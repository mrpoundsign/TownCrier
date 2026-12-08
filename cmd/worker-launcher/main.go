package main

import (
	"embed"
	"fmt"
	"os"

	"github.com/mrpoundsign/appinstaller/pkg/launcher"
)

//go:embed payload/*
var payloadFS embed.FS

// AppVersion is injected at build time via -ldflags "-X main.AppVersion=...".
var AppVersion = "0.5.0-beta2"

const (
	appID   = "com.github.mrpoundsign.towncrier-worker"
	coreExe = "towncrier-worker-core"
)

func main() {
	exitCode, err := run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "TownCrier Worker launcher error: %v\n", err)
	}
	if exitCode != 0 {
		os.Exit(exitCode)
	}
}

func run() (int, error) {
	if os.Getenv("FYNE_CACHE") == "" {
		_ = os.Setenv("FYNE_CACHE", "15s")
	}
	return launcher.Run(launcher.Config{
		AppID:          appID,
		AppVersion:     AppVersion,
		CoreBinaryName: coreExe,
		PayloadFS:      payloadFS,
		PayloadSubdir:  "payload",
	})
}
