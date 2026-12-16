package main

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"fyne.io/systray"

	"github.com/mrpoundsign/TownCrier/assets"
	"github.com/mrpoundsign/TownCrier/internal/worker"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

// WorkerAppOptions configures dependencies for the Obsidian Slate worker GUI.
type WorkerAppOptions struct {
	App                  fyne.App
	ConfigPath           string
	Config               worker.Config
	Runner               *worker.Runner
	LogRing              *worker.LogRing
	Version              string
	StartMinimized       bool
	AutostartSupportedFn func() bool
	AutostartEnabledFn   func() (bool, error)
	SetAutostartFn       func(enabled bool, exePath string, startMinimized bool) error
	OpenFolderFn         func(dir string)
}

// WorkerApp encapsulates the worker desktop window, system tray integration, and live telemetry loop.
type WorkerApp struct {
	app            fyne.App
	win            fyne.Window
	cfgPath        string
	runner         *worker.Runner
	logRing        *worker.LogRing
	version        string
	startMinimized bool

	autostartSupported func() bool
	autostartEnabled   func() (bool, error)
	setAutostart       func(enabled bool, exePath string, startMinimized bool) error
	openFolder         func(dir string)

	quitting atomic.Bool
	closed   atomic.Bool
	shutOnce sync.Once
	pollMu   sync.Mutex
	pollStop context.CancelFunc
	pollWG   sync.WaitGroup
	bgWG     sync.WaitGroup

	// Cached signature state so unchanged ticks skip canvas redraws.
	stateMu      sync.Mutex
	lastStateSig string
	lastAddrsSig string
	lastLogSig   string
	lastModelSig string
	busy         bool

	// Header controls
	headerDot  *canvas.Image
	statusLbl  *widget.Label
	startBtn   *widget.Button
	restartBtn *widget.Button
	trayToggle *fyne.MenuItem

	// Connection & discovery controls
	boundAddrsBox *fyne.Container
	nameEntry     *widget.Entry
	httpPortEntry *widget.Entry
	discPortEntry *widget.Entry
	tokenEntry    *widget.Entry
	genTokenBtn   *widget.Button
	copyTokenBtn  *widget.Button
	autoStartChk  *widget.Check
	minToTrayChk  *widget.Check
	loginChk      *widget.Check
	startMinChk   *widget.Check
	saveBtn       *widget.Button
	saveFeedback  *widget.Label

	// Hardware, telemetry & Ollama controls
	gpuNameLbl      *widget.Label
	providersLbl    *widget.Label
	vramBar         *widget.ProgressBar
	vramTextLbl     *widget.Label
	clientsLbl      *widget.Label
	blendsLbl       *widget.Label
	useGPUChk       *widget.Check
	threadsEntry    *widget.Entry
	idleUnloadEntry *widget.Entry
	ollamaDot           *canvas.Image
	ollamaStatusLbl     *widget.Label
	ollamaURLEntry      *widget.Entry
	llmOllamaURLEntry   *widget.Entry
	translateModelEntry *widget.Entry
	autoOllamaChk       *widget.Check
	warmOllamaBtn   *widget.Button

	// Models & updates controls
	modelsBox      *fyne.Container
	modelsSummary  *widget.Label
	checkUpdBtn    *widget.Button
	applyUpdBtn    *widget.Button
	openModelsBtn  *widget.Button
	modelActionLbl *widget.Label

	// Activity log controls
	logView   *widget.RichText
	logScroll *container.Scroll
}

// NewWorkerApp builds the Obsidian Slate worker GUI window and optional system tray controls.
func NewWorkerApp(opts WorkerAppOptions) *WorkerApp {
	appObj := opts.App
	cfg := opts.Config
	ring := opts.LogRing
	if ring == nil {
		ring = worker.NewLogRing(250)
	}
	r := opts.Runner
	if r == nil {
		r = worker.NewRunner(cfg, opts.Version, worker.WithLogger(func(format string, args ...any) {
			ring.Append(fmt.Sprintf(format, args...))
		}))
	}
	autostartSup := opts.AutostartSupportedFn
	if autostartSup == nil {
		autostartSup = worker.AutostartSupported
	}
	autostartEn := opts.AutostartEnabledFn
	if autostartEn == nil {
		autostartEn = worker.IsStartAtLoginEnabled
	}
	setAutostart := opts.SetAutostartFn
	if setAutostart == nil {
		setAutostart = worker.SetStartAtLogin
	}
	openFolder := opts.OpenFolderFn
	if openFolder == nil {
		openFolder = openLocalFolder
	}

	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = "dev"
	}

	wa := &WorkerApp{
		app:                appObj,
		cfgPath:            opts.ConfigPath,
		runner:             r,
		logRing:            ring,
		version:            ver,
		startMinimized:     opts.StartMinimized,
		autostartSupported: autostartSup,
		autostartEnabled:   autostartEn,
		setAutostart:       setAutostart,
		openFolder:         openFolder,
	}

	wa.win = appObj.NewWindow("TownCrier Worker")
	wa.win.SetIcon(assets.WorkerIcon)
	wa.win.Resize(fyne.NewSize(780, 860))
	wa.win.SetContent(wa.buildUI(cfg))
	wa.setupSystemTray()
	wa.win.SetCloseIntercept(wa.handleCloseIntercept)
	return wa
}

func (wa *WorkerApp) handleCloseIntercept() {
	if !wa.quitting.Load() && wa.minToTrayChk != nil && wa.minToTrayChk.Checked {
		wa.win.Hide()
		return
	}
	wa.Shutdown()
}

// Window returns the primary Fyne window.
func (wa *WorkerApp) Window() fyne.Window {
	return wa.win
}

// Runner returns the underlying worker.Runner instance.
func (wa *WorkerApp) Runner() *worker.Runner {
	return wa.runner
}

// StartPolling starts the 2-second live status & log refresh loop.
func (wa *WorkerApp) StartPolling() {
	wa.pollMu.Lock()
	if wa.pollStop != nil || wa.closed.Load() {
		wa.pollMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	wa.pollStop = cancel
	wa.pollMu.Unlock()

	wa.pollWG.Go(func() {
		wa.RefreshNow()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				wa.RefreshNow()
			}
		}
	})
}

// ShowAndRun displays the window (unless StartMinimized is set) and runs the Fyne event loop.
func (wa *WorkerApp) ShowAndRun() {
	wa.StartPolling()
	if wa.startMinimized {
		wa.win.Hide()
	} else {
		wa.win.Show()
	}
	wa.app.Run()
}

// Shutdown stops polling, terminates the worker runtime, and exits the Fyne application.
func (wa *WorkerApp) Shutdown() {
	wa.shutOnce.Do(func() {
		wa.quitting.Store(true)
		wa.closed.Store(true)

		wa.pollMu.Lock()
		cancel := wa.pollStop
		wa.pollStop = nil
		wa.pollMu.Unlock()
		if cancel != nil {
			cancel()
		}
		wa.pollWG.Wait()
		wa.bgWG.Wait()

		_ = wa.runner.Stop()
		wa.app.Quit()
	})
}

var setWorkerTrayTooltipFunc = systray.SetTooltip

func (wa *WorkerApp) setupSystemTray() {
	deskApp, ok := wa.app.(desktop.App)
	if !ok {
		return
	}
	deskApp.SetSystemTrayIcon(assets.WorkerIcon)

	showItem := fyne.NewMenuItem("Show Window", func() {
		fyne.Do(func() {
			wa.win.Show()
			wa.win.RequestFocus()
		})
	})
	wa.trayToggle = fyne.NewMenuItem("Start Worker", func() {
		wa.toggleRunningAsync()
	})
	quitItem := fyne.NewMenuItem("Quit", func() {
		wa.quitting.Store(true)
		wa.Shutdown()
	})

	menu := fyne.NewMenu("TownCrier Worker",
		showItem,
		fyne.NewMenuItemSeparator(),
		wa.trayToggle,
		fyne.NewMenuItemSeparator(),
		quitItem,
	)
	deskApp.SetSystemTrayMenu(menu)
	if setWorkerTrayTooltipFunc != nil {
		setWorkerTrayTooltipFunc("TownCrier Worker")
	}
}

func (wa *WorkerApp) buildUI(cfg worker.Config) fyne.CanvasObject {
	// --- Header Bar ---
	iconImg := canvas.NewImageFromResource(assets.WorkerIcon)
	iconImg.FillMode = canvas.ImageFillContain
	iconImg.SetMinSize(fyne.NewSize(28, 28))

	titleLbl := widget.NewLabelWithStyle("TownCrier Worker", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	verLbl := widget.NewLabel("v" + strings.TrimPrefix(wa.version, "v"))
	wa.headerDot = newStatusDotIcon(resDotSlate)
	wa.statusLbl = widget.NewLabel("Stopped")

	wa.startBtn = widget.NewButtonWithIcon("Start", theme.MediaPlayIcon(), func() {
		wa.toggleRunningAsync()
	})
	wa.startBtn.Importance = widget.HighImportance

	wa.restartBtn = widget.NewButtonWithIcon("Restart", theme.ViewRefreshIcon(), func() {
		wa.restartAsync()
	})

	hdrBg := canvas.NewRectangle(colorFooterSurface)
	hdrSep := canvas.NewRectangle(colorCardHeaderSep)
	hdrSep.SetMinSize(fyne.NewSize(0, 1))

	hdrContent := container.NewBorder(
		nil,
		hdrSep,
		container.NewHBox(
			iconImg,
			titleLbl,
			container.NewThemeOverride(verLbl, sharedSubtleTextTheme),
			widget.NewSeparator(),
			container.NewCenter(wa.headerDot),
			wa.statusLbl,
		),
		container.NewHBox(wa.restartBtn, wa.startBtn),
		layout.NewSpacer(),
	)
	headerBar := container.NewStack(hdrBg, container.NewPadded(hdrContent))

	// --- Connection & Discovery Card ---
	port := worker.ParsePort(cfg.Listen)
	wa.boundAddrsBox = container.NewVBox()
	wa.rebuildBoundAddresses(worker.LocalBoundAddresses(port))

	wa.nameEntry = widget.NewEntry()
	wa.nameEntry.SetText(cfg.Name)
	wa.nameEntry.SetPlaceHolder("Worker hostname")

	wa.httpPortEntry = widget.NewEntry()
	wa.httpPortEntry.SetText(strconv.Itoa(port))
	wa.httpPortEntry.SetPlaceHolder(strconv.Itoa(remote.DefaultPort))

	wa.discPortEntry = widget.NewEntry()
	wa.discPortEntry.SetText(strconv.Itoa(cfg.DiscoveryPort))
	wa.discPortEntry.SetPlaceHolder("8771 (0 to disable)")

	wa.tokenEntry = widget.NewPasswordEntry()
	wa.tokenEntry.SetText(cfg.Token)
	wa.tokenEntry.SetPlaceHolder("Optional bearer token")

	wa.genTokenBtn = widget.NewButton("Generate", func() {
		tok := worker.GenerateToken()
		if tok != "" {
			wa.tokenEntry.SetText(tok)
			wa.setSaveFeedback("Generated new token. Click Save & Apply to activate.")
		}
	})
	wa.copyTokenBtn = widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
		wa.app.Clipboard().SetContent(wa.tokenEntry.Text)
		wa.setSaveFeedback("Copied bearer token to clipboard.")
	})
	tokenRow := container.NewBorder(nil, nil, nil, container.NewHBox(wa.genTokenBtn, wa.copyTokenBtn), wa.tokenEntry)

	wa.autoStartChk = widget.NewCheck("Start worker automatically on launch", nil)
	wa.autoStartChk.SetChecked(cfg.AutoStartServer)

	wa.minToTrayChk = widget.NewCheck("Minimize to system tray on close", nil)
	wa.minToTrayChk.SetChecked(cfg.MinimizeToTrayOnClose)

	loginChecked := cfg.StartAtLogin
	if wa.autostartSupported() {
		if regEnabled, err := wa.autostartEnabled(); err == nil {
			loginChecked = regEnabled || cfg.StartAtLogin
		}
	}
	wa.loginChk = widget.NewCheck("Start TownCrier Worker at Windows login", nil)
	wa.loginChk.SetChecked(loginChecked)

	wa.startMinChk = widget.NewCheck("Start minimized to tray on auto-launch", nil)
	wa.startMinChk.SetChecked(cfg.StartMinimized)

	if !wa.autostartSupported() {
		wa.loginChk.Disable()
		wa.loginChk.Hide()
		wa.startMinChk.Hide()
	}

	wa.saveBtn = widget.NewButtonWithIcon("Save & Apply", theme.DocumentSaveIcon(), func() {
		wa.saveAndApplyAsync()
	})
	wa.saveBtn.Importance = widget.HighImportance
	wa.saveFeedback = widget.NewLabel("")

	connCardContent := container.NewVBox(
		container.NewBorder(nil, nil, fieldLabel("Bound URLs"), nil, wa.boundAddrsBox),
		formRow("Worker Name", wa.nameEntry),
		formRow("HTTP Port", wa.httpPortEntry),
		formRow("UDP Discovery Port (0 = off)", wa.discPortEntry),
		formRow("Bearer Token", tokenRow),
		container.NewGridWithColumns(2, wa.autoStartChk, wa.minToTrayChk),
		container.NewGridWithColumns(2, wa.loginChk, wa.startMinChk),
		container.NewHBox(
			wa.saveBtn,
			container.NewThemeOverride(wa.saveFeedback, sharedSubtleTextTheme),
			layout.NewSpacer(),
		),
	)
	connCard := sectionCard(
		"Connection & Discovery",
		"Clients on your LAN can auto-discover this worker or connect via any bound URL below.",
		connCardContent,
	)

	// --- Hardware, Telemetry & Ollama Card ---
	wa.gpuNameLbl = widget.NewLabel("Probing GPU...")
	wa.providersLbl = widget.NewLabel("--")
	wa.providersLbl.Wrapping = fyne.TextWrapWord
	wa.vramBar = widget.NewProgressBar()
	wa.vramTextLbl = widget.NewLabel("VRAM: --")
	wa.clientsLbl = widget.NewLabel("Active Clients: 0")
	wa.blendsLbl = widget.NewLabel(fmt.Sprintf("Active Blends: 0 / %d", remote.DefaultMaxCustomBlends))

	wa.useGPUChk = widget.NewCheck("Enable GPU acceleration (DirectML TTS + Vulkan Whisper)", nil)
	wa.useGPUChk.SetChecked(cfg.UseGPU)

	wa.threadsEntry = widget.NewEntry()
	wa.threadsEntry.SetText(strconv.Itoa(max(cfg.Threads, 1)))
	wa.threadsEntry.SetPlaceHolder("4")

	wa.idleUnloadEntry = widget.NewEntry()
	wa.idleUnloadEntry.SetText(strconv.Itoa(max(cfg.IdleUnloadMin, 0)))
	wa.idleUnloadEntry.SetPlaceHolder("0 (keep loaded)")

	wa.ollamaDot = newStatusDotIcon(resDotSlate)
	wa.ollamaStatusLbl = widget.NewLabel("Checking Ollama...")
	wa.ollamaURLEntry = widget.NewEntry()
	wa.ollamaURLEntry.SetText(strings.Join(cfg.EffectiveOllamaURLs(), ", "))
	wa.ollamaURLEntry.SetPlaceHolder(translate.DefaultOllamaURL + ", http://192.168.1.50:11434")

	wa.llmOllamaURLEntry = widget.NewEntry()
	wa.llmOllamaURLEntry.SetText(strings.Join(cfg.EffectiveLLMOllamaURLs(), ", "))
	wa.llmOllamaURLEntry.SetPlaceHolder("Optional dedicated Ollama URL(s) for /v1/llm/chat")

	wa.translateModelEntry = widget.NewEntry()
	trModelText := strings.TrimSpace(cfg.TranslateModel)
	if trModelText == "" {
		trModelText = translate.DefaultOllamaModel
	}
	wa.translateModelEntry.SetText(trModelText)
	wa.translateModelEntry.SetPlaceHolder(translate.DefaultOllamaModel)

	wa.autoOllamaChk = widget.NewCheck("Auto-start local Ollama if installed", nil)
	wa.autoOllamaChk.SetChecked(cfg.AutoStartOllama)

	wa.warmOllamaBtn = widget.NewButtonWithIcon("Check / Warm Ollama", theme.ViewRefreshIcon(), func() {
		wa.warmOllamaAsync()
	})
	dlURL, _ := url.Parse("https://ollama.com/download")
	ollamaDownloadLink := widget.NewHyperlink("Download Ollama", dlURL)

	hwCardContent := container.NewVBox(
		container.NewBorder(nil, nil, fieldLabel("GPU Device"), nil, wa.gpuNameLbl),
		container.NewBorder(nil, nil, fieldLabel("Providers"), nil, container.NewThemeOverride(wa.providersLbl, sharedSubtleTextTheme)),
		container.NewBorder(nil, nil, fieldLabel("VRAM Usage"), container.NewThemeOverride(wa.vramTextLbl, sharedSubtleTextTheme), wa.vramBar),
		container.NewGridWithColumns(2, wa.clientsLbl, wa.blendsLbl),
		widget.NewSeparator(),
		wa.useGPUChk,
		container.NewGridWithColumns(2,
			formRow("CPU Threads", wa.threadsEntry),
			formRow("Idle Unload (min)", wa.idleUnloadEntry),
		),
		widget.NewSeparator(),
		container.NewHBox(fieldLabel("Ollama Translation"), layout.NewSpacer(), container.NewCenter(wa.ollamaDot), wa.ollamaStatusLbl),
		formRow("Ollama URL(s)", wa.ollamaURLEntry),
		formRow("LLM Ollama URL(s)", wa.llmOllamaURLEntry),
		formRow("Translate Model", wa.translateModelEntry),
		container.NewBorder(nil, nil, wa.autoOllamaChk, container.NewHBox(wa.warmOllamaBtn, ollamaDownloadLink), layout.NewSpacer()),
	)
	hwCard := sectionCard(
		"Hardware, Telemetry & Ollama",
		"Local GPU acceleration via DirectML + Vulkan and optional Ollama translation daemon.",
		hwCardContent,
	)

	// --- Models & Updates Card ---
	wa.modelsSummary = widget.NewLabel("No models loaded yet. Models install automatically when clients connect.")
	wa.modelsSummary.Wrapping = fyne.TextWrapWord
	wa.modelsBox = container.NewVBox(container.NewThemeOverride(wa.modelsSummary, sharedSubtleTextTheme))

	wa.checkUpdBtn = widget.NewButtonWithIcon("Check Updates", theme.SearchIcon(), func() {
		wa.checkUpdatesAsync()
	})
	wa.applyUpdBtn = widget.NewButtonWithIcon("Apply Updates Now", theme.DownloadIcon(), func() {
		wa.applyUpdatesAsync()
	})
	wa.openModelsBtn = widget.NewButtonWithIcon("Open Models Folder", theme.FolderOpenIcon(), func() {
		modelDir := wa.runner.Config().ModelDir
		if strings.TrimSpace(modelDir) != "" {
			wa.openFolder(filepath.Dir(modelDir))
		}
	})
	wa.modelActionLbl = widget.NewLabel("")

	modelsCardContent := container.NewVBox(
		wa.modelsBox,
		container.NewHBox(
			wa.checkUpdBtn,
			wa.applyUpdBtn,
			wa.openModelsBtn,
			container.NewThemeOverride(wa.modelActionLbl, sharedSubtleTextTheme),
			layout.NewSpacer(),
		),
	)
	modelsCard := sectionCard(
		"Models & Updates",
		"Requested TTS, Whisper STT, and Ollama translation models are maintained automatically while idle.",
		modelsCardContent,
	)

	// --- Activity Log Card ---
	wa.logView = widget.NewRichTextWithText("")
	wa.logView.Wrapping = fyne.TextWrapWord
	wa.logScroll = container.NewVScroll(wa.logView)
	wa.logScroll.SetMinSize(fyne.NewSize(0, 170))

	logBg := canvas.NewRectangle(colorSubtleSurface)
	logBg.CornerRadius = 6
	logBg.StrokeColor = colorCardHeaderSep
	logBg.StrokeWidth = 1

	copyLogsBtn := widget.NewButtonWithIcon("Copy Logs", theme.ContentCopyIcon(), func() {
		wa.app.Clipboard().SetContent(wa.logRing.Text())
	})
	clearLogsBtn := widget.NewButtonWithIcon("Clear", theme.DeleteIcon(), func() {
		wa.logRing.Clear()
		wa.RefreshNow()
	})

	logCardContent := container.NewVBox(
		container.NewStack(logBg, container.NewPadded(wa.logScroll)),
		container.NewHBox(copyLogsBtn, clearLogsBtn, layout.NewSpacer()),
	)
	logCard := sectionCard("Activity Log", "", logCardContent)

	scrollBody := container.NewVScroll(container.NewPadded(container.NewVBox(
		connCard,
		hwCard,
		modelsCard,
		logCard,
	)))

	return container.NewBorder(headerBar, nil, nil, nil, scrollBody)
}

func (wa *WorkerApp) readFormConfig() worker.Config {
	cfg := wa.runner.Config()
	if name := strings.TrimSpace(wa.nameEntry.Text); name != "" {
		cfg.Name = name
	}
	port, err := strconv.Atoi(strings.TrimSpace(wa.httpPortEntry.Text))
	if err == nil && port > 0 && port <= 65535 {
		cfg.Listen = worker.FormatListenAddr(port)
	}
	if dp, err := strconv.Atoi(strings.TrimSpace(wa.discPortEntry.Text)); err == nil && dp >= 0 && dp <= 65535 {
		cfg.DiscoveryPort = dp
	}
	cfg.Token = strings.TrimSpace(wa.tokenEntry.Text)
	cfg.AutoStartServer = wa.autoStartChk.Checked
	cfg.MinimizeToTrayOnClose = wa.minToTrayChk.Checked
	cfg.StartAtLogin = wa.loginChk.Checked
	cfg.StartMinimized = wa.startMinChk.Checked

	cfg.UseGPU = wa.useGPUChk.Checked
	if th, err := strconv.Atoi(strings.TrimSpace(wa.threadsEntry.Text)); err == nil && th > 0 {
		cfg.Threads = th
	}
	if idleMin, err := strconv.Atoi(strings.TrimSpace(wa.idleUnloadEntry.Text)); err == nil && idleMin >= 0 {
		cfg.IdleUnloadMin = idleMin
	}
	ollamaURLs := worker.ParseOllamaURLList(wa.ollamaURLEntry.Text)
	if len(ollamaURLs) == 0 {
		ollamaURLs = []string{translate.DefaultOllamaURL}
	}
	cfg.OllamaURLs = ollamaURLs
	cfg.OllamaURL = ollamaURLs[0]
	cfg.LLMOllamaURLs = worker.ParseOllamaURLList(wa.llmOllamaURLEntry.Text)
	trModel := strings.TrimSpace(wa.translateModelEntry.Text)
	if trModel == "" {
		trModel = translate.DefaultOllamaModel
	}
	cfg.TranslateModel = trModel
	cfg.AutoStartOllama = wa.autoOllamaChk.Checked
	return cfg
}

func (wa *WorkerApp) setSaveFeedback(msg string) {
	if wa.saveFeedback != nil {
		wa.saveFeedback.SetText(msg)
	}
}

func (wa *WorkerApp) setModelActionLabel(msg string) {
	if wa.modelActionLbl != nil {
		wa.modelActionLbl.SetText(msg)
	}
}

func (wa *WorkerApp) setBusy(b bool) {
	wa.stateMu.Lock()
	wa.busy = b
	wa.stateMu.Unlock()
}

func (wa *WorkerApp) isBusy() bool {
	wa.stateMu.Lock()
	defer wa.stateMu.Unlock()
	return wa.busy
}

func (wa *WorkerApp) saveAndApplyAsync() {
	if wa.closed.Load() || wa.isBusy() {
		return
	}
	cfg := wa.readFormConfig()
	wa.setBusy(true)
	wa.setSaveFeedback("Saving settings...")

	wa.bgWG.Go(func() {
		defer wa.setBusy(false)

		if wa.cfgPath != "" {
			if err := worker.SaveConfig(wa.cfgPath, cfg); err != nil {
				wa.logRing.Append(fmt.Sprintf("[Worker-GUI] Failed to save config: %v", err))
				fyne.Do(func() {
					wa.setSaveFeedback("Save failed: " + err.Error())
				})
				return
			}
		}

		if wa.autostartSupported() {
			if err := wa.setAutostart(cfg.StartAtLogin, "", cfg.StartMinimized); err != nil {
				wa.logRing.Append(fmt.Sprintf("[Worker-GUI] Start-at-login update failed: %v", err))
			}
		}

		var applyErr error
		if wa.runner.Running() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			applyErr = wa.runner.Restart(ctx, cfg)
			cancel()
		} else {
			wa.runner.SetConfig(cfg)
		}

		fyne.Do(func() {
			switch {
			case applyErr != nil:
				wa.setSaveFeedback("Saved, restart failed: " + applyErr.Error())
			case wa.runner.Running():
				wa.setSaveFeedback("Saved and restarted worker.")
			default:
				wa.setSaveFeedback("Saved settings.")
			}
		})
		wa.RefreshNow()
	})
}

func (wa *WorkerApp) toggleRunningAsync() {
	if wa.closed.Load() || wa.isBusy() {
		return
	}
	cfg := wa.readFormConfig()
	running := wa.runner.Running()
	wa.setBusy(true)

	wa.bgWG.Go(func() {
		defer wa.setBusy(false)

		var err error
		if running {
			err = wa.runner.Stop()
		} else {
			wa.runner.SetConfig(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err = wa.runner.Start(ctx)
			cancel()
		}
		if err != nil {
			wa.logRing.Append(fmt.Sprintf("[Worker-GUI] Worker action failed: %v", err))
		}
		wa.RefreshNow()
	})
}

func (wa *WorkerApp) restartAsync() {
	if wa.closed.Load() || wa.isBusy() {
		return
	}
	cfg := wa.readFormConfig()
	wa.setBusy(true)

	wa.bgWG.Go(func() {
		defer wa.setBusy(false)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := wa.runner.Restart(ctx, cfg)
		cancel()
		if err != nil {
			wa.logRing.Append(fmt.Sprintf("[Worker-GUI] Restart failed: %v", err))
		}
		wa.RefreshNow()
	})
}

func (wa *WorkerApp) warmOllamaAsync() {
	if wa.closed.Load() || wa.isBusy() {
		return
	}
	cfg := wa.readFormConfig()
	wa.runner.SetConfig(cfg)
	wa.setBusy(true)
	fyne.Do(func() {
		wa.warmOllamaBtn.Disable()
		wa.ollamaStatusLbl.SetText("Checking / warming Ollama...")
	})

	wa.bgWG.Go(func() {
		defer wa.setBusy(false)

		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		msg, err := wa.runner.WarmOllama(ctx, cfg.TranslateModel)
		cancel()

		if err != nil {
			wa.logRing.Append(fmt.Sprintf("[Worker-Ollama] Check/warm: %v", err))
		} else {
			wa.logRing.Append("[Worker-Ollama] " + msg)
		}

		// Invalidate cached state signature because ollamaStatusLbl was temporarily overridden above.
		wa.stateMu.Lock()
		wa.lastStateSig = ""
		wa.stateMu.Unlock()

		fyne.Do(func() {
			if wa.closed.Load() {
				return
			}
			wa.warmOllamaBtn.Enable()
			if err != nil {
				wa.setSaveFeedback("Ollama check failed: " + err.Error())
			} else if msg != "" {
				wa.setSaveFeedback(msg)
			}
		})
		wa.RefreshNow()
	})
}

func (wa *WorkerApp) checkUpdatesAsync() {
	if wa.closed.Load() || wa.isBusy() {
		return
	}
	wa.setBusy(true)
	fyne.Do(func() {
		wa.setModelActionLabel("Checking upstream manifests...")
	})

	wa.bgWG.Go(func() {
		defer wa.setBusy(false)

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := wa.runner.CheckUpdatesNow(ctx)
		cancel()
		fyne.Do(func() {
			if err != nil {
				wa.setModelActionLabel("Update check failed: " + err.Error())
			} else {
				wa.setModelActionLabel("Update check complete.")
			}
		})
		wa.RefreshNow()
	})
}

func (wa *WorkerApp) applyUpdatesAsync() {
	if wa.closed.Load() || wa.isBusy() {
		return
	}
	wa.setBusy(true)
	fyne.Do(func() {
		wa.setModelActionLabel("Applying available model updates...")
	})

	wa.bgWG.Go(func() {
		defer wa.setBusy(false)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		err := wa.runner.ApplyUpdatesNow(ctx)
		cancel()
		fyne.Do(func() {
			if err != nil {
				wa.setModelActionLabel("Update failed: " + err.Error())
			} else {
				wa.setModelActionLabel("Updates applied.")
			}
		})
		wa.RefreshNow()
	})
}

// RefreshNow polls the runner snapshot + activity log and updates UI widgets when values changed.
func (wa *WorkerApp) RefreshNow() {
	if wa.closed.Load() {
		return
	}
	snap := wa.runner.Snapshot()
	logText := wa.logRing.Text()

	modelRows := formatModelRows(snap.Info.Models)
	modelSig := strings.Join(modelRows, "\n")

	gpuName := "DirectML / Vulkan / CPU (nvidia-smi telemetry unavailable)"
	vramText := "VRAM: --"
	vramPct := 0.0
	if snap.Info.GPU != nil {
		gpuName = snap.Info.GPU.Name
		if snap.Info.GPU.VRAMTotalMB > 0 {
			vramPct = min(max(float64(snap.Info.GPU.VRAMUsedMB)/float64(snap.Info.GPU.VRAMTotalMB), 0), 1)
			vramText = fmt.Sprintf("VRAM: %d / %d MB", snap.Info.GPU.VRAMUsedMB, snap.Info.GPU.VRAMTotalMB)
		}
	}

	reachableInstances := 0
	for _, inst := range snap.Ollama.Instances {
		if inst.Reachable {
			reachableInstances++
		}
	}
	var ollamaText string
	ollamaDot := resDotSlate
	switch {
	case snap.Ollama.Reachable:
		ollamaDot = resDotGreen
		if len(snap.Ollama.Instances) > 1 {
			ollamaText = fmt.Sprintf("Connected (%d/%d instances, %d model(s))", reachableInstances, len(snap.Ollama.Instances), len(snap.Ollama.Models))
		} else {
			ollamaText = fmt.Sprintf("Connected (%d model(s))", len(snap.Ollama.Models))
		}
	case snap.Ollama.BinaryPath != "":
		ollamaDot = resDotAmber
		ollamaText = "Not running (installed)"
	default:
		ollamaDot = resDotRed
		ollamaText = "Not installed (optional)"
	}

	maxBlends := snap.Info.MaxBlends
	if maxBlends <= 0 {
		maxBlends = remote.DefaultMaxCustomBlends
	}

	statusDot := resDotSlate
	statusText := "Stopped"
	startLabel := "Start"
	startIcon := theme.MediaPlayIcon()
	trayLabel := "Start Worker"
	if snap.LastError != "" && !snap.Running {
		statusDot = resDotRed
		statusText = "Error: " + snap.LastError
	} else if snap.Running {
		startLabel = "Stop"
		startIcon = theme.MediaStopIcon()
		trayLabel = "Stop Worker"
		switch snap.Info.State {
		case remote.StateLoading:
			statusDot = resDotAmber
			statusText = "Loading (" + snap.ListenAddr + ")"
		case remote.StateUpdating:
			statusDot = resDotAmber
			statusText = "Updating (" + snap.ListenAddr + ")"
		case remote.StateError:
			statusDot = resDotRed
			statusText = "Error: " + snap.Info.Message
		default:
			statusDot = resDotGreen
			statusText = "Running (" + snap.ListenAddr + ")"
		}
	}

	provText := strings.TrimSpace(snap.Info.Provider)
	if provText == "" {
		provText = "None loaded"
	}

	addrsSig := formatBoundAddrsSig(snap.BoundAddresses)
	stateSig := fmt.Sprintf("%v|%s|%s|%s|%s|%s|%d|%d|%d|%d|%v|%s|%d|%d|%d|%v",
		snap.Running, snap.ListenAddr, snap.LANURL, statusText, gpuName, provText,
		vramPctBytes(snap.Info.GPU), snap.Info.ActiveClients, snap.Info.ActiveBlends, maxBlends,
		snap.Ollama.Reachable, snap.Ollama.BinaryPath, len(snap.Ollama.Models),
		reachableInstances, len(snap.Ollama.Instances), snap.Info.UpdatesPending,
	)

	wa.stateMu.Lock()
	stateChanged := stateSig != wa.lastStateSig
	if stateChanged {
		wa.lastStateSig = stateSig
	}
	addrsChanged := addrsSig != wa.lastAddrsSig
	if addrsChanged {
		wa.lastAddrsSig = addrsSig
	}
	modelsChanged := modelSig != wa.lastModelSig
	if modelsChanged {
		wa.lastModelSig = modelSig
	}
	logsChanged := logText != wa.lastLogSig
	if logsChanged {
		wa.lastLogSig = logText
	}
	wa.stateMu.Unlock()

	if !stateChanged && !addrsChanged && !modelsChanged && !logsChanged {
		return
	}

	fyne.Do(func() {
		if wa.closed.Load() {
			return
		}
		if addrsChanged {
			wa.rebuildBoundAddresses(snap.BoundAddresses)
		}
		if stateChanged {
			wa.headerDot.Resource = statusDot
			wa.headerDot.Refresh()
			wa.statusLbl.SetText(statusText)
			wa.startBtn.SetText(startLabel)
			wa.startBtn.SetIcon(startIcon)
			wa.gpuNameLbl.SetText(gpuName)
			wa.providersLbl.SetText(provText)
			wa.vramBar.SetValue(vramPct)
			wa.vramTextLbl.SetText(vramText)
			wa.clientsLbl.SetText(fmt.Sprintf("Active Clients: %d", snap.Info.ActiveClients))
			wa.blendsLbl.SetText(fmt.Sprintf("Active Blends: %d / %d", snap.Info.ActiveBlends, maxBlends))

			wa.ollamaDot.Resource = ollamaDot
			wa.ollamaDot.Refresh()
			wa.ollamaStatusLbl.SetText(ollamaText)

			if snap.Running {
				wa.restartBtn.Enable()
				wa.checkUpdBtn.Enable()
				wa.applyUpdBtn.Enable()
			} else {
				wa.restartBtn.Disable()
				wa.checkUpdBtn.Disable()
				wa.applyUpdBtn.Disable()
			}
			if wa.trayToggle != nil && wa.trayToggle.Label != trayLabel {
				wa.trayToggle.Label = trayLabel
			}
		}

		if modelsChanged {
			wa.rebuildModelRows(modelRows)
		}

		if logsChanged {
			wa.logView.ParseMarkdown("") // keep clean; reset below via Segments
			wa.logView.Segments = []widget.RichTextSegment{
				&widget.TextSegment{
					Text: logText,
					Style: widget.RichTextStyle{
						TextStyle: fyne.TextStyle{Monospace: true},
					},
				},
			}
			wa.logView.Refresh()
			wa.logScroll.ScrollToBottom()
		}
	})
}

func vramPctBytes(gpu *remote.GPUInfo) int {
	if gpu == nil {
		return -1
	}
	return gpu.VRAMUsedMB*100000 + gpu.VRAMTotalMB
}

func formatBoundAddrsSig(addrs []worker.BoundAddress) string {
	parts := make([]string, len(addrs))
	for i, a := range addrs {
		parts[i] = fmt.Sprintf("%s|%s|%v", a.Interface, a.URL, a.Virtual)
	}
	return strings.Join(parts, ";")
}

func (wa *WorkerApp) rebuildBoundAddresses(addrs []worker.BoundAddress) {
	if wa.boundAddrsBox == nil {
		return
	}
	objs := make([]fyne.CanvasObject, 0, len(addrs))
	for _, a := range addrs {
		urlCopy := a.URL
		urlLbl := widget.NewLabelWithStyle(urlCopy, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true, Bold: !a.Virtual})
		ifaceText := a.Interface
		if a.Virtual {
			ifaceText += " [virtual]"
		}
		ifaceLbl := widget.NewLabel(ifaceText)
		copyBtn := widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
			wa.app.Clipboard().SetContent(urlCopy)
			wa.setSaveFeedback("Copied " + urlCopy + " to clipboard.")
		})
		row := container.NewBorder(
			nil, nil,
			nil,
			container.NewHBox(container.NewThemeOverride(ifaceLbl, sharedSubtleTextTheme), copyBtn),
			urlLbl,
		)
		objs = append(objs, row)
	}
	wa.boundAddrsBox.Objects = objs
	wa.boundAddrsBox.Refresh()
}

func formatModelRows(models map[string]remote.ModelState) []string {
	if len(models) == 0 {
		return nil
	}
	keys := make([]string, 0, len(models))
	for k := range models {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	rows := make([]string, 0, len(keys))
	for _, k := range keys {
		m := models[k]
		name := m.DisplayName
		if name == "" {
			name = m.ID
		}
		kindLabel := strings.ToUpper(m.Kind)
		status := m.Status
		if (status == remote.ModelStatusDownloading || status == remote.ModelStatusUpdating) && m.ProgressPct > 0 {
			status = fmt.Sprintf("%s (%d%%)", status, m.ProgressPct)
		}
		if m.UpdateAvailable {
			status += " [update available]"
		}
		if m.Error != "" {
			status += " (" + m.Error + ")"
		}
		prov := m.Provider
		if prov == "" {
			prov = "--"
		}
		rows = append(rows, fmt.Sprintf("[%s] %s | %s | %s", kindLabel, name, status, prov))
	}
	return rows
}

func (wa *WorkerApp) rebuildModelRows(rows []string) {
	if len(rows) == 0 {
		wa.modelsBox.Objects = []fyne.CanvasObject{
			container.NewThemeOverride(wa.modelsSummary, sharedSubtleTextTheme),
		}
		wa.modelsBox.Refresh()
		return
	}
	objs := make([]fyne.CanvasObject, 0, len(rows))
	for _, row := range rows {
		lbl := widget.NewLabel(row)
		lbl.Wrapping = fyne.TextWrapWord
		objs = append(objs, lbl)
	}
	wa.modelsBox.Objects = objs
	wa.modelsBox.Refresh()
}

func openLocalFolder(dir string) {
	clean := filepath.Clean(dir)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer.exe", clean)
	case "darwin":
		cmd = exec.Command("open", clean)
	default:
		cmd = exec.Command("xdg-open", clean)
	}
	_ = cmd.Start()
}
