package assets

import (
	_ "embed"

	"fyne.io/fyne/v2"
)

//go:embed icon.png
var iconPNG []byte

//go:embed worker-icon.png
var workerIconPNG []byte

// AppIcon is the embedded TownCrier application icon resource.
var AppIcon = fyne.NewStaticResource("icon.png", iconPNG)

// WorkerIcon is the embedded TownCrier Worker application icon resource.
var WorkerIcon = fyne.NewStaticResource("worker-icon.png", workerIconPNG)
