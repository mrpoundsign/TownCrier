package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	_ "net/http/pprof" // #nosec G108 -- only bound on loopback when -pprof flag is explicitly provided
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/driver/desktop"

	"github.com/mrpoundsign/TownCrier/assets"
	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/logging"
	"github.com/mrpoundsign/TownCrier/internal/singleinstance"
	"github.com/mrpoundsign/TownCrier/internal/ui"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

type cliFlags struct {
	logPath       string
	logCWD        bool
	configDir     string
	twitchChannel string
	minimized     bool
	pprofAddr     string
	cpuProfile    string
}

func parseCLIFlags(args []string, errOut io.Writer) (cliFlags, error) {
	fs := flag.NewFlagSet("towncrier", flag.ContinueOnError)
	if errOut != nil {
		fs.SetOutput(errOut)
	} else {
		fs.SetOutput(io.Discard)
	}

	var opts cliFlags
	fs.StringVar(&opts.logPath, "log", "", "Path to custom log file")
	fs.BoolVar(&opts.logCWD, "log-cwd", false, "Also mirror logs to towncrier.log in the current working directory (for testing)")
	fs.StringVar(&opts.configDir, "config-dir", "", "Use an isolated configuration and data directory (in-memory secrets, separate instance lock)")
	fs.StringVar(&opts.twitchChannel, "twitch-channel", "", "Twitch channel name to configure")
	fs.BoolVar(&opts.minimized, "minimized", false, "Start TownCrier minimized to the system tray")
	fs.StringVar(&opts.pprofAddr, "pprof", "", "Start pprof HTTP server on address (e.g. 127.0.0.1:6060)")
	fs.StringVar(&opts.cpuProfile, "cpuprofile", "", "Write CPU profile to file")

	if err := fs.Parse(args); err != nil {
		return cliFlags{}, err
	}
	opts.configDir = strings.TrimSpace(opts.configDir)
	if opts.configDir == "" {
		opts.configDir = strings.TrimSpace(os.Getenv("TOWNCRIER_CONFIG_DIR"))
	}
	return opts, nil
}

func resolveInstanceLockDir(isolatedConfigDir string) string {
	if clean := strings.TrimSpace(isolatedConfigDir); clean != "" {
		return clean
	}
	if cfgPath, err := config.ConfigPath(); err == nil && strings.TrimSpace(cfgPath) != "" {
		return filepath.Dir(cfgPath)
	}
	return filepath.Join(os.TempDir(), "TownCrier")
}

func legacyInstanceMutexName(configDir string) string {
	clean := strings.TrimSpace(configDir)
	if clean == "" {
		return app.DefaultInstanceMutexName
	}
	abs, err := filepath.Abs(clean)
	if err != nil {
		abs = filepath.Clean(clean)
	}
	if runtime.GOOS == "windows" {
		abs = strings.ToLower(abs)
	}
	sum := sha256.Sum256([]byte(abs))
	return app.DefaultInstanceMutexName + "_" + hex.EncodeToString(sum[:8])
}

func main() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	if err := run(); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func run() error {
	cli, parseErr := parseCLIFlags(os.Args[1:], os.Stderr)
	if parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			return nil
		}
		return parseErr
	}

	rawConfigDir := cli.configDir
	var isolatedConfigDir string
	if rawConfigDir != "" {
		absDir, absErr := filepath.Abs(rawConfigDir)
		if absErr != nil {
			log.Printf("Warning: could not resolve --config-dir %q: %v", rawConfigDir, absErr)
			isolatedConfigDir = filepath.Clean(rawConfigDir)
		} else {
			isolatedConfigDir = absDir
		}
		if mkErr := os.MkdirAll(isolatedConfigDir, 0o755); mkErr != nil {
			log.Printf("Warning: could not create --config-dir %q: %v", isolatedConfigDir, mkErr)
		}
	}

	instGuard, lockErr := singleinstance.Acquire(resolveInstanceLockDir(isolatedConfigDir), cli.minimized)
	switch {
	case lockErr != nil:
		log.Printf("Error: could not acquire single-instance lock: %v", lockErr)
		return fmt.Errorf("acquire single-instance lock: %w", lockErr)
	case !instGuard.IsPrimary():
		if cli.minimized {
			log.Println("TownCrier is already running; exiting duplicate minimized launch.")
		} else if wakeupErr := instGuard.WakeupErr(); wakeupErr != nil {
			if app.FocusExistingInstance() {
				log.Printf("TownCrier is already running; wakeup socket failed (%v), focused existing window via OS fallback and exiting duplicate launch.", wakeupErr)
			} else {
				log.Printf("Warning: TownCrier is already running, but signaling the existing instance failed (%v); exiting duplicate launch.", wakeupErr)
			}
		} else {
			log.Println("TownCrier is already running; signaled existing instance and exiting duplicate launch.")
		}
		return nil
	default:
		defer func() {
			if closeErr := instGuard.Close(); closeErr != nil {
				log.Printf("Warning: close single-instance guard: %v", closeErr)
			}
		}()
	}

	releaseLegacyLock, legacyErr := app.AcquireInstanceLock(legacyInstanceMutexName(isolatedConfigDir))
	if legacyErr != nil {
		if errors.Is(legacyErr, app.ErrInstanceAlreadyRunning) {
			_ = instGuard.Close()
			if !cli.minimized && app.FocusExistingInstance() {
				log.Println("TownCrier is already running; focused existing window and exiting duplicate instance.")
			} else {
				log.Println("TownCrier is already running; exiting duplicate instance.")
			}
			return nil
		}
		log.Printf("Warning: could not acquire legacy compatibility lock (per-profile lock remains active): %v", legacyErr)
	} else {
		defer releaseLegacyLock()
	}

	earlyLogPath := cli.logPath
	if earlyLogPath == "" && isolatedConfigDir != "" {
		earlyLogPath = filepath.Join(isolatedConfigDir, "logs", "towncrier.log")
	}
	logPath, err := logging.InitWithMirror(earlyLogPath, cli.logCWD)
	if err != nil {
		log.Printf("Warning: failed to initialize persistent log file: %v", err)
	} else {
		log.Printf("=== TownCrier Started (Log: %s) ===", logPath)
	}
	if wakeupErr := instGuard.WakeupErr(); wakeupErr != nil {
		log.Printf("Warning: single-instance wakeup listener unavailable (instance lock still active): %v", wakeupErr)
	}
	defer logging.Close()
	defer logging.RecoverAndExit("main")

	if cli.cpuProfile != "" {
		f, profErr := os.Create(cli.cpuProfile)
		if profErr != nil {
			log.Printf("Warning: could not create CPU profile %s: %v", cli.cpuProfile, profErr)
		} else {
			if startErr := pprof.StartCPUProfile(f); startErr != nil {
				log.Printf("Warning: could not start CPU profile: %v", startErr)
				_ = f.Close()
			} else {
				log.Printf("CPU profiling enabled -> %s", cli.cpuProfile)
				defer func() {
					pprof.StopCPUProfile()
					_ = f.Close()
					log.Printf("CPU profile written to %s", cli.cpuProfile)
				}()
			}
		}
	}

	if cli.pprofAddr != "" {
		addr := cli.pprofAddr
		go func() {
			log.Printf("Starting pprof HTTP server on http://%s/debug/pprof/", addr)
			srv := &http.Server{
				Addr:              addr,
				ReadHeaderTimeout: 5 * time.Second,
			}
			if srvErr := srv.ListenAndServe(); srvErr != nil && !errors.Is(srvErr, http.ErrServerClosed) {
				log.Printf("pprof server error: %v", srvErr)
			}
		}()
	}

	var preCfg *config.Config
	preConfigPath := ""
	if isolatedConfigDir != "" {
		preConfigPath = filepath.Join(isolatedConfigDir, "config.json")
	} else if defPath, pathErr := config.ConfigPath(); pathErr == nil {
		preConfigPath = defPath
	}
	if preConfigPath != "" {
		if loadedPreCfg, cfgErr := config.Load(preConfigPath); cfgErr == nil && loadedPreCfg != nil {
			preCfg = loadedPreCfg
		}
	}

	if os.Getenv("FYNE_DISABLE_DPI_DETECTION") == "" && os.Getenv("FYNE_SCALE") == "" {
		initialScale := ui.UIScale100
		if preCfg != nil && preCfg.UIScale != "" {
			initialScale = preCfg.UIScale
		}
		ui.ApplyUIScale(nil, initialScale)
	}

	myApp := fyneapp.NewWithID("com.github.mrpoundsign.towncrier")
	myApp.SetIcon(assets.AppIcon)

	var activeSession *app.Session
	var activePlayer audio.Player
	var activeEngine tts.Engine
	var activeRemoteClient *remote.Client
	var activeMainWin *ui.MainWindow
	var revealRequested atomic.Bool
	var launchWinClosed atomic.Bool

	// 1. Create initial launch status window (shown immediately unless launching minimized to tray)
	tracker, launchWin := ui.NewLaunchWindow(myApp)

	revealActiveUI := func() {
		revealRequested.Store(true)
		if activeMainWin != nil {
			activeMainWin.ShowAndFocus()
			return
		}
		if !launchWinClosed.Load() {
			launchWin.Show()
			ui.BringWindowToForeground(launchWin)
			launchWin.RequestFocus()
		}
	}

	quitActiveUI := func() {
		if activeMainWin != nil {
			activeMainWin.RequestQuit()
			return
		}
		launchWinClosed.Store(true)
		launchWin.Close()
		myApp.Quit()
	}

	desk, isDesktop := myApp.(desktop.App)
	trayAvailable := isDesktop && ui.IsSystemTrayAvailable()
	if trayAvailable {
		bootstrapQuit := fyne.NewMenuItem("Quit", func() {
			fyne.Do(quitActiveUI)
		})
		bootstrapQuit.IsQuit = true
		bootstrapMenu := fyne.NewMenu(
			"TownCrier",
			fyne.NewMenuItem("Show TownCrier", func() {
				fyne.Do(revealActiveUI)
			}),
			fyne.NewMenuItemSeparator(),
			bootstrapQuit,
		)
		desk.SetSystemTrayIcon(assets.AppIcon)
		desk.SetSystemTrayMenu(bootstrapMenu)
		ui.SetSystemTrayOnTapped(func() {
			fyne.Do(revealActiveUI)
		})
	}

	if instGuard != nil {
		instGuard.SetOnShow(func() {
			fyne.Do(revealActiveUI)
		})
	}

	// Register OS signal handler for graceful shutdown on SIGINT/SIGTERM (e.g. ^C)
	sigChan := make(chan os.Signal, 2)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigChan)

	go func() {
		sig, ok := <-sigChan
		if !ok {
			return
		}
		log.Printf("Received termination signal (%v), shutting down gracefully...", sig)
		fyne.Do(quitActiveUI)

		// If a second signal arrives before graceful shutdown completes, force immediate exit
		sig2, ok := <-sigChan
		if ok {
			log.Printf("Received second termination signal (%v), forcing exit...", sig2)
			os.Exit(1)
		}
	}()

	launchWin.SetCloseIntercept(func() {
		log.Println("Launch window closed by user, aborting startup...")
		launchWinClosed.Store(true)
		launchWin.Close()
		myApp.Quit()
	})
	tracker.SetOnRequireAttention(func() {
		if !launchWinClosed.Load() && activeMainWin == nil {
			launchWin.Show()
			ui.BringWindowToForeground(launchWin)
			launchWin.RequestFocus()
		}
	})

	wantMinimized := cli.minimized || (preCfg != nil && preCfg.Tray.StartMinimizedToTray)
	launchHidden := wantMinimized && trayAvailable
	if !launchHidden {
		launchWin.Show()
		ui.BringWindowToForeground(launchWin)
	} else {
		log.Println("Starting minimized to system tray...")
	}

	// 2. Perform initialization in background goroutine so window renders instantly
	go func() {
		defer logging.RecoverAndExit("background-init")

		// Step 1: Configuration
		tracker.SetStatus("Loading configuration...")
		var (
			locations *config.Locations
			locErr    error
		)
		if isolatedConfigDir != "" {
			locations, locErr = config.CustomLocations(isolatedConfigDir)
		} else {
			locations, locErr = config.ProductionLocations()
		}
		if locErr != nil {
			log.Fatalf("Fatal: could not resolve configuration locations: %v", locErr)
		}
		configStore, storeErr := config.NewFileStore(locations)
		if storeErr != nil {
			log.Fatalf("Fatal: could not initialize configuration store: %v", storeErr)
		}

		cfg, err := configStore.Load()
		if err != nil {
			log.Printf("Using default config (load error: %v)", err)
			cfg = config.DefaultConfig()
			tracker.SetConfigStatus(false, "Using defaults")
		} else {
			log.Printf("Loaded config.json successfully from %s", configStore.Location())
			tracker.SetConfigStatus(true, "Loaded config.json")
		}

		if cli.twitchChannel != "" {
			if cfg.Platforms == nil {
				cfg.Platforms = make(map[string]config.PlatformConfig)
			}
			p := cfg.Platforms["twitch"]
			p.AccountName = cli.twitchChannel
			p.Enabled = true
			cfg.Platforms["twitch"] = p
			_ = configStore.Save(cfg)
			log.Printf("Configured Twitch channel from CLI flag: %s", cli.twitchChannel)
		}

		var secretStore secrets.Store
		if isolatedConfigDir != "" {
			log.Printf("Isolated --config-dir mode (%s): using in-memory secrets store (OS keyring untouched)", isolatedConfigDir)
			secretStore = secrets.NewMemoryStore()
		} else {
			secretStore = secrets.NewKeyringStore("")
		}

		var remoteClient *remote.Client
		if cfg.EffectiveRemoteEnabled() {
			tok := strings.TrimSpace(cfg.Remote.AuthToken)
			if secretStore != nil {
				if secTok, sErr := secretStore.Get("remote_auth_token"); sErr == nil && strings.TrimSpace(secTok) != "" {
					tok = strings.TrimSpace(secTok)
				}
			}
			rCli, rErr := remote.NewClient(cfg.Remote.EndpointURL, tok)
			if rErr != nil {
				log.Printf("Warning: invalid remote processing endpoint %q: %v", cfg.Remote.EndpointURL, rErr)
			} else {
				remoteClient = rCli
				activeRemoteClient = rCli
			}
		}

		// Step 2: Audio subsystem
		tracker.SetStatus("Connecting to audio subsystem...")
		player, err := audio.NewPlayer(cfg.Audio.DeviceID)
		if err != nil {
			log.Printf("Warning: failed to open target audio device: %v", err)
			tracker.SetAudioStatus(false, "Using fallback")
		} else {
			activePlayer = player
			if cfg.Audio.Volume > 0 {
				player.SetVolume(cfg.Audio.Volume)
			}
			log.Printf("Audio device initialized successfully")
			tracker.SetAudioStatus(true, "WASAPI ready")
		}

		// Step 3 & 4: Neural TTS engine (auto-download if missing, hard gate before opening MainWindow)
		quitApp := func() {
			fyne.Do(func() {
				launchWinClosed.Store(true)
				launchWin.Close()
				myApp.Quit()
			})
		}

		var initTTSAndLaunch func()
		skipModelAndRetry := func(failedFam string) func() {
			return func() {
				modelDir := tts.DefaultModelDir()
				var remaining []string
				for _, m := range cfg.TTS.EffectiveEnabledModels() {
					if m == failedFam {
						continue
					}
					if (failedFam == tts.ModelKokoro || failedFam == tts.ModelKokoroIntl) &&
						(m == tts.ModelKokoro || m == tts.ModelKokoroIntl) {
						continue
					}
					if tts.IsModelFamilyInstalled(modelDir, m, cfg.TTS.UseGPU) {
						remaining = append(remaining, m)
					}
				}
				if len(remaining) == 0 {
					for _, spec := range tts.AllModelFamilies {
						if tts.IsModelFamilyInstalled(modelDir, spec.ID, cfg.TTS.UseGPU) {
							remaining = append(remaining, spec.ID)
							break
						}
					}
				}
				if len(remaining) > 0 {
					cfg.TTS.EnabledModels = remaining
				} else {
					cfg.TTS.Enabled = false
				}
				_ = configStore.Save(cfg)
				initTTSAndLaunch()
			}
		}

		initTTSAndLaunch = func() {
			defer logging.RecoverAndExit("tts-init")

			ensureLocalModelDownloads := func(modelDir string, families []string) bool {
				needsFP32 := cfg.TTS.NeedsKokoroFP32()
				for _, fam := range families {
					if fam == tts.ModelKokoro || fam == tts.ModelKokoroIntl {
						if !tts.IsKokoroInstalledForMode(modelDir, needsFP32) {
							log.Printf("Kokoro models missing in %s; starting download...", modelDir)
							tracker.SetDownloadModel("Kokoro-82M")
							tracker.SetStatus("Downloading Kokoro-82M neural TTS models...")
							dlErr := tts.DownloadKokoroModelForMode(modelDir, needsFP32, tracker.SetDownloadProgress)
							if dlErr != nil {
								log.Printf("Error: failed to download Kokoro TTS models: %v", dlErr)
								tracker.ShowFatalError(
									"Failed to download Kokoro-82M models. You can retry, skip to launch with installed voices, or quit.",
									"Download failed ("+dlErr.Error()+")",
									initTTSAndLaunch,
									skipModelAndRetry(fam),
									quitApp,
								)
								return false
							}
							log.Printf("Kokoro models downloaded and extracted to %s", modelDir)
						}
						continue
					}

					if !tts.IsModelFamilyInstalled(modelDir, fam, needsFP32) {
						spec, _ := tts.ModelSpecByID(fam)
						log.Printf("Model pack %q missing in %s; starting download...", fam, modelDir)
						tracker.SetDownloadModel(spec.ShortName)
						tracker.SetStatus("Downloading " + spec.ShortName + " neural TTS models...")
						dlErr := tts.DownloadModelFamily(modelDir, fam, needsFP32, tracker.SetDownloadProgress)
						if dlErr != nil {
							log.Printf("Error: failed to download %s TTS models: %v", fam, dlErr)
							tracker.ShowFatalError(
								"Failed to download "+spec.ShortName+" TTS models. You can retry, skip to launch, or quit.",
								"Download failed ("+dlErr.Error()+")",
								initTTSAndLaunch,
								skipModelAndRetry(fam),
								quitApp,
							)
							return false
						}
						log.Printf("Model pack %q downloaded and extracted", fam)
					}
				}
				return true
			}

			allRequiredTTS := tts.CollectRequiredTTSModels(cfg)
			remoteTTSModels := cfg.EffectiveRemoteTTSModels(allRequiredTTS)
			localTTSModels := cfg.EffectiveLocalTTSModels(allRequiredTTS)

			var engine tts.Engine
			switch {
			case !cfg.TTS.Enabled:
				log.Println("TTS is disabled in configuration. Skipping model download checks and initialization.")
				tracker.SetTTSStatus(true, "Disabled")
			case cfg.EffectiveRemoteTTSEnabled() && remoteClient != nil && len(remoteTTSModels) > 0:
				modelDir := tts.DefaultModelDir()
				tts.SetCustomVoiceBlends(cfg.TTS.CustomBlends)
				threads := max(cfg.TTS.NumThreads, 4)
				maxClause := cfg.TTS.MaxClauseWords
				if maxClause <= 0 {
					maxClause = tts.DefaultMaxClauseWords
				}
				computeMode := cfg.TTS.EffectiveKokoroComputeMode()
				needsFP32 := cfg.TTS.NeedsKokoroFP32()
				idleMin := cfg.TTS.IdleUnloadMinutes

				var primaryLocal tts.Engine
				if len(localTTSModels) > 0 {
					if !ensureLocalModelDownloads(modelDir, localTTSModels) {
						return
					}
					tracker.SetStatus(fmt.Sprintf("Initializing local CPU TTS model(s) (%v)...", localTTSModels))
					localEng, lErr := tts.NewMultiEngineWithComputeMode(modelDir, localTTSModels, threads, computeMode, maxClause, idleMin)
					if lErr != nil {
						log.Printf("Error: failed to initialize primary local TTS engine (%v): %v", localTTSModels, lErr)
						tracker.ShowFatalError(
							"Failed to initialize local TTS models for hybrid mode. You can retry, skip to launch, or quit.",
							"Init error: "+lErr.Error(),
							initTTSAndLaunch,
							func() {
								cfg.TTS.Enabled = false
								initTTSAndLaunch()
							},
							quitApp,
						)
						return
					}
					primaryLocal = localEng
				}

				tracker.SetStatus("Connecting to remote TTS worker...")
				remTTS, rErr := tts.NewRemoteEngine(remoteClient, remoteTTSModels)
				if rErr != nil {
					if primaryLocal != nil {
						_ = primaryLocal.Close()
					}
					log.Printf("Error: failed to initialize remote TTS engine: %v", rErr)
					tracker.ShowFatalError(
						"Failed to initialize remote TTS engine. You can retry, skip to launch, or quit.",
						"Init error: "+rErr.Error(),
						initTTSAndLaunch,
						func() {
							cfg.TTS.Enabled = false
							initTTSAndLaunch()
						},
						quitApp,
					)
					return
				}

				failoverEng, fErr := tts.NewFailoverEngine(tts.FailoverConfig{
					Remote:          remTTS,
					RemoteFamilies:  remoteTTSModels,
					PrimaryLocal:    primaryLocal,
					FallbackToLocal: cfg.Remote.FallbackToLocal,
					LocalReadyCheck: func() bool {
						return tts.IsAnyModelFamilyInstalled(modelDir)
					},
					LocalFactory: func() (tts.Engine, error) {
						var installed []string
						for _, fam := range remoteTTSModels {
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
				if fErr != nil {
					log.Printf("Error: failed to initialize TTS failover engine: %v", fErr)
					_ = remTTS.Close()
					if primaryLocal != nil {
						_ = primaryLocal.Close()
					}
					tracker.ShowFatalError(
						"Failed to initialize remote TTS failover. You can retry, skip to launch, or quit.",
						"Init error: "+fErr.Error(),
						initTTSAndLaunch,
						func() {
							cfg.TTS.Enabled = false
							initTTSAndLaunch()
						},
						quitApp,
					)
					return
				}

				engine = failoverEng
				activeEngine = failoverEng
				if primaryLocal != nil {
					log.Printf("Hybrid TTS engine ready (endpoint=%s, remote=%v, local=%v)", remoteClient.Endpoint(), remoteTTSModels, localTTSModels)
					tracker.SetTTSStatus(true, "Hybrid Ready")
				} else {
					log.Printf("Remote TTS engine ready (endpoint=%s, models=%v)", remoteClient.Endpoint(), remoteTTSModels)
					tracker.SetTTSStatus(true, "Remote Ready")
				}
			default:
				modelDir := tts.DefaultModelDir()
				enabledModels := cfg.TTS.EffectiveEnabledModels()
				if !ensureLocalModelDownloads(modelDir, enabledModels) {
					return
				}

				tracker.SetStatus("Initializing neural TTS model(s)...")
				threads := cfg.TTS.NumThreads
				if threads <= 0 {
					threads = 4
				}
				maxClause := cfg.TTS.MaxClauseWords
				if maxClause <= 0 {
					maxClause = tts.DefaultMaxClauseWords
				}
				tts.SetCustomVoiceBlends(cfg.TTS.CustomBlends)
				tts.SetAutoVoiceBlends(tts.EffectiveAutoBlends(
					enabledModels,
					cfg.GlobalChatRules.DisabledChatterVoices,
					cfg.GlobalChatRules.HashChatterVoices,
					cfg.GlobalChatRules.AutoBlendCount,
				))
				computeMode := cfg.TTS.EffectiveKokoroComputeMode()
				log.Printf("Initializing MultiEngine (models=%v, threads=%d, compute=%s)...", enabledModels, threads, computeMode)
				eng, engErr := tts.NewMultiEngineWithComputeMode(modelDir, enabledModels, threads, computeMode, maxClause, cfg.TTS.IdleUnloadMinutes)
				if engErr != nil {
					log.Printf("Error: failed to initialize TTS engine: %v", engErr)
					tracker.ShowFatalError(
						"Failed to initialize neural TTS engine. You can retry, skip to launch, or quit.",
						"Init error: "+engErr.Error(),
						initTTSAndLaunch,
						func() {
							cfg.TTS.Enabled = false
							initTTSAndLaunch()
						},
						quitApp,
					)
					return
				}

				engine = eng
				activeEngine = eng
				log.Printf("TTS engine ready (provider=%s)", eng.Provider())
				tracker.SetTTSStatus(true, "Ready")
			}

			// Brief pause so user can see all status items verified
			tracker.SetStatus("Ready! Opening main interface...")
			if cfg.TTS.Enabled {
				time.Sleep(400 * time.Millisecond)
			} else {
				time.Sleep(50 * time.Millisecond)
			}

			// Step 4: Initialize application session and open full MainWindow
			log.Println("Starting application session...")
			session := app.NewSession(cfg, secretStore, configStore)
			activeSession = session
			if remoteClient != nil {
				session.SetRemoteClient(remoteClient)
				go func() {
					ensureCtx, ensureCancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer ensureCancel()
					if _, eErr := session.EnsureRemoteModels(ensureCtx); eErr != nil {
						log.Printf("Remote model ensure deferred (server may still be booting/offline): %v", eErr)
					}
				}()
			}

			dbPath := strings.TrimSpace(cfg.Logging.DBPath)
			if dbPath == "" {
				if isolatedConfigDir != "" {
					dbPath = filepath.Join(isolatedConfigDir, "logs", "events.db")
				} else if defPath, pathErr := eventlog.DefaultDBPath(); pathErr != nil {
					log.Printf("Warning: failed to resolve default SQLite event log path: %v", pathErr)
				} else {
					dbPath = defPath
				}
			}
			if dbPath != "" {
				if sqlStore, logErr := eventlog.NewSQLiteBackend(dbPath); logErr != nil {
					log.Printf("Warning: failed to initialize SQLite event log store: %v", logErr)
				} else {
					logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
						ChatRetentionDays:  cfg.Logging.ChatRetentionDays,
						EventRetentionDays: cfg.Logging.EventRetentionDays,
					}, sqlStore)
					logMgr.SetEnabled(cfg.Logging.Enabled)
					logMgr.StartAutoPrune(15 * time.Minute)
					session.SetEventLogger(logMgr)
					log.Printf("Event log initialized at %s", sqlStore.Path())
				}
			}

			if player != nil {
				session.SetPlayer(player)
			}
			session.SetEngine(engine)
			if startErr := session.Start(); startErr != nil {
				log.Printf("Warning: session.Start() error: %v", startErr)
			}

			// Proactively detect live stream status on launch across configured platforms
			tracker.SetStatus("Checking live stream status...")
			detectCtx, detectCancel := context.WithTimeout(context.Background(), 5*time.Second)
			session.DetectLiveStatus(detectCtx)
			detectCancel()

			tracker.SetStatus("Ready! Opening main interface...")
			fyne.Do(func() {
				defer logging.RecoverAndExit("ui-init")
				log.Println("Creating MainWindow and rendering tabs...")
				mainWindow := ui.NewMainWindow(myApp, session)
				activeMainWin = mainWindow
				trayReady := mainWindow.SetupSystemTray(assets.AppIcon)
				mainWindow.Window.SetMaster()
				shouldStartHidden := (cli.minimized || session.Config().Tray.StartMinimizedToTray) && trayReady && !revealRequested.Load()
				if shouldStartHidden {
					mainWindow.SetInitiallyHiddenInTray(true)
					log.Println("MainWindow initialized minimized to system tray. Closing launch window...")
				} else {
					mainWindow.Window.Show()
					mainWindow.ApplyPostShowWindowState()
					log.Println("MainWindow rendered and shown. Closing launch window...")
				}
				launchWinClosed.Store(true)
				launchWin.Close()
				log.Println("Launch window closed.")
				go func() {
					time.Sleep(2 * time.Second)
					tts.ReclaimOSMemory()
				}()
			})
		}

		initTTSAndLaunch()
	}()

	log.Println("Entering Fyne event loop...")
	myApp.Run()
	ui.NotifyAppLoopExited()
	log.Println("Fyne event loop terminated. Shutting down subsystems...")

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		if activeSession != nil {
			_ = activeSession.Close()
			if p := activeSession.Player(); p != nil {
				_ = p.Close()
			}
			if e := activeSession.Engine(); e != nil {
				_ = e.Close()
			}
		} else {
			if activePlayer != nil {
				_ = activePlayer.Close()
			}
			if activeEngine != nil {
				_ = activeEngine.Close()
			}
			if activeRemoteClient != nil {
				_ = activeRemoteClient.Close()
			}
		}
	}()
	select {
	case <-shutdownDone:
		log.Println("Subsystems shutdown complete. Process exiting.")
	case <-time.After(3 * time.Second):
		log.Println("Warning: final subsystem shutdown timed out after 3s; forcing process exit.")
	}
	return nil
}

