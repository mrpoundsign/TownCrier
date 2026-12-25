package ui

import (
	"testing"

	"fyne.io/fyne/v2/test"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestFormatSliderValueAndRoundToStep(t *testing.T) {
	t.Parallel()

	require.Equal(t, 0.65, roundToStep(0.6500000000000001, 0.05))
	require.Equal(t, "0.65", formatSliderValue(0.6500000000000001, 0.05, ""))
	require.Equal(t, "0.7", formatSliderValue(0.7000000000000001, 0.05, ""))
	require.Equal(t, "50%", formatSliderValue(50, 1, "%"))
	require.Equal(t, "1.5x", formatSliderValue(1.5000000000000002, 0.25, "x"))
	require.Equal(t, 0.0, roundToStep(-0.0001, 0.1))
}

func TestBuildPluginWidgetFormSchemaParity(t *testing.T) {
	_ = test.NewApp()
	win := test.NewWindow(nil)
	defer win.Close()

	minV, maxV, stepV := 0.0, 1.0, 0.05
	w := ws.PluginOverlayWidget{
		Key:        "plugin:com.example.jar:jar",
		PluginUUID: "com.example.jar",
		WidgetID:   "jar",
		Name:       "Stream Jar",
		StyleSchema: []ws.PluginOverlayWidgetField{
			{Key: "friction", Label: "Friction", Type: "number", Min: &minV, Max: &maxV, Step: &stepV, Unit: "", Default: 0.6500000000000001},
			{Key: "copy_url", Label: "Overlay URL", Type: "info", Copyable: true, Default: "http://127.0.0.1:8765/plugins/com.example.jar/overlay"},
			{Key: "helper", Label: "Helper", Type: "link", LinkLabel: "Open Helper", Default: "http://127.0.0.1:8765/helper"},
			{Key: "redrop", Label: "Redrop Session", Type: "button", Default: "Redrop Now"},
			{Key: "cup_img", Label: "Custom Cup", Type: "file", FileExtensions: []string{".svg", ".png"}},
		},
	}

	st := config.PluginOverlayStyle{
		Values: map[string]any{
			"friction": 0.6500000000000001,
			"copy_url": "http://127.0.0.1:8765/plugins/com.example.jar/overlay",
			"helper":   "http://127.0.0.1:8765/helper",
		},
	}

	ed := newPluginOverlayStyleEditor(nil)
	defer ed.Close()
	objs := ed.buildWidgetFormObjects(w, &st, true, func() {})
	require.NotEmpty(t, objs)
}
