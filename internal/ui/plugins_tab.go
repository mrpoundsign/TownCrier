package ui

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

type pluginsTabRefreshEvent struct {
	target *PluginsTabView
}

func (pluginsTabRefreshEvent) uiEvent()          {}
func (pluginsTabRefreshEvent) CoalesceKey() string { return "plugins_tab.refresh" }

// PluginsTabView renders the Settings -> Plugins management view.
type PluginsTabView struct {
	window    fyne.Window
	session   *app.Session
	onStatus  func(string)
	onOpenTab func(string)

	bus      *UIBus
	ownBus   bool
	unsubBus func()
	closed   atomic.Bool

	enabledCheck  *widget.Check
	reloadBtn     *widget.Button
	openDirBtn    *widget.Button
	addPathBtn    *widget.Button
	summaryBadge  *fyne.Container
	runtimeCard   *SectionCard
	runtimeBody   fyne.CanvasObject
	runtimeToggle *widget.Button
	runtimeOpen   bool
	runtimeInit   bool
	extraBox      *fyne.Container
	cardsBox      *fyne.Container
	unsub         func()
	initializing  bool
	busyOps       atomic.Int32
	globalBusyOps atomic.Int32
	busyPlugins   map[string]int // guarded by opMu so dropped UIBus completions can release safely
	opMu          sync.Mutex
	opQueue       []pluginOpTask
	opRunning     bool
	curatedIcons    *curatedIconCache
	onCuratedLoaded func()
}

type pluginOpTask struct {
	pluginUUID string
	busyMsg    string
	doneMsg    string
	errPrefix  string
	bus        *UIBus
	fn         func() error
}

// NewPluginsTabView constructs the Plugins management tab view.
func NewPluginsTabView(win fyne.Window, sess *app.Session, onStatus func(string)) *PluginsTabView {
	return &PluginsTabView{
		window:   win,
		session:  sess,
		onStatus: onStatus,
	}
}

// SetOnOpenTab registers a callback invoked when the user clicks "Open <View>" on a running plugin card.
func (v *PluginsTabView) SetOnOpenTab(fn func(string)) {
	v.onOpenTab = fn
}

// SetBus attaches a shared UIBus to PluginsTabView.
func (v *PluginsTabView) SetBus(bus *UIBus) {
	if v == nil || bus == nil || v.bus == bus {
		return
	}
	if v.ownBus && v.bus != nil {
		v.bus.Close()
		v.ownBus = false
	}
	v.bus = bus
}

func (v *PluginsTabView) ensureBus() *UIBus {
	if v.bus == nil {
		v.bus = NewUIBus()
		v.ownBus = true
	}
	return v.bus
}

// Build constructs the Fyne canvas hierarchy for Settings -> Plugins.
func (v *PluginsTabView) Build() fyne.CanvasObject {
	cfg := v.currentConfig()

	v.enabledCheck = widget.NewCheck("Enable Plugins (WASM & Native Subprocess)", func(checked bool) {
		if v.initializing || v.session == nil {
			return
		}
		if err := v.session.UpdateConfig(func(c *config.Config) {
			c.Plugins.Enabled = checked
		}); err != nil {
			v.reportStatus("Failed saving plugin toggle: " + err.Error())
			return
		}
		if mgr := v.session.PluginManager(); mgr != nil {
			doneMsg := "Plugins disabled"
			if checked {
				doneMsg = "Plugins enabled"
			}
			v.runPluginOp("", "Reloading plugins...", doneMsg, "Plugin reload failed: ", mgr.Reload)
			return
		}
		v.Refresh()
	})
	v.initializing = true
	v.enabledCheck.SetChecked(cfg.Plugins.Enabled)
	v.initializing = false

	v.reloadBtn = widget.NewButtonWithIcon("Reload All", theme.ViewRefreshIcon(), func() {
		if v.session == nil || v.session.PluginManager() == nil {
			return
		}
		mgr := v.session.PluginManager()
		v.runPluginOp("", "Reloading plugins...", "Plugins reloaded", "Reload plugins failed: ", mgr.Reload)
	})

	v.openDirBtn = widget.NewButtonWithIcon("Open Plugins Folder", theme.FolderOpenIcon(), func() {
		if v.session == nil || v.session.PluginManager() == nil {
			return
		}
		base := strings.TrimSpace(v.session.PluginManager().BaseDir())
		if base == "" {
			v.reportStatus("Plugins folder unavailable for in-memory config")
			return
		}
		_ = os.MkdirAll(filepath.Join(base, "wasm"), 0o755)
		_ = os.MkdirAll(filepath.Join(base, "native"), 0o755)
		_ = openLocalPath(base)
		v.reportStatus("Plugins folder: " + base)
	})

	v.addPathBtn = widget.NewButtonWithIcon("Add Folder...", theme.ContentAddIcon(), func() {
		if v.window == nil {
			return
		}
		dialog.ShowFolderOpen(func(uri fyne.ListableURI, err error) {
			if err != nil || uri == nil || v.session == nil {
				return
			}
			p := filepath.Clean(uri.Path())
			if err := v.session.UpdateConfig(func(c *config.Config) {
				if !slices.Contains(c.Plugins.ExtraPaths, p) {
					c.Plugins.ExtraPaths = append(c.Plugins.ExtraPaths, p)
				}
			}); err != nil {
				v.reportStatus("Failed adding plugin path: " + err.Error())
				return
			}
			if mgr := v.session.PluginManager(); mgr != nil {
				v.runPluginOp("", "Reloading plugins...", "Plugins reloaded", "Reload plugins failed: ", mgr.Reload)
				return
			}
			v.Refresh()
		}, v.window)
	})

	v.extraBox = container.NewVBox()
	v.cardsBox = container.NewVBox()
	v.summaryBadge = container.NewHBox()

	toolbar := container.NewVBox(
		container.NewBorder(nil, nil, nil, v.summaryBadge, v.enabledCheck),
		container.NewHBox(widget.NewButton("Browse Plugins", v.browseCurated), v.openDirBtn, v.addPathBtn, v.reloadBtn, layout.NewSpacer()),
	)
	header := container.NewVBox(
		NewSectionCard("Plugin System", "Host sandboxed WebAssembly (.wasm) and trusted Native Subprocess plugins via Protobuf v1.0.0.", container.NewVBox(toolbar, v.extraBox)),
	)

	bus := v.ensureBus()
	if v.unsubBus != nil {
		v.unsubBus()
		v.unsubBus = nil
	}
	v.unsubBus = Subscribe(bus, func(ev pluginsTabRefreshEvent) {
		if ev.target != v || v.closed.Load() {
			return
		}
		if v.busyOps.Load() <= 0 && v.reloadBtn != nil {
			v.reloadBtn.Enable()
		}
		v.Refresh()
	})
	if v.session != nil && v.session.PluginManager() != nil {
		if v.unsub != nil {
			v.unsub()
			v.unsub = nil
		}
		v.unsub = v.session.PluginManager().SubscribeStatusChange(func() {
			if v.closed.Load() {
				return
			}
			bus.Emit(pluginsTabRefreshEvent{target: v})
		})
	}

	v.runtimeBody = NewSubgroupBox(container.NewVBox(
		NewRowCard(container.NewBorder(nil, nil, NewBadgePill("WebAssembly (.wasm)", badgeSky), nil,
			container.NewThemeOverride(func() *widget.Label {
				l := widget.NewLabel("Runs inside an isolated wazero sandbox with explicit host capability grants (plugins/wasm/).")
				l.Wrapping = fyne.TextWrapWord
				return l
			}(), sharedSubtleTextTheme),
		)),
		NewRowCard(container.NewBorder(nil, nil, NewBadgePill("Native Subprocess", badgeAmber), nil,
			container.NewThemeOverride(func() *widget.Label {
				l := widget.NewLabel("Requires manual fingerprint approval or a verified curated installation before auto-launch (plugins/native/).")
				l.Wrapping = fyne.TextWrapWord
				return l
			}(), sharedSubtleTextTheme),
		)),
	))
	v.runtimeToggle = widget.NewButtonWithIcon("Show Security Details", theme.MenuExpandIcon(), func() {
		v.setRuntimeOpen(!v.runtimeOpen)
	})
	v.runtimeToggle.Importance = widget.LowImportance

	v.Refresh()
	v.runtimeCard = NewSectionCard(
		"Plugin Runtime & Security Model",
		"Dual-backend Protobuf plugin architecture (protocol v1.0.0)",
		v.runtimeBody,
	)
	v.runtimeCard.SetHeaderRight(v.runtimeToggle)
	return newPanelVScroll(container.NewVBox(header, v.cardsBox, v.runtimeCard))
}

func (v *PluginsTabView) setRuntimeOpen(open bool) {
	v.runtimeOpen = open
	if v.runtimeBody != nil {
		if open {
			v.runtimeBody.Show()
		} else {
			v.runtimeBody.Hide()
		}
	}
	if v.runtimeToggle != nil {
		if open {
			v.runtimeToggle.SetText("Hide Details")
			v.runtimeToggle.SetIcon(theme.MenuDropUpIcon())
		} else {
			v.runtimeToggle.SetText("How Security Works")
			v.runtimeToggle.SetIcon(theme.MenuExpandIcon())
		}
	}
	if v.runtimeCard != nil {
		v.runtimeCard.Refresh()
	}
}

// Close unsubscribes any plugin status listener and cancels in-flight tasks.
func (v *PluginsTabView) Close() {
	if v == nil {
		return
	}
	v.closed.Store(true)
	if v.unsub != nil {
		v.unsub()
		v.unsub = nil
	}
	if v.unsubBus != nil {
		v.unsubBus()
		v.unsubBus = nil
	}
	if v.ownBus && v.bus != nil {
		v.bus.Close()
		v.ownBus = false
	}
}

func (v *PluginsTabView) isPluginBusy(pluginUUID string) bool {
	if v.globalBusyOps.Load() > 0 {
		return true
	}
	if pluginUUID == "" {
		return false
	}
	v.opMu.Lock()
	busy := v.busyPlugins[pluginUUID] > 0
	v.opMu.Unlock()
	return busy
}

func (v *PluginsTabView) releasePluginOp(pluginUUID string) int32 {
	remaining := v.busyOps.Add(-1)
	if pluginUUID == "" {
		v.globalBusyOps.Add(-1)
		return remaining
	}
	v.opMu.Lock()
	if v.busyPlugins != nil {
		v.busyPlugins[pluginUUID]--
		if v.busyPlugins[pluginUUID] <= 0 {
			delete(v.busyPlugins, pluginUUID)
		}
	}
	v.opMu.Unlock()
	return remaining
}

func (v *PluginsTabView) runPluginOp(pluginUUID, busyMsg, doneMsg, errPrefix string, fn func() error) {
	if v.closed.Load() {
		return
	}
	v.busyOps.Add(1)
	if pluginUUID == "" {
		v.globalBusyOps.Add(1)
	} else {
		v.opMu.Lock()
		if v.busyPlugins == nil {
			v.busyPlugins = make(map[string]int)
		}
		v.busyPlugins[pluginUUID]++
		v.opMu.Unlock()
	}
	if v.reloadBtn != nil {
		v.reloadBtn.Disable()
	}
	v.Refresh()
	if busyMsg != "" {
		v.reportStatus(busyMsg)
	}

	task := pluginOpTask{
		pluginUUID: pluginUUID,
		busyMsg:    busyMsg,
		doneMsg:    doneMsg,
		errPrefix:  errPrefix,
		bus:        v.ensureBus(),
		fn:         fn,
	}
	v.opMu.Lock()
	v.opQueue = append(v.opQueue, task)
	startWorker := !v.opRunning
	if startWorker {
		v.opRunning = true
	}
	v.opMu.Unlock()

	if startWorker {
		go v.drainPluginOps()
	}
}

func (v *PluginsTabView) drainPluginOps() {
	for {
		v.opMu.Lock()
		if len(v.opQueue) == 0 {
			v.opRunning = false
			v.opMu.Unlock()
			return
		}
		task := v.opQueue[0]
		v.opQueue[0] = pluginOpTask{}
		v.opQueue = v.opQueue[1:]
		v.opMu.Unlock()

		var opErr error
		func() {
			defer func() {
				if r := recover(); r != nil {
					opErr = fmt.Errorf("recovered panic: %v", r)
					log.Printf("[PluginsTab] %v\n%s", opErr, debug.Stack())
				}
			}()
			if task.fn != nil {
				opErr = task.fn()
			}
		}()

		var releaseOnce sync.Once
		release := func() int32 {
			var rem int32
			releaseOnce.Do(func() {
				rem = v.releasePluginOp(task.pluginUUID)
			})
			return rem
		}

		task.bus.PostOrDrop(func() {
			remaining := release()
			if v.closed.Load() {
				return
			}
			if remaining <= 0 && v.reloadBtn != nil {
				v.reloadBtn.Enable()
			}
			v.Refresh()
			switch {
			case opErr != nil:
				v.reportStatus(task.errPrefix + opErr.Error())
			case task.doneMsg != "":
				v.reportStatus(task.doneMsg)
			case task.busyMsg != "":
				v.reportStatus("")
			}
		}, func() {
			release()
			if !v.closed.Load() {
				// Coalescing refresh is never dropped by maxPending, so even if the
				// discrete post was evicted on a live bus, the UI still re-enables actions.
				task.bus.Emit(pluginsTabRefreshEvent{target: v})
			}
		})
	}
}

func pluginStartupError(mgr *pluginhost.Manager, uuid string) error {
	if mgr == nil || strings.TrimSpace(uuid) == "" {
		return nil
	}
	for _, st := range mgr.Plugins() {
		if st.UUID == uuid {
			if st.State == pluginhost.StatusError {
				if msg := strings.TrimSpace(st.Error); msg != "" {
					return errors.New(msg)
				}
				return errors.New("plugin failed to start")
			}
			return nil
		}
	}
	return nil
}

// Refresh reloads plugin cards and extra paths from Session/PluginManager.
func (v *PluginsTabView) Refresh() {
	if v.cardsBox == nil || v.closed.Load() {
		return
	}
	cfg := v.currentConfig()
	v.initializing = true
	if v.enabledCheck != nil {
		v.enabledCheck.SetChecked(cfg.Plugins.Enabled)
	}
	v.initializing = false

	v.refreshExtraPaths(cfg)

	var mgr *pluginhost.Manager
	if v.session != nil {
		mgr = v.session.PluginManager()
	}
	if mgr == nil {
		v.cardsBox.Objects = []fyne.CanvasObject{widget.NewLabel("Plugin manager unavailable.")}
		v.cardsBox.Refresh()
		return
	}

	plugins := mgr.Plugins()
	if v.summaryBadge != nil {
		runningCount := 0
		pendingCount := 0
		for _, pl := range plugins {
			switch pl.State {
			case pluginhost.StatusRunning:
				runningCount++
			case pluginhost.StatusAwaitingTrust:
				pendingCount++
			}
		}
		var summaryPills []fyne.CanvasObject
		if len(plugins) == 0 {
			summaryPills = append(summaryPills, NewBadgePill("0 Plugins", badgeSlate))
		} else {
			summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d Active", runningCount), badgeEmerald))
			if pendingCount > 0 {
				summaryPills = append(summaryPills, NewBadgePill(fmt.Sprintf("%d Pending Approval", pendingCount), badgeAmber))
			}
		}
		v.summaryBadge.Objects = summaryPills
		v.summaryBadge.Refresh()
	}
	if !v.runtimeInit {
		v.runtimeInit = true
		v.setRuntimeOpen(len(plugins) == 0)
	}

	if len(plugins) == 0 {
		dirMsg := "Place .wasm modules in plugins/wasm/ or native plugin.json bundles in plugins/native/."
		if base := mgr.BaseDir(); base != "" {
			dirMsg = fmt.Sprintf("No plugins discovered yet.\n\nWASM folder: %s\nNative folder: %s", filepath.Join(base, "wasm"), filepath.Join(base, "native"))
		}
		empty := widget.NewLabel(dirMsg)
		empty.Wrapping = fyne.TextWrapWord
		v.cardsBox.Objects = []fyne.CanvasObject{NewSectionCard("Installed Plugins", "", empty)}
		v.cardsBox.Refresh()
		return
	}

	cards := make([]fyne.CanvasObject, 0, len(plugins))
	for _, p := range plugins {
		cards = append(cards, v.buildPluginCard(mgr, p))
	}
	v.cardsBox.Objects = cards
	v.cardsBox.Refresh()
}

func (v *PluginsTabView) refreshExtraPaths(cfg *config.Config) {
	if v.extraBox == nil {
		return
	}
	if cfg == nil || len(cfg.Plugins.ExtraPaths) == 0 {
		v.extraBox.Objects = nil
		v.extraBox.Refresh()
		return
	}
	rows := make([]fyne.CanvasObject, 0, len(cfg.Plugins.ExtraPaths))
	for _, p := range cfg.Plugins.ExtraPaths {
		pathCopy := p
		lbl := widget.NewLabel("Extra Path: " + pathCopy)
		lbl.Truncation = fyne.TextTruncateEllipsis
		rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
			if v.session == nil {
				return
			}
			_ = v.session.UpdateConfig(func(c *config.Config) {
				filtered := make([]string, 0, len(c.Plugins.ExtraPaths))
				for _, ep := range c.Plugins.ExtraPaths {
					if ep != pathCopy {
						filtered = append(filtered, ep)
					}
				}
				c.Plugins.ExtraPaths = filtered
			})
			if mgr := v.session.PluginManager(); mgr != nil {
				v.runPluginOp("", "Reloading plugins...", "Plugins reloaded", "Reload plugins failed: ", mgr.Reload)
				return
			}
			v.Refresh()
		})
		rows = append(rows, container.NewBorder(nil, nil, nil, rmBtn, lbl))
	}
	v.extraBox.Objects = rows
	v.extraBox.Refresh()
}

func formatPluginStateLabel(st pluginhost.RunState) string {
	switch st {
	case pluginhost.StatusAwaitingTrust:
		return "Awaiting Approval"
	case pluginhost.StatusRunning:
		return "Running"
	case pluginhost.StatusDisabled:
		return "Disabled"
	case pluginhost.StatusError:
		return "Error"
	case pluginhost.StatusStopped:
		return "Stopped"
	default:
		return string(st)
	}
}

func formatPluginDisplayPath(mgr *pluginhost.Manager, p string) string {
	if p == "" {
		return ""
	}
	if mgr != nil {
		if base := strings.TrimSpace(mgr.BaseDir()); base != "" {
			if rel, err := filepath.Rel(base, p); err == nil && !strings.HasPrefix(rel, "..") {
				return filepath.ToSlash(filepath.Join("plugins", rel))
			}
		}
	}
	return p
}

func (v *PluginsTabView) buildPluginCard(mgr *pluginhost.Manager, p pluginhost.PluginStatus) fyne.CanvasObject {
	runtimeBadge := "WASM • Sandboxed"
	if p.Runtime == pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE {
		runtimeBadge = "Native • Unsandboxed"
	}

	title := p.Name
	if p.Version != "" {
		title += " v" + p.Version
	}
	stateLabel := formatPluginStateLabel(p.State)
	var subParts []string
	if p.APIVersion != "" && p.APIVersion != "unspecified" {
		subParts = append(subParts, "API "+p.APIVersion)
	}
	if p.Author != "" {
		subParts = append(subParts, "by "+p.Author)
	}

	runtimeTone := badgeSky
	if p.Runtime == pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE {
		runtimeTone = badgeSlate
	}
	stateTone := badgeSlate
	switch p.State {
	case pluginhost.StatusRunning:
		stateTone = badgeEmerald
	case pluginhost.StatusAwaitingTrust:
		stateTone = badgeAmber
	case pluginhost.StatusError:
		stateTone = badgeRose
	}
	badgesRow := container.NewHBox(
		NewBadgePill(runtimeBadge, runtimeTone),
		NewBadgePill(stateLabel, stateTone),
	)

	var body []fyne.CanvasObject
	if p.Description != "" {
		desc := widget.NewLabel(p.Description)
		desc.Wrapping = fyne.TextWrapWord
		body = append(body, desc)
	}

	if p.State == pluginhost.StatusAwaitingTrust && p.Runtime == pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE {
		body = append(body, NewCalloutBanner(
			"Security Notice: Native plugins run unsandboxed with your user permissions. Verify publisher and fingerprint before approving.",
			badgeAmber,
		))
	}

	displayPath := formatPluginDisplayPath(mgr, p.Path)
	metaBoxContent := container.NewVBox(
		NewFormRow(80, "ID:", widget.NewLabelWithStyle(p.UUID, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})),
	)
	if displayPath != "" {
		pathLbl := widget.NewLabel(displayPath)
		pathLbl.Wrapping = fyne.TextWrapWord
		metaBoxContent.Add(NewFormRow(80, "Manifest:", pathLbl))
	}
	if p.BinarySHA256 != "" {
		shaFull := p.BinarySHA256
		shaLbl := widget.NewLabelWithStyle(formatGroupedSHA256(shaFull), fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
		shaLbl.Wrapping = fyne.TextWrapWord
		copyBtn := widget.NewButtonWithIcon("Copy Hash", theme.ContentCopyIcon(), func() {
			if a := fyne.CurrentApp(); a != nil && a.Clipboard() != nil {
				a.Clipboard().SetContent(shaFull)
			}
			v.reportStatus("Copied SHA-256 fingerprint for " + p.Name)
		})
		copyBtn.Importance = widget.MediumImportance
		metaBoxContent.Add(NewFormRow(80, "SHA-256:", container.NewBorder(nil, nil, nil, container.NewCenter(copyBtn), shaLbl)))
	}
	body = append(body, NewSubgroupBox(metaBoxContent))

	if permLine := formatPermissionsSummary(p); permLine != "" {
		pLbl := widget.NewLabel(permLine)
		pLbl.Wrapping = fyne.TextWrapWord
		body = append(body, pLbl)
	}

	if p.Error != "" {
		errText := p.Error
		if p.APIError != nil && p.APIError.GetDetail() != "" {
			errText += "\n" + p.APIError.GetDetail()
		}
		errLbl := widget.NewLabel("Error: " + errText)
		errLbl.Wrapping = fyne.TextWrapWord
		body = append(body, errLbl)
	}

	var actions []fyne.CanvasObject
	cardBusy := v.isPluginBusy(p.UUID)
	if p.State == pluginhost.StatusAwaitingTrust {
		trustBtn := widget.NewButtonWithIcon("Review & Approve…", theme.ConfirmIcon(), func() {
			publisher := p.Author
			if publisher == "" {
				publisher = "Unknown Publisher"
			}
			msg := fmt.Sprintf(
				"Native plugin %q runs outside the WebAssembly sandbox with your user permissions.\n\nPublisher: %s\nPlugin ID: %s\nManifest: %s\nBinary: %s\nSHA-256: %s\n\nTrust and launch this binary?",
				p.Name,
				publisher,
				p.UUID,
				displayPath,
				p.BinaryPath,
				p.BinarySHA256,
			)
			trustOp := func() error {
				if err := mgr.TrustNativePlugin(p.UUID); err != nil {
					return err
				}
				return pluginStartupError(mgr, p.UUID)
			}
			if v.window != nil {
				dialog.ShowConfirm("Trust Native Plugin", msg, func(ok bool) {
					if !ok {
						return
					}
					v.runPluginOp(p.UUID, "Starting "+p.Name+"...", "Started "+p.Name, "Trust failed: ", trustOp)
				}, v.window)
				return
			}
			v.runPluginOp(p.UUID, "Starting "+p.Name+"...", "Started "+p.Name, "Trust failed: ", trustOp)
		})
		trustBtn.Importance = widget.WarningImportance
		if cardBusy {
			trustBtn.Disable()
		}
		actions = append(actions, trustBtn)
	} else if p.Runtime == pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE && p.State != pluginhost.StatusDisabled {
		revokeBtn := widget.NewButton("Revoke Trust", func() {
			v.runPluginOp(p.UUID, "Revoking trust for "+p.Name+"...", "Revoked trust for "+p.Name, "Revoke trust failed: ", func() error {
				return mgr.RevokeNativeTrust(p.UUID)
			})
		})
		if cardBusy {
			revokeBtn.Disable()
		}
		actions = append(actions, revokeBtn)
	}

	if p.UUID != "" && p.State != pluginhost.StatusAwaitingTrust {
		isDisabled := p.State == pluginhost.StatusDisabled
		toggleLbl := "Disable"
		busyLbl := "Disabling " + p.Name + "..."
		doneLbl := "Disabled " + p.Name
		if isDisabled {
			toggleLbl = "Enable"
			busyLbl = "Enabling " + p.Name + "..."
			doneLbl = "Enabled " + p.Name
		}
		toggleBtn := widget.NewButton(toggleLbl, func() {
			v.runPluginOp(p.UUID, busyLbl, doneLbl, "Plugin update failed: ", func() error {
				if err := mgr.SetPluginEnabled(p.UUID, isDisabled); err != nil {
					return err
				}
				if isDisabled {
					return pluginStartupError(mgr, p.UUID)
				}
				return nil
			})
		})
		if cardBusy {
			toggleBtn.Disable()
		}
		actions = append(actions, toggleBtn)
	}

	if p.HasGlobalSettings && p.State == pluginhost.StatusRunning {
		cfgBtn := widget.NewButtonWithIcon("Configure", theme.SettingsIcon(), func() {
			v.openPluginSettingsDialog(mgr, p)
		})
		cfgBtn.Importance = widget.HighImportance
		actions = append(actions, cfgBtn)
	}

	if p.State == pluginhost.StatusRunning && v.onOpenTab != nil {
		for _, vd := range p.Views {
			if vd == nil || vd.GetPlacement() != pluginv1.ViewPlacement_VIEW_PLACEMENT_MAIN_TAB {
				continue
			}
			viewTitle := strings.TrimSpace(vd.GetTitle())
			if viewTitle == "" {
				viewTitle = p.Name
			}
			viewKey := p.UUID + ":" + vd.GetId()
			openViewBtn := widget.NewButtonWithIcon("Open "+viewTitle, theme.NavigateNextIcon(), func() {
				v.onOpenTab(viewKey)
			})
			actions = append(actions, openViewBtn)
		}
	}

	if p.State == pluginhost.StatusRunning && p.UUID != "" {
		reloadPluginBtn := widget.NewButtonWithIcon("Reload", theme.ViewRefreshIcon(), func() {
			v.runPluginOp(p.UUID, "Reloading "+title+"...", "Reloaded "+title, "Reload failed: ", func() error {
				if err := mgr.RestartPlugin(p.UUID); err != nil {
					return err
				}
				return pluginStartupError(mgr, p.UUID)
			})
		})
		if cardBusy {
			reloadPluginBtn.Disable()
		}
		actions = append(actions, reloadPluginBtn)
	}

	if p.State == pluginhost.StatusError && p.UUID != "" {
		restartBtn := widget.NewButtonWithIcon("Restart", theme.ViewRefreshIcon(), func() {
			v.runPluginOp(p.UUID, "Restarting "+title+"...", "Restarted "+title, "Restart failed: ", func() error {
				if err := mgr.RestartPlugin(p.UUID); err != nil {
					return err
				}
				return pluginStartupError(mgr, p.UUID)
			})
		})
		if cardBusy {
			restartBtn.Disable()
		}
		actions = append(actions, restartBtn)
	}

	var headerRight []fyne.CanvasObject
	headerRight = append(headerRight, badgesRow)
	if p.UUID != "" {
		logsBtn := widget.NewButtonWithIcon("Logs", theme.DocumentIcon(), func() {
			v.openPluginLogsDialog(mgr, p)
		})
		logsBtn.Importance = widget.LowImportance
		headerRight = append(headerRight, logsBtn)
	}

	if len(actions) > 0 {
		body = append(body, container.NewHBox(actions...))
	}

	card := NewSectionCard(title, strings.Join(subParts, " • "), container.NewVBox(body...))
	card.SetHeaderRight(container.NewHBox(headerRight...))
	return card
}

func formatGroupedSHA256(hex string) string {
	clean := strings.TrimSpace(hex)
	if len(clean) <= 8 {
		return clean
	}
	var groups []string
	for i := 0; i < len(clean); i += 8 {
		end := min(i+8, len(clean))
		groups = append(groups, clean[i:end])
	}
	return strings.Join(groups, " ")
}

func (v *PluginsTabView) openPluginSettingsDialog(mgr *pluginhost.Manager, p pluginhost.PluginStatus) {
	if v.window == nil {
		return
	}
	form := newPluginSettingsFormWithBus(v.window, mgr, p.UUID, p.GlobalSchema, v.reportStatus, v.ensureBus())
	content := form.Build()
	content.Resize(fyne.NewSize(560, 480))
	dlg := dialog.NewCustom("Configure — "+p.Name, "Close", content, v.window)
	dlg.SetOnClosed(func() {
		form.Close()
	})
	dlg.Resize(fyne.NewSize(600, 540))
	dlg.Show()
}

func (v *PluginsTabView) openPluginLogsDialog(mgr *pluginhost.Manager, p pluginhost.PluginStatus) {
	if v.window == nil {
		return
	}
	lines := mgr.PluginLogs(p.UUID)
	text := "No log entries yet."
	if len(lines) > 0 {
		text = strings.Join(lines, "\n")
	}
	entry := NewScrollPassMultiLineEntry()
	entry.SetReadOnlyScroll(true)
	entry.SetText(text)
	entry.Disable()
	dlg := dialog.NewCustom("Plugin Logs — "+p.Name, "Close", newPanelVScroll(entry), v.window)
	dlg.Resize(fyne.NewSize(620, 420))
	dlg.Show()
}

func formatPermissionsSummary(p pluginhost.PluginStatus) string {
	var caps []string
	if perms := p.Permissions; perms != nil {
		if perms.GetReadEvents() {
			caps = append(caps, "events")
		}
		if perms.GetSpeakTts() {
			caps = append(caps, "speak_tts")
		}
		if perms.GetKvStorage() {
			caps = append(caps, "kv_storage")
		}
		if perms.GetOverlayBroadcast() {
			caps = append(caps, "overlay")
		}
		if perms.GetSendChat() {
			caps = append(caps, "send_chat")
		}
		if perms.GetModerate() {
			caps = append(caps, "moderate")
		}
		if perms.GetUseLlm() {
			caps = append(caps, "llm")
		}
	}
	var parts []string
	if len(caps) > 0 {
		parts = append(parts, "Permissions: "+strings.Join(caps, ", "))
	}
	if len(p.AllowedHosts) > 0 {
		parts = append(parts, "Allowed Hosts: "+strings.Join(p.AllowedHosts, ", "))
	}
	return strings.Join(parts, " | ")
}

func (v *PluginsTabView) currentConfig() *config.Config {
	if v.session != nil {
		return v.session.Config()
	}
	return config.DefaultConfig()
}

func (v *PluginsTabView) reportStatus(msg string) {
	if v.onStatus != nil {
		v.onStatus(msg)
	}
}
