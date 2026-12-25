package ui

import (
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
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
			"friction": 0.26,
			"copy_url": "http://127.0.0.1:8765/plugins/com.example.jar/overlay",
			"helper":   "http://127.0.0.1:8765/helper",
		},
	}

	var changed int
	ed := newPluginOverlayStyleEditor(nil)
	defer ed.Close()
	objs := ed.buildWidgetFormObjects(w, &st, true, func() { changed++ })
	require.NotEmpty(t, objs)
	require.Equal(t, 0.25, st.Values["friction"], "initial unrounded slider value must be normalized in form state")
	require.Equal(t, 0, changed, "initial slider normalization must not trigger a save")
}

func TestPluginWidgetMediaClearRetainsValueOnDeleteError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory read-only permissions")
	}
	_ = test.NewApp()
	win := test.NewWindow(nil)
	defer win.Close()

	tmp := t.TempDir()
	loc := config.TestLocations(tmp)
	cfg := config.DefaultConfig()
	fs, err := config.NewFileStore(loc)
	require.NoError(t, err)
	require.NoError(t, fs.Save(cfg))
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), fs)
	defer func() { _ = sess.Close() }()

	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d}
	mediaURL, err := sess.SavePluginOverlayMedia("com.example.jar", "jar", "cup_img", "cup.png", pngBytes)
	require.NoError(t, err)

	mediaDir := filepath.Join(tmp, "plugins", "overlay-media", "com.example.jar", "jar")
	require.NoError(t, os.Chmod(mediaDir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(mediaDir, 0o755) })

	sv := &SettingsView{window: win, session: sess}
	ed := newPluginOverlayStyleEditor(sv)
	defer ed.Close()

	w := ws.PluginOverlayWidget{
		Key:        "plugin:com.example.jar:jar",
		PluginUUID: "com.example.jar",
		WidgetID:   "jar",
		Name:       "Stream Jar",
		StyleSchema: []ws.PluginOverlayWidgetField{
			{Key: "cup_img", Label: "Custom Cup", Type: "file", FileExtensions: []string{".png"}},
		},
	}
	st := config.PluginOverlayStyle{Values: map[string]any{"cup_img": mediaURL}}
	var changed int
	objs := ed.buildWidgetFormObjects(w, &st, true, func() { changed++ })

	var clearBtn *widget.Button
	var walk func(fyne.CanvasObject)
	walk = func(o fyne.CanvasObject) {
		if o == nil {
			return
		}
		if b, ok := o.(*widget.Button); ok && b.Text == "Clear" {
			clearBtn = b
			return
		}
		if c, ok := o.(*fyne.Container); ok {
			for _, ch := range c.Objects {
				walk(ch)
			}
		}
	}
	for _, o := range objs {
		walk(o)
	}
	require.NotNil(t, clearBtn)

	// Delete fails (read-only dir) -> value preserved, no save triggered.
	test.Tap(clearBtn)
	require.Equal(t, mediaURL, st.Values["cup_img"])
	require.Equal(t, 0, changed)

	// Restore dir permissions -> delete succeeds, value cleared and save triggered.
	require.NoError(t, os.Chmod(mediaDir, 0o755))
	test.Tap(clearBtn)
	require.Empty(t, st.Values["cup_img"])
	require.Equal(t, 1, changed)
}
