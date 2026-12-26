package ui

import (
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/streamdeck"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// ChatOverlayFadeOptions lists selectable OBS Live Chat auto-fade durations.
var ChatOverlayFadeOptions = []string{
	"Never Fade (Default)",
	"15 seconds",
	"30 seconds",
	"1 minute",
	"2 minutes",
	"5 minutes",
}

func formatChatOverlayFadeOption(sec int) string {
	switch {
	case sec <= 0:
		return "Never Fade (Default)"
	case sec <= 15:
		return "15 seconds"
	case sec <= 30:
		return "30 seconds"
	case sec <= 60:
		return "1 minute"
	case sec <= 120:
		return "2 minutes"
	default:
		return "5 minutes"
	}
}

func parseChatOverlayFadeOption(label string) int {
	switch strings.TrimSpace(label) {
	case "15 seconds":
		return 15
	case "30 seconds":
		return 30
	case "1 minute":
		return 60
	case "2 minutes":
		return 120
	case "5 minutes":
		return 300
	default:
		return 0
	}
}


func (v *SettingsView) listLANInterfaces(refresh bool) []ws.NetworkInterface {
	enumFn := v.wsIfaceEnumerator
	cached := v.wsLANIfaces

	if !refresh && cached != nil {
		return cached
	}
	var ifaces []ws.NetworkInterface
	if enumFn != nil {
		ifaces = append([]ws.NetworkInterface(nil), enumFn()...)
	} else {
		ifaces = ws.ListLANInterfaces()
	}
	ws.SortNetworkInterfaces(ifaces)
	v.wsLANIfaces = ifaces
	return ifaces
}

func (v *SettingsView) wsAuthToken() string {
	if v.session != nil {
		return v.session.WebSocketAuthToken()
	}
	if cfg := v.currentConfig(); cfg != nil {
		return strings.TrimSpace(cfg.WebSocket.AuthToken)
	}
	return ""
}

func (v *SettingsView) saveWSAuthToken(newToken string) error {
	trimmed := strings.TrimSpace(newToken)
	if v.session != nil {
		return v.session.SetWebSocketAuthToken(trimmed)
	}
	v.updateConfig(func(c *config.Config) {
		c.WebSocket.AuthToken = trimmed
	})
	return nil
}

func (v *SettingsView) wsBindConfigState() (bindHost, prefOverlayHost string, port int, token string, loopbackBound bool) {
	cfg := v.currentConfig()
	bindHost = config.DefaultWebSocketHost
	port = config.DefaultWebSocketPort
	if cfg != nil {
		if h := ws.NormalizeHost(cfg.WebSocket.Host); h != "" {
			bindHost = h
		}
		prefOverlayHost = ws.NormalizeHost(cfg.WebSocket.OverlayHost)
		if cfg.WebSocket.Port > 0 && cfg.WebSocket.Port <= 65535 {
			port = cfg.WebSocket.Port
		}
	}
	token = v.wsAuthToken()
	loopbackBound = true
	if v.session != nil && v.session.WSServer() != nil && v.session.WSServer().IsRunning() {
		srv := v.session.WSServer()
		if bh := srv.BindHost(); bh != "" {
			bindHost = bh
		}
		if p := srv.Port(); p > 0 {
			port = p
		}
		loopbackBound = srv.IsLoopbackBound()
	}
	return bindHost, prefOverlayHost, port, token, loopbackBound
}

func (v *SettingsView) reachableOverlayHosts() []ws.OverlayHostOption {
	bindHost, _, _, _, loopbackBound := v.wsBindConfigState()
	return ws.ReachableOverlayHosts(bindHost, loopbackBound, v.listLANInterfaces(false))
}

func (v *SettingsView) resolvedOverlayHost() ws.OverlayHostOption {
	bindHost, prefOverlayHost, _, _, loopbackBound := v.wsBindConfigState()
	return ws.ResolveOverlayHost(bindHost, prefOverlayHost, loopbackBound, v.listLANInterfaces(false))
}

func (v *SettingsView) buildURLWithHost(host string, port int, token, path string, query map[string]string) string {
	u := &url.URL{
		Scheme: "http",
		Host:   ws.JoinHostPort(host, port),
		Path:   path,
	}
	vals := url.Values{}
	for k, val := range query {
		if strings.TrimSpace(val) != "" {
			vals.Set(k, val)
		}
	}
	if token != "" {
		vals.Set("token", token)
	}
	u.RawQuery = vals.Encode()
	return u.String()
}

func (v *SettingsView) overlayURL(path string, query map[string]string) string {
	_, _, port, token, _ := v.wsBindConfigState()
	opt := v.resolvedOverlayHost()
	return v.buildURLWithHost(opt.Host, port, token, path, query)
}

func (v *SettingsView) localOverlayURL(path string, query map[string]string) string {
	_, _, port, token, loopbackBound := v.wsBindConfigState()
	if loopbackBound {
		return v.buildURLWithHost("127.0.0.1", port, token, path, query)
	}
	return v.overlayURL(path, query)
}

func (v *SettingsView) displayOverlayURL(rawURL string) string {
	return ws.FormatMaskedURL(rawURL, v.resolvedOverlayHost().Label, v.wsRevealLANIPs)
}

func formatUniqueOptionLabel(opt ws.OverlayHostOption, revealIP bool, used map[string]int) string {
	label := ws.FormatOptionLabel(opt, revealIP)
	if opt.IsLoopback || revealIP {
		used[label]++
		return label
	}
	if used[label] == 0 {
		used[label] = 1
		return label
	}
	used[label]++
	if before, ok := strings.CutSuffix(label, " (LAN)"); ok {
		return fmt.Sprintf("%s #%d (LAN)", before, used[label])
	}
	return fmt.Sprintf("%s #%d", label, used[label])
}

func (v *SettingsView) syncRevealButtons() {
	label := "Show LAN IPs"
	icon := theme.VisibilityIcon()
	if v.wsRevealLANIPs {
		label = "Hide LAN IPs"
		icon = theme.VisibilityOffIcon()
	}
	for _, btn := range []*widget.Button{v.wsRevealOverlayBtn, v.wsRevealNetBtn} {
		if btn != nil {
			btn.SetText(label)
			btn.SetIcon(icon)
		}
	}
	if v.wsHostEntry != nil {
		txt := strings.TrimSpace(v.wsHostEntry.Text)
		v.wsHostEntry.Password = !v.wsRevealLANIPs && txt != "" && !ws.IsLoopbackHost(txt) && !ws.IsWildcardHost(txt)
		v.wsHostEntry.Refresh()
	}
	if v.wsOverlayCustomEntry != nil {
		txt := strings.TrimSpace(v.wsOverlayCustomEntry.Text)
		v.wsOverlayCustomEntry.Password = !v.wsRevealLANIPs && txt != "" && !ws.IsLoopbackHost(txt)
		v.wsOverlayCustomEntry.Refresh()
	}
}

func (v *SettingsView) toggleRevealLANIPs() {
	v.wsRevealLANIPs = !v.wsRevealLANIPs
	v.syncRevealButtons()
	v.refreshListenSelectOptions()
	v.refreshOverlayHostSelectOptions()
	v.refreshWSStatusLabel()
}

func (v *SettingsView) refreshListenSelectOptions() {
	if v.wsListenSelect == nil {
		return
	}
	cfg := v.currentConfig()
	curHost := config.DefaultWebSocketHost
	if cfg != nil {
		if h := ws.NormalizeHost(cfg.WebSocket.Host); h != "" {
			curHost = h
		}
	}

	ifaces := v.listLANInterfaces(false)
	optMap := make(map[string]string, len(ifaces)+3)
	options := make([]string, 0, len(ifaces)+3)
	used := make(map[string]int)

	localLabel := "Localhost only (127.0.0.1)"
	options = append(options, localLabel)
	optMap[localLabel] = "127.0.0.1"

	selectedLabel := ""
	if ws.IsLoopbackHost(curHost) && (curHost == "127.0.0.1" || strings.EqualFold(curHost, "localhost")) {
		selectedLabel = localLabel
	}

	for _, iface := range ifaces {
		opt := ws.OverlayHostOption{Host: iface.IP, Label: iface.Name, IsPrimary: iface.IsPrimary}
		lbl := formatUniqueOptionLabel(opt, v.wsRevealLANIPs, used)
		options = append(options, lbl)
		optMap[lbl] = iface.IP
		if strings.EqualFold(curHost, iface.IP) {
			selectedLabel = lbl
		}
	}

	allLabel := "All interfaces (0.0.0.0)"
	options = append(options, allLabel)
	optMap[allLabel] = "0.0.0.0"
	if ws.IsWildcardHost(curHost) && (curHost == "0.0.0.0" || curHost == "*") {
		selectedLabel = allLabel
	}

	customLabel := "Custom..."
	options = append(options, customLabel)
	optMap[customLabel] = "__custom__"
	if selectedLabel == "" {
		selectedLabel = customLabel
	}

	v.wsListenMap = optMap

	prevInit := v.initializing
	v.initializing = true
	v.wsListenSelect.Options = options
	v.wsListenSelect.SetSelected(selectedLabel)
	v.initializing = prevInit
	v.wsListenSelect.Refresh()

	if v.wsCustomHostRow != nil {
		if selectedLabel == customLabel {
			v.wsCustomHostRow.Show()
		} else {
			v.wsCustomHostRow.Hide()
		}
	}
}

func (v *SettingsView) refreshOverlayHostSelectOptions() {
	if v.wsOverlayHostSelect == nil {
		return
	}
	cfg := v.currentConfig()
	prefHost := ""
	if cfg != nil {
		prefHost = ws.NormalizeHost(cfg.WebSocket.OverlayHost)
	}

	reachable := v.reachableOverlayHosts()
	optMap := make(map[string]ws.OverlayHostOption, len(reachable)+2)
	options := make([]string, 0, len(reachable)+2)
	used := make(map[string]int)

	selectedLabel := ""
	for _, opt := range reachable {
		lbl := formatUniqueOptionLabel(opt, v.wsRevealLANIPs, used)
		options = append(options, lbl)
		optMap[lbl] = opt
		if prefHost != "" && strings.EqualFold(prefHost, opt.Host) {
			selectedLabel = lbl
		}
	}

	customLabel := "Custom..."
	options = append(options, customLabel)
	optMap[customLabel] = ws.OverlayHostOption{Host: "__custom__", Label: "Custom LAN", IsCustom: true}

	if selectedLabel == "" {
		if prefHost != "" && !ws.IsWildcardHost(prefHost) && !ws.IsLoopbackHost(v.resolvedOverlayHost().Host) {
			selectedLabel = customLabel
		} else if len(options) > 0 {
			selectedLabel = options[0]
		}
	}

	v.wsOverlayHostMap = optMap

	prevInit := v.initializing
	v.initializing = true
	v.wsOverlayHostSelect.Options = options
	if selectedLabel != "" {
		v.wsOverlayHostSelect.SetSelected(selectedLabel)
	}
	v.initializing = prevInit
	v.wsOverlayHostSelect.Refresh()

	if v.wsOverlayCustomRow != nil {
		if selectedLabel == customLabel && v.wsOverlayHostBar != nil && v.wsOverlayHostBar.Visible() {
			v.wsOverlayCustomRow.Show()
		} else {
			v.wsOverlayCustomRow.Hide()
		}
	}
}

func (v *SettingsView) openOverlayPreview() {
	v.openOverlayPreviewTarget("unified", nil)
}

func (v *SettingsView) openOverlayPreviewTarget(target string, extra map[string]string) {
	q := make(map[string]string, len(extra)+1)
	maps.Copy(q, extra)
	if strings.TrimSpace(target) != "" {
		q["target"] = target
	}
	targetURL := v.localOverlayURL("/overlay/preview", q)
	if parsed, err := url.Parse(targetURL); err == nil {
		_ = openExternalURL(parsed)
	}
	if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
		app.Clipboard().SetContent(targetURL)
	}
	v.setStatus("Opened Live Overlay Preview: " + v.displayOverlayURL(targetURL))
}

func (v *SettingsView) rebuildActiveOverlayModeUI(force bool) {
	cfg := v.currentConfig()
	mode := "unified"
	var ttsOn, chatOn, subOn bool
	if cfg != nil {
		mode = config.NormalizeOverlayMode(cfg.WebSocket.OverlayMode)
		ttsOn = cfg.WebSocket.TTSOverlayEnabled
		chatOn = cfg.WebSocket.ChatOverlayEnabled
		subOn = cfg.WebSocket.SubtitlesOverlayEnabled
	}
	if v.overlaySubtitlesEd != nil {
		v.overlaySubtitlesEd.SetMode(mode)
	}
	if v.session != nil {
		if srv := v.session.WSServer(); srv != nil {
			srv.SetOverlayMode(mode)
		}
	}
	if v.wsModeContentBox == nil {
		return
	}

	var pluginWidgets []ws.PluginOverlayWidget
	var pluginParts []string
	if v.session != nil {
		pluginWidgets = v.session.ListPluginOverlayWidgets()
		for _, pw := range pluginWidgets {
			pluginParts = append(pluginParts, pw.Key)
		}
	}
	sig := fmt.Sprintf("%s|%t:%t:%t|%t:%t:%t|%s",
		mode, v.ttsEnabled, v.loggingEnabled, v.voiceSubtitlesEnabled,
		ttsOn, chatOn, subOn, strings.Join(pluginParts, ","),
	)
	if !force && sig == v.lastOverlayModeUISig {
		return
	}
	v.lastOverlayModeUISig = sig

	// Detach every previously mounted child before rebuilding so no Fyne widget ever has two parents.
	v.wsModeContentBox.Objects = nil
	v.wsPluginOverlayLinks = nil
	if v.overlayCanvasEd != nil {
		v.overlayCanvasEd.ClearLayers()
	}

	if mode == "unified" {
		if v.overlayCanvasEd != nil {
			v.overlayCanvasEd.RefreshFromConfig()
			v.wsModeContentBox.Objects = []fyne.CanvasObject{
				v.wsUnifiedSection,
				v.overlayCanvasEd.Content(),
			}
		} else {
			v.wsModeContentBox.Objects = []fyne.CanvasObject{v.wsUnifiedSection}
		}
		v.wsModeContentBox.Refresh()
		return
	}

	items := make([]fyne.CanvasObject, 0, 5+len(pluginWidgets))
	items = append(items, v.wsIndividualOverlaysHeader)

	if v.ttsEnabled && v.wsTTSOverlayGroup != nil {
		rows := []fyne.CanvasObject{
			container.NewBorder(nil, nil, nil, container.NewHBox(v.wsCopyTTSOverlayBtn, v.wsTTSPreviewBtn), v.wsTTSOverlayCheck),
		}
		if ttsOn {
			rows = append(rows, v.wsTTSOverlaySection)
			if v.overlayChatTTSEd != nil {
				rows = append(rows, newOverlayFoldingSection("Style & Options", v.overlayChatTTSEd.TTSContent(), v.refreshOverlayLayout))
			}
		}
		items = append(items, NewRowCard(container.NewVBox(rows...)))
	}

	if v.loggingEnabled && v.wsChatOverlayGroup != nil {
		rows := []fyne.CanvasObject{
			container.NewBorder(nil, nil, nil, container.NewHBox(v.wsCopyChatOverlayBtn, v.wsChatPreviewBtn), v.wsChatOverlayCheck),
		}
		if chatOn {
			rows = append(rows, v.wsChatOverlaySection)
			if v.overlayChatTTSEd != nil {
				rows = append(rows, newOverlayFoldingSection("Style & Options", v.overlayChatTTSEd.ChatContent(), v.refreshOverlayLayout))
			}
		}
		items = append(items, NewRowCard(container.NewVBox(rows...)))
	}

	if v.voiceSubtitlesEnabled && v.wsSubtitlesOverlayGroup != nil {
		rows := []fyne.CanvasObject{
			container.NewBorder(nil, nil, nil, container.NewHBox(v.wsCopySubtitlesOverlayBtn, v.wsSubtitlesPreviewBtn), v.wsSubtitlesOverlayCheck),
		}
		if subOn {
			rows = append(rows, v.wsSubtitlesOverlaySection)
			if v.overlaySubtitlesEd != nil {
				rows = append(rows, newOverlayFoldingSection("Style & Options", v.overlaySubtitlesEd.Content(), v.refreshOverlayLayout))
			}
		}
		items = append(items, NewRowCard(container.NewVBox(rows...)))
	}

	if len(pluginWidgets) > 0 {
		items = append(items, NewSubsectionHeader("Plugin Browser Sources"))
		for _, pw := range pluginWidgets {
			w := pw
			asset := strings.TrimSpace(strings.TrimPrefix(w.EntryAsset, "/"))
			if asset == "" {
				asset = "index.html"
			}
			pathRoute := "/plugins/" + url.PathEscape(w.PluginUUID) + "/overlay/" + asset
			widgetID := w.WidgetID
			targetURL := v.overlayURL(pathRoute, map[string]string{"widget": widgetID})
			title := widgetDisplayTitle(w)

			copyBtn := widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
				curURL := v.overlayURL(pathRoute, map[string]string{"widget": widgetID})
				if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
					app.Clipboard().SetContent(curURL)
				}
				v.setStatus("Copied Plugin Overlay URL: " + v.displayOverlayURL(curURL))
			})
			copyBtn.Importance = widget.HighImportance

			previewBtn := widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
				v.openOverlayPreviewTarget("plugin:"+w.Key, map[string]string{
					"route":  pathRoute,
					"widget": widgetID,
					"title":  title,
				})
			})
			previewBtn.Importance = widget.MediumImportance

			link := widget.NewHyperlink(v.displayOverlayURL(targetURL), nil)
			if parsed, err := url.Parse(targetURL); err == nil {
				link.SetURL(parsed)
			}
			v.wsPluginOverlayLinks = append(v.wsPluginOverlayLinks, pluginOverlayLinkRef{
				pathRoute: pathRoute,
				widgetID:  widgetID,
				link:      link,
			})

			cardRows := []fyne.CanvasObject{
				container.NewBorder(nil, nil, nil, container.NewHBox(copyBtn, previewBtn), widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})),
				container.NewHBox(widget.NewLabel("URL:"), link),
			}
			if v.overlayPluginEd != nil {
				cardRows = append(cardRows, newOverlayFoldingSection("Style & Options", v.overlayPluginEd.BuildWidgetContent(w), v.refreshOverlayLayout))
			}
			items = append(items, NewRowCard(container.NewVBox(cardRows...)))
		}
	}

	v.wsModeContentBox.Objects = items
	v.wsModeContentBox.Refresh()
}

func (v *SettingsView) refreshOverlayLayout() {
	if v == nil {
		return
	}
	if v.overlayCanvasEd != nil {
		v.overlayCanvasEd.RefreshLayout()
	}
	if v.wsModeContentBox != nil {
		v.wsModeContentBox.Refresh()
	}
	if v.wsControlCard != nil {
		v.wsControlCard.Refresh()
	}
	if v.obsBox != nil {
		v.obsBox.Refresh()
	}
	if v.obsPanel != nil {
		v.obsPanel.RefreshLayout()
	}
}

func (v *SettingsView) openOverlayDesignerTab(tab string) {
	var q map[string]string
	if strings.TrimSpace(tab) != "" {
		q = map[string]string{"tab": strings.TrimSpace(tab)}
	}
	targetURL := v.localOverlayURL("/overlay/designer", q)
	if parsed, err := url.Parse(targetURL); err == nil {
		_ = openExternalURL(parsed)
	}
	if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
		app.Clipboard().SetContent(targetURL)
	}
	v.setStatus("Opened Legacy Web Overlay Designer: " + v.displayOverlayURL(targetURL))
}

func (v *SettingsView) selectOBSSection(label string) {
	if v.subTabs != nil && v.obsTabItem != nil {
		v.EnsureTabBuilt(v.obsTabItem)
		v.subTabs.Select(v.obsTabItem)
		v.applySelectedSettingsTab(v.obsTabItem)
	}
	if v.obsPanel == nil {
		return
	}
	for i, sec := range v.obsPanel.sections {
		if strings.EqualFold(strings.TrimSpace(sec.Label), strings.TrimSpace(label)) {
			if sec.Target != nil && !sec.Target.Visible() {
				sec.Target.Show()
				v.obsPanel.SyncVisibility()
			}
			v.obsPanel.ScrollTo(i)
			return
		}
	}
}

func (v *SettingsView) buildChatTTSBehaviorSection() fyne.CanvasObject {
	cfg := v.currentConfig()

	v.wsChatOverlayPresetSelect = widget.NewSelect(nil, func(selected string) {
		if v.initializing {
			return
		}
		presetID := v.wsChatOverlayPresetMap[selected]
		if presetID == "" {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayPresetID = presetID
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		v.setStatus("OBS Chat Overlay Live Log set to: " + selected)
	})
	v.RefreshChatOverlayPresets()

	v.wsChatOverlayFadeSelect = widget.NewSelect(ChatOverlayFadeOptions, func(selected string) {
		if v.initializing {
			return
		}
		sec := parseChatOverlayFadeOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayFadeSeconds = sec
		})
		v.setStatus("OBS Chat Overlay Auto-Fade set to: " + selected)
	})
	v.wsChatOverlayFadeSelect.SetSelected(formatChatOverlayFadeOption(cfg.WebSocket.ChatOverlayFadeSeconds))

	v.wsChatOverlaySummaryPosSelect = widget.NewSelect([]string{"Bottom (Default)", "Top"}, func(selected string) {
		if v.initializing {
			return
		}
		pos := config.SummaryPositionBottom
		if strings.EqualFold(strings.TrimSpace(selected), "Top") {
			pos = config.SummaryPositionTop
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlaySummaryPosition = pos
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		v.setStatus("OBS Chat Overlay Events & Likes Bar set to: " + selected)
	})
	if config.NormalizeChatOverlaySummaryPosition(cfg.WebSocket.ChatOverlaySummaryPosition) == config.SummaryPositionTop {
		v.wsChatOverlaySummaryPosSelect.SetSelected("Top")
	} else {
		v.wsChatOverlaySummaryPosSelect.SetSelected("Bottom (Default)")
	}

	v.wsChatOverlayScrollDirSelect = widget.NewSelect([]string{"Scroll Up (Newest at Bottom)", "Scroll Down (Newest at Top)"}, func(selected string) {
		if v.initializing {
			return
		}
		dir := config.ScrollDirectionUp
		if strings.Contains(strings.ToLower(selected), "down") {
			dir = config.ScrollDirectionDown
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayScrollDirection = dir
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		v.setStatus("OBS Chat Overlay Scroll Direction set to: " + selected)
	})
	if config.NormalizeChatOverlayScrollDirection(cfg.WebSocket.ChatOverlayScrollDirection) == config.ScrollDirectionDown {
		v.wsChatOverlayScrollDirSelect.SetSelected("Scroll Down (Newest at Top)")
	} else {
		v.wsChatOverlayScrollDirSelect.SetSelected("Scroll Up (Newest at Bottom)")
	}

	v.wsChatOverlaySummaryCheck = widget.NewCheck("Show Events Summary", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayShowSummary = checked
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		if checked {
			v.setStatus("OBS Chat Overlay Events Summary enabled.")
		} else {
			v.setStatus("OBS Chat Overlay Events Summary disabled.")
		}
	})
	v.wsChatOverlaySummaryCheck.SetChecked(cfg.WebSocket.ChatOverlayShowSummary)

	v.wsChatOverlayTikTokLikesCounterCheck = widget.NewCheck("Show TikTok Live Likes Counter", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayShowTikTokLikesCounter = checked
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		if checked {
			v.setStatus("OBS Chat Overlay TikTok Live Likes Counter enabled.")
		} else {
			v.setStatus("OBS Chat Overlay TikTok Live Likes Counter disabled.")
		}
	})
	v.wsChatOverlayTikTokLikesCounterCheck.SetChecked(cfg.WebSocket.ChatOverlayShowTikTokLikesCounter)

	v.wsChatOverlayTikTokLikesModeSelect = widget.NewSelect([]string{
		"Off",
		"Bottom Popup (Compact)",
		"Chat Feed Rows (Debounced)",
	}, func(opt string) {
		if v.initializing {
			return
		}
		mode := parseChatOverlayTikTokLikesModeOption(opt)
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayTikTokLikesMode = mode
			c.WebSocket.ChatOverlayShowTikTokLikesFeed = mode != config.TikTokLikesModeOff
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		switch mode {
		case config.TikTokLikesModeTicker:
			v.setStatus("OBS Chat Overlay TikTok Likes set to Bottom Popup (Compact).")
		case config.TikTokLikesModeFeed:
			v.setStatus("OBS Chat Overlay TikTok Likes set to Chat Feed Rows (Debounced).")
		default:
			v.setStatus("OBS Chat Overlay TikTok Likes display disabled.")
		}
	})
	v.wsChatOverlayTikTokLikesModeSelect.SetSelected(formatChatOverlayTikTokLikesModeOption(cfg.WebSocket.EffectiveChatOverlayTikTokLikesMode()))

	v.wsChatOverlayGroupCheck = widget.NewCheck("Group Consecutive Messages from Same User", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayGroupMessages = checked
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		if checked {
			v.setStatus("OBS Chat Overlay consecutive message grouping enabled.")
		} else {
			v.setStatus("OBS Chat Overlay consecutive message grouping disabled.")
		}
	})
	v.wsChatOverlayGroupCheck.SetChecked(cfg.WebSocket.ChatOverlayGroupMessages)

	return NewSubgroupBox(container.NewVBox(
		container.NewGridWithColumns(2,
			NewFormRow(84, "Live Log:", wrapSelectMinWidth(v.wsChatOverlayPresetSelect, "Latest Session (Default)")),
			NewFormRow(84, "Auto-Fade:", wrapSelectMinWidth(v.wsChatOverlayFadeSelect, "Never Fade (Default)")),
		),
		container.NewGridWithColumns(2,
			NewFormRow(140, "Events & Likes Bar:", wrapSelectMinWidth(v.wsChatOverlaySummaryPosSelect, "Bottom (Default)")),
			NewFormRow(140, "Chat Scroll Direction:", wrapSelectMinWidth(v.wsChatOverlayScrollDirSelect, "Scroll Up (Newest at Bottom)", "Scroll Down (Newest at Top)")),
		),
		NewFormRow(140, "TikTok Likes Display:", wrapSelectMinWidth(v.wsChatOverlayTikTokLikesModeSelect, "Off", "Bottom Popup (Compact)", "Chat Feed Rows (Debounced)")),
		container.NewGridWithColumns(2,
			v.wsChatOverlaySummaryCheck,
			v.wsChatOverlayTikTokLikesCounterCheck,
			v.wsChatOverlayGroupCheck,
		),
	))
}

func formatChatOverlayTikTokLikesModeOption(mode string) string {
	switch config.NormalizeChatOverlayTikTokLikesMode(mode) {
	case config.TikTokLikesModeTicker:
		return "Bottom Popup (Compact)"
	case config.TikTokLikesModeFeed:
		return "Chat Feed Rows (Debounced)"
	default:
		return "Off"
	}
}

func parseChatOverlayTikTokLikesModeOption(opt string) string {
	switch opt {
	case "Bottom Popup (Compact)":
		return config.TikTokLikesModeTicker
	case "Chat Feed Rows (Debounced)":
		return config.TikTokLikesModeFeed
	default:
		return config.TikTokLikesModeOff
	}
}

func (v *SettingsView) syncVoiceSubtitlesPartialSelect() {
	if v == nil || v.vsPartialModeSelect == nil {
		return
	}
	cfg := v.currentConfig()
	if cfg == nil {
		return
	}
	prevInit := v.initializing
	v.initializing = true
	v.vsPartialModeSelect.SetSelected(formatSubtitlePartialModeOption(cfg.VoiceSubtitles.EffectivePartialMode()))
	v.initializing = prevInit
}

func (v *SettingsView) syncVoiceSubtitlesMaxLinesSelect() {
	if v == nil || v.vsOverlayMaxLinesSelect == nil {
		return
	}
	cfg := v.currentConfig()
	if cfg == nil {
		return
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)
	prevInit := v.initializing
	v.initializing = true
	v.vsOverlayMaxLinesSelect.SetSelected(formatSubtitleMaxLinesOption(vs.OverlayMaxLines))
	v.initializing = prevInit
}

func (v *SettingsView) refreshWSStatusLabel() {
	cfg := v.currentConfig()
	var controlOn, ttsOverlayOn, chatOverlayOn, subtitlesOverlayOn, anyOn bool
	if cfg != nil {
		controlOn = cfg.WebSocket.Enabled
		ttsOverlayOn = cfg.WebSocket.TTSOverlayEnabled && v.ttsEnabled
		chatOverlayOn = cfg.WebSocket.ChatOverlayEnabled && v.loggingEnabled
		subtitlesOverlayOn = cfg.WebSocket.SubtitlesOverlayEnabled && v.voiceSubtitlesEnabled
		anyOn = controlOn || ttsOverlayOn || chatOverlayOn || subtitlesOverlayOn
	}

	if v.wsIndividualOverlaysHeader != nil {
		if v.ttsEnabled || v.loggingEnabled || v.voiceSubtitlesEnabled {
			v.wsIndividualOverlaysHeader.Show()
		} else {
			v.wsIndividualOverlaysHeader.Hide()
		}
	}
	if v.wsTTSOverlayGroup != nil {
		if v.ttsEnabled {
			v.wsTTSOverlayGroup.Show()
		} else {
			v.wsTTSOverlayGroup.Hide()
		}
	}
	if v.wsChatOverlayGroup != nil {
		if v.loggingEnabled {
			v.wsChatOverlayGroup.Show()
		} else {
			v.wsChatOverlayGroup.Hide()
		}
	}
	if v.wsSubtitlesOverlayGroup != nil {
		if v.voiceSubtitlesEnabled {
			v.wsSubtitlesOverlayGroup.Show()
		} else {
			v.wsSubtitlesOverlayGroup.Hide()
		}
	}

	if v.wsTTSOverlaySection != nil {
		if cfg != nil && cfg.WebSocket.TTSOverlayEnabled {
			v.wsTTSOverlaySection.Show()
		} else {
			v.wsTTSOverlaySection.Hide()
		}
	}
	if v.wsChatOverlaySection != nil {
		if cfg != nil && cfg.WebSocket.ChatOverlayEnabled {
			v.wsChatOverlaySection.Show()
		} else {
			v.wsChatOverlaySection.Hide()
		}
	}
	if v.wsSubtitlesOverlaySection != nil {
		if cfg != nil && cfg.WebSocket.SubtitlesOverlayEnabled {
			v.wsSubtitlesOverlaySection.Show()
		} else {
			v.wsSubtitlesOverlaySection.Hide()
		}
	}
	pluginWidgetsOn := v.refreshPluginOverlaysSection()
	if v.wsPluginOverlaysCard != nil {
		if pluginWidgetsOn {
			v.wsPluginOverlaysCard.Show()
		} else {
			v.wsPluginOverlaysCard.Hide()
		}
	}
	anyOn = anyOn || pluginWidgetsOn
	if v.wsControlSection != nil {
		if controlOn {
			v.wsControlSection.Show()
		} else {
			v.wsControlSection.Hide()
		}
	}
	if v.wsNetSection != nil {
		if anyOn {
			v.wsNetSection.Show()
		} else {
			v.wsNetSection.Hide()
		}
	}
	anyOverlayOn := ttsOverlayOn || chatOverlayOn || subtitlesOverlayOn || pluginWidgetsOn
	if v.wsOpenPreviewBtn != nil {
		if anyOverlayOn {
			v.wsOpenPreviewBtn.Enable()
		} else {
			v.wsOpenPreviewBtn.Disable()
		}
	}
	if v.wsTTSPreviewBtn != nil {
		if ttsOverlayOn {
			v.wsTTSPreviewBtn.Enable()
		} else {
			v.wsTTSPreviewBtn.Disable()
		}
	}
	if v.wsChatPreviewBtn != nil {
		if chatOverlayOn {
			v.wsChatPreviewBtn.Enable()
		} else {
			v.wsChatPreviewBtn.Disable()
		}
	}
	if v.wsSubtitlesPreviewBtn != nil {
		if subtitlesOverlayOn {
			v.wsSubtitlesPreviewBtn.Enable()
		} else {
			v.wsSubtitlesPreviewBtn.Disable()
		}
	}
	if v.wsOpenDesignerBtn != nil {
		if anyOverlayOn {
			v.wsOpenDesignerBtn.Enable()
		} else {
			v.wsOpenDesignerBtn.Disable()
		}
	}
	if v.wsOverlayDesignerSection != nil {
		if cfg != nil && cfg.WebSocket.OverlayDesignerEnabled && anyOverlayOn {
			v.wsOverlayDesignerSection.Show()
		} else {
			v.wsOverlayDesignerSection.Hide()
		}
	}
	if v.wsUnifiedSection != nil {
		if anyOverlayOn {
			v.wsUnifiedSection.Show()
		} else {
			v.wsUnifiedSection.Hide()
		}
	}

	updateOverlayLink := func(link *widget.Hyperlink, path string) {
		if link == nil {
			return
		}
		raw := v.overlayURL(path, nil)
		link.SetText(v.displayOverlayURL(raw))
		if parsed, err := url.Parse(raw); err == nil {
			link.SetURL(parsed)
		}
	}
	updateOverlayLink(v.wsUnifiedLink, "/overlay")
	updateOverlayLink(v.wsTTSOverlayLink, "/overlay/tts")
	updateOverlayLink(v.wsChatOverlayLink, "/overlay/chat")
	updateOverlayLink(v.wsSubtitlesOverlayLink, "/overlay/subtitles")
	updateOverlayLink(v.wsOverlayDesignerLink, "/overlay/designer")
	for _, ref := range v.wsPluginOverlayLinks {
		if ref.link == nil {
			continue
		}
		raw := v.overlayURL(ref.pathRoute, map[string]string{"widget": ref.widgetID})
		ref.link.SetText(v.displayOverlayURL(raw))
		if parsed, err := url.Parse(raw); err == nil {
			ref.link.SetURL(parsed)
		}
	}

	if v.wsOverlayHostBar != nil {
		reachable := v.reachableOverlayHosts()
		prefOverlay := ""
		if cfg != nil {
			prefOverlay = ws.NormalizeHost(cfg.WebSocket.OverlayHost)
		}
		if len(reachable) > 1 || (prefOverlay != "" && !ws.IsLoopbackHost(prefOverlay)) {
			v.wsOverlayHostBar.Show()
			if v.wsOverlayCustomRow != nil {
				if v.wsOverlayHostSelect != nil && v.wsOverlayHostSelect.Selected == "Custom..." {
					v.wsOverlayCustomRow.Show()
				} else {
					v.wsOverlayCustomRow.Hide()
				}
			}
		} else {
			v.wsOverlayHostBar.Hide()
			if v.wsOverlayCustomRow != nil {
				v.wsOverlayCustomRow.Hide()
			}
		}
	}
	if v.wsLANAuthWarnRow != nil {
		bindH := config.DefaultWebSocketHost
		if cfg != nil {
			if h := ws.NormalizeHost(cfg.WebSocket.Host); h != "" {
				bindH = h
			}
		}
		tok := v.wsAuthToken()
		if !ws.IsLoopbackHost(bindH) && tok == "" {
			v.wsLANAuthWarnRow.Show()
		} else {
			v.wsLANAuthWarnRow.Hide()
		}
	}

	if v.overlayChatTTSEd != nil {
		v.overlayChatTTSEd.RefreshFromConfig()
	}
	if v.overlaySubtitlesEd != nil {
		v.overlaySubtitlesEd.RefreshFromConfig()
	}
	if v.overlayPluginEd != nil {
		v.overlayPluginEd.RefreshWidgets()
	}
	v.rebuildActiveOverlayModeUI(false)
	activeMode := "unified"
	if cfg != nil {
		activeMode = config.NormalizeOverlayMode(cfg.WebSocket.OverlayMode)
	}
	if activeMode == "unified" && v.overlayCanvasEd != nil {
		v.overlayCanvasEd.RefreshFromConfig()
	}
	if v.wsControlCard != nil {
		v.wsControlCard.Refresh()
	}
	if v.wsAPICard != nil {
		v.wsAPICard.Refresh()
	}
	if v.obsBox != nil {
		v.obsBox.Refresh()
	}
	if v.obsPanel != nil {
		v.obsPanel.SyncVisibility()
	}
	if v.generalBox != nil {
		v.generalBox.Refresh()
	}

	if v.wsStatusLabel == nil {
		return
	}
	if !anyOn {
		setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotSlate, "Local Web Server Stopped (enable a feature above to start)")
		return
	}
	var activeFeatures []string
	if ttsOverlayOn {
		activeFeatures = append(activeFeatures, "Now-Speaking Overlay")
	}
	if chatOverlayOn {
		activeFeatures = append(activeFeatures, "Chat Overlay")
	}
	if subtitlesOverlayOn {
		activeFeatures = append(activeFeatures, "Voice Subtitles Overlay")
	}
	if pluginWidgetsOn {
		activeFeatures = append(activeFeatures, "Plugin Overlays")
	}
	if controlOn {
		activeFeatures = append(activeFeatures, "Control API / Stream Deck")
	}
	featSummary := strings.Join(activeFeatures, ", ")

	host := ws.NormalizeHost(cfg.WebSocket.Host)
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	port := cfg.WebSocket.Port
	if port <= 0 || port > 65535 {
		port = config.DefaultWebSocketPort
	}
	if v.session != nil && v.session.WSServer() != nil {
		srv := v.session.WSServer()
		if srv.IsRunning() {
			clients := srv.ClientCount()
			srvPort := srv.Port()
			if srvPort <= 0 {
				srvPort = port
			}
			bindHost := srv.BindHost()
			if bindHost == "" {
				bindHost = host
			}
			var statusMsg string
			switch {
			case ws.IsLoopbackHost(bindHost):
				statusMsg = fmt.Sprintf("Listening on %s [%s] (%d WS clients)", ws.JoinHostPort(bindHost, srvPort), featSummary, clients)
			case ws.IsWildcardHost(bindHost):
				if v.wsRevealLANIPs {
					ifaces := v.listLANInterfaces(false)
					ips := make([]string, 0, len(ifaces))
					for _, iface := range ifaces {
						ips = append(ips, iface.IP)
					}
					if len(ips) > 0 {
						statusMsg = fmt.Sprintf("Listening on all interfaces (port %d · %s) [%s] (%d WS clients)", srvPort, strings.Join(ips, ", "), featSummary, clients)
					} else {
						statusMsg = fmt.Sprintf("Listening on all interfaces (port %d · loopback only) [%s] (%d WS clients)", srvPort, featSummary, clients)
					}
				} else {
					statusMsg = fmt.Sprintf("Listening on all interfaces (port %d) [%s] (%d WS clients)", srvPort, featSummary, clients)
				}
			default:
				loopSuffix := ""
				if srv.IsLoopbackBound() {
					if v.wsRevealLANIPs {
						loopSuffix = " (+ 127.0.0.1)"
					} else {
						loopSuffix = " (+ localhost)"
					}
				}
				if v.wsRevealLANIPs {
					statusMsg = fmt.Sprintf("Listening on %s%s [%s] (%d WS clients)", ws.JoinHostPort(bindHost, srvPort), loopSuffix, featSummary, clients)
				} else {
					adapterLabel := "LAN"
					for _, iface := range v.listLANInterfaces(false) {
						if strings.EqualFold(iface.IP, bindHost) && strings.TrimSpace(iface.Name) != "" {
							adapterLabel = strings.TrimSpace(iface.Name)
							break
						}
					}
					statusMsg = fmt.Sprintf("Listening on %s (LAN):%d%s [%s] (%d WS clients)", adapterLabel, srvPort, loopSuffix, featSummary, clients)
				}
			}
			setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotGreen, statusMsg)
			return
		}
		if lastErr := srv.LastError(); lastErr != "" {
			if !v.wsRevealLANIPs && !ws.IsLoopbackHost(host) && !ws.IsWildcardHost(host) {
				setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotRed, fmt.Sprintf("Failed to bind LAN interface on port %d (click Show LAN IPs for details)", port))
			} else {
				setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotRed, fmt.Sprintf("Failed to listen on %s: %s", ws.JoinHostPort(host, port), lastErr))
			}
			return
		}
	}
	switch {
	case v.wsRevealLANIPs || ws.IsLoopbackHost(host):
		setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotGreen, fmt.Sprintf("Configured for http://%s [%s]", ws.JoinHostPort(host, port), featSummary))
	case ws.IsWildcardHost(host):
		setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotGreen, fmt.Sprintf("Configured for all interfaces (port %d) [%s]", port, featSummary))
	default:
		setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotGreen, fmt.Sprintf("Configured for LAN interface (port %d) [%s]", port, featSummary))
	}
}

func (v *SettingsView) refreshPluginOverlaysSection() bool {
	if v.wsPluginOverlaysSection == nil {
		return false
	}
	if v.session == nil {
		v.wsPluginOverlaysSection.RemoveAll()
		v.wsPluginOverlaysSection.Hide()
		return false
	}
	widgets := v.session.ListPluginOverlayWidgets()
	v.wsPluginOverlaysSection.RemoveAll()
	if len(widgets) == 0 {
		v.wsPluginOverlaysSection.Hide()
		return false
	}
	v.wsPluginOverlaysSection.Add(widget.NewLabelWithStyle("Plugin OBS Overlays (Active Plugins)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}))

	for _, pw := range widgets {
		w := pw
		asset := strings.TrimSpace(strings.TrimPrefix(w.EntryAsset, "/"))
		if asset == "" {
			asset = "index.html"
		}
		pathRoute := "/plugins/" + url.PathEscape(w.PluginUUID) + "/overlay/" + asset
		widgetID := w.WidgetID
		targetURL := v.overlayURL(pathRoute, map[string]string{"widget": widgetID})
		title := w.Name
		if strings.TrimSpace(title) == "" {
			title = widgetID
		}
		if strings.TrimSpace(w.PluginName) != "" {
			title = fmt.Sprintf("%s (%s)", title, w.PluginName)
		}

		copyBtn := widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
			curURL := v.overlayURL(pathRoute, map[string]string{"widget": widgetID})
			if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
				app.Clipboard().SetContent(curURL)
			}
			v.setStatus("Copied Plugin Overlay URL: " + v.displayOverlayURL(curURL))
		})
		copyBtn.Importance = widget.HighImportance

		customizeBtn := widget.NewButtonWithIcon("Customize Style", theme.ColorPaletteIcon(), func() {
			if v.overlayPluginEd != nil {
				v.overlayPluginEd.SelectWidget(w.Key)
			}
			v.selectOBSSection("Core Overlays")
		})

		link := widget.NewHyperlink(v.displayOverlayURL(targetURL), nil)
		if parsed, err := url.Parse(targetURL); err == nil {
			link.SetURL(parsed)
		}

		v.wsPluginOverlaysSection.Add(container.NewVBox(
			container.NewBorder(nil, nil, nil, container.NewHBox(copyBtn, customizeBtn), widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})),
			container.NewHBox(widget.NewLabel("URL:"), link),
		))
	}
	v.wsPluginOverlaysSection.Show()
	v.wsPluginOverlaysSection.Refresh()
	return true
}

// RefreshChatOverlayPresets reloads the saved Live Log presets dropdown in the OBS Chat Overlay settings section.
func (v *SettingsView) RefreshChatOverlayPresets() {
	if v.wsChatOverlayPresetSelect == nil {
		return
	}
	cfg := v.currentConfig()
	var presets []config.LiveLogPreset
	if cfg != nil && len(cfg.Logging.LiveLogs) > 0 {
		presets = cfg.Logging.LiveLogs
	} else {
		presets = config.DefaultLiveLogPresets()
	}

	nameCounts := make(map[string]int, len(presets))
	for _, p := range presets {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = "Live Log"
		}
		nameCounts[name]++
	}

	options := make([]string, 0, len(presets))
	labelMap := make(map[string]string, len(presets))
	selectedLabel := ""
	targetID := ""
	if cfg != nil {
		targetID = strings.TrimSpace(cfg.WebSocket.ChatOverlayPresetID)
	}

	for i, p := range presets {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = fmt.Sprintf("Live Log %d", i+1)
		}
		label := name
		if nameCounts[name] > 1 {
			label = fmt.Sprintf("%s (%s)", name, p.ID)
		}
		options = append(options, label)
		labelMap[label] = p.ID
		if targetID != "" && (strings.EqualFold(p.ID, targetID) || strings.EqualFold(p.Name, targetID)) {
			selectedLabel = label
		}
	}
	if selectedLabel == "" && len(options) > 0 {
		selectedLabel = options[0]
	}

	v.wsChatOverlayPresetMap = labelMap

	prevInit := v.initializing
	v.initializing = true
	v.wsChatOverlayPresetSelect.Options = options
	v.wsChatOverlayPresetSelect.SetSelected(selectedLabel)
	v.initializing = prevInit
	v.wsChatOverlayPresetSelect.Refresh()
}

func (v *SettingsView) buildWSControlCards() (*SectionCard, *SectionCard, *SectionCard) {
	cfg := v.currentConfig()

	v.wsStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.wsStatusLabel = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	// 1. OBS "Now Speaking" Caption Overlay toggle + section
	v.wsTTSOverlayCheck = widget.NewCheck("Enable OBS 'Now Speaking' Caption Overlay (/overlay/tts)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.TTSOverlayEnabled = checked
		})
		v.refreshWSStatusLabel()
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("OBS 'Now Speaking' Caption Overlay enabled.")
		} else {
			v.setStatus("OBS 'Now Speaking' Caption Overlay disabled.")
		}
	})
	v.wsTTSOverlayCheck.SetChecked(cfg.WebSocket.TTSOverlayEnabled)

	v.wsCopyTTSOverlayBtn = widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
		targetURL := v.overlayURL("/overlay/tts", nil)
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(targetURL)
		}
		v.setStatus("Copied OBS Now-Speaking Overlay URL: " + v.displayOverlayURL(targetURL))
	})
	v.wsCopyTTSOverlayBtn.Importance = widget.MediumImportance

	v.wsOpenPreviewBtn = widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		v.openOverlayPreview()
	})
	v.wsOpenPreviewBtn.Importance = widget.MediumImportance

	v.wsOpenDesignerBtn = widget.NewButtonWithIcon("Open Web Designer", theme.ColorPaletteIcon(), func() {
		v.openOverlayDesignerTab("")
	})
	v.wsOpenDesignerBtn.Importance = widget.LowImportance

	v.wsCopyUnifiedBtn = widget.NewButtonWithIcon("Copy Unified Overlay URL", theme.ContentCopyIcon(), func() {
		targetURL := v.overlayURL("/overlay", nil)
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(targetURL)
		}
		v.setStatus("Copied Unified OBS Canvas Overlay URL: " + v.displayOverlayURL(targetURL))
	})
	v.wsCopyUnifiedBtn.Importance = widget.HighImportance

	v.wsUnifiedLink = widget.NewHyperlink("", nil)
	unifiedInfo := widget.NewLabel("Single OBS Browser Source · Drag, resize, and customize each enabled module below.")
	unifiedInfo.Wrapping = fyne.TextWrapWord

	v.wsUnifiedSection = container.NewVBox(
		NewSubsectionHeader("Unified Canvas Overlay"),
		NewAccentRowCard(container.NewVBox(
			container.NewBorder(
				nil, nil, nil,
				container.NewHBox(v.wsCopyUnifiedBtn, v.wsOpenPreviewBtn),
				container.NewHBox(
					widget.NewLabelWithStyle("Unified OBS Canvas Overlay (/overlay — All Enabled Modules)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
					NewBadgePill("Recommended", badgeSky),
				),
			),
			container.NewHBox(widget.NewLabel("URL:"), v.wsUnifiedLink),
			container.NewThemeOverride(unifiedInfo, sharedMutedTextTheme),
		), badgeSky),
	)

	ttsOverlayInfo := widget.NewLabel("Fills the OBS Browser Source window automatically (recommended: 800×200).")
	ttsOverlayInfo.Wrapping = fyne.TextWrapWord

	v.wsIndividualOverlaysHeader = NewSubsectionHeader("Individual Browser Sources")

	v.wsTTSPreviewBtn = widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		v.openOverlayPreviewTarget("tts", nil)
	})
	v.wsTTSPreviewBtn.Importance = widget.MediumImportance

	v.wsTTSOverlayLink = widget.NewHyperlink("", nil)
	v.wsTTSOverlaySection = container.NewVBox(
		container.NewHBox(widget.NewLabel("URL:"), v.wsTTSOverlayLink),
		container.NewThemeOverride(ttsOverlayInfo, sharedMutedTextTheme),
	)
	v.wsTTSOverlayGroup = container.NewVBox()

	// 2. OBS Live Chat & Alerts Overlay toggle + section
	v.wsChatOverlayCheck = widget.NewCheck("Enable OBS Live Chat & Alerts Overlay (/overlay/chat)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayEnabled = checked
		})
		v.refreshWSStatusLabel()
		if v.logsView != nil {
			v.logsView.refreshLiveLogCards()
		}
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("OBS Live Chat & Alerts Overlay enabled.")
		} else {
			v.setStatus("OBS Live Chat & Alerts Overlay disabled.")
		}
	})
	v.wsChatOverlayCheck.SetChecked(cfg.WebSocket.ChatOverlayEnabled)

	v.wsCopyChatOverlayBtn = widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
		targetURL := v.overlayURL("/overlay/chat", nil)
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(targetURL)
		}
		v.setStatus("Copied OBS Chat Overlay URL: " + v.displayOverlayURL(targetURL))
	})
	v.wsCopyChatOverlayBtn.Importance = widget.MediumImportance

	v.wsChatPreviewBtn = widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		v.openOverlayPreviewTarget("chat", nil)
	})
	v.wsChatPreviewBtn.Importance = widget.MediumImportance

	chatOverlayInfo := widget.NewLabel("Fills the OBS Browser Source window automatically (recommended: 450×700).")
	chatOverlayInfo.Wrapping = fyne.TextWrapWord

	v.wsChatOverlayLink = widget.NewHyperlink("", nil)
	v.wsChatOverlaySection = container.NewVBox(
		container.NewHBox(widget.NewLabel("URL:"), v.wsChatOverlayLink),
		container.NewThemeOverride(chatOverlayInfo, sharedMutedTextTheme),
	)
	v.wsChatOverlayGroup = container.NewVBox()

	// 2b. OBS Multi-Language Voice Subtitles Overlay toggle + section
	v.wsSubtitlesOverlayCheck = widget.NewCheck("Enable OBS Multi-Language Voice Subtitles Overlay (/overlay/subtitles)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.SubtitlesOverlayEnabled = checked
		})
		v.refreshWSStatusLabel()
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("OBS Multi-Language Voice Subtitles Overlay enabled.")
		} else {
			v.setStatus("OBS Multi-Language Voice Subtitles Overlay disabled.")
		}
	})
	v.wsSubtitlesOverlayCheck.SetChecked(cfg.WebSocket.SubtitlesOverlayEnabled)

	v.wsCopySubtitlesOverlayBtn = widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
		targetURL := v.overlayURL("/overlay/subtitles", nil)
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(targetURL)
		}
		v.setStatus("Copied OBS Voice Subtitles Overlay URL: " + v.displayOverlayURL(targetURL))
	})
	v.wsCopySubtitlesOverlayBtn.Importance = widget.MediumImportance

	subtitlesOverlayInfo := widget.NewLabel("Fills the OBS Browser Source window automatically and fits to page (recommended: 1100×280).")
	subtitlesOverlayInfo.Wrapping = fyne.TextWrapWord

	v.wsSubtitlesPreviewBtn = widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		v.openOverlayPreviewTarget("subtitles", nil)
	})
	v.wsSubtitlesPreviewBtn.Importance = widget.MediumImportance

	v.wsSubtitlesOverlayLink = widget.NewHyperlink("", nil)
	v.wsSubtitlesOverlaySection = container.NewVBox(
		container.NewHBox(widget.NewLabel("URL:"), v.wsSubtitlesOverlayLink),
		container.NewThemeOverride(subtitlesOverlayInfo, sharedMutedTextTheme),
	)
	v.wsSubtitlesOverlayGroup = container.NewVBox()

	v.wsPluginOverlaysSection = container.NewVBox()
	v.wsPluginOverlaysSection.Hide()

	v.wsRevealOverlayBtn = widget.NewButtonWithIcon("Show LAN IPs", theme.VisibilityIcon(), func() {
		v.toggleRevealLANIPs()
	})
	v.wsRevealOverlayBtn.Importance = widget.LowImportance

	v.wsRevealNetBtn = widget.NewButtonWithIcon("Show LAN IPs", theme.VisibilityIcon(), func() {
		v.toggleRevealLANIPs()
	})
	v.wsRevealNetBtn.Importance = widget.LowImportance

	v.wsOverlayCustomEntry = NewScrollPassEntry()
	v.wsOverlayCustomEntry.SetPlaceHolder("e.g. 192.168.1.42 or gaming-pc.local")
	if cfg != nil {
		v.wsOverlayCustomEntry.SetText(cfg.WebSocket.OverlayHost)
	}
	applyCustomOverlayBtn := widget.NewButtonWithIcon("Apply", theme.ConfirmIcon(), func() {
		customHost := ws.NormalizeHost(v.wsOverlayCustomEntry.Text)
		if customHost == "" || ws.IsWildcardHost(customHost) {
			v.setStatus("Warning: Enter a valid hostname or IP for overlay URLs.")
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.OverlayHost = customHost
		})
		v.syncRevealButtons()
		v.refreshOverlayHostSelectOptions()
		v.refreshWSStatusLabel()
		if v.wsRevealLANIPs || ws.IsLoopbackHost(customHost) {
			v.setStatus("Overlay URL host set to: " + customHost)
		} else {
			v.setStatus("Overlay URL host updated (hidden).")
		}
	})
	v.wsOverlayCustomRow = container.NewBorder(nil, nil, widget.NewLabel("Custom Overlay Host:"), applyCustomOverlayBtn, v.wsOverlayCustomEntry)
	v.wsOverlayCustomRow.Hide()

	v.wsOverlayHostSelect = widget.NewSelect(nil, func(selected string) {
		if v.initializing {
			return
		}
		opt, ok := v.wsOverlayHostMap[selected]
		if !ok {
			return
		}
		if opt.Host == "__custom__" {
			if v.wsOverlayCustomRow != nil {
				v.wsOverlayCustomRow.Show()
			}
			return
		}
		if v.wsOverlayCustomRow != nil {
			v.wsOverlayCustomRow.Hide()
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.OverlayHost = opt.Host
		})
		v.refreshWSStatusLabel()
		v.setStatus("Overlay URL host set to: " + formatUniqueOptionLabel(opt, v.wsRevealLANIPs, map[string]int{}))
	})

	refreshOverlayIfacesBtn := widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		v.listLANInterfaces(true)
		v.refreshListenSelectOptions()
		v.refreshOverlayHostSelectOptions()
		v.refreshWSStatusLabel()
		v.setStatus("Refreshed network interfaces.")
	})
	overlayHostControls := container.NewBorder(
		nil, nil,
		widget.NewLabel("Overlay URL Host:"),
		container.NewHBox(refreshOverlayIfacesBtn, v.wsRevealOverlayBtn),
		v.wsOverlayHostSelect,
	)
	v.wsOverlayHostBar = container.NewVBox(
		NewRowCard(container.NewVBox(
			overlayHostControls,
			v.wsOverlayCustomRow,
		)),
	)
	v.wsOverlayHostBar.Hide()

	// 3. External Control API & Elgato Stream Deck toggle + section
	v.wsEnabledCheck = widget.NewCheck("Enable External Control API & Elgato Stream Deck (/ws, /api/*)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.Enabled = checked
		})
		v.refreshWSStatusLabel()
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("External Control API & Stream Deck Server enabled.")
		} else {
			v.setStatus("External Control API & Stream Deck Server disabled.")
		}
	})
	v.wsEnabledCheck.SetChecked(cfg.WebSocket.Enabled)

	hostEntry := NewScrollPassEntry()
	hostEntry.SetPlaceHolder(config.DefaultWebSocketHost)
	host := ws.NormalizeHost(cfg.WebSocket.Host)
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	hostEntry.SetText(host)
	v.wsHostEntry = hostEntry

	v.wsListenSelect = widget.NewSelect(nil, func(selected string) {
		if v.initializing {
			return
		}
		target, ok := v.wsListenMap[selected]
		if !ok {
			return
		}
		if target == "__custom__" {
			if v.wsCustomHostRow != nil {
				v.wsCustomHostRow.Show()
			}
			return
		}
		if v.wsCustomHostRow != nil {
			v.wsCustomHostRow.Hide()
		}
		if v.wsHostEntry != nil {
			v.wsHostEntry.SetText(target)
		}
	})

	refreshNetIfacesBtn := widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		v.listLANInterfaces(true)
		v.refreshListenSelectOptions()
		v.refreshOverlayHostSelectOptions()
		v.refreshWSStatusLabel()
		v.setStatus("Refreshed network interfaces.")
	})
	listenRow := container.NewBorder(
		nil, nil,
		widget.NewLabel("Listen On:"),
		container.NewHBox(refreshNetIfacesBtn, v.wsRevealNetBtn),
		v.wsListenSelect,
	)
	v.wsCustomHostRow = container.NewBorder(nil, nil, widget.NewLabel("Custom Bind Host:"), nil, hostEntry)
	v.wsCustomHostRow.Hide()

	portEntry := NewScrollPassEntry()
	portEntry.SetPlaceHolder(strconv.Itoa(config.DefaultWebSocketPort))
	port := cfg.WebSocket.Port
	if port <= 0 || port > 65535 {
		port = config.DefaultWebSocketPort
	}
	portEntry.SetText(strconv.Itoa(port))
	v.wsPortEntry = portEntry

	tokenEntry := NewScrollPassEntry()
	tokenEntry.Password = true
	tokenEntry.SetPlaceHolder("Optional shared secret (stored encrypted in OS Keyring)")
	tokenEntry.SetText(v.wsAuthToken())
	v.wsTokenEntry = tokenEntry

	applyNetBtn := widget.NewButtonWithIcon("Apply Network Settings", theme.ConfirmIcon(), func() {
		newHost := ""
		if v.wsListenSelect != nil {
			selHost, ok := v.wsListenMap[v.wsListenSelect.Selected]
			if ok && selHost != "__custom__" {
				newHost = selHost
			}
		}
		if newHost == "" {
			newHost = ws.NormalizeHost(hostEntry.Text)
		}
		if newHost == "" {
			newHost = config.DefaultWebSocketHost
		}
		hostEntry.SetText(newHost)

		newPort, err := strconv.Atoi(strings.TrimSpace(portEntry.Text))
		if err != nil || newPort <= 0 || newPort > 65535 {
			v.setStatus("Warning: Invalid port number (must be 1..65535)")
			return
		}
		newToken := strings.TrimSpace(tokenEntry.Text)
		if v.session != nil {
			if tokErr := v.saveWSAuthToken(newToken); tokErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Failed to save Auth Token to OS Keyring: %v", tokErr))
				return
			}
			v.updateConfig(func(c *config.Config) {
				c.WebSocket.Host = newHost
				c.WebSocket.Port = newPort
				c.WebSocket.AuthToken = ""
			})
		} else {
			v.updateConfig(func(c *config.Config) {
				c.WebSocket.Host = newHost
				c.WebSocket.Port = newPort
				c.WebSocket.AuthToken = newToken
			})
		}
		v.listLANInterfaces(true)
		v.syncRevealButtons()
		v.refreshListenSelectOptions()
		v.refreshOverlayHostSelectOptions()
		v.refreshWSStatusLabel()
		if v.logsView != nil {
			v.logsView.refreshLiveLogCards()
		}
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if v.wsRevealLANIPs || ws.IsLoopbackHost(newHost) || ws.IsWildcardHost(newHost) {
			v.setStatus(fmt.Sprintf("Local Web Server network settings updated (%s).", ws.JoinHostPort(newHost, newPort)))
		} else {
			v.setStatus(fmt.Sprintf("Local Web Server network settings updated (LAN interface, port %d).", newPort))
		}
	})
	v.wsApplyNetBtn = applyNetBtn

	v.wsGenerateTokenBtn = widget.NewButtonWithIcon("Generate", theme.ViewRefreshIcon(), func() {
		applyGenerated := func() {
			tok, genErr := ws.GenerateAuthToken()
			if genErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Failed to generate Auth Token: %v", genErr))
				return
			}
			if saveErr := v.saveWSAuthToken(tok); saveErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Failed to save Auth Token to OS Keyring: %v", saveErr))
				return
			}
			tokenEntry.SetText(tok)
			if appObj := fyne.CurrentApp(); appObj != nil && appObj.Clipboard() != nil {
				appObj.Clipboard().SetContent(tok)
			}
			v.refreshWSStatusLabel()
			if v.logsView != nil {
				v.logsView.refreshLiveLogCards()
			}
			if v.onOverlayChanged != nil {
				v.onOverlayChanged()
			}
			v.setStatus("Generated new Auth Token (saved in OS Keyring) and copied to clipboard.")
		}
		if v.wsAuthToken() != "" && v.window != nil {
			dialog.ShowConfirm(
				"Rotate Auth Token?",
				"Generate a new Auth Token?\n\nExisting OBS Browser Sources, Stream Deck, and PoundControl connections using the old token will need to be updated.",
				func(confirmed bool) {
					if confirmed {
						applyGenerated()
					}
				},
				v.window,
			)
			return
		}
		applyGenerated()
	})
	v.wsGenerateTokenBtn.Importance = widget.MediumImportance

	v.wsCopyTokenBtn = widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
		tok := strings.TrimSpace(tokenEntry.Text)
		if tok == "" {
			tok = v.wsAuthToken()
		}
		if tok == "" {
			v.setStatus("Warning: No Auth Token is set yet — click Generate to create one.")
			return
		}
		if appObj := fyne.CurrentApp(); appObj != nil && appObj.Clipboard() != nil {
			appObj.Clipboard().SetContent(tok)
		}
		v.setStatus("Copied Auth Token to clipboard.")
	})
	v.wsCopyTokenBtn.Importance = widget.MediumImportance

	portApplyRow := container.NewBorder(nil, nil, widget.NewLabel("Port:"), applyNetBtn, portEntry)
	tokenRow := container.NewBorder(nil, nil, widget.NewLabel("Auth Token:"), container.NewHBox(v.wsGenerateTokenBtn, v.wsCopyTokenBtn), tokenEntry)

	lanWarnLbl := widget.NewLabel("Warning: Listening on LAN without an Auth Token — consider setting a token so other devices on your network cannot trigger TTS or bot actions.")
	lanWarnLbl.Wrapping = fyne.TextWrapWord
	v.wsLANAuthWarnRow = container.NewVBox(
		container.NewThemeOverride(lanWarnLbl, sharedMutedTextTheme),
	)
	v.wsLANAuthWarnRow.Hide()

	v.wsNetSection = container.NewVBox(
		NewSubsectionHeader("Local Web Server & Auth"),
		NewSubgroupBox(container.NewVBox(
			newStatusIndicatorRow(v.wsStatusDot, v.wsStatusLabel),
			listenRow,
			v.wsCustomHostRow,
			portApplyRow,
			tokenRow,
			v.wsLANAuthWarnRow,
		)),
	)

	infoLabel := widget.NewLabelWithStyle(
		"Supports binary Protocol Buffers (proto/control/v1/control.proto) and JSON over WebSocket (/ws), plus HTTP REST webhooks (/api/status, /api/speak, /api/mode, /api/panic, /api/queue, /api/volume).",
		fyne.TextAlignLeading,
		fyne.TextStyle{Italic: true},
	)
	infoLabel.Wrapping = fyne.TextWrapWord

	v.streamDeckStatusLabel = widget.NewLabel("")
	v.streamDeckStatusLabel.Wrapping = fyne.TextWrapWord

	refreshStreamDeckUI := func(justInstalledPath string) {
		var st streamdeck.PluginStatus
		if testing.Testing() && v.streamDeckPluginsDir == "" {
			st = streamdeck.PluginStatus{
				Installed:      false,
				BundledVersion: streamdeck.BundledPluginVersion(),
			}
		} else {
			st = streamdeck.CheckPluginStatus(v.streamDeckPluginsDir)
		}
		if !st.Installed {
			v.streamDeckStatusLabel.SetText("Stream Deck Plugin: Not installed (Bundled: v" + st.BundledVersion + ")")
			if v.streamDeckInstallBtn != nil {
				v.streamDeckInstallBtn.SetText("Install Elgato Stream Deck Plugin (v" + st.BundledVersion + ")")
				v.streamDeckInstallBtn.Importance = widget.HighImportance
				v.streamDeckInstallBtn.Refresh()
			}
			return
		}
		if st.NeedsUpdate {
			v.streamDeckStatusLabel.SetText(fmt.Sprintf("↑ Stream Deck Plugin update available: v%s -> v%s", st.InstalledVersion, st.BundledVersion))
			if v.streamDeckInstallBtn != nil {
				v.streamDeckInstallBtn.SetText("Update Elgato Stream Deck Plugin to v" + st.BundledVersion)
				v.streamDeckInstallBtn.Importance = widget.HighImportance
				v.streamDeckInstallBtn.Refresh()
			}
			return
		}
		if justInstalledPath != "" {
			v.streamDeckStatusLabel.SetText(fmt.Sprintf("Installed Stream Deck plugin v%s to %s (restart Elgato Stream Deck app to load)", st.InstalledVersion, justInstalledPath))
		} else {
			v.streamDeckStatusLabel.SetText("Stream Deck Plugin v" + st.InstalledVersion + " installed (up to date)")
		}
		if v.streamDeckInstallBtn != nil {
			v.streamDeckInstallBtn.SetText("Reinstall Elgato Stream Deck Plugin (v" + st.BundledVersion + ")")
			v.streamDeckInstallBtn.Importance = widget.MediumImportance
			v.streamDeckInstallBtn.Refresh()
		}
	}

	v.streamDeckInstallBtn = widget.NewButtonWithIcon("Install Elgato Stream Deck Plugin", theme.DownloadIcon(), func() {
		installedPath, err := streamdeck.InstallPlugin(v.streamDeckPluginsDir)
		if err != nil {
			errMsg := fmt.Sprintf("Warning: Stream Deck plugin install failed: %v", err)
			v.streamDeckStatusLabel.SetText(errMsg)
			v.setStatus(errMsg)
			return
		}
		if cur := v.currentConfig(); cur != nil && !cur.WebSocket.Enabled {
			v.updateConfig(func(c *config.Config) {
				c.WebSocket.Enabled = true
			})
			v.initializing = true
			if v.wsEnabledCheck != nil {
				v.wsEnabledCheck.SetChecked(true)
			}
			v.initializing = false
			v.refreshWSStatusLabel()
		}
		refreshStreamDeckUI(installedPath)
		v.setStatus("Elgato Stream Deck plugin v" + streamdeck.BundledPluginVersion() + " installed & WebSocket control server enabled.")
	})
	v.streamDeckInstallBtn.Importance = widget.HighImportance
	refreshStreamDeckUI("")

	sdRow := container.NewBorder(nil, nil, v.streamDeckInstallBtn, nil, v.streamDeckStatusLabel)

	v.poundControlStatusLabel = widget.NewLabel("PoundControl Plugin: Install 1-click from PoundControl → Settings → Plugins → Curated Plugins")
	v.poundControlStatusLabel.Wrapping = fyne.TextWrapWord

	v.wsControlSection = container.NewVBox(
		infoLabel,
		sdRow,
		v.poundControlStatusLabel,
	)

	v.wsOverlayDesignerCheck = widget.NewCheck("Enable Legacy Web Overlay Designer (/overlay/designer)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.OverlayDesignerEnabled = checked
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().SetOverlayDesignerEnabled(checked)
		}
		v.refreshWSStatusLabel()
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("Legacy Web Overlay Designer (/overlay/designer) enabled.")
		} else {
			v.setStatus("Legacy Web Overlay Designer (/overlay/designer) disabled.")
		}
	})
	v.wsOverlayDesignerCheck.SetChecked(cfg.WebSocket.OverlayDesignerEnabled)

	v.wsOverlayDesignerLink = widget.NewHyperlink("", nil)
	designerInfo := widget.NewLabel("Optional browser-based fallback for dual-PC or LAN tweaking. Native TownCrier controls above edit the exact same settings.")
	designerInfo.Wrapping = fyne.TextWrapWord
	v.wsOverlayDesignerSection = container.NewVBox(
		container.NewBorder(nil, nil, widget.NewLabel("URL:"), v.wsOpenDesignerBtn, v.wsOverlayDesignerLink),
		container.NewThemeOverride(designerInfo, sharedMutedTextTheme),
	)

	const (
		modeLabelUnified    = "Unified Canvas (Single OBS Browser Source)"
		modeLabelIndividual = "Individual Browser Sources (Separate OBS Sources)"
	)
	v.wsModeContentBox = container.NewVBox()
	v.wsOverlayModeRadio = widget.NewRadioGroup([]string{modeLabelUnified, modeLabelIndividual}, func(selected string) {
		if v.initializing {
			return
		}
		mode := "unified"
		if selected == modeLabelIndividual {
			mode = "individual"
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.OverlayMode = mode
		})
		if v.session != nil {
			if srv := v.session.WSServer(); srv != nil {
				srv.SetOverlayMode(mode)
				srv.BroadcastOverlayReload()
			}
		}
		v.rebuildActiveOverlayModeUI(true)
		v.refreshWSStatusLabel()
	})
	v.wsOverlayModeRadio.Horizontal = true

	initialMode := "unified"
	if cfg != nil {
		initialMode = config.NormalizeOverlayMode(cfg.WebSocket.OverlayMode)
	}
	if initialMode == "individual" {
		v.wsOverlayModeRadio.SetSelected(modeLabelIndividual)
	} else {
		v.wsOverlayModeRadio.SetSelected(modeLabelUnified)
	}

	globalThemeAccordion := NewRowCard(newOverlayFoldingSection(
		"Global Overlay Colors & Theme (Shared Defaults)",
		v.overlayChatTTSEd.GlobalThemeContent(),
		v.refreshOverlayLayout,
	))

	overlaysContent := container.NewVBox(
		v.wsOverlayHostBar,
		NewSubsectionHeader("Overlay Mode"),
		NewRowCard(v.wsOverlayModeRadio),
		globalThemeAccordion,
		v.wsModeContentBox,
		NewSubsectionHeader("Optional Browser Tools"),
		NewRowCard(container.NewVBox(
			v.wsOverlayDesignerCheck,
			v.wsOverlayDesignerSection,
		)),
	)

	apiContent := container.NewVBox(
		NewSubsectionHeader("Stream Deck & Control API"),
		v.wsEnabledCheck,
		v.wsControlSection,
		v.wsNetSection,
	)

	v.listLANInterfaces(true)
	v.syncRevealButtons()
	v.refreshListenSelectOptions()
	v.refreshOverlayHostSelectOptions()
	v.rebuildActiveOverlayModeUI(true)
	v.refreshWSStatusLabel()

	overlaysCard := NewSectionCard("OBS Browser Source Overlays", "Operate in Unified Canvas or Individual Browser Sources mode", overlaysContent)
	pluginOverlaysCard := NewSectionCard("Plugin Overlays", "OBS browser overlay routes registered by active TownCrier plugins", container.NewVBox())
	pluginOverlaysCard.Hide()
	apiCard := NewSectionCard("Stream Deck & Control API", "Elgato Stream Deck, PoundControl WASM, and local WebSocket/HTTP control server", apiContent)
	return overlaysCard, pluginOverlaysCard, apiCard
}

