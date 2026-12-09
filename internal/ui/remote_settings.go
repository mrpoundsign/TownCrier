package ui

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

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

	v.remoteUIMu.Lock()
	if v.remoteModeBanners == nil {
		v.remoteModeBanners = make(map[string]*remoteModeBanner)
	}
	v.remoteModeBanners[subsystem] = &remoteModeBanner{
		root:  wrap,
		label: lbl,
	}
	v.refreshSingleRemoteModeBannerLocked(subsystem)
	v.remoteUIMu.Unlock()
	return wrap
}

func (v *SettingsView) refreshRemoteModeBanners() {
	v.remoteUIMu.Lock()
	defer v.remoteUIMu.Unlock()
	if v.remoteClosed.Load() {
		return
	}
	for sub := range v.remoteModeBanners {
		v.refreshSingleRemoteModeBannerLocked(sub)
	}
}

var remoteTTSModelCheckSpecs = []struct {
	ID    string
	Label string
}{
	{ID: tts.ModelKokoro, Label: "Kokoro-82M & Multi-Lang (GPU — recommended for LAN GPU)"},
	{ID: tts.ModelSupertonic, Label: "Supertonic INT8 (CPU — fast locally)"},
	{ID: tts.ModelKittenMini, Label: "KittenTTS Mini (CPU)"},
	{ID: tts.ModelKittenNano, Label: "KittenTTS Nano (CPU)"},
	{ID: tts.ModelPiper, Label: "Piper VITS (CPU)"},
}

func remoteTTSShortNames(families []string) []string {
	out := make([]string, 0, len(families))
	for _, fam := range families {
		if spec, ok := tts.ModelSpecByID(fam); ok && spec.ShortName != "" {
			out = append(out, spec.ShortName)
		} else {
			out = append(out, fam)
		}
	}
	return out
}

func (v *SettingsView) refreshSingleRemoteModeBannerLocked(subsystem string) {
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

	var remoteTTS []string
	var localTTS []string
	if subsystem == "tts" {
		required := tts.CollectRequiredTTSModels(cfg)
		remoteTTS = cfg.EffectiveRemoteTTSModels(required)
		localTTS = cfg.EffectiveLocalTTSModels(required)
		if len(remoteTTS) == 0 {
			const noModelMsg = "Running locally (no active TTS models selected for LAN offload)."
			if b.label.Text != noModelMsg {
				b.label.SetText(noModelMsg)
			}
			if b.root.Hidden {
				b.root.Show()
			}
			return
		}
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
	switch {
	case subsystem == "tts" && len(localTTS) > 0:
		remNames := strings.Join(remoteTTSShortNames(remoteTTS), ", ")
		locNames := strings.Join(remoteTTSShortNames(localTTS), ", ")
		bannerText = fmt.Sprintf("Hybrid Mode • %s | Remote: [%s] | Local: [%s]", statusMsg, remNames, locNames)
	case subsystem == "translate":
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
		if v.translationRemoteBadgeBg != nil && v.translationRemoteBadgeLbl != nil {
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

	var syncingRemoteChecks bool
	selectedTTS := cfg.Remote.EffectiveTTSModels()
	if len(selectedTTS) == 0 {
		selectedTTS = slices.Clone(config.DefaultRemoteTTSModels)
	}

	v.remoteTTSModelChecks = make(map[string]*widget.Check, len(remoteTTSModelCheckSpecs))
	modelCheckObjs := make([]fyne.CanvasObject, 0, len(remoteTTSModelCheckSpecs)+2)

	v.remoteOffloadTTSCheck = widget.NewCheck("Offload selected Text-to-Speech (TTS) models — syncs voice mappings & blends", func(checked bool) {
		if v.initializing || syncingRemoteChecks {
			return
		}
		if checked {
			hasAny := false
			for _, spec := range remoteTTSModelCheckSpecs {
				if chk := v.remoteTTSModelChecks[spec.ID]; chk != nil && chk.Checked {
					hasAny = true
					break
				}
			}
			if !hasAny {
				if kChk := v.remoteTTSModelChecks[tts.ModelKokoro]; kChk != nil {
					syncingRemoteChecks = true
					kChk.SetChecked(true)
					syncingRemoteChecks = false
				}
			}
		}
		v.refreshRemoteTTSCheckStates()
		v.applyRemoteConfig()
	})
	v.remoteOffloadTTSCheck.SetChecked(cfg.Remote.OffloadTTS)

	setRemoteTTSCheckSelection := func(ids []string) {
		syncingRemoteChecks = true
		for _, spec := range remoteTTSModelCheckSpecs {
			if chk := v.remoteTTSModelChecks[spec.ID]; chk != nil {
				chk.SetChecked(slices.Contains(ids, spec.ID))
			}
		}
		if v.remoteOffloadTTSCheck != nil {
			v.remoteOffloadTTSCheck.SetChecked(len(ids) > 0)
		}
		syncingRemoteChecks = false
		v.refreshRemoteTTSCheckStates()
		v.applyRemoteConfig()
	}

	v.remoteTTSPresetGPUOnlyBtn = widget.NewButton("GPU Only (Kokoro)", func() {
		setRemoteTTSCheckSelection(config.DefaultRemoteTTSModels)
	})
	v.remoteTTSPresetAllBtn = widget.NewButton("All TTS Models", func() {
		setRemoteTTSCheckSelection(config.AllRemoteTTSModels)
	})
	ttsModelsHeader := container.NewBorder(
		nil, nil, nil,
		container.NewHBox(v.remoteTTSPresetGPUOnlyBtn, v.remoteTTSPresetAllBtn),
		container.NewThemeOverride(widget.NewLabel("Models to run over LAN (unchecked models run locally on CPU):"), sharedMutedTextTheme),
	)
	modelCheckObjs = append(modelCheckObjs, ttsModelsHeader)

	for _, spec := range remoteTTSModelCheckSpecs {
		chk := widget.NewCheck(spec.Label, func(bool) {
			if v.initializing || syncingRemoteChecks {
				return
			}
			anyChecked := false
			for _, s := range remoteTTSModelCheckSpecs {
				if c := v.remoteTTSModelChecks[s.ID]; c != nil && c.Checked {
					anyChecked = true
					break
				}
			}
			if !anyChecked && v.remoteOffloadTTSCheck != nil && v.remoteOffloadTTSCheck.Checked {
				syncingRemoteChecks = true
				v.remoteOffloadTTSCheck.SetChecked(false)
				syncingRemoteChecks = false
			}
			v.refreshRemoteTTSCheckStates()
			v.applyRemoteConfig()
		})
		chk.SetChecked(slices.Contains(selectedTTS, spec.ID))
		v.remoteTTSModelChecks[spec.ID] = chk
		modelCheckObjs = append(modelCheckObjs, chk)
	}
	v.remoteTTSModelsBox = indentLeft(22, container.NewVBox(modelCheckObjs...))
	v.refreshRemoteTTSCheckStates()

	v.remoteOffloadSTTCheck = widget.NewCheck("Offload Speech Recognition (Whisper STT) — keeps Silero VAD local", func(bool) {
		if !v.initializing {
			v.applyRemoteConfig()
		}
	})
	v.remoteOffloadSTTCheck.SetChecked(cfg.Remote.OffloadSTT)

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

	offloadHint := widget.NewLabel("Clients automatically wait while the server downloads or loads requested models. Local fallback only activates if the server becomes unreachable (using already-installed local models).")
	offloadHint.Wrapping = fyne.TextWrapWord

	offloadCard := NewSectionCard(
		"Offload Subsystems & Offline Fallback",
		"Choose which pipelines run on the remote worker without changing your existing voices or mappings.",
		container.NewVBox(
			v.remoteOffloadTTSCheck,
			v.remoteTTSModelsBox,
			v.remoteOffloadSTTCheck,
			v.remoteOffloadTranslateCheck,
			remoteFieldRow("Remote Translate Model:", container.NewThemeOverride(v.remoteTranslateModelLbl, sharedMutedTextTheme)),
			v.remoteFallbackCheck,
			container.NewThemeOverride(offloadHint, sharedMutedTextTheme),
		),
	)

	v.remoteServerStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.remoteServerStatusLbl = widget.NewLabel("Not connected.")
	v.remoteServerStatusLbl.Wrapping = fyne.TextWrapWord
	v.remoteIdleInfoLbl = widget.NewLabel("Automatic model updates run only after 1 hour with 0 connected clients.")
	v.remoteIdleInfoLbl.Wrapping = fyne.TextWrapWord
	v.remoteModelsListBox = container.NewVBox()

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
			v.remoteModelsListBox,
		),
	)

	if v.session != nil && v.remoteStatusUnsub == nil {
		v.remoteStatusUnsub = v.session.AddOnRemoteStatus(func(connected bool, info remote.InfoResponse, lastErr string) {
			if v.remoteClosed.Load() {
				return
			}
			fyne.Do(func() {
				if v.remoteClosed.Load() {
					return
				}
				v.refreshRemoteStatusUI()
				v.refreshRemoteModeBanners()
			})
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

func (v *SettingsView) selectedRemoteTTSModels() []string {
	if len(v.remoteTTSModelChecks) == 0 {
		return nil
	}
	var out []string
	for _, spec := range remoteTTSModelCheckSpecs {
		if chk := v.remoteTTSModelChecks[spec.ID]; chk != nil && chk.Checked {
			out = append(out, spec.ID)
		}
	}
	return out
}

func (v *SettingsView) refreshRemoteTTSCheckStates() {
	if v.remoteOffloadTTSCheck == nil {
		return
	}
	enabled := v.remoteOffloadTTSCheck.Checked
	for _, chk := range v.remoteTTSModelChecks {
		if chk == nil {
			continue
		}
		if enabled {
			chk.Enable()
		} else {
			chk.Disable()
		}
	}
	if v.remoteTTSPresetGPUOnlyBtn != nil {
		if enabled {
			v.remoteTTSPresetGPUOnlyBtn.Enable()
		} else {
			v.remoteTTSPresetGPUOnlyBtn.Disable()
		}
	}
	if v.remoteTTSPresetAllBtn != nil {
		if enabled {
			v.remoteTTSPresetAllBtn.Enable()
		} else {
			v.remoteTTSPresetAllBtn.Disable()
		}
	}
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
	selectedTTS := cfg.Remote.EffectiveTTSModels()
	for _, spec := range remoteTTSModelCheckSpecs {
		if chk := v.remoteTTSModelChecks[spec.ID]; chk != nil {
			chk.SetChecked(slices.Contains(selectedTTS, spec.ID))
		}
	}
	v.refreshRemoteTTSCheckStates()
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
	prevRemoteModels := prevCfg.EffectiveRemoteTTSModels(tts.CollectRequiredTTSModels(prevCfg))

	enabled := v.remoteEnableCheck.Checked
	endpoint := strings.TrimSpace(v.remoteEndpointEntry.Text)
	token := strings.TrimSpace(v.remoteTokenEntry.Text)
	offloadTTS := v.remoteOffloadTTSCheck.Checked
	selectedRemoteModels := v.selectedRemoteTTSModels()
	if offloadTTS && len(selectedRemoteModels) == 0 {
		selectedRemoteModels = slices.Clone(config.DefaultRemoteTTSModels)
	}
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
		c.Remote.TTSModels = selectedRemoteModels
		c.Remote.OffloadSTT = offloadSTT
		c.Remote.OffloadTranslate = offloadTranslate
		c.Remote.FallbackToLocal = fallback
	})

	newCfg := v.currentConfig()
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
			}
			v.remoteLastToken = ""
		case curCli == nil || curCli.Endpoint() != wantEndpoint || v.remoteLastToken != token:
			newCli, err := remote.NewClient(wantEndpoint, token)
			if err != nil {
				v.setStatus("Invalid remote endpoint URL: " + err.Error())
			} else {
				v.remoteLastToken = token
				v.session.SetRemoteClient(newCli)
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
	newRemoteModels := newCfg.EffectiveRemoteTTSModels(tts.CollectRequiredTTSModels(newCfg))
	if newRemoteTTS != prevRemoteTTS || !slices.Equal(prevRemoteModels, newRemoteModels) || len(newRemoteModels) > 0 {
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

	v.remoteEndpointEntry.SetText(b.URL)
	v.remoteEnableCheck.SetChecked(true)
	v.applyRemoteConfig()

	if tokenCleared {
		v.setStatus(fmt.Sprintf("Selected worker %q (%s) — cleared previous auth token for safety", b.Name, b.URL))
		return
	}
	v.setStatus(fmt.Sprintf("Selected discovered worker %q (%s)", b.Name, b.URL))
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

	currentEndpoint := firstNonEmpty(v.remoteEndpointEntry.Text, v.readConfig().Remote.EndpointURL)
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
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		beacons, err := remote.DiscoverServers(ctx, remote.DefaultDiscoveryPort, 1800*time.Millisecond)
		fyne.Do(func() {
			if err != nil {
				v.setStatus("LAN discovery error: " + err.Error())
				return
			}
			v.presentDiscoveredWorkers(beacons)
		})
	}()
}

func (v *SettingsView) testRemoteConnection() {
	endpoint := strings.TrimSpace(v.remoteEndpointEntry.Text)
	token := strings.TrimSpace(v.remoteTokenEntry.Text)
	if endpoint == "" {
		v.setStatus("Enter a remote server URL first.")
		return
	}
	v.setStatus("Probing remote worker " + endpoint + "...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		info, rtt, err := remote.TestConnection(ctx, endpoint, token)
		fyne.Do(func() {
			if err != nil {
				v.setStatus("Warning: Remote connection failed: " + err.Error())
				setStatusIndicator(v.remoteServerStatusDot, v.remoteServerStatusLbl, resStatusDotRed, "Offline / Error: "+err.Error())
				return
			}
			v.setStatus(fmt.Sprintf("Connected to %s (%s, %s)", endpoint, info.State, rtt.Round(time.Millisecond)))
			if v.session != nil {
				if cli := v.session.RemoteClient(); cli != nil {
					cli.UpdateInfoFromResponse(*info)
					go func() {
						eCtx, eCancel := context.WithTimeout(context.Background(), 10*time.Second)
						defer eCancel()
						_, _ = v.session.EnsureRemoteModels(eCtx)
					}()
				}
			}
			v.refreshRemoteStatusUI()
		})
	}()
}

func (v *SettingsView) triggerRemoteEnsureModels() {
	if v.session == nil || v.session.RemoteClient() == nil {
		v.setStatus("Enable and configure a remote server URL first.")
		return
	}
	v.setStatus("Syncing required models & custom blends to remote worker...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := v.session.EnsureRemoteModels(ctx)
		fyne.Do(func() {
			if err != nil {
				v.setStatus("Model sync failed: " + err.Error())
			} else {
				v.setStatus("Requested models synced to remote worker.")
			}
			v.refreshRemoteStatusUI()
		})
	}()
}

func (v *SettingsView) triggerRemoteCheckUpdates() {
	if v.session == nil || v.session.RemoteClient() == nil {
		v.setStatus("Enable and configure a remote server URL first.")
		return
	}
	v.setStatus("Checking remote worker for upstream model updates...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		info, err := v.session.RemoteClient().CheckUpdates(ctx)
		fyne.Do(func() {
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
		})
	}()
}

func (v *SettingsView) triggerRemoteApplyUpdates() {
	if v.session == nil || v.session.RemoteClient() == nil {
		return
	}
	v.setStatus("Applying model updates on remote worker...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_, err := v.session.RemoteClient().ApplyUpdates(ctx)
		fyne.Do(func() {
			if err != nil {
				v.setStatus("Remote update failed: " + err.Error())
			} else {
				v.setStatus("Remote worker models updated and reloaded.")
			}
			v.refreshRemoteStatusUI()
		})
	}()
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

func (v *SettingsView) refreshRemoteStatusUI() {
	v.remoteUIMu.Lock()
	defer v.remoteUIMu.Unlock()
	if v.remoteClosed.Load() || v.remoteServerStatusLbl == nil || v.remoteModelsListBox == nil {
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
			v.remoteModelsListBox.Objects = []fyne.CanvasObject{
				container.NewThemeOverride(widget.NewLabel("Enable Remote Processing above to inspect remote models."), sharedMutedTextTheme),
			}
			v.remoteModelsListBox.Refresh()
		}
		return
	}

	if v.session == nil || v.session.RemoteClient() == nil {
		setStatusIndicator(v.remoteServerStatusDot, v.remoteServerStatusLbl, resStatusDotAmber, "Connecting to "+rc.EndpointURL+"...")
		if v.remoteTranslateModelLbl != nil {
			const notConnTxt = "Managed by server (not connected)"
			if v.remoteTranslateModelLbl.Text != notConnTxt {
				v.remoteTranslateModelLbl.SetText(notConnTxt)
			}
		}
		const connectingSig = "state:connecting"
		if v.remoteModelsSig != connectingSig {
			v.remoteModelsSig = connectingSig
			v.remoteModelsListBox.Objects = nil
			v.remoteModelsListBox.Refresh()
		}
		return
	}

	conn, info, lastErr := v.session.RemoteClient().Status()
	if !conn {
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
			v.remoteModelsListBox.Objects = []fyne.CanvasObject{
				container.NewThemeOverride(widget.NewLabel("Waiting for remote worker to come online..."), sharedMutedTextTheme),
			}
			v.remoteModelsListBox.Refresh()
		}
		return
	}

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
	if v.remoteModelsSig == newSig {
		return
	}
	v.remoteModelsSig = newSig

	keys := make([]string, 0, len(info.Models))
	for k := range info.Models {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	v.remoteModelsListBox.Objects = nil
	if len(keys) == 0 {
		v.remoteModelsListBox.Add(container.NewThemeOverride(
			widget.NewLabel("No models reported yet — click Sync Models Now to install required models."),
			sharedMutedTextTheme,
		))
	} else {
		for _, k := range keys {
			m := info.Models[k]
			v.remoteModelsListBox.Add(renderRemoteModelRow(m))
		}
	}
	v.remoteModelsListBox.Refresh()
}

func renderRemoteModelRow(m remote.ModelState) fyne.CanvasObject {
	name := firstNonEmpty(m.DisplayName, m.ID)
	kindTag := strings.ToUpper(m.Kind)
	titleLbl := widget.NewLabelWithStyle(fmt.Sprintf("[%s] %s", kindTag, name), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	statusText := m.Status
	switch m.Status {
	case remote.ModelStatusReady:
		if m.Provider != "" {
			statusText = "Ready (" + m.Provider + ")"
		} else {
			statusText = "Ready"
		}
		if m.UpdateAvailable {
			statusText += " • Update Available"
		}
	case remote.ModelStatusDownloading:
		statusText = fmt.Sprintf("Downloading (%d%%)", m.ProgressPct)
	case remote.ModelStatusUpdating:
		statusText = fmt.Sprintf("Updating (%d%%)", m.ProgressPct)
	case remote.ModelStatusLoading:
		statusText = "Loading into memory..."
	case remote.ModelStatusQueued:
		statusText = "Queued for install..."
	case remote.ModelStatusError:
		statusText = "Error: " + firstNonEmpty(m.Error, "failed")
	}
	statusLbl := widget.NewLabel(statusText)
	row := container.NewBorder(nil, nil, nil, statusLbl, titleLbl)

	if m.Status == remote.ModelStatusDownloading || m.Status == remote.ModelStatusUpdating {
		bar := widget.NewProgressBar()
		bar.Min = 0
		bar.Max = 100
		bar.SetValue(float64(m.ProgressPct))
		return container.NewVBox(row, bar)
	}
	return row
}

func (v *SettingsView) reloadRemoteTTSEngine(cfg *config.Config, onDoneUI func()) {
	if cfg == nil || v.session == nil || v.session.RemoteClient() == nil {
		return
	}
	cli := v.session.RemoteClient()
	allRequired := tts.CollectRequiredTTSModels(cfg)
	remoteModels := cfg.EffectiveRemoteTTSModels(allRequired)
	localModels := cfg.EffectiveLocalTTSModels(allRequired)
	if len(remoteModels) == 0 {
		v.reloadTTSEngine(onDoneUI)
		return
	}
	tts.SetCustomVoiceBlends(cfg.TTS.CustomBlends)

	v.mu.Lock()
	v.reloadSeq++
	mySeq := v.reloadSeq
	oldEng := v.engine
	v.engine = nil
	v.mu.Unlock()

	v.session.SetEngine(nil)
	if oldEng != nil {
		_ = oldEng.Close()
		tts.ReclaimOSMemory()
	}

	modelDir := v.modelDir
	computeMode := cfg.TTS.EffectiveKokoroComputeMode()
	needsFP32 := cfg.TTS.NeedsKokoroFP32()
	threads := max(cfg.TTS.NumThreads, 4)
	maxClause := cfg.TTS.MaxClauseWords
	if maxClause <= 0 {
		maxClause = tts.DefaultMaxClauseWords
	}
	idleMin := cfg.TTS.IdleUnloadMinutes

	v.remoteReloadWG.Go(func() {
		if v.remoteClosed.Load() {
			return
		}
		var primaryLocal tts.Engine
		if len(localModels) > 0 && (!testing.Testing() || tts.IsAnyModelFamilyInstalled(modelDir)) {
			missingLocal := v.missingModelFamilies(localModels, needsFP32)
			for _, fam := range missingLocal {
				spec, _ := tts.ModelSpecByID(fam)
				v.setStatus(fmt.Sprintf("Downloading local CPU model %s...", spec.ShortName))
				var dlErr error
				if fam == tts.ModelKokoro || fam == tts.ModelKokoroIntl {
					dlErr = tts.DownloadKokoroModelForMode(modelDir, needsFP32, nil)
				} else {
					dlErr = tts.DownloadModelFamily(modelDir, fam, needsFP32, nil)
				}
				if dlErr != nil {
					v.setStatus(fmt.Sprintf("Warning: Failed to download local model %s: %v", spec.ShortName, dlErr))
					return
				}
			}
			localEng, lErr := tts.NewMultiEngineWithComputeMode(modelDir, localModels, threads, computeMode, maxClause, idleMin)
			if lErr != nil {
				v.setStatus("Failed to initialize local CPU TTS engine: " + lErr.Error())
				return
			}
			primaryLocal = localEng
		}

		remTTS, err := tts.NewRemoteEngine(cli, remoteModels)
		if err != nil {
			if primaryLocal != nil {
				_ = primaryLocal.Close()
			}
			v.setStatus("Failed to initialize remote TTS engine: " + err.Error())
			return
		}

		failover, err := tts.NewFailoverEngine(tts.FailoverConfig{
			Remote:          remTTS,
			RemoteFamilies:  remoteModels,
			PrimaryLocal:    primaryLocal,
			FallbackToLocal: cfg.Remote.FallbackToLocal,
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
			if primaryLocal != nil {
				_ = primaryLocal.Close()
			}
			v.setStatus("Failed to initialize remote TTS failover: " + err.Error())
			return
		}

		if v.remoteClosed.Load() {
			_ = failover.Close()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, _ = v.session.EnsureRemoteModels(ctx)
		cancel()

		if v.remoteClosed.Load() {
			_ = failover.Close()
			return
		}
		fyne.Do(func() {
			if v.remoteClosed.Load() {
				_ = failover.Close()
				return
			}
			v.mu.Lock()
			if v.reloadSeq != mySeq {
				v.mu.Unlock()
				_ = failover.Close()
				return
			}
			v.engine = failover
			v.prevModels = append([]string(nil), allRequired...)
			v.prevPreset = cfg.TTS.Preset
			v.prevUseGPU = cfg.TTS.UseGPU
			v.prevComputeMode = computeMode
			v.mu.Unlock()

			v.session.SetEngine(failover)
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
		})
	})
}
