package ui

import (
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

type mockSettingsExtraPlayer struct {
	mu        sync.Mutex
	playCalls int
	vol       float32
}

func (m *mockSettingsExtraPlayer) Play(samples []float32, rate int) error {
	return m.PlayWithOptions(samples, rate, audio.PlayOptions{Gain: 1.0})
}
func (m *mockSettingsExtraPlayer) PlayWithOptions([]float32, int, audio.PlayOptions) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.playCalls++
	return nil
}
func (m *mockSettingsExtraPlayer) Pause()                                  {}
func (m *mockSettingsExtraPlayer) Resume()                                 {}
func (m *mockSettingsExtraPlayer) ResumeFromSentenceStart()                {}
func (m *mockSettingsExtraPlayer) RewindSentence()                         {}
func (m *mockSettingsExtraPlayer) IsPaused() bool                          { return false }
func (m *mockSettingsExtraPlayer) MarkSentenceBoundary()                   {}
func (m *mockSettingsExtraPlayer) Stop()                                   {}
func (m *mockSettingsExtraPlayer) PanicStop()                              {}
func (m *mockSettingsExtraPlayer) ResetPanic()                             {}
func (m *mockSettingsExtraPlayer) SwitchDevice(string) error               { return nil }
func (m *mockSettingsExtraPlayer) SetVolume(v float32) {
	m.mu.Lock()
	m.vol = v
	m.mu.Unlock()
}
func (m *mockSettingsExtraPlayer) Volume() float32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.vol
}
func (m *mockSettingsExtraPlayer) IsPlaying() bool                         { return false }
func (m *mockSettingsExtraPlayer) Close() error                            { return nil }
func (m *mockSettingsExtraPlayer) SetFallbackListener(func(reason string)) {}

func TestSettingsExtraAudioOutputsAndTestButton(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "hp", Name: "Headphones (Private)", DeviceID: "dev-hp", DeviceName: "GoXLR Headphones", Volume: 0.75},
	}

	memStore := config.NewMemoryStore(cfg)
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), memStore)
	defer func() { _ = sess.Close() }()

	hpPlayer := &mockSettingsExtraPlayer{}
	sess.SetExtraPlayerFactory(func(deviceID string) (audio.Player, error) {
		require.Equal(t, "dev-hp", deviceID)
		return hpPlayer, nil
	})

	win := fyneApp.NewWindow("Audio Outputs Test")
	win.Resize(fyne.NewSize(1000, 750))
	defer win.Close()

	sv := NewSettingsView(win, cfg, nil, nil)
	sv.SetSession(sess)
	sv.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{
			{ID: "dev-main", Name: "Stream Mix"},
			{ID: "dev-hp", Name: "GoXLR Headphones"},
		}, nil
	})
	sv.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return nil, nil
	})
	_ = sv.Build()

	require.NotNil(t, sv.extraOutputsBox)
	var labels []string
	collectLabelsFromObject(sv.extraOutputsBox, &labels)
	require.Contains(t, labels, "Headphones (Private)")

	// Trigger Test button (MediaPlayIcon) on the Headphones row.
	var playBtn *widget.Button
	walkCanvasSubtree(sv.extraOutputsBox, func(o fyne.CanvasObject) bool {
		if btn, ok := o.(*widget.Button); ok && btn.Text == "" && btn.Importance == widget.LowImportance {
			playBtn = btn
			return true
		}
		return false
	})
	require.NotNil(t, playBtn, "expected Test button on extra audio output row")
	test.Tap(playBtn)

	require.Eventually(t, func() bool {
		hpPlayer.mu.Lock()
		defer hpPlayer.mu.Unlock()
		return hpPlayer.playCalls == 1
	}, 2*time.Second, 15*time.Millisecond)
}

func TestBotTabAudioOutputDisplayMapAndSummarizeSubAction(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "hp", Name: "Headphones (Private)", DeviceID: "dev-hp", DeviceName: "GoXLR Phones", Volume: 0.8},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Bot Audio Routing UI Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	labels, l2id, id2l := view.audioOutputDisplayMap(*cfg, "deleted-out")
	require.Equal(t, []string{"Default (Primary Output)", "Headphones (Private)", "Missing Output (deleted-out)"}, labels)
	require.Equal(t, "", l2id["Default (Primary Output)"])
	require.Equal(t, "hp", l2id["Headphones (Private)"])
	require.Equal(t, "Headphones (Private)", id2l["hp"])
	require.Equal(t, "Missing Output (deleted-out)", id2l["deleted-out"])

	sumBeep := view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:          "play_sound",
		SoundPreset:   "double_beep",
		SoundVolume:   0.6,
		AudioOutputID: "hp",
	})
	require.Equal(t, "Play Sound: Double Beep (Reminder) (60%) -> Headphones (Private)", sumBeep)

	sumTTS := view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:          "speak_tts",
		Text:          "Mic is muted",
		AudioOutputID: "hp",
	})
	require.Equal(t, `Speak TTS: "Mic is muted" -> Headphones (Private)`, sumTTS)
}
