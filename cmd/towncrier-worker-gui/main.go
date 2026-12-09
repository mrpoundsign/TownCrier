package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"fyne.io/fyne/v2/app"

	"github.com/mrpoundsign/TownCrier/internal/worker"
)

// AppVersion is injected at build time via -ldflags "-X main.AppVersion=...".
var AppVersion = "0.5.0-beta2"

func main() {
	if os.Getenv("FYNE_DISABLE_DPI_DETECTION") == "" {
		_ = os.Setenv("FYNE_DISABLE_DPI_DETECTION", "true")
	}
	if os.Getenv("FYNE_SCALE") == "" {
		_ = os.Setenv("FYNE_SCALE", "1.0")
	}
	if os.Getenv("FYNE_CACHE") == "" {
		_ = os.Setenv("FYNE_CACHE", "15s")
	}

	fs := flag.NewFlagSet("towncrier-worker-gui", flag.ExitOnError)
	minimizedFlag := fs.Bool("minimized", false, "Start minimized in the system tray")
	configFlag := fs.String("config", worker.DefaultConfigPath(), "Path to JSON worker configuration file")
	noAutostartFlag := fs.Bool("no-autostart", false, "Do not automatically start the worker server on launch")
	_ = fs.Parse(os.Args[1:])

	logRing := worker.NewLogRing(250)
	log.SetOutput(io.MultiWriter(os.Stderr, logRing))

	cfg, err := worker.LoadConfig(*configFlag)
	if err != nil {
		log.Printf("[Worker-GUI] Warning: failed to load %s: %v (using defaults)", *configFlag, err)
		cfg = worker.DefaultConfig()
	}

	fyneApp := app.NewWithID(worker.AppID)
	fyneApp.Settings().SetTheme(newObsidianTheme())

	runner := worker.NewRunner(cfg, AppVersion, worker.WithLogger(func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		log.Print(msg)
	}))

	workerApp := NewWorkerApp(WorkerAppOptions{
		App:            fyneApp,
		ConfigPath:     *configFlag,
		Config:         cfg,
		Runner:         runner,
		LogRing:        logRing,
		Version:        AppVersion,
		StartMinimized: *minimizedFlag,
	})

	if cfg.AutoStartServer && !*noAutostartFlag {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if sErr := runner.Start(ctx); sErr != nil {
				log.Printf("[Worker-GUI] Auto-start failed: %v", sErr)
			}
			workerApp.RefreshNow()
		}()
	}

	workerApp.ShowAndRun()
}
