package ui

import (
	"context"
	"fmt"
	"image/color"
	"sort"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

const (
	originRemote = "remote"
	originLocal  = "local"
	originCloud  = "cloud"
)

func originIconResource(origin string) fyne.Resource {
	switch strings.ToLower(strings.TrimSpace(origin)) {
	case originRemote:
		return resOriginRemote
	case originCloud:
		return resOriginCloud
	default:
		return resOriginLocal
	}
}

func newOriginIcon(origin string, size float32) fyne.CanvasObject {
	if size <= 0 {
		size = 14
	}
	sz := fyne.NewSize(size, size)
	img := &canvas.Image{FillMode: canvas.ImageFillContain}
	img.SetMinSize(sz)
	bindCachedSVGImage(img, originIconResource(origin), sz, img)
	return container.NewCenter(img)
}

func newOriginBadgePill(origin string, customLabel string) fyne.CanvasObject {
	norm := strings.ToLower(strings.TrimSpace(origin))
	label := strings.TrimSpace(customLabel)
	var fill, border, fg color.NRGBA
	switch norm {
	case originRemote:
		if label == "" {
			label = "Remote"
		}
		fill, border, fg = badgeToneColors(badgeSky)
	case originCloud:
		if label == "" {
			label = "Cloud"
		}
		fill = color.NRGBA{R: 0x1E, G: 0x1B, B: 0x4B, A: 0xFF}
		border = color.NRGBA{R: 0x63, G: 0x66, B: 0xF1, A: 0xCC}
		fg = color.NRGBA{R: 0xC7, G: 0xD2, B: 0xFE, A: 0xFF}
	default:
		if label == "" {
			label = "Local"
		}
		fill, border, fg = badgeToneColors(badgeSlate)
	}

	bg := canvas.NewRectangle(fill)
	bg.CornerRadius = 10
	bg.StrokeColor = border
	bg.StrokeWidth = 1

	lbl := canvas.NewText(label, fg)
	lbl.TextStyle = fyne.TextStyle{Bold: true}
	lbl.TextSize = 12

	content := container.NewHBox(newOriginIcon(norm, 13), container.NewCenter(lbl))
	return container.NewCenter(container.NewStack(bg, newPaddingBox(8, 3, 8, 3, content)))
}

func canonicalRemoteTTSFamily(id string) string {
	norm := strings.ToLower(strings.TrimSpace(id))
	if norm == tts.ModelKokoroIntl {
		return tts.ModelKokoro
	}
	return norm
}

// effectiveRemoteAllowedTTSSet returns strict=true and the canonical remote-allowed TTS families
// whenever Remote Processing has TTS offload enabled (regardless of FallbackToLocal, so users
// only see and select voice families actually served by the remote worker).
func effectiveRemoteAllowedTTSSet(cfg *config.Config, conn bool, info remote.InfoResponse) (bool, map[string]bool) {
	if cfg == nil || !cfg.Remote.Enabled || (strings.TrimSpace(cfg.Remote.EndpointURL) == "" && !conn) || !cfg.Remote.OffloadTTS {
		return false, nil
	}
	allowed := make(map[string]bool)
	if conn && len(info.AllowedTTSModels) > 0 {
		for _, id := range info.AllowedTTSModels {
			if norm := canonicalRemoteTTSFamily(id); norm != "" {
				allowed[norm] = true
			}
		}
		return true, allowed
	}
	if conn && !info.Capabilities.TTS {
		return true, allowed
	}
	if conn {
		for _, m := range info.Models {
			if m.Kind == remote.ModelKindTTS {
				if norm := canonicalRemoteTTSFamily(m.ID); norm != "" {
					allowed[norm] = true
				}
			}
		}
		for _, id := range info.LoadedFamilies {
			if norm := canonicalRemoteTTSFamily(id); norm != "" {
				allowed[norm] = true
			}
		}
		if len(allowed) > 0 {
			return true, allowed
		}
	}
	for _, id := range config.AllRemoteTTSModels {
		if norm := canonicalRemoteTTSFamily(id); norm != "" {
			allowed[norm] = true
		}
	}
	return true, allowed
}

func isTTSFamilyRemote(cfg *config.Config, conn bool, info remote.InfoResponse, familyID string) bool {
	strict, allowed := effectiveRemoteAllowedTTSSet(cfg, conn, info)
	if !strict {
		return false
	}
	return allowed[canonicalRemoteTTSFamily(familyID)]
}

func sessionRemoteStatus(session *app.Session) (*config.Config, bool, remote.InfoResponse) {
	if session == nil {
		return nil, false, remote.InfoResponse{}
	}
	cfg := session.ConfigSnapshot()
	if cfg == nil || !cfg.Remote.Enabled || session.RemoteClient() == nil {
		return cfg, false, remote.InfoResponse{}
	}
	conn, info, _ := session.RemoteClient().Status()
	return cfg, conn, info
}

func (v *SettingsView) connectedRemoteInfo() (bool, config.RemoteConfig, remote.InfoResponse) {
	var rc config.RemoteConfig
	if v.session != nil {
		rc = v.session.RemoteConfig()
	} else {
		rc = v.readConfig().Remote
	}
	if !rc.Enabled || v.session == nil || v.session.RemoteClient() == nil {
		return false, rc, remote.InfoResponse{}
	}
	conn, info, _ := v.session.RemoteClient().Status()
	return conn, rc, info
}

type remoteModeBanner struct {
	root  *fyne.Container
	label *widget.Label
}

func (v *SettingsView) buildRemoteModeBanner(subsystem string) fyne.CanvasObject {
	lbl := widget.NewLabel("")
	lbl.Wrapping = fyne.TextWrapWord
	jumpBtn := widget.NewButton("Remote Settings", func() {
		if v.subTabs != nil && v.remoteTabItem != nil {
			v.SyncPlatformTabVisibility()
			v.subTabs.Select(v.remoteTabItem)
		}
	})
	jumpBtn.Importance = widget.LowImportance

	row := container.NewBorder(nil, nil, nil, jumpBtn, lbl)
	banner := NewSectionCard(
		"Remote Processing",
		"",
		row,
	)
	wrap := container.NewVBox(banner)

	if v.remoteModeBanners == nil {
		v.remoteModeBanners = make(map[string]*remoteModeBanner)
	}
	v.remoteModeBanners[subsystem] = &remoteModeBanner{
		root:  wrap,
		label: lbl,
	}
	v.refreshSingleRemoteModeBanner(subsystem)
	return wrap
}

func (v *SettingsView) refreshRemoteModeBanners() {
	if v.closed.Load() {
		return
	}
	for sub := range v.remoteModeBanners {
		v.refreshSingleRemoteModeBanner(sub)
	}
}

func remoteTTSShortNames(families []string) []string {
	out := make([]string, 0, len(families))
	seen := make(map[string]bool, len(families))
	for _, raw := range families {
		fam := canonicalRemoteTTSFamily(raw)
		if fam == "" || seen[fam] {
			continue
		}
		seen[fam] = true
		if spec, ok := tts.ModelSpecByID(fam); ok && spec.ShortName != "" {
			out = append(out, spec.ShortName)
		} else {
			out = append(out, fam)
		}
	}
	return out
}

func (v *SettingsView) refreshSingleRemoteModeBanner(subsystem string) {
	b, ok := v.remoteModeBanners[subsystem]
	if !ok || b == nil {
		return
	}
	var (
		cfg *config.Config
		rc  config.RemoteConfig
	)
	if v.session != nil && subsystem != "tts" {
		rc = v.session.RemoteConfig()
	} else {
		cfg = v.readConfig()
		rc = cfg.Remote
	}
	if !rc.Enabled {
		if !b.root.Hidden {
			b.root.Hide()
		}
		return
	}

	remActive := rc.Enabled && strings.TrimSpace(rc.EndpointURL) != ""
	var offloadOn bool
	switch subsystem {
	case "tts":
		offloadOn = remActive && rc.OffloadTTS
	case "stt":
		offloadOn = remActive && rc.OffloadSTT
	case "translate":
		offloadOn = remActive && rc.OffloadTranslate
	}

	if !offloadOn {
		const localOnlyMsg = "Running locally (remote offload is unchecked for this subsystem)."
		if b.label.Text != localOnlyMsg {
			b.label.SetText(localOnlyMsg)
		}
		if b.root.Hidden {
			b.root.Show()
		}
		return
	}

	host := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rc.EndpointURL), "http://"), "https://")
	if host == "" {
		host = "unconfigured"
	}

	var statusMsg string
	isConnectedReady := false
	serverTranslateModel := ""
	if v.session != nil && v.session.RemoteClient() != nil {
		cli := v.session.RemoteClient()
		conn, info, _ := cli.Status()
		switch {
		case !conn && rc.FallbackToLocal:
			statusMsg = fmt.Sprintf("Remote server (%s) is offline — using installed local fallback.", host)
		case !conn:
			statusMsg = fmt.Sprintf("Remote server (%s) is offline (local fallback disabled).", host)
		case info.State == remote.StateUpdating:
			serverTranslateModel = strings.TrimSpace(info.TranslateModel)
			statusMsg = fmt.Sprintf("Remote (%s): updating models — requests will wait until ready.", host)
		case info.State == remote.StateLoading:
			serverTranslateModel = strings.TrimSpace(info.TranslateModel)
			statusMsg = fmt.Sprintf("Remote (%s): installing/loading requested models...", host)
		default:
			isConnectedReady = true
			serverTranslateModel = strings.TrimSpace(info.TranslateModel)
			statusMsg = fmt.Sprintf("Active: Remote (%s) — %s", host, firstNonEmpty(info.Provider, "Ready"))
		}
	} else {
		statusMsg = fmt.Sprintf("Configured for Remote (%s) — connecting...", host)
	}

	var bannerText string
	switch subsystem {
	case "translate":
		model := firstNonEmpty(serverTranslateModel, "server-configured model")
		fallbackNote := "enabled providers below act as fallback"
		if !rc.FallbackToLocal {
			fallbackNote = "local fallback disabled"
		}
		if isConnectedReady {
			bannerText = fmt.Sprintf("Active: Remote (%s) — Primary Translation via LAN Ollama (%s); %s", host, model, fallbackNote)
		} else {
			bannerText = fmt.Sprintf("%s | Model: %s", statusMsg, model)
		}
		if v.translationRemotePill != nil || (v.translationRemoteBadgeBg != nil && v.translationRemoteBadgeLbl != nil) {
			var remSt translate.ProviderStatus
			if v.session != nil && v.session.Translator() != nil {
				remSt = v.session.Translator().ProviderStatus(translate.ProviderRemote)
			}
			now := time.Now()
			var badgeText string
			var tone badgeTone
			switch {
			case remSt.InBackoff(now):
				rem := max(remSt.CooldownUntil.Sub(now).Round(time.Second), time.Second)
				badgeText = fmt.Sprintf("Backoff (%s)", rem)
				tone = badgeAmber
			case v.session != nil && v.session.RemoteClient() != nil:
				conn, _, _ := v.session.RemoteClient().Status()
				switch {
				case !conn:
					badgeText = "Offline"
					tone = badgeAmber
				case remSt.SuccessCount > 0:
					badgeText = fmt.Sprintf("Healthy (%d ok, %dms)", remSt.SuccessCount, remSt.LastLatency.Milliseconds())
					tone = badgeEmerald
				default:
					badgeText = "Healthy (Ready)"
					tone = badgeEmerald
				}
			default:
				badgeText = "Connecting..."
				tone = badgeSky
			}
			if v.translationRemotePill != nil {
				v.translationRemotePill.SetText(badgeText)
				v.translationRemotePill.SetTone(tone)
			} else {
				fill, border, fg := badgeToneColors(tone)
				if v.translationRemoteBadgeLbl.Text != badgeText || v.translationRemoteBadgeBg.FillColor != fill {
					v.translationRemoteBadgeBg.FillColor = fill
					v.translationRemoteBadgeBg.StrokeColor = border
					v.translationRemoteBadgeLbl.Text = badgeText
					v.translationRemoteBadgeLbl.Color = fg
					v.translationRemoteBadgeBg.Refresh()
					v.translationRemoteBadgeLbl.Refresh()
				}
			}
		}
	default:
		bannerText = statusMsg
	}
	if b.label.Text != bannerText {
		b.label.SetText(bannerText)
	}
	if b.root.Hidden {
		b.root.Show()
	}
}

func firstNonEmpty(values ...string) string {
	for _, val := range values {
		if s := strings.TrimSpace(val); s != "" {
			return s
		}
	}
	return ""
}

func remoteFieldRow(label string, ctrl fyne.CanvasObject) *fyne.Container {
	lbl := widget.NewLabel(label)
	lblBox := container.NewGridWrap(fyne.NewSize(190, lbl.MinSize().Height), lbl)
	return container.NewBorder(nil, nil, lblBox, nil, ctrl)
}

func (v *SettingsView) buildRemoteProcessingTab() fyne.CanvasObject {
	cfg := v.currentConfig()

	v.remoteEnableCheck = widget.NewCheck("Enable Remote Processing Worker (LAN GPU / Cloud)", func(checked bool) {
		if v.initializing {
			return
		}
		v.applyRemoteConfig()
	})
	v.remoteEnableCheck.SetChecked(cfg.Remote.Enabled)

	v.remoteEndpointEntry = widget.NewEntry()
	v.remoteEndpointEntry.SetPlaceHolder("http://192.168.86.50:8770")
	v.remoteEndpointEntry.SetText(cfg.Remote.EndpointURL)
	v.remoteEndpointEntry.OnSubmitted = func(string) {
		if !v.initializing {
			v.applyRemoteConfig()
		}
	}

	scanBtn := widget.NewButtonWithIcon("Scan LAN", theme.SearchIcon(), func() {
		v.scanLANRemoteWorkers()
	})

	testBtn := widget.NewButtonWithIcon("Test & Save", theme.ConfirmIcon(), func() {
		v.applyRemoteConfig()
		v.testRemoteConnection()
	})
	testBtn.Importance = widget.HighImportance

	v.remoteTokenEntry = widget.NewPasswordEntry()
	v.remoteTokenEntry.SetPlaceHolder("Optional Bearer Auth Token (leave blank if unauthenticated)")
	if v.session != nil {
		v.remoteTokenEntry.SetText(v.session.RemoteAuthToken())
	} else {
		v.remoteTokenEntry.SetText(cfg.Remote.AuthToken)
	}

	endpointRow := container.NewBorder(nil, nil, nil, container.NewHBox(scanBtn, testBtn), v.remoteEndpointEntry)
	connCard := NewSectionCard(
		"Remote Worker Connection",
		"Offload heavy TTS, Whisper STT, and Translation models to a LAN GPU box or remote TownCrier worker.",
		container.NewVBox(
			v.remoteEnableCheck,
			remoteFieldRow("Server URL:", endpointRow),
			remoteFieldRow("Auth Token:", v.remoteTokenEntry),
		),
	)

	v.remoteOffloadTTSCheck = widget.NewCheck("Offload Text-to-Speech (TTS) — uses all voice models loaded on the server & syncs custom blends", func(checked bool) {
		if !v.initializing {
			v.applyRemoteConfig()
		}
	})
	v.remoteOffloadTTSCheck.SetChecked(cfg.Remote.OffloadTTS)

	v.remoteTTSModelsLbl = widget.NewLabel("Managed by server (not connected)")
	v.remoteTTSModelsLbl.Wrapping = fyne.TextWrapWord

	v.remoteOffloadSTTCheck = widget.NewCheck("Offload Speech Recognition (Whisper STT) — keeps Silero VAD local", func(bool) {
		if !v.initializing {
			v.applyRemoteConfig()
		}
	})
	v.remoteOffloadSTTCheck.SetChecked(cfg.Remote.OffloadSTT)

	v.remoteSTTModelLbl = widget.NewLabel("Managed by server (not connected)")
	v.remoteSTTModelLbl.Wrapping = fyne.TextWrapWord

	v.remoteOffloadTranslateCheck = widget.NewCheck("Offload Chat & Subtitle Translation", func(bool) {
		if !v.initializing {
			v.applyRemoteConfig()
		}
	})
	v.remoteOffloadTranslateCheck.SetChecked(cfg.Remote.OffloadTranslate)

	v.remoteTranslateModelLbl = widget.NewLabel("Managed by server (not connected)")
	v.remoteTranslateModelLbl.Wrapping = fyne.TextWrapWord

	v.remoteFallbackCheck = widget.NewCheck("Fallback to installed local models if server is offline", func(bool) {
		if !v.initializing {
			v.applyRemoteConfig()
		}
	})
	v.remoteFallbackCheck.SetChecked(cfg.Remote.FallbackToLocal)

	offloadHint := widget.NewLabel("Clients automatically wait while the server downloads or loads models. Local fallback only activates if the server becomes unreachable (using already-installed local models).")
	offloadHint.Wrapping = fyne.TextWrapWord

	offloadCard := NewSectionCard(
		"Offload Subsystems & Offline Fallback",
		"Choose which pipelines run on the remote worker without changing your existing voices or mappings.",
		container.NewVBox(
			v.remoteOffloadTTSCheck,
			remoteFieldRow("Remote TTS Models:", container.NewBorder(nil, nil, newOriginIcon(originRemote, 14), nil, container.NewThemeOverride(v.remoteTTSModelsLbl, sharedMutedTextTheme))),
			v.remoteOffloadSTTCheck,
			remoteFieldRow("Remote STT Model:", container.NewBorder(nil, nil, newOriginIcon(originRemote, 14), nil, container.NewThemeOverride(v.remoteSTTModelLbl, sharedMutedTextTheme))),
			v.remoteOffloadTranslateCheck,
			remoteFieldRow("Remote Translate Model:", container.NewBorder(nil, nil, newOriginIcon(originRemote, 14), nil, container.NewThemeOverride(v.remoteTranslateModelLbl, sharedMutedTextTheme))),
			v.remoteFallbackCheck,
			container.NewThemeOverride(offloadHint, sharedMutedTextTheme),
		),
	)

	v.remoteServerStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.remoteServerStatusLbl = widget.NewLabel("Not connected.")
	v.remoteServerStatusLbl.Wrapping = fyne.TextWrapWord
	v.remoteIdleInfoLbl = widget.NewLabel("Automatic model updates run only after 1 hour with 0 connected clients.")
	v.remoteIdleInfoLbl.Wrapping = fyne.TextWrapWord
	v.remoteModelsEmptyLbl = widget.NewLabel("")
	v.remoteModelsEmptyLbl.Wrapping = fyne.TextWrapWord
	v.remoteModelsEmptyLbl.Hide()
	v.remoteModelsListBox = container.NewVBox()
	remoteModelRows := make(map[string]*remoteModelRowWidgets)
	v.remoteModelsKeyed = NewKeyedContainer[string, remote.ModelState](
		v.remoteModelsListBox,
		func(key string, m remote.ModelState) fyne.CanvasObject {
			rw := newRemoteModelRowWidgets(m)
			remoteModelRows[key] = rw
			return rw.root
		},
		func(_ fyne.CanvasObject, key string, m remote.ModelState) {
			if rw := remoteModelRows[key]; rw != nil {
				rw.update(m)
			}
		},
	)
	v.remoteModelsKeyed.SetDisposeFunc(func(_ fyne.CanvasObject, key string) {
		delete(remoteModelRows, key)
	})

	v.remoteSyncModelsBtn = widget.NewButtonWithIcon("Sync Models Now", theme.DownloadIcon(), func() {
		v.triggerRemoteEnsureModels()
	})
	v.remoteCheckUpdatesBtn = widget.NewButtonWithIcon("Check Updates", theme.ViewRefreshIcon(), func() {
		v.triggerRemoteCheckUpdates()
	})
	v.remoteApplyUpdatesBtn = widget.NewButtonWithIcon("Apply Updates Now", theme.UploadIcon(), func() {
		v.triggerRemoteApplyUpdates()
	})
	v.remoteApplyUpdatesBtn.Hide()

	stateCard := NewSectionCard(
		"Server & Model State",
		"Live GPU telemetry, client-requested model download progress, and safe idle updates.",
		container.NewVBox(
			newStatusIndicatorRow(v.remoteServerStatusDot, v.remoteServerStatusLbl),
			container.NewThemeOverride(v.remoteIdleInfoLbl, sharedMutedTextTheme),
			container.NewHBox(v.remoteSyncModelsBtn, v.remoteCheckUpdatesBtn, v.remoteApplyUpdatesBtn),
			widget.NewSeparator(),
			container.NewThemeOverride(v.remoteModelsEmptyLbl, sharedMutedTextTheme),
			v.remoteModelsListBox,
		),
	)

	if v.session != nil && v.remoteStatusUnsub == nil {
		v.remoteStatusUnsub = v.session.AddOnRemoteStatus(func(bool, remote.InfoResponse, string) {
			if v.closed.Load() {
				return
			}
			v.ensureBus().Emit(settingsRemoteStatusEvent{target: v})
		})
	}
	v.refreshRemoteStatusUI()

	v.remotePanel = newPagedSectionPanel([]panelSection{
		{Label: "Connection", Target: connCard},
		{Label: "Offload & Fallback", Target: offloadCard},
		{Label: "Server & Model State", Target: stateCard},
	})
	return v.remotePanel.Root()
}

func (v *SettingsView) syncRemoteControlsFromConfig() {
	if v.remoteEnableCheck == nil {
		return
	}
	prevInit := v.initializing
	v.initializing = true
	defer func() { v.initializing = prevInit }()

	cfg := v.currentConfig()
	v.remoteEnableCheck.SetChecked(cfg.Remote.Enabled)
	v.remoteEndpointEntry.SetText(cfg.Remote.EndpointURL)
	if v.session != nil {
		v.remoteTokenEntry.SetText(v.session.RemoteAuthToken())
	} else {
		v.remoteTokenEntry.SetText(cfg.Remote.AuthToken)
	}
	v.remoteOffloadTTSCheck.SetChecked(cfg.Remote.OffloadTTS)
	v.remoteOffloadSTTCheck.SetChecked(cfg.Remote.OffloadSTT)
	v.remoteOffloadTranslateCheck.SetChecked(cfg.Remote.OffloadTranslate)
	v.remoteFallbackCheck.SetChecked(cfg.Remote.FallbackToLocal)
	v.refreshRemoteStatusUI()
	v.refreshRemoteModeBanners()
	if v.translationRefreshNodes != nil {
		v.translationRefreshNodes()
	}
	if v.onRemoteChanged != nil {
		v.onRemoteChanged()
	}
}

func (v *SettingsView) applyRemoteConfig() {
	if v.remoteEnableCheck == nil {
		return
	}
	prevCfg := v.currentConfig()
	prevRemoteTTS := prevCfg.EffectiveRemoteTTSEnabled()
	prevEndpoint := strings.TrimSpace(prevCfg.Remote.EndpointURL)

	enabled := v.remoteEnableCheck.Checked
	endpoint := strings.TrimSpace(v.remoteEndpointEntry.Text)
	token := strings.TrimSpace(v.remoteTokenEntry.Text)
	offloadTTS := v.remoteOffloadTTSCheck.Checked
	offloadSTT := v.remoteOffloadSTTCheck.Checked
	offloadTranslate := v.remoteOffloadTranslateCheck.Checked
	fallback := v.remoteFallbackCheck.Checked

	if v.session != nil {
		_ = v.session.SetRemoteAuthToken(token)
	}

	v.updateConfig(func(c *config.Config) {
		c.Remote.Enabled = enabled
		c.Remote.EndpointURL = endpoint
		// Keep inline token empty when session secret store is active so secrets stay in OS keyring.
		if v.session == nil {
			c.Remote.AuthToken = token
		} else {
			c.Remote.AuthToken = ""
		}
		c.Remote.OffloadTTS = offloadTTS
		c.Remote.OffloadSTT = offloadSTT
		c.Remote.OffloadTranslate = offloadTranslate
		c.Remote.FallbackToLocal = fallback
	})

	newCfg := v.currentConfig()
	clientReplaced := false
	if v.session != nil {
		curCli := v.session.RemoteClient()
		wantEndpoint := ""
		if newCfg.EffectiveRemoteEnabled() {
			if norm, err := remote.NormalizeEndpoint(newCfg.Remote.EndpointURL); err == nil {
				wantEndpoint = norm
			}
		}

		switch {
		case wantEndpoint == "":
			if curCli != nil {
				v.session.SetRemoteClient(nil)
				clientReplaced = true
			}
			v.remoteLastToken = ""
		case curCli == nil || curCli.Endpoint() != wantEndpoint || v.remoteLastToken != token:
			newCli, err := remote.NewClient(wantEndpoint, token)
			if err != nil {
				v.setStatus("Invalid remote endpoint URL: " + err.Error())
			} else {
				v.remoteLastToken = token
				v.session.SetRemoteClient(newCli)
				clientReplaced = true
			}
		}
		// Re-sync STT and Translate with updated client/config.
		_ = v.session.ReloadConfig(newCfg)
	}

	v.refreshRemoteStatusUI()
	v.refreshRemoteModeBanners()
	if v.translationRefreshNodes != nil {
		v.translationRefreshNodes()
	}

	newRemoteTTS := newCfg.EffectiveRemoteTTSEnabled()
	newEndpoint := strings.TrimSpace(newCfg.Remote.EndpointURL)
	if newRemoteTTS != prevRemoteTTS || (newRemoteTTS && (clientReplaced || newEndpoint != prevEndpoint || newCfg.Remote.FallbackToLocal != prevCfg.Remote.FallbackToLocal)) {
		v.reloadTTSEngine(v.refreshPackLabels)
	}
	if v.onRemoteChanged != nil {
		v.onRemoteChanged()
	}
}

func normalizedRemoteEndpoint(raw string) string {
	norm, err := remote.NormalizeEndpoint(raw)
	if err != nil {
		return ""
	}
	return norm
}

func formatDiscoveredWorkerLabel(b remote.DiscoveryBeacon, currentEndpoint string) string {
	urlStr := strings.TrimSpace(b.URL)
	base := urlStr
	if name := strings.TrimSpace(b.Name); name != "" {
		if urlStr != "" {
			base = fmt.Sprintf("%s — %s", name, urlStr)
		} else {
			base = name
		}
	}

	var details []string
	if b.GPU != nil && strings.TrimSpace(b.GPU.Name) != "" {
		details = append(details, strings.TrimSpace(b.GPU.Name))
	}
	var caps []string
	if b.Capabilities.TTS {
		caps = append(caps, "TTS")
	}
	if b.Capabilities.STT {
		caps = append(caps, "STT")
	}
	if b.Capabilities.Translate {
		caps = append(caps, "Translate")
	}
	if len(caps) > 0 {
		details = append(details, strings.Join(caps, "/"))
	}

	label := base
	if len(details) > 0 {
		label += " • " + strings.Join(details, " • ")
	}
	if b.RequiresAuth {
		label += " [Auth required]"
	} else {
		label += " [No auth]"
	}
	curNorm := normalizedRemoteEndpoint(currentEndpoint)
	if curNorm != "" && curNorm == normalizedRemoteEndpoint(urlStr) {
		label += " (Current)"
	}
	return label
}

func (v *SettingsView) applyDiscoveredWorkerSelection(b remote.DiscoveryBeacon) {
	if v.remoteEndpointEntry == nil || v.remoteEnableCheck == nil {
		return
	}
	prevRaw := strings.TrimSpace(v.remoteEndpointEntry.Text)
	if prevRaw == "" {
		prevRaw = strings.TrimSpace(v.readConfig().Remote.EndpointURL)
	}
	prevNorm := normalizedRemoteEndpoint(prevRaw)
	nextNorm := normalizedRemoteEndpoint(b.URL)

	tokenCleared := false
	if prevNorm != "" && nextNorm != "" && prevNorm != nextNorm && v.remoteTokenEntry != nil && strings.TrimSpace(v.remoteTokenEntry.Text) != "" {
		v.remoteTokenEntry.SetText("")
		tokenCleared = true
	}

	if tokenCleared {
		v.setStatus(fmt.Sprintf("Selected worker %q (%s) — cleared previous auth token for safety", b.Name, b.URL))
	} else {
		v.setStatus(fmt.Sprintf("Selected discovered worker %q (%s)", b.Name, b.URL))
	}

	v.remoteEndpointEntry.SetText(b.URL)
	v.remoteEnableCheck.SetChecked(true)
	v.applyRemoteConfig()
}

func (v *SettingsView) presentDiscoveredWorkers(beacons []remote.DiscoveryBeacon) {
	if len(beacons) == 0 {
		v.setStatus("No TownCrier remote workers responded on UDP port 8771.")
		if v.window != nil {
			dialog.ShowInformation("Scan LAN", "No TownCrier remote workers found on your local network (UDP :8771).", v.window)
		}
		return
	}
	if v.window == nil {
		v.setStatus(fmt.Sprintf("Found %d worker(s) on LAN — confirm selection in the UI to connect.", len(beacons)))
		return
	}

	entryEndpoint := ""
	if v.remoteEndpointEntry != nil {
		entryEndpoint = v.remoteEndpointEntry.Text
	}
	currentEndpoint := firstNonEmpty(entryEndpoint, v.readConfig().Remote.EndpointURL)
	curNorm := normalizedRemoteEndpoint(currentEndpoint)

	labels := make([]string, len(beacons))
	defaultIdx := 0
	for i, b := range beacons {
		labels[i] = formatDiscoveredWorkerLabel(b, currentEndpoint)
		if curNorm != "" && curNorm == normalizedRemoteEndpoint(b.URL) {
			defaultIdx = i
		}
	}

	prompt := widget.NewLabel(fmt.Sprintf("Found %d worker(s) on your LAN. Confirm which worker to connect to:", len(beacons)))
	prompt.Wrapping = fyne.TextWrapWord

	sel := widget.NewRadioGroup(labels, nil)
	sel.SetSelected(labels[defaultIdx])

	content := container.NewVBox(prompt, sel)
	dialog.ShowCustomConfirm("Select Remote Worker", "Use Worker", "Cancel", content, func(ok bool) {
		if !ok {
			return
		}
		for i, lbl := range labels {
			if lbl == sel.Selected {
				v.applyDiscoveredWorkerSelection(beacons[i])
				return
			}
		}
	}, v.window)
}

func (v *SettingsView) scanLANRemoteWorkers() {
	v.setStatus("Scanning LAN for TownCrier remote workers...")
	v.ensureTasks().RunLatest("scan_lan_remote", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
		defer cancel()
		beacons, err := remote.DiscoverServers(ctx, remote.DefaultDiscoveryPort, 1800*time.Millisecond)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				v.setStatus("LAN discovery error: " + err.Error())
				return
			}
			v.presentDiscoveredWorkers(beacons)
		}}
	})
}

func (v *SettingsView) testRemoteConnection() {
	endpoint := strings.TrimSpace(v.remoteEndpointEntry.Text)
	token := strings.TrimSpace(v.remoteTokenEntry.Text)
	if endpoint == "" {
		v.setStatus("Enter a remote server URL first.")
		return
	}
	v.setStatus("Probing remote worker " + endpoint + "...")
	sess := v.session
	v.ensureTasks().RunLatest("test_remote_conn", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
		defer cancel()
		info, rtt, err := remote.TestConnection(ctx, endpoint, token)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				v.setStatus("Warning: Remote connection failed: " + err.Error())
				setStatusIndicator(v.remoteServerStatusDot, v.remoteServerStatusLbl, resStatusDotRed, "Offline / Error: "+err.Error())
				return
			}
			v.setStatus(fmt.Sprintf("Connected to %s (%s, %s)", endpoint, info.State, rtt.Round(time.Millisecond)))
			if sess != nil {
				if cli := sess.RemoteClient(); cli != nil {
					cli.UpdateInfoFromResponse(*info)
					v.ensureTasks().RunLatest("ensure_remote_models_after_probe", func(eParent context.Context) UIEvent {
						eCtx, eCancel := context.WithTimeout(eParent, 10*time.Second)
						defer eCancel()
						_, _ = sess.EnsureRemoteModels(eCtx)
						return nil
					})
				}
			}
			v.refreshRemoteStatusUI()
		}}
	})
}

func (v *SettingsView) triggerRemoteEnsureModels() {
	if v.session == nil || v.session.RemoteClient() == nil {
		v.setStatus("Enable and configure a remote server URL first.")
		return
	}
	sess := v.session
	v.setStatus("Syncing required models & custom blends to remote worker...")
	v.ensureTasks().RunLatest("ensure_remote_models", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
		defer cancel()
		_, err := sess.EnsureRemoteModels(ctx)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				v.setStatus("Model sync failed: " + err.Error())
			} else {
				v.setStatus("Requested models synced to remote worker.")
			}
			v.refreshRemoteStatusUI()
		}}
	})
}

func (v *SettingsView) triggerRemoteCheckUpdates() {
	if v.session == nil || v.session.RemoteClient() == nil {
		v.setStatus("Enable and configure a remote server URL first.")
		return
	}
	cli := v.session.RemoteClient()
	v.setStatus("Checking remote worker for upstream model updates...")
	v.ensureTasks().RunLatest("check_remote_updates", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
		defer cancel()
		info, err := cli.CheckUpdates(ctx)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				v.setStatus("Update check failed: " + err.Error())
				return
			}
			if info.UpdatesPending {
				v.setStatus("Model updates available on remote worker (auto-applies after 1h idle, or click Apply Updates Now).")
			} else {
				v.setStatus("All remote worker models are up to date.")
			}
			v.refreshRemoteStatusUI()
		}}
	})
}

func (v *SettingsView) triggerRemoteApplyUpdates() {
	if v.session == nil || v.session.RemoteClient() == nil {
		return
	}
	cli := v.session.RemoteClient()
	v.setStatus("Applying model updates on remote worker...")
	v.ensureTasks().RunLatest("apply_remote_updates", func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 10*time.Minute)
		defer cancel()
		_, err := cli.ApplyUpdates(ctx)
		return uiPostEvent{fn: func() {
			if v.closed.Load() {
				return
			}
			if err != nil {
				v.setStatus("Remote update failed: " + err.Error())
			} else {
				v.setStatus("Remote worker models updated and reloaded.")
			}
			v.refreshRemoteStatusUI()
		}}
	})
}

func remoteModelsSignature(models map[string]remote.ModelState) string {
	if len(models) == 0 {
		return "empty"
	}
	keys := make([]string, 0, len(models))
	for k := range models {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		m := models[k]
		fmt.Fprintf(&b, "%s|%s|%s|%d|%t|%s|%s;", k, m.DisplayName, m.Status, m.ProgressPct, m.UpdateAvailable, m.Provider, m.Error)
	}
	return b.String()
}

func (v *SettingsView) setRemoteSubsystemChecksEnabled(ttsOn, sttOn, trOn bool) {
	if v.remoteOffloadTTSCheck != nil {
		if ttsOn {
			v.remoteOffloadTTSCheck.Enable()
		} else {
			v.remoteOffloadTTSCheck.Disable()
		}
	}
	if v.remoteOffloadSTTCheck != nil {
		if sttOn {
			v.remoteOffloadSTTCheck.Enable()
		} else {
			v.remoteOffloadSTTCheck.Disable()
		}
	}
	if v.remoteOffloadTranslateCheck != nil {
		if trOn {
			v.remoteOffloadTranslateCheck.Enable()
		} else {
			v.remoteOffloadTranslateCheck.Disable()
		}
	}
}

func (v *SettingsView) refreshRemoteDependentViews() {
	v.refreshVoiceSubtitleModelStatus()
	if v.refreshPackLabels != nil {
		v.refreshPackLabels()
	}
	if v.globalVoiceField != nil {
		v.globalVoiceField.refreshOriginBadge()
	}
	if v.voiceBlender != nil {
		v.voiceBlender.RefreshFromConfig()
	}
	if v.translationRefreshNodes != nil {
		v.translationRefreshNodes()
	}
}

func (v *SettingsView) setRemoteModelsEmptyMessage(msg string) {
	if v.remoteModelsKeyed != nil {
		v.remoteModelsKeyed.Reconcile(nil)
	}
	if v.remoteModelsEmptyLbl != nil {
		if msg == "" {
			v.remoteModelsEmptyLbl.Hide()
		} else {
			if v.remoteModelsEmptyLbl.Text != msg {
				v.remoteModelsEmptyLbl.SetText(msg)
			}
			v.remoteModelsEmptyLbl.Show()
		}
	}
}

func (v *SettingsView) refreshRemoteStatusUI() {
	if v.closed.Load() || v.remoteServerStatusLbl == nil || v.remoteModelsListBox == nil {
		v.refreshRemoteDependentViews()
		return
	}
	var rc config.RemoteConfig
	if v.session != nil {
		rc = v.session.RemoteConfig()
	} else {
		rc = v.currentConfig().Remote
	}
	if !rc.Enabled || strings.TrimSpace(rc.EndpointURL) == "" {
		setStatusIndicator(v.remoteServerStatusDot, v.remoteServerStatusLbl, resStatusDotSlate, "Remote processing is disabled.")
		v.setRemoteSubsystemChecksEnabled(true, true, true)
		if v.remoteTTSModelsLbl != nil {
			const disabledTTSTxt = "Managed by server (remote processing disabled)"
			if v.remoteTTSModelsLbl.Text != disabledTTSTxt {
				v.remoteTTSModelsLbl.SetText(disabledTTSTxt)
			}
		}
		if v.remoteSTTModelLbl != nil {
			const disabledSTTTxt = "Managed by server (remote processing disabled)"
			if v.remoteSTTModelLbl.Text != disabledSTTTxt {
				v.remoteSTTModelLbl.SetText(disabledSTTTxt)
			}
		}
		if v.remoteTranslateModelLbl != nil {
			const disabledModelTxt = "Managed by server (remote processing disabled)"
			if v.remoteTranslateModelLbl.Text != disabledModelTxt {
				v.remoteTranslateModelLbl.SetText(disabledModelTxt)
			}
		}
		const idleMsg = "Automatic model updates run only after 1 hour with 0 connected clients."
		if v.remoteIdleInfoLbl.Text != idleMsg {
			v.remoteIdleInfoLbl.SetText(idleMsg)
		}
		if v.remoteApplyUpdatesBtn != nil && !v.remoteApplyUpdatesBtn.Hidden {
			v.remoteApplyUpdatesBtn.Hide()
		}
		const disabledSig = "state:disabled"
		if v.remoteModelsSig != disabledSig {
			v.remoteModelsSig = disabledSig
			v.setRemoteModelsEmptyMessage("Enable Remote Processing above to inspect remote models.")
		}
		v.refreshRemoteDependentViews()
		return
	}

	if v.session == nil || v.session.RemoteClient() == nil {
		setStatusIndicator(v.remoteServerStatusDot, v.remoteServerStatusLbl, resStatusDotAmber, "Connecting to "+rc.EndpointURL+"...")
		v.setRemoteSubsystemChecksEnabled(true, true, true)
		if v.remoteTTSModelsLbl != nil {
			const notConnTxt = "Managed by server (not connected)"
			if v.remoteTTSModelsLbl.Text != notConnTxt {
				v.remoteTTSModelsLbl.SetText(notConnTxt)
			}
		}
		if v.remoteSTTModelLbl != nil {
			const notConnTxt = "Managed by server (not connected)"
			if v.remoteSTTModelLbl.Text != notConnTxt {
				v.remoteSTTModelLbl.SetText(notConnTxt)
			}
		}
		if v.remoteTranslateModelLbl != nil {
			const notConnTxt = "Managed by server (not connected)"
			if v.remoteTranslateModelLbl.Text != notConnTxt {
				v.remoteTranslateModelLbl.SetText(notConnTxt)
			}
		}
		const connectingSig = "state:connecting"
		if v.remoteModelsSig != connectingSig {
			v.remoteModelsSig = connectingSig
			v.setRemoteModelsEmptyMessage("")
		}
		v.refreshRemoteDependentViews()
		return
	}

	conn, info, lastErr := v.session.RemoteClient().Status()
	if !conn {
		v.setRemoteSubsystemChecksEnabled(true, true, true)
		if v.remoteTTSModelsLbl != nil {
			const notConnTxt = "Managed by server (not connected)"
			if v.remoteTTSModelsLbl.Text != notConnTxt {
				v.remoteTTSModelsLbl.SetText(notConnTxt)
			}
		}
		if v.remoteSTTModelLbl != nil {
			const notConnTxt = "Managed by server (not connected)"
			if v.remoteSTTModelLbl.Text != notConnTxt {
				v.remoteSTTModelLbl.SetText(notConnTxt)
			}
		}
		if v.remoteTranslateModelLbl != nil {
			const notConnTxt = "Managed by server (not connected)"
			if v.remoteTranslateModelLbl.Text != notConnTxt {
				v.remoteTranslateModelLbl.SetText(notConnTxt)
			}
		}
		fbText := "local fallback disabled"
		dotRes := resStatusDotRed
		if rc.FallbackToLocal {
			fbText = "using installed local fallback when available"
			dotRes = resStatusDotAmber
		}
		if strings.Contains(strings.ToLower(lastErr), "unauthorized") {
			dotRes = resStatusDotRed
		}
		setStatusIndicator(v.remoteServerStatusDot, v.remoteServerStatusLbl, dotRes, fmt.Sprintf("Offline (%s) — %s", firstNonEmpty(lastErr, "unreachable"), fbText))
		if v.remoteApplyUpdatesBtn != nil && !v.remoteApplyUpdatesBtn.Hidden {
			v.remoteApplyUpdatesBtn.Hide()
		}
		const offlineSig = "state:offline"
		if v.remoteModelsSig != offlineSig {
			v.remoteModelsSig = offlineSig
			v.setRemoteModelsEmptyMessage("Waiting for remote worker to come online...")
		}
		v.refreshRemoteDependentViews()
		return
	}

	v.setRemoteSubsystemChecksEnabled(info.Capabilities.TTS, info.Capabilities.STT, info.Capabilities.Translate)

	gpuDesc := "CPU"
	if info.GPU != nil && info.GPU.Name != "" {
		if info.GPU.VRAMTotalMB > 0 {
			gpuDesc = fmt.Sprintf("%s (%d / %d MB VRAM)", info.GPU.Name, info.GPU.VRAMUsedMB, info.GPU.VRAMTotalMB)
		} else {
			gpuDesc = info.GPU.Name
		}
	}
	connDot := resStatusDotGreen
	switch info.State {
	case remote.StateLoading, remote.StateUpdating:
		connDot = resStatusDotAmber
	case remote.StateError:
		connDot = resStatusDotRed
	}
	setStatusIndicator(v.remoteServerStatusDot, v.remoteServerStatusLbl, connDot, fmt.Sprintf(
		"Connected • State: %s • Hardware: %s • Active Clients: %d",
		info.State, gpuDesc, info.ActiveClients,
	))
	if v.remoteTTSModelsLbl != nil {
		ttsTxt := "Text-to-Speech unavailable on worker"
		if info.Capabilities.TTS {
			fams := info.AllowedTTSModels
			if len(fams) == 0 {
				fams = info.LoadedFamilies
			}
			names := remoteTTSShortNames(fams)
			if len(names) > 0 {
				ttsTxt = strings.Join(names, ", ") + " (managed by server)"
			} else {
				ttsTxt = "Managed by server (ready)"
			}
		}
		if v.remoteTTSModelsLbl.Text != ttsTxt {
			v.remoteTTSModelsLbl.SetText(ttsTxt)
		}
	}
	if v.remoteSTTModelLbl != nil {
		sttTxt := "Speech recognition unavailable on worker"
		if info.Capabilities.STT {
			sttID := firstNonEmpty(strings.TrimSpace(info.STTModel), remote.DefaultSTTModel)
			sttTxt = stt.ModelLabelForID(sttID) + " (managed by server)"
		}
		if v.remoteSTTModelLbl.Text != sttTxt {
			v.remoteSTTModelLbl.SetText(sttTxt)
		}
	}
	if v.remoteTranslateModelLbl != nil {
		trTxt := "Managed by server (translation unavailable on worker)"
		if m := strings.TrimSpace(info.TranslateModel); m != "" {
			trTxt = m + " (managed by server)"
		}
		if v.remoteTranslateModelLbl.Text != trTxt {
			v.remoteTranslateModelLbl.SetText(trTxt)
		}
	}

	idleWindow := "1h"
	if info.UpdateIdleSeconds > 0 {
		idleWindow = (time.Duration(info.UpdateIdleSeconds) * time.Second).String()
	}
	blendSuffix := ""
	if info.MaxBlends > 0 {
		blendIdle := "24h"
		if info.BlendIdleSeconds > 0 {
			blendIdle = (time.Duration(info.BlendIdleSeconds) * time.Second).String()
		}
		blendSuffix = fmt.Sprintf(" • Custom blends: %d/%d (idle eviction: %s)", info.ActiveBlends, info.MaxBlends, blendIdle)
	}
	var idleTxt string
	if info.UpdatesPending {
		idleTxt = fmt.Sprintf("Updates pending — auto-applies after %s with 0 clients.%s", idleWindow, blendSuffix)
		if v.remoteApplyUpdatesBtn != nil && v.remoteApplyUpdatesBtn.Hidden {
			v.remoteApplyUpdatesBtn.Show()
		}
	} else {
		idleTxt = fmt.Sprintf("Up to date • Auto-update idle gate: %s with 0 clients.%s", idleWindow, blendSuffix)
		if v.remoteApplyUpdatesBtn != nil && !v.remoteApplyUpdatesBtn.Hidden {
			v.remoteApplyUpdatesBtn.Hide()
		}
	}
	if v.remoteIdleInfoLbl.Text != idleTxt {
		v.remoteIdleInfoLbl.SetText(idleTxt)
	}

	newSig := remoteModelsSignature(info.Models)
	if v.remoteModelsSig != newSig {
		v.remoteModelsSig = newSig

		keys := make([]string, 0, len(info.Models))
		for k := range info.Models {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		if len(keys) == 0 {
			v.setRemoteModelsEmptyMessage("No models reported yet — click Sync Models Now to install required models.")
		} else {
			if v.remoteModelsEmptyLbl != nil {
				v.remoteModelsEmptyLbl.Hide()
			}
			items := make([]KeyedItem[string, remote.ModelState], 0, len(keys))
			for _, k := range keys {
				items = append(items, KeyedItem[string, remote.ModelState]{Key: k, Data: info.Models[k]})
			}
			if v.remoteModelsKeyed != nil {
				v.remoteModelsKeyed.Reconcile(items)
			}
		}
	}
	v.refreshRemoteDependentViews()
}

type remoteModelRowWidgets struct {
	root      fyne.CanvasObject
	titleLbl  *widget.Label
	statusLbl *widget.Label
	bar       *widget.ProgressBar
}

func formatRemoteModelTitle(m remote.ModelState) string {
	return fmt.Sprintf("[%s] %s", strings.ToUpper(m.Kind), firstNonEmpty(m.DisplayName, m.ID))
}

func formatRemoteModelStatusText(m remote.ModelState) string {
	switch m.Status {
	case remote.ModelStatusReady:
		statusText := "Ready"
		if m.Provider != "" {
			statusText = "Ready (" + m.Provider + ")"
		}
		if m.UpdateAvailable {
			statusText += " • Update Available"
		}
		return statusText
	case remote.ModelStatusNotInstalled:
		return "Available on demand"
	case remote.ModelStatusDownloading:
		return fmt.Sprintf("Downloading (%d%%)", m.ProgressPct)
	case remote.ModelStatusUpdating:
		return fmt.Sprintf("Updating (%d%%)", m.ProgressPct)
	case remote.ModelStatusLoading:
		return "Loading into memory..."
	case remote.ModelStatusQueued:
		return "Queued for install..."
	case remote.ModelStatusError:
		return "Error: " + firstNonEmpty(m.Error, "failed")
	default:
		return m.Status
	}
}

func newRemoteModelRowWidgets(m remote.ModelState) *remoteModelRowWidgets {
	titleLbl := widget.NewLabelWithStyle(formatRemoteModelTitle(m), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	titleLbl.Truncation = fyne.TextTruncateEllipsis
	statusLbl := widget.NewLabel(formatRemoteModelStatusText(m))
	row := container.NewBorder(nil, nil, newOriginIcon(originRemote, 15), statusLbl, titleLbl)
	bar := widget.NewProgressBar()
	bar.Min = 0
	bar.Max = 100
	rw := &remoteModelRowWidgets{
		titleLbl:  titleLbl,
		statusLbl: statusLbl,
		bar:       bar,
		root:      container.NewVBox(row, bar),
	}
	rw.update(m)
	return rw
}

func (rw *remoteModelRowWidgets) update(m remote.ModelState) {
	title := formatRemoteModelTitle(m)
	if rw.titleLbl.Text != title {
		rw.titleLbl.SetText(title)
	}
	status := formatRemoteModelStatusText(m)
	if rw.statusLbl.Text != status {
		rw.statusLbl.SetText(status)
	}
	if m.Status == remote.ModelStatusDownloading || m.Status == remote.ModelStatusUpdating {
		rw.bar.SetValue(float64(m.ProgressPct))
		rw.bar.Show()
	} else {
		rw.bar.Hide()
	}
}

func (v *SettingsView) reloadRemoteTTSEngine(cfg *config.Config, onDoneUI func()) {
	if cfg == nil || v.session == nil || v.session.RemoteClient() == nil {
		return
	}
	cli := v.session.RemoteClient()
	remoteModels := v.session.ResolveRemoteTTSModels(cfg)
	if len(remoteModels) == 0 {
		v.reloadLocalTTSEngine(onDoneUI)
		return
	}
	tts.SetCustomVoiceBlends(cfg.TTS.CustomBlends)

	mySeq := v.reloadSeq.Add(1)
	oldEng := v.engine
	v.engine = nil

	v.session.SetEngine(nil)

	modelDir := v.modelDir
	computeMode := cfg.TTS.EffectiveKokoroComputeMode()
	needsFP32 := cfg.TTS.NeedsKokoroFP32()
	threads := max(cfg.TTS.NumThreads, 4)
	maxClause := cfg.TTS.MaxClauseWords
	if maxClause <= 0 {
		maxClause = tts.DefaultMaxClauseWords
	}
	idleMin := cfg.TTS.IdleUnloadMinutes
	fallbackToLocal := cfg.Remote.FallbackToLocal
	preset := cfg.TTS.Preset
	useGPU := cfg.TTS.UseGPU
	sess := v.session

	v.ensureTasks().RunLatest("reload_local_tts", func(taskCtx context.Context) UIEvent {
		if oldEng != nil {
			_ = oldEng.Close()
			tts.ReclaimOSMemory()
		}
		if v.closed.Load() || v.reloadSeq.Load() != mySeq || taskCtx.Err() != nil {
			return nil
		}
		remTTS, err := tts.NewRemoteEngine(cli, remoteModels)
		if err != nil {
			v.setStatus("Failed to initialize remote TTS engine: " + err.Error())
			return nil
		}

		failover, err := tts.NewFailoverEngine(tts.FailoverConfig{
			Remote:          remTTS,
			FallbackToLocal: fallbackToLocal,
			LocalReadyCheck: func() bool {
				return tts.IsAnyModelFamilyInstalled(modelDir)
			},
			LocalFactory: func() (tts.Engine, error) {
				var installed []string
				for _, fam := range remoteModels {
					if tts.IsModelFamilyInstalled(modelDir, fam, needsFP32) {
						installed = append(installed, fam)
					}
				}
				if len(installed) == 0 {
					for _, spec := range tts.AllModelFamilies {
						if spec.ID == tts.ModelKokoroIntl {
							continue
						}
						if tts.IsModelFamilyInstalled(modelDir, spec.ID, needsFP32) {
							installed = append(installed, spec.ID)
							break
						}
					}
				}
				return tts.NewMultiEngineWithComputeMode(modelDir, installed, threads, computeMode, maxClause, idleMin)
			},
		})
		if err != nil {
			_ = remTTS.Close()
			v.setStatus("Failed to initialize remote TTS failover: " + err.Error())
			return nil
		}

		if v.closed.Load() || v.reloadSeq.Load() != mySeq || taskCtx.Err() != nil {
			_ = failover.Close()
			return nil
		}
		ctx, cancel := context.WithTimeout(taskCtx, 15*time.Second)
		_, _ = sess.EnsureRemoteModels(ctx)
		cancel()

		if v.closed.Load() || v.reloadSeq.Load() != mySeq || taskCtx.Err() != nil {
			_ = failover.Close()
			return nil
		}
		var closeOnce sync.Once
		closeFailover := func() {
			closeOnce.Do(func() { _ = failover.Close() })
		}
		return uiPostEvent{
			fn: func() {
				if v.closed.Load() || v.reloadSeq.Load() != mySeq {
					closeFailover()
					return
				}
				v.engine = failover
				v.prevModels = append([]string(nil), remoteModels...)
				v.prevPreset = preset
				v.prevUseGPU = useGPU
				v.prevComputeMode = computeMode

				sess.SetEngine(failover)
				if onDoneUI != nil {
					onDoneUI()
				}
				if v.voiceBlender != nil {
					v.voiceBlender.RefreshFromConfig()
				}
				if v.onModelsChanged != nil {
					v.onModelsChanged()
				}
				v.setStatus("Remote TTS active: " + failover.Provider())
				v.refreshRemoteModeBanners()
			},
			onDrop: closeFailover,
		}
	})
}
