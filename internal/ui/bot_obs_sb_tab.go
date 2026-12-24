package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// --- Sub-tab 5: OBS Studio WebSocket v5 ---

func (v *BotTabView) buildOBSTab() fyne.CanvasObject {
	v.obsEnabledCheck = widget.NewCheck("Enable OBS Studio WebSocket v5 Integration", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.OBS.Enabled = checked
		})
	})

	v.obsAutoReconnChk = widget.NewCheck("Auto-Connect & Reconnect Automatically", func(checked bool) {
		if v.initializing {
			return
		}
		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.OBS.AutoReconnect = checked
		})
	})

	v.obsHostEntry = NewScrollPassEntry()
	v.obsHostEntry.SetPlaceHolder(config.DefaultOBSHost)
	v.obsPortEntry = NewScrollPassEntry()
	v.obsPortEntry.SetPlaceHolder(strconv.Itoa(config.DefaultOBSPort))
	v.obsPasswordEntry = widget.NewPasswordEntry()
	v.obsPasswordEntry.SetPlaceHolder("Stored encrypted in OS Keyring (never config.json)")

	v.obsConnectBtn = widget.NewButtonWithIcon("Save & Connect OBS", theme.LoginIcon(), v.saveAndConnectOBS)
	v.obsConnectBtn.Importance = widget.HighImportance
	v.obsDisconnectBtn = widget.NewButtonWithIcon("Disconnect", theme.LogoutIcon(), func() {
		if v.session != nil && v.session.BotEngine() != nil && v.session.BotEngine().OBSClient() != nil {
			v.session.BotEngine().OBSClient().Disconnect()
			v.reportStatus("OBS WebSocket disconnected.")
			v.Refresh()
		}
	})
	v.obsTestBtn = widget.NewButtonWithIcon("Test Connection", theme.ConfirmIcon(), v.testOBSConnection)
	v.obsInventoryLbl = widget.NewLabel("")
	v.obsInventoryLbl.Wrapping = fyne.TextWrapWord
	v.obsRefreshBtn = widget.NewButtonWithIcon("Refresh OBS Lists", theme.ViewRefreshIcon(), func() {
		client := v.obsClient()
		if client == nil || !client.IsConnected() {
			v.reportStatus("Connect to OBS Studio first.")
			return
		}
		v.ensureTasks().RunLatest("obs_refresh_lists", func(parentCtx context.Context) UIEvent {
			ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
			defer cancel()
			_, err1 := client.ListScenes(ctx, true)
			_, err2 := client.ListInputs(ctx, true)
			_, err3 := client.ListTransitions(ctx, true)
			firstErr := err1
			if firstErr == nil {
				firstErr = err2
			}
			if firstErr == nil {
				firstErr = err3
			}
			return uiPostEvent{fn: func() {
				if v.closed.Load() {
					return
				}
				v.refreshOBSInventorySummary()
				if firstErr != nil {
					v.reportStatus("Warning: Partial OBS list refresh failed: " + firstErr.Error())
					return
				}
				v.reportStatus("Refreshed OBS scenes, inputs, and transitions.")
			}}
		})
	})

	credRows := container.NewVBox(
		container.NewGridWithColumns(
			2,
			NewFormRow(155, "OBS Host:", v.obsHostEntry),
			NewFormRow(90, "OBS Port:", v.obsPortEntry),
		),
		NewFormRow(155, "WebSocket Password:", v.obsPasswordEntry),
	)

	card := NewSectionCard(
		"OBS Studio WebSocket v5",
		"Configure obs-websocket (Tools > WebSocket Server Settings in OBS Studio v28+)",
		container.NewVBox(
			NewAccentRowCard(container.NewVBox(
				newStatusIndicatorRow(v.obsStatusDot, v.obsStatusLbl),
				container.NewThemeOverride(v.obsInventoryLbl, sharedSubtleTextTheme),
			), badgeEmerald),
			container.NewGridWithColumns(2, v.obsEnabledCheck, v.obsAutoReconnChk),
			NewSubsectionHeader("Connection Credentials"),
			credRows,
			newPaddingBox(0, 4, 0, 2, container.NewHBox(v.obsConnectBtn, v.obsDisconnectBtn, v.obsTestBtn, v.obsRefreshBtn)),
		),
	)
	capsCard := NewSectionCard(
		"OBS Studio Capabilities",
		"Sub-actions and state queries exposed via obs-websocket v5",
		NewSubgroupBox(container.NewVBox(
			NewCompactRowCard(container.NewBorder(nil, nil, NewBadgePill("Scenes & Transitions", badgeSky), nil,
				container.NewThemeOverride(widget.NewLabel("Switch program scenes, trigger Studio Mode transitions, and read active scene state."), sharedSubtleTextTheme))),
			NewCompactRowCard(container.NewBorder(nil, nil, NewBadgePill("Sources & Filters", badgeEmerald), nil,
				container.NewThemeOverride(widget.NewLabel("Show/hide sources, toggle filters, and zoom or reset scene item transforms smoothly."), sharedSubtleTextTheme))),
			NewCompactRowCard(container.NewBorder(nil, nil, NewBadgePill("Audio & Recording", badgeSlate), nil,
				container.NewThemeOverride(widget.NewLabel("Mute/unmute OBS audio inputs, save replay buffers, and manage stream/record state."), sharedSubtleTextTheme))),
		)),
	)

	v.refreshOBSInventorySummary()
	return newPanelVScroll(container.NewVBox(card, newPaddingBox(0, 4, 0, 0, capsCard)))
}

func buildActionTestRunArgs(act *config.BotActionDef) map[string]string {
	args := map[string]string{
		"platform":    "twitch",
		"user":        "tester",
		"displayName": "tester",
		"userId":      "test-user-1",
		"message":     "test run",
		"arg0":        "test",
		"targetUser":  "test",
		"rawInput":    "test",
	}
	if act == nil || len(act.TestArgs) == 0 {
		return args
	}
	overridden := make(map[string]bool, len(act.TestArgs))
	for rawKey, val := range act.TestArgs {
		k := strings.TrimSpace(strings.Trim(strings.TrimSpace(rawKey), "%"))
		if k == "" {
			continue
		}
		args[k] = val
		overridden[k] = true
	}
	if overridden["arg0"] && !overridden["targetUser"] {
		args["targetUser"] = strings.TrimPrefix(strings.TrimSpace(args["arg0"]), "@")
	}
	if overridden["arg0"] && !overridden["rawInput"] {
		args["rawInput"] = args["arg0"]
	}
	if overridden["user"] && !overridden["displayName"] {
		args["displayName"] = args["user"]
	}
	return args
}

func (v *BotTabView) syncOBSFieldsFromConfig(b config.BotAutomationConfig) {
	v.initializing = true
	defer func() { v.initializing = false }()

	if v.obsEnabledCheck != nil && v.obsEnabledCheck.Checked != b.OBS.Enabled {
		v.obsEnabledCheck.SetChecked(b.OBS.Enabled)
	}
	if v.obsAutoReconnChk != nil && v.obsAutoReconnChk.Checked != b.OBS.AutoReconnect {
		v.obsAutoReconnChk.SetChecked(b.OBS.AutoReconnect)
	}
	if v.obsHostEntry != nil {
		host := b.OBS.Host
		if host == "" {
			host = config.DefaultOBSHost
		}
		if v.obsHostEntry.Text != host {
			v.obsHostEntry.SetText(host)
		}
	}
	if v.obsPortEntry != nil {
		port := b.OBS.Port
		if port <= 0 {
			port = config.DefaultOBSPort
		}
		portStr := strconv.Itoa(port)
		if v.obsPortEntry.Text != portStr {
			v.obsPortEntry.SetText(portStr)
		}
	}
	if v.obsPasswordEntry != nil && v.session != nil && v.session.Secrets() != nil {
		pw, _ := v.session.Secrets().Get(config.SecretOBSPassword)
		if v.obsPasswordEntry.Text != pw {
			v.obsPasswordEntry.SetText(pw)
		}
	}
}

func (v *BotTabView) saveOBSSettings() (host string, port int, pw string) {
	host = strings.TrimSpace(v.obsHostEntry.Text)
	if host == "" {
		host = config.DefaultOBSHost
	}
	port, _ = strconv.Atoi(strings.TrimSpace(v.obsPortEntry.Text))
	if port <= 0 || port > 65535 {
		port = config.DefaultOBSPort
	}
	pw = v.obsPasswordEntry.Text
	if v.session != nil && v.session.Secrets() != nil {
		if pw == "" {
			_ = v.session.Secrets().Delete(config.SecretOBSPassword)
		} else {
			_ = v.session.Secrets().Set(config.SecretOBSPassword, pw)
		}
	}
	autoConn := v.obsAutoReconnChk != nil && v.obsAutoReconnChk.Checked
	_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
		b.OBS.Enabled = true
		b.OBS.Host = host
		b.OBS.Port = port
		b.OBS.AutoReconnect = autoConn
	})
	return host, port, pw
}

func (v *BotTabView) saveAndConnectOBS() {
	host, port, pw := v.saveOBSSettings()
	if v.session == nil || v.session.BotEngine() == nil || v.session.BotEngine().OBSClient() == nil {
		v.reportStatus("OBS settings saved.")
		return
	}
	client := v.session.BotEngine().OBSClient()
	if v.obsAutoReconnChk != nil && v.obsAutoReconnChk.Checked {
		client.StartAutoReconnect(host, port, pw)
		v.reportStatus(fmt.Sprintf("Connecting to OBS WebSocket at %s:%d...", host, port))
		return
	}
	v.ensureTasks().RunLatest("obs_connect", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 8*time.Second)
		defer cancel()
		err := client.Connect(ctx, host, port, pw)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				v.reportStatus("OBS connection failed: " + err.Error())
			} else {
				v.reportStatus("Connected to OBS WebSocket.")
			}
			v.Refresh()
		}}
	})
}

func (v *BotTabView) testOBSConnection() {
	host, port, pw := v.saveOBSSettings()
	if v.session == nil || v.session.BotEngine() == nil || v.session.BotEngine().OBSClient() == nil {
		v.reportStatus("OBS client unavailable.")
		return
	}
	client := v.session.BotEngine().OBSClient()
	v.ensureTasks().RunLatest("obs_test", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 8*time.Second)
		defer cancel()
		if !client.IsConnected() {
			if err := client.Connect(ctx, host, port, pw); err != nil {
				return uiPostEvent{fn: func() {
					if v.closed.Load() {
						return
					}
					v.reportStatus("OBS test failed: " + err.Error())
					v.Refresh()
				}}
			}
		}
		_, err := client.Call(ctx, "GetVersion", nil)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				v.reportStatus("OBS GetVersion failed: " + err.Error())
			} else {
				st := client.Status()
				v.reportStatus(fmt.Sprintf("OBS Studio %s responding at %s", st.OBSVersion, st.Address))
			}
			v.Refresh()
		}}
	})
}

func splitCommaTrim(raw string) []string {
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func varKindAllowed(kind string, allowedKinds []string) bool {
	if len(allowedKinds) == 0 {
		return true
	}
	norm := strings.ToLower(strings.TrimSpace(kind))
	if norm == "" {
		norm = "string"
	}
	for _, ak := range allowedKinds {
		if strings.EqualFold(norm, strings.TrimSpace(ak)) {
			return true
		}
	}
	return false
}

func emptyBotVarHint(scopeKey string, allowedKinds []string) string {
	typeDesc := ""
	switch {
	case len(allowedKinds) == 1 && strings.EqualFold(allowedKinds[0], "list"):
		typeDesc = "List / Array "
	case len(allowedKinds) == 1 && strings.EqualFold(allowedKinds[0], "string"):
		typeDesc = "Text "
	case len(allowedKinds) > 0 && varKindAllowed("int", allowedKinds) && varKindAllowed("float", allowedKinds):
		typeDesc = "numeric (Int / Float) "
	}
	if scopeKey == "action" {
		return fmt.Sprintf("No %sPer-Action variables declared yet. Click Edit on this Action to declare one.", typeDesc)
	}
	return fmt.Sprintf("No %svariables declared for this scope yet. Declare one in Bot → Queues & Variables.", typeDesc)
}

func populateBotVarKeyChoices(
	cfg config.BotAutomationConfig,
	curAction *config.BotActionDef,
	scopeKey, preferredKey string,
	allowedKinds []string,
	varKeySelect *widget.Select,
	varKeyHintLbl *widget.Label,
	varKindSelect *widget.Select,
	syncing *bool,
) (varOptionToKey, varKeyToKind map[string]string) {
	var opts []string
	varOptionToKey = make(map[string]string)
	varKeyToKind = make(map[string]string)
	keyToOpt := make(map[string]string)
	allDeclared := make(map[string]struct{})

	addVar := func(name, kind string) {
		allDeclared[strings.ToLower(name)] = struct{}{}
		if !varKindAllowed(kind, allowedKinds) {
			return
		}
		lbl := fmt.Sprintf("%s (%s)", name, botOptionLabel(botVarKindOptions, kind))
		opts = append(opts, lbl)
		varOptionToKey[lbl] = name
		varKeyToKind[name] = kind
		keyToOpt[strings.ToLower(name)] = lbl
	}

	switch scopeKey {
	case "action":
		if curAction != nil {
			for _, av := range curAction.Variables {
				avCopy := av
				avCopy.Scope = "action"
				effKind, _ := effectiveDeclaredVarKind(avCopy, nil)
				addVar(av.Name, effKind)
			}
		}
	case "session":
		for _, dv := range cfg.Variables {
			if strings.EqualFold(dv.Scope, "session") {
				effKind, _ := effectiveDeclaredVarKind(dv, nil)
				addVar(dv.Name, effKind)
			}
		}
	default:
		for _, dv := range cfg.Variables {
			if !strings.EqualFold(dv.Scope, "session") {
				effKind, _ := effectiveDeclaredVarKind(dv, nil)
				addVar(dv.Name, effKind)
			}
		}
	}

	sortStringsNaturalFold(opts)
	cleanPref := strings.TrimSpace(preferredKey)
	if cleanPref != "" {
		_, inScope := allDeclared[strings.ToLower(cleanPref)]
		if _, exists := keyToOpt[strings.ToLower(cleanPref)]; !exists && !inScope {
			legacyLbl := cleanPref + " (Undeclared)"
			opts = append(opts, legacyLbl)
			varOptionToKey[legacyLbl] = cleanPref
			keyToOpt[strings.ToLower(cleanPref)] = legacyLbl
		}
	}

	*syncing = true
	varKeySelect.Options = opts
	if len(opts) == 0 {
		varKeySelect.ClearSelected()
		varKeySelect.Disable()
		varKeyHintLbl.SetText(emptyBotVarHint(scopeKey, allowedKinds))
		varKeyHintLbl.Show()
	} else {
		varKeySelect.Enable()
		if lbl, ok := keyToOpt[strings.ToLower(cleanPref)]; ok {
			varKeySelect.SetSelected(lbl)
		} else {
			varKeySelect.SetSelected(opts[0])
		}
		varKeyHintLbl.Hide()
	}
	varKeySelect.Refresh()
	if selKey, ok := varOptionToKey[varKeySelect.Selected]; ok {
		if kind, hasKind := varKeyToKind[selKey]; hasKind && kind != "" && varKindSelect != nil {
			varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, kind))
		}
	}
	*syncing = false
	return varOptionToKey, varKeyToKind
}

type botSetVarEditor struct {
	win       fyne.Window
	cfg       config.BotAutomationConfig
	curAction *config.BotActionDef
	botVars   []TemplateVar
	onStatus  func(string)

	syncing        bool
	varOptionToKey map[string]string
	varKeyToKind   map[string]string

	scopeSelect        *widget.Select
	userKeyEntry       *widget.Entry
	argKeyEntry        *widget.SelectEntry
	varKeySelect       *widget.Select
	varKeyHintLbl      *widget.Label
	varKeyBox          *fyne.Container
	varKindSelect      *widget.Select
	modeSelect         *widget.Select
	valEntry           *widget.Entry
	defaultValEntry    *widget.Entry
	valRevealed        bool
	defRevealed        bool
	valToggleBtn       *widget.Button
	defToggleBtn       *widget.Button
	regexPatternEntry  *widget.Entry
	regexOutputEntry   *widget.Entry
	caseInsensitiveChk *widget.Check
	regexHintLbl       *widget.Label
	root               *fyne.Container
}

func newBotSetVarEditor(
	win fyne.Window,
	cfg config.BotAutomationConfig,
	curAction *config.BotActionDef,
	cur config.BotSubActionDef,
	botVars []TemplateVar,
	onStatus func(string),
) *botSetVarEditor {
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}
	ed := &botSetVarEditor{
		win:       win,
		cfg:       cfg,
		curAction: curAction,
		botVars:   botVars,
		onStatus:  onStatus,
	}

	initScope := canonicalBotVarScope(cur.Scope)
	ed.scopeSelect = widget.NewSelect(botOptionLabels(botVarScopeOptions), nil)
	ed.scopeSelect.SetSelected(botOptionLabel(botVarScopeOptions, initScope))

	ed.varKindSelect = widget.NewSelect(botOptionLabels(botVarKindOptions), nil)
	ed.varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, cur.VarKind))

	ed.userKeyEntry = widget.NewEntry()
	ed.userKeyEntry.SetPlaceHolder("Per-user variable name")
	ed.userKeyEntry.SetText(cur.Key)

	ed.argKeyEntry = widget.NewSelectEntry([]string{"arg0", "arg1", "arg2", "targetUser", "rawInput"})
	ed.argKeyEntry.SetPlaceHolder("Argument name (e.g. arg0, targetUser)")
	ed.argKeyEntry.SetText(cur.Key)

	ed.varKeyHintLbl = widget.NewLabel("")
	ed.varKeyHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.varKeyHintLbl.Wrapping = fyne.TextWrapWord

	ed.modeSelect = widget.NewSelect(botOptionLabels(botSetVarModeOptions), nil)
	initMode := strings.ToLower(strings.TrimSpace(cur.ValueMode))
	if initMode == "" && strings.TrimSpace(cur.Key) != "" {
		initMode = "direct"
	}

	ed.varKeySelect = widget.NewSelect(nil, func(sel string) {
		if ed.syncing {
			return
		}
		if k, ok := ed.varOptionToKey[sel]; ok {
			if kind, hasKind := ed.varKeyToKind[k]; hasKind && kind != "" {
				ed.syncing = true
				ed.varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, kind))
				ed.syncing = false
			}
		}
		curScope := botOptionKey(botVarScopeOptions, ed.scopeSelect.Selected)
		curMode := botOptionKey(botSetVarModeOptions, ed.modeSelect.Selected)
		ed.valRevealed = false
		ed.defRevealed = false
		ed.syncModesForKind(ed.selectedVarKind(curScope), curMode)
		ed.rebuild()
	})
	ed.varKindSelect.OnChanged = func(_ string) {
		if ed.syncing {
			return
		}
		curScope := botOptionKey(botVarScopeOptions, ed.scopeSelect.Selected)
		curMode := botOptionKey(botSetVarModeOptions, ed.modeSelect.Selected)
		ed.syncModesForKind(ed.selectedVarKind(curScope), curMode)
		ed.rebuild()
	}
	ed.varKeyBox = container.NewVBox(ed.varKeySelect, ed.varKeyHintLbl)

	ed.valEntry = widget.NewEntry()
	ed.valEntry.SetPlaceHolder("Value or %token% (e.g. %arg0%)")
	ed.valEntry.SetText(cur.Value)
	ed.valToggleBtn = widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
		ed.valRevealed = !ed.valRevealed
		if ed.valRevealed {
			ed.valToggleBtn.SetIcon(theme.VisibilityOffIcon())
		} else {
			ed.valToggleBtn.SetIcon(theme.VisibilityIcon())
		}
		ed.valEntry.Password = !ed.valRevealed
		ed.valEntry.Refresh()
	})
	ed.valToggleBtn.Importance = widget.LowImportance

	ed.defaultValEntry = widget.NewEntry()
	ed.defaultValEntry.SetPlaceHolder("Optional fallback when value is empty")
	ed.defaultValEntry.SetText(cur.DefaultValue)
	ed.defToggleBtn = widget.NewButtonWithIcon("", theme.VisibilityIcon(), func() {
		ed.defRevealed = !ed.defRevealed
		if ed.defRevealed {
			ed.defToggleBtn.SetIcon(theme.VisibilityOffIcon())
		} else {
			ed.defToggleBtn.SetIcon(theme.VisibilityIcon())
		}
		ed.defaultValEntry.Password = !ed.defRevealed
		ed.defaultValEntry.Refresh()
	})
	ed.defToggleBtn.Importance = widget.LowImportance

	ed.regexPatternEntry = widget.NewEntry()
	ed.regexPatternEntry.SetPlaceHolder("e.g. ^@?([A-Za-z0-9_]+)$")
	ed.regexPatternEntry.SetText(cur.RegexPattern)

	ed.regexOutputEntry = widget.NewEntry()
	ed.regexOutputEntry.SetPlaceHolder("e.g. $1, ${name}, or GZClayground (blank = $1/$0)")
	ed.regexOutputEntry.SetText(cur.RegexOutput)

	ed.caseInsensitiveChk = widget.NewCheck("Case Insensitive (ignore uppercase/lowercase)", nil)
	ed.caseInsensitiveChk.SetChecked(cur.IsCaseInsensitive())

	ed.regexHintLbl = widget.NewLabel("Regex Extract leaves the variable unchanged if no match is found; use $1/${name} for captures or a literal value to normalize.")
	ed.regexHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.regexHintLbl.Wrapping = fyne.TextWrapWord

	ed.root = container.NewVBox()
	ed.syncScopeKey(initScope, cur.Key, initMode)
	ed.rebuild()

	ed.scopeSelect.OnChanged = func(sel string) {
		if ed.syncing {
			return
		}
		nextScope := botOptionKey(botVarScopeOptions, sel)
		pref := strings.TrimSpace(cur.Key)
		switch {
		case nextScope == "arg" && strings.TrimSpace(ed.argKeyEntry.Text) != "":
			pref = strings.TrimSpace(ed.argKeyEntry.Text)
		case nextScope == "user_persistent" && strings.TrimSpace(ed.userKeyEntry.Text) != "":
			pref = strings.TrimSpace(ed.userKeyEntry.Text)
		default:
			if k, ok := ed.varOptionToKey[ed.varKeySelect.Selected]; ok {
				pref = k
			}
		}
		curMode := botOptionKey(botSetVarModeOptions, ed.modeSelect.Selected)
		ed.valRevealed = false
		ed.defRevealed = false
		ed.syncScopeKey(nextScope, pref, curMode)
		ed.rebuild()
	}
	ed.modeSelect.OnChanged = func(_ string) {
		if ed.syncing {
			return
		}
		ed.rebuild()
	}

	return ed
}

func setVarModesForKind(kind string) []botOption {
	pick := func(keys ...string) []botOption {
		out := make([]botOption, 0, len(keys))
		for _, k := range keys {
			for _, opt := range botSetVarModeOptions {
				if opt.Key == k {
					out = append(out, opt)
					break
				}
			}
		}
		return out
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "list":
		return pick("list_add_unique", "list_append", "list_remove", "list_clear", "direct")
	case "int", "float", "bool":
		return pick("direct")
	default:
		return pick("direct", "regex_extract", "regex_replace")
	}
}

func (e *botSetVarEditor) isDeclaredVarSelected(scope string) bool {
	if scope == "arg" || scope == "user_persistent" {
		return false
	}
	selKey := strings.TrimSpace(e.varOptionToKey[e.varKeySelect.Selected])
	if selKey == "" {
		return true
	}
	_, declared := e.varKeyToKind[selKey]
	return declared
}

func (e *botSetVarEditor) selectedVarKind(scope string) string {
	switch scope {
	case "arg":
		return "string"
	case "user_persistent":
		k := botOptionKey(botVarKindOptions, e.varKindSelect.Selected)
		if k == "" {
			return "string"
		}
		return k
	default:
		if selKey, ok := e.varOptionToKey[e.varKeySelect.Selected]; ok {
			if kind, declared := e.varKeyToKind[selKey]; declared && strings.TrimSpace(kind) != "" {
				return strings.ToLower(strings.TrimSpace(kind))
			}
		}
		k := botOptionKey(botVarKindOptions, e.varKindSelect.Selected)
		if k == "" {
			return "string"
		}
		return k
	}
}

func (e *botSetVarEditor) syncModesForKind(kind, preferredMode string) {
	allowed := setVarModesForKind(kind)
	if len(allowed) == 0 {
		allowed = setVarModesForKind("string")
	}
	chosen := allowed[0].Key
	cleanPref := strings.ToLower(strings.TrimSpace(preferredMode))
	for _, opt := range allowed {
		if strings.EqualFold(opt.Key, cleanPref) {
			chosen = opt.Key
			break
		}
	}
	e.syncing = true
	e.modeSelect.Options = botOptionLabels(allowed)
	e.modeSelect.SetSelected(botOptionLabel(allowed, chosen))
	e.modeSelect.Refresh()
	e.syncing = false
}

func (e *botSetVarEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botSetVarEditor) syncScopeKey(scopeKey, preferredKey, preferredMode string) {
	switch scopeKey {
	case "arg":
		if strings.TrimSpace(e.argKeyEntry.Text) == "" && strings.TrimSpace(preferredKey) != "" {
			e.argKeyEntry.SetText(strings.TrimSpace(preferredKey))
		}
		e.syncing = true
		e.varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, "string"))
		e.varKindSelect.Disable()
		e.syncing = false
		e.syncModesForKind("string", preferredMode)
		e.varKeyBox.Objects = []fyne.CanvasObject{e.argKeyEntry}
		e.varKeyBox.Refresh()
	case "user_persistent":
		e.varKindSelect.Enable()
		e.syncModesForKind(e.selectedVarKind(scopeKey), preferredMode)
		e.varKeyBox.Objects = []fyne.CanvasObject{e.userKeyEntry}
		e.varKeyBox.Refresh()
	default:
		e.varOptionToKey, e.varKeyToKind = populateBotVarKeyChoices(e.cfg, e.curAction, scopeKey, preferredKey, nil, e.varKeySelect, e.varKeyHintLbl, e.varKindSelect, &e.syncing)
		if e.isDeclaredVarSelected(scopeKey) {
			e.varKindSelect.Disable()
		} else {
			e.varKindSelect.Enable()
		}
		e.syncModesForKind(e.selectedVarKind(scopeKey), preferredMode)
		e.varKeyBox.Objects = []fyne.CanvasObject{e.varKeySelect, e.varKeyHintLbl}
		e.varKeyBox.Refresh()
	}
}

func isBotSubActionVarSensitive(b config.BotAutomationConfig, selectedActionID string, sa config.BotSubActionDef) bool {
	if !strings.EqualFold(strings.TrimSpace(sa.Kind), "set_var") && !strings.EqualFold(strings.TrimSpace(sa.Kind), "inc_var") {
		return false
	}
	scope := canonicalBotVarScope(sa.Scope)
	key := strings.TrimSpace(sa.Key)
	if key == "" {
		return false
	}
	switch scope {
	case "action":
		for _, a := range b.Actions {
			if selectedActionID != "" && a.ID == selectedActionID {
				return a.IsActionVariableSensitive(key)
			}
		}
		if sa.ID != "" {
			for _, a := range b.Actions {
				if subActionsContainID(a.SubActions, sa.ID) && a.IsActionVariableSensitive(key) {
					return true
				}
			}
		}
		return false
	case "global_persistent", "session":
		return b.IsVariableSensitive(scope, key)
	default:
		return false
	}
}

func subActionsContainID(steps []config.BotSubActionDef, id string) bool {
	for _, s := range steps {
		if s.ID == id {
			return true
		}
		if subActionsContainID(s.ThenSubActions, id) ||
			subActionsContainID(s.ElseSubActions, id) ||
			subActionsContainID(s.SubActions, id) {
			return true
		}
	}
	return false
}

func (e *botSetVarEditor) isSelectedVarSensitive(scope string) bool {
	switch scope {
	case "arg", "user_persistent":
		return false
	case "action":
		if e.curAction == nil {
			return false
		}
		selKey := strings.TrimSpace(e.varOptionToKey[e.varKeySelect.Selected])
		return e.curAction.IsActionVariableSensitive(selKey)
	default:
		selKey := strings.TrimSpace(e.varOptionToKey[e.varKeySelect.Selected])
		return e.cfg.IsVariableSensitive(scope, selKey)
	}
}

func (e *botSetVarEditor) syncSensitiveMasking(sensitive bool) {
	if !sensitive {
		e.valEntry.Password = false
		e.defaultValEntry.Password = false
		e.valEntry.Refresh()
		e.defaultValEntry.Refresh()
		return
	}
	e.valEntry.Password = !e.valRevealed
	if e.valRevealed {
		e.valToggleBtn.SetIcon(theme.VisibilityOffIcon())
	} else {
		e.valToggleBtn.SetIcon(theme.VisibilityIcon())
	}
	e.defaultValEntry.Password = !e.defRevealed
	if e.defRevealed {
		e.defToggleBtn.SetIcon(theme.VisibilityOffIcon())
	} else {
		e.defToggleBtn.SetIcon(theme.VisibilityIcon())
	}
	e.valEntry.Refresh()
	e.defaultValEntry.Refresh()
}

func (e *botSetVarEditor) rebuild() {
	scope := botOptionKey(botVarScopeOptions, e.scopeSelect.Selected)
	kind := e.selectedVarKind(scope)
	allowedModes := setVarModesForKind(kind)
	mode := botOptionKey(allowedModes, e.modeSelect.Selected)
	sensitive := e.isSelectedVarSensitive(scope)
	e.syncSensitiveMasking(sensitive)
	wrapSensitive := func(field fyne.CanvasObject, btn *widget.Button) fyne.CanvasObject {
		if !sensitive {
			return field
		}
		return container.NewBorder(nil, nil, nil, newPaddingBox(4, 0, 0, 0, btn), field)
	}
	keyLabel := "Variable"
	if scope == "arg" {
		keyLabel = "Argument"
	}

	items := []*widget.FormItem{
		widget.NewFormItem("Scope", e.scopeSelect),
		widget.NewFormItem(keyLabel, e.varKeyBox),
	}
	if scope == "user_persistent" || (scope != "arg" && !e.isDeclaredVarSelected(scope)) {
		items = append(items, widget.NewFormItem("Type", e.varKindSelect))
	}
	if len(allowedModes) > 1 {
		items = append(items, widget.NewFormItem("Value Mode", e.modeSelect))
	}

	switch mode {
	case "regex_extract", "regex_replace":
		items = append(items,
			widget.NewFormItem("Source Value", withBotVarHelpVars(e.win, "Source Value", e.valEntry, e.botVars, e.onStatus)),
			widget.NewFormItem("Regex Pattern", e.regexPatternEntry),
			widget.NewFormItem("Output Template", withBotVarHelpVars(e.win, "Regex Output", e.regexOutputEntry, e.botVars, e.onStatus)),
			widget.NewFormItem("Matching", e.caseInsensitiveChk),
			widget.NewFormItem("", e.regexHintLbl),
		)
	case "list_add_unique", "list_append", "list_remove":
		e.valEntry.SetPlaceHolder("Item to add or remove (e.g. %user% or %arg0%)")
		items = append(items,
			widget.NewFormItem("Item Value", withBotVarHelpVars(e.win, "List Item Value", e.valEntry, e.botVars, e.onStatus)),
		)
		if mode == "list_add_unique" || mode == "list_remove" {
			items = append(items, widget.NewFormItem("Matching", e.caseInsensitiveChk))
		}
		listHint := "Adds the item only if it is not already in the list (atomic across concurrent runs)."
		switch mode {
		case "list_append":
			listHint = "Appends the item to the end of the list even if duplicates exist."
		case "list_remove":
			listHint = "Removes all matching items from the list."
		}
		hintLbl := widget.NewLabel(listHint)
		hintLbl.TextStyle = fyne.TextStyle{Italic: true}
		hintLbl.Wrapping = fyne.TextWrapWord
		items = append(items, widget.NewFormItem("", hintLbl))
	case "list_clear":
		clearHint := widget.NewLabel("Removes all items from the list (resets to []).")
		clearHint.TextStyle = fyne.TextStyle{Italic: true}
		clearHint.Wrapping = fyne.TextWrapWord
		items = append(items, widget.NewFormItem("", clearHint))
	default:
		if kind == "list" {
			e.valEntry.SetPlaceHolder("Comma-separated items (e.g. Alice, Bob) or %token%")
		} else {
			e.valEntry.SetPlaceHolder("Value or %token% (e.g. %arg0%)")
		}
		items = append(items,
			widget.NewFormItem("Value", wrapSensitive(withBotVarHelpVars(e.win, "Variable Value", e.valEntry, e.botVars, e.onStatus), e.valToggleBtn)),
			widget.NewFormItem("Default Value", wrapSensitive(withBotVarHelpVars(e.win, "Default Value", e.defaultValEntry, e.botVars, e.onStatus), e.defToggleBtn)),
		)
	}

	e.root.Objects = []fyne.CanvasObject{widget.NewForm(items...)}
	e.root.Refresh()
}

func (e *botSetVarEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	dst.Scope = botOptionKey(botVarScopeOptions, e.scopeSelect.Selected)
	switch dst.Scope {
	case "arg":
		dst.Key = strings.TrimSpace(e.argKeyEntry.Text)
	case "user_persistent":
		dst.Key = strings.TrimSpace(e.userKeyEntry.Text)
	default:
		dst.Key = strings.TrimSpace(e.varOptionToKey[e.varKeySelect.Selected])
	}
	dst.VarKind = e.selectedVarKind(dst.Scope)
	mode := botOptionKey(setVarModesForKind(dst.VarKind), e.modeSelect.Selected)
	switch mode {
	case "regex_extract", "regex_replace":
		dst.Value = e.valEntry.Text
		dst.DefaultValue = ""
		dst.ValueMode = mode
		dst.RegexPattern = strings.TrimSpace(e.regexPatternEntry.Text)
		dst.RegexOutput = e.regexOutputEntry.Text
		ci := e.caseInsensitiveChk.Checked
		dst.CaseInsensitive = &ci
	case "list_add_unique", "list_remove":
		dst.Value = e.valEntry.Text
		dst.DefaultValue = ""
		dst.ValueMode = mode
		dst.RegexPattern = ""
		dst.RegexOutput = ""
		ci := e.caseInsensitiveChk.Checked
		dst.CaseInsensitive = &ci
	case "list_append":
		dst.Value = e.valEntry.Text
		dst.DefaultValue = ""
		dst.ValueMode = mode
		dst.RegexPattern = ""
		dst.RegexOutput = ""
		dst.CaseInsensitive = nil
	case "list_clear":
		dst.Value = ""
		dst.DefaultValue = ""
		dst.ValueMode = mode
		dst.RegexPattern = ""
		dst.RegexOutput = ""
		dst.CaseInsensitive = nil
	default:
		dst.Value = e.valEntry.Text
		dst.DefaultValue = e.defaultValEntry.Text
		dst.ValueMode = ""
		dst.RegexPattern = ""
		dst.RegexOutput = ""
		dst.CaseInsensitive = nil
	}
}

func formatBotVarCardValue(kind, raw string) string {
	if !strings.EqualFold(strings.TrimSpace(kind), "list") {
		return fmt.Sprintf("%q", raw)
	}
	items := config.ParseBotList(raw)
	if len(items) == 0 {
		return "0 items"
	}
	preview := items
	suffix := ""
	if len(items) > 3 {
		preview = items[:3]
		suffix = ", …"
	}
	return fmt.Sprintf("%d items: %s%s", len(items), strings.Join(preview, ", "), suffix)
}

func declaredListTokens(botCfg config.BotAutomationConfig, action *config.BotActionDef) []string {
	var globalTokens, sessionTokens, actionTokens []string
	for _, dv := range botCfg.Variables {
		name := strings.TrimSpace(dv.Name)
		if name == "" {
			continue
		}
		kind, _ := effectiveDeclaredVarKind(dv, nil)
		if kind != "list" {
			continue
		}
		if strings.EqualFold(dv.Scope, "session") {
			sessionTokens = append(sessionTokens, fmt.Sprintf("%%session.%s%%", name))
		} else {
			globalTokens = append(globalTokens, fmt.Sprintf("%%global.%s%%", name))
		}
	}
	if action != nil {
		for _, av := range action.Variables {
			name := strings.TrimSpace(av.Name)
			if name == "" {
				continue
			}
			avCopy := av
			avCopy.Scope = "action"
			kind, _ := effectiveDeclaredVarKind(avCopy, nil)
			if kind != "list" {
				continue
			}
			actionTokens = append(actionTokens, fmt.Sprintf("%%action.%s%%", name))
		}
	}
	out := make([]string, 0, len(globalTokens)+len(sessionTokens)+len(actionTokens))
	out = append(out, globalTokens...)
	out = append(out, sessionTokens...)
	out = append(out, actionTokens...)
	return out
}

func filterBotListHelpVars(cfg config.BotAutomationConfig, action *config.BotActionDef, provided []TemplateVar) []TemplateVar {
	allowed := make(map[string]struct{})
	for _, tok := range declaredListTokens(cfg, action) {
		allowed[strings.ToLower(tok)] = struct{}{}
	}
	allowed["%rawinput%"] = struct{}{}
	allowed["%httpresponse%"] = struct{}{}

	var filtered []TemplateVar
	seen := make(map[string]struct{})
	for _, tv := range provided {
		key := strings.ToLower(strings.TrimSpace(tv.Var))
		if strings.Contains(key, "<list>") {
			continue
		}
		_, isAllowed := allowed[key]
		isListDesc := strings.Contains(strings.ToLower(tv.Desc), "(list)")
		if isAllowed || isListDesc {
			if _, dup := seen[key]; !dup {
				filtered = append(filtered, tv)
				seen[key] = struct{}{}
			}
		}
	}
	if len(filtered) == 0 {
		return BotListTemplateVars(cfg, action, nil)
	}
	for _, fallback := range []TemplateVar{
		{Var: "%rawInput%", Desc: "Comma-separated arguments typed after a !command"},
		{Var: "%httpResponse%", Desc: "JSON array or comma/newline-separated HTTP response body"},
	} {
		key := strings.ToLower(fallback.Var)
		if _, dup := seen[key]; !dup {
			filtered = append(filtered, fallback)
			seen[key] = struct{}{}
		}
	}
	return filtered
}

type botForEachEditor struct {
	targetMap    map[string]string
	listHelpVars []TemplateVar

	modeSelect       *widget.Select
	listSourceEntry  *widget.Entry
	listSourceSelect *widget.SelectEntry
	listHintLbl      *widget.Label
	targetActSelect  *widget.Select
	targetActRow     *fyne.Container
	itemVarEntry     *widget.SelectEntry
	delayEntry       *widget.Entry
	stopOnBreakChk   *widget.Check
	stopOnBreakRow   *fyne.Container
	hintLbl          *widget.Label
	root             *fyne.Container
}

func newBotForEachEditor(
	win fyne.Window,
	cfg config.BotAutomationConfig,
	curAction *config.BotActionDef,
	cur config.BotSubActionDef,
	targetActLabels []string,
	targetMap, targetRevMap map[string]string,
	botVars []TemplateVar,
	onStatus func(string),
) *botForEachEditor {
	listVars := filterBotListHelpVars(cfg, curAction, botVars)
	ed := &botForEachEditor{
		targetMap:    targetMap,
		listHelpVars: listVars,
	}

	var listTokens []string
	seenTok := make(map[string]struct{})
	for _, tok := range declaredListTokens(cfg, curAction) {
		k := strings.ToLower(strings.TrimSpace(tok))
		if _, dup := seenTok[k]; !dup {
			listTokens = append(listTokens, tok)
			seenTok[k] = struct{}{}
		}
	}
	for _, tv := range listVars {
		if !strings.Contains(strings.ToLower(tv.Desc), "(list)") {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(tv.Var))
		if _, dup := seenTok[k]; !dup {
			listTokens = append(listTokens, tv.Var)
			seenTok[k] = struct{}{}
		}
	}

	sortStringsNaturalFold(listTokens)
	ed.listHintLbl = widget.NewLabel("")
	ed.listHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.listHintLbl.Wrapping = fyne.TextWrapWord

	var listSourceRow fyne.CanvasObject
	if len(listTokens) > 0 {
		ed.listSourceSelect = widget.NewSelectEntry(listTokens)
		ed.listSourceEntry = &ed.listSourceSelect.Entry
		ed.listSourceSelect.SetPlaceHolder("e.g. %session.shouted_out%")
		ed.listSourceSelect.SetText(cur.ListSource)
		ed.listHintLbl.SetText(fmt.Sprintf("Pick from %d declared List / Array variable(s), or type a %%token%% / comma-separated list.", len(listTokens)))
		listSourceRow = withBotVarHelpSelectVars(win, "List Source", ed.listSourceSelect, listVars, onStatus)
	} else {
		ed.listSourceEntry = widget.NewEntry()
		ed.listSourceEntry.SetPlaceHolder("e.g. %session.shouted_out%")
		ed.listSourceEntry.SetText(cur.ListSource)
		ed.listHintLbl.SetText("No List / Array variables declared yet — declare one in Bot → Queues & Variables, or type a %token% / comma-separated list.")
		listSourceRow = withBotVarHelpVars(win, "List Source", ed.listSourceEntry, listVars, onStatus)
	}

	ed.targetActSelect = widget.NewSelect(targetActLabels, nil)
	if lbl, ok := targetRevMap[cur.TargetActionID]; ok {
		ed.targetActSelect.SetSelected(lbl)
	} else if len(targetActLabels) > 0 {
		ed.targetActSelect.SetSelected(targetActLabels[0])
	}
	targetActTrigger := newSearchableSelectTrigger(ed.targetActSelect, "Select target action...", func() {
		openSearchablePickerDialog(
			win,
			"Pick Target Action",
			"Search Bot actions...",
			botActionLabelsToPickerItems(targetActLabels, targetMap),
			targetMap[ed.targetActSelect.Selected],
			func(it botPickerItem) {
				ed.targetActSelect.SetSelected(it.Label)
			},
		)
	})

	ed.itemVarEntry = widget.NewSelectEntry([]string{"arg0", "item", "targetUser"})
	ed.itemVarEntry.SetPlaceHolder("item")
	itemVar := strings.TrimSpace(cur.ItemVar)
	if itemVar == "" {
		itemVar = "item"
	}
	ed.itemVarEntry.SetText(itemVar)

	ed.delayEntry = widget.NewEntry()
	ed.delayEntry.SetPlaceHolder("0")
	ed.delayEntry.SetText(strconv.Itoa(max(0, cur.DelayMs)))

	ed.stopOnBreakChk = widget.NewCheck("Stop loop if target action stops (Break / Error)", nil)
	ed.stopOnBreakChk.SetChecked(cur.StopOnBreak)

	ed.hintLbl = widget.NewLabel("")
	ed.hintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.hintLbl.Wrapping = fyne.TextWrapWord

	initMode := "inline"
	if strings.TrimSpace(cur.ID) != "" {
		tmp := cur
		tmp.Kind = "foreach"
		if !tmp.IsInlineLoop() {
			initMode = "action"
		}
	}

	ed.targetActRow = container.NewVBox(widget.NewForm(widget.NewFormItem("Target Action", targetActTrigger)))
	ed.stopOnBreakRow = container.NewVBox(widget.NewForm(widget.NewFormItem("On Break / Error", ed.stopOnBreakChk)))

	syncMode := func(selected string) {
		modeKey := botOptionKey(botLoopExecModeOptions, selected)
		if modeKey == "action" {
			ed.targetActRow.Show()
			ed.stopOnBreakRow.Show()
		} else {
			ed.targetActRow.Hide()
			ed.stopOnBreakRow.Hide()
		}
		if arg := strings.TrimSpace(ed.itemVarEntry.Text); config.IsReservedBotLoopArgName(arg) {
			ed.hintLbl.SetText(fmt.Sprintf("Warning: %q collides with a reserved loop counter (loopIndex, loopIteration, loopCount) and cannot be used as the Item Argument.", arg))
			return
		}
		if modeKey == "action" {
			ed.hintLbl.SetText("Runs the target action once per list item in order. Each iteration sets the chosen argument (e.g. %item% or %arg0%) plus %loopIndex% (0-based) and %loopCount%. Unchecked Break/Error skips only the current item; capped at 250 items.")
		} else {
			ed.hintLbl.SetText("Executes nested inline steps once per list item in order (add steps inside the For Each block after saving). Each iteration sets the chosen argument (e.g. %item%) plus %loopIndex% (0-based), %loopIteration% (1-based), and %loopCount%. Use Break Loop or Continue Loop inside; capped at 250 items.")
		}
	}

	ed.itemVarEntry.OnChanged = func(_ string) {
		if ed.modeSelect != nil {
			syncMode(ed.modeSelect.Selected)
		}
	}

	ed.modeSelect = widget.NewSelect(botOptionLabels(botLoopExecModeOptions), syncMode)
	ed.modeSelect.SetSelected(botOptionLabel(botLoopExecModeOptions, initMode))
	syncMode(ed.modeSelect.Selected)

	topForm := widget.NewForm(
		widget.NewFormItem("Execution Mode", ed.modeSelect),
		widget.NewFormItem("List Source", listSourceRow),
		widget.NewFormItem("", ed.listHintLbl),
	)
	bottomForm := widget.NewForm(
		widget.NewFormItem("Item Argument", ed.itemVarEntry),
		widget.NewFormItem("Delay Between Items (ms)", ed.delayEntry),
	)
	ed.root = container.NewVBox(topForm, ed.targetActRow, bottomForm, ed.stopOnBreakRow, ed.hintLbl)
	return ed
}

func (e *botForEachEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botForEachEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	modeKey := botOptionKey(botLoopExecModeOptions, e.modeSelect.Selected)
	if modeKey != "action" {
		modeKey = "inline"
	}
	dst.Mode = modeKey
	dst.ListSource = strings.TrimSpace(e.listSourceEntry.Text)
	if modeKey == "action" {
		dst.TargetActionID = e.targetMap[e.targetActSelect.Selected]
		dst.StopOnBreak = e.stopOnBreakChk.Checked
	} else {
		dst.TargetActionID = ""
		dst.StopOnBreak = false
	}
	itemVar := strings.TrimSpace(e.itemVarEntry.Text)
	if itemVar == "" {
		itemVar = "item"
	}
	dst.ItemVar = itemVar
	delayMs, _ := strconv.Atoi(strings.TrimSpace(e.delayEntry.Text))
	dst.DelayMs = max(0, delayMs)
}

type botRepeatEditor struct {
	targetMap       map[string]string
	modeSelect      *widget.Select
	countEntry      *widget.Entry
	targetActSelect *widget.Select
	targetActRow    *fyne.Container
	delayEntry      *widget.Entry
	stopOnBreakChk  *widget.Check
	stopOnBreakRow  *fyne.Container
	hintLbl         *widget.Label
	root            *fyne.Container
}

func newBotRepeatEditor(
	win fyne.Window,
	cur config.BotSubActionDef,
	targetActLabels []string,
	targetMap, targetRevMap map[string]string,
	numericVars []TemplateVar,
	onStatus func(string),
) *botRepeatEditor {
	ed := &botRepeatEditor{
		targetMap: targetMap,
	}
	ed.countEntry = widget.NewEntry()
	ed.countEntry.SetPlaceHolder("3 or %var%")
	countText := strings.TrimSpace(cur.RepeatCount)
	if countText == "" && strings.TrimSpace(cur.ID) == "" {
		countText = "3"
	}
	ed.countEntry.SetText(countText)
	countRow := withBotVarHelpVars(win, "Repeat Count", ed.countEntry, numericVars, onStatus)

	ed.targetActSelect = widget.NewSelect(targetActLabels, nil)
	if lbl, ok := targetRevMap[cur.TargetActionID]; ok {
		ed.targetActSelect.SetSelected(lbl)
	} else if len(targetActLabels) > 0 {
		ed.targetActSelect.SetSelected(targetActLabels[0])
	}
	targetActTrigger := newSearchableSelectTrigger(ed.targetActSelect, "Select target action...", func() {
		openSearchablePickerDialog(
			win,
			"Pick Target Action",
			"Search Bot actions...",
			botActionLabelsToPickerItems(targetActLabels, targetMap),
			targetMap[ed.targetActSelect.Selected],
			func(it botPickerItem) {
				ed.targetActSelect.SetSelected(it.Label)
			},
		)
	})

	ed.delayEntry = widget.NewEntry()
	ed.delayEntry.SetPlaceHolder("0")
	ed.delayEntry.SetText(strconv.Itoa(max(0, cur.DelayMs)))

	ed.stopOnBreakChk = widget.NewCheck("Stop loop if target action stops (Break / Error)", nil)
	ed.stopOnBreakChk.SetChecked(cur.StopOnBreak)

	ed.hintLbl = widget.NewLabel("")
	ed.hintLbl.TextStyle = fyne.TextStyle{Italic: true}
	ed.hintLbl.Wrapping = fyne.TextWrapWord

	initMode := "inline"
	if strings.TrimSpace(cur.ID) != "" {
		tmp := cur
		tmp.Kind = "repeat"
		if !tmp.IsInlineLoop() {
			initMode = "action"
		}
	}

	ed.targetActRow = container.NewVBox(widget.NewForm(widget.NewFormItem("Target Action", targetActTrigger)))
	ed.stopOnBreakRow = container.NewVBox(widget.NewForm(widget.NewFormItem("On Break / Error", ed.stopOnBreakChk)))

	syncMode := func(selected string) {
		modeKey := botOptionKey(botLoopExecModeOptions, selected)
		if modeKey == "action" {
			ed.targetActRow.Show()
			ed.stopOnBreakRow.Show()
			ed.hintLbl.SetText("Runs the target action N times in order (literal number or %variable%). Each iteration sets %loopIndex% (0-based), %loopIteration% (1-based), and %loopCount%. Unchecked Break/Error skips only the current iteration; capped at 250 runs.")
		} else {
			ed.targetActRow.Hide()
			ed.stopOnBreakRow.Hide()
			ed.hintLbl.SetText("Executes nested inline steps N times in order (add steps inside the Repeat block after saving). Each iteration sets %loopIndex% (0-based), %loopIteration% (1-based), and %loopCount%. Use Break Loop or Continue Loop inside; capped at 250 runs.")
		}
	}

	ed.modeSelect = widget.NewSelect(botOptionLabels(botLoopExecModeOptions), syncMode)
	ed.modeSelect.SetSelected(botOptionLabel(botLoopExecModeOptions, initMode))
	syncMode(ed.modeSelect.Selected)

	topForm := widget.NewForm(
		widget.NewFormItem("Execution Mode", ed.modeSelect),
		widget.NewFormItem("Repeat Count", countRow),
	)
	delayForm := widget.NewForm(
		widget.NewFormItem("Delay Between Runs (ms)", ed.delayEntry),
	)
	ed.root = container.NewVBox(topForm, ed.targetActRow, delayForm, ed.stopOnBreakRow, ed.hintLbl)
	return ed
}

func (e *botRepeatEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

func (e *botRepeatEditor) ApplyTo(dst *config.BotSubActionDef) {
	if dst == nil {
		return
	}
	modeKey := botOptionKey(botLoopExecModeOptions, e.modeSelect.Selected)
	if modeKey != "action" {
		modeKey = "inline"
	}
	dst.Mode = modeKey
	dst.RepeatCount = strings.TrimSpace(e.countEntry.Text)
	if modeKey == "action" {
		dst.TargetActionID = e.targetMap[e.targetActSelect.Selected]
		dst.StopOnBreak = e.stopOnBreakChk.Checked
	} else {
		dst.TargetActionID = ""
		dst.StopOnBreak = false
	}
	delayMs, _ := strconv.Atoi(strings.TrimSpace(e.delayEntry.Text))
	dst.DelayMs = max(0, delayMs)
}
