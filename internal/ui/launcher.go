package ui

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type launchConfigStatusEvent struct {
	done   bool
	detail string
}

func (launchConfigStatusEvent) uiEvent()            {}
func (launchConfigStatusEvent) CoalesceKey() string { return "launch.config" }

type launchAudioStatusEvent struct {
	done   bool
	detail string
}

func (launchAudioStatusEvent) uiEvent()            {}
func (launchAudioStatusEvent) CoalesceKey() string { return "launch.audio" }

type launchTTSStatusEvent struct {
	done   bool
	detail string
}

func (launchTTSStatusEvent) uiEvent()            {}
func (launchTTSStatusEvent) CoalesceKey() string { return "launch.tts" }

type launchBannerEvent struct {
	msg string
}

func (launchBannerEvent) uiEvent()            {}
func (launchBannerEvent) CoalesceKey() string { return "launch.banner" }

type launchDownloadModelEvent struct {
	name string
}

func (launchDownloadModelEvent) uiEvent() {}

type launchDownloadProgressEvent struct {
	current int64
	total   int64
}

func (launchDownloadProgressEvent) uiEvent()            {}
func (launchDownloadProgressEvent) CoalesceKey() string { return "launch.progress" }

type launchFatalErrorEvent struct {
	statusMsg string
	ttsDetail string
	onRetry   func()
	onSkip    func()
	onQuit    func()
}

func (launchFatalErrorEvent) uiEvent() {}

type launchAttentionHandlerEvent struct {
	fn func()
}

func (launchAttentionHandlerEvent) uiEvent() {}

type launchRequireAttentionEvent struct{}

func (launchRequireAttentionEvent) uiEvent() {}

// LaunchStateTracker manages the visual checklist and progress during application startup.
// All mutable UI state is owned exclusively by the UI thread via UIBus (zero view mutexes).
type LaunchStateTracker struct {
	window       fyne.Window
	bus          *UIBus
	tasks        *TaskRunner
	statusLabel  *widget.Label
	stepConfig   *widget.Label
	stepAudio    *widget.Label
	stepTTS      *widget.Label
	progress     *widget.ProgressBarInfinite
	downloadProg *widget.ProgressBar
	actionBox    *fyne.Container
	retryBtn     *widget.Button
	skipBtn      *widget.Button
	quitBtn      *widget.Button

	lastProgressNano atomic.Int64

	// UI-thread-owned state (only read/written on the Fyne UI thread via UIBus).
	downloadModel      string
	onRetryFn          func()
	onSkipFn           func()
	onQuitFn           func()
	onRequireAttention func()
	attentionNotified  bool
}

// NewLaunchWindow creates a centered launch status window.
func NewLaunchWindow(a fyne.App) (*LaunchStateTracker, fyne.Window) {
	w := a.NewWindow("TownCrier " + AppVersion + " — Launching")
	w.Resize(fyne.NewSize(480, 300))
	w.SetFixedSize(true)
	w.CenterOnScreen()

	title := widget.NewLabelWithStyle("TownCrier "+AppVersion, fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	sub := widget.NewLabelWithStyle("Local Neural TTS Stream Chat Reader", fyne.TextAlignCenter, fyne.TextStyle{Italic: true})

	dlProg := widget.NewProgressBar()
	dlProg.Hide()

	bus := NewUIBus()
	tasks := NewTaskRunner(context.Background(), bus)

	tracker := &LaunchStateTracker{
		window:       w,
		bus:          bus,
		tasks:        tasks,
		statusLabel:  widget.NewLabelWithStyle("Starting up subsystems...", fyne.TextAlignCenter, fyne.TextStyle{}),
		stepConfig:   widget.NewLabel("Reading configuration..."),
		stepAudio:    widget.NewLabel("Enumerating WASAPI playback devices..."),
		stepTTS:      widget.NewLabel("Loading neural TTS engine..."),
		progress:     widget.NewProgressBarInfinite(),
		downloadProg: dlProg,
	}
	tracker.statusLabel.Truncation = fyne.TextTruncateEllipsis
	tracker.stepConfig.Truncation = fyne.TextTruncateEllipsis
	tracker.stepAudio.Truncation = fyne.TextTruncateEllipsis
	tracker.stepTTS.Truncation = fyne.TextTruncateEllipsis

	tracker.retryBtn = widget.NewButtonWithIcon("Retry Download", theme.ViewRefreshIcon(), func() {
		retry := tracker.onRetryFn
		if retry != nil {
			tracker.actionBox.Hide()
			tracker.downloadProg.Hide()
			tracker.progress.Show()
			tracker.progress.Start()
			tracker.stepTTS.SetText("Loading neural TTS engine...")
			tracker.tasks.Run(func(context.Context) UIEvent {
				retry()
				return nil
			})
		}
	})
	tracker.retryBtn.Importance = widget.HighImportance

	tracker.skipBtn = widget.NewButtonWithIcon("Skip & Launch App", theme.MediaSkipNextIcon(), func() {
		skip := tracker.onSkipFn
		if skip != nil {
			tracker.actionBox.Hide()
			tracker.downloadProg.Hide()
			tracker.progress.Show()
			tracker.progress.Start()
			tracker.stepTTS.SetText("Skipping failed model & launching app...")
			tracker.tasks.Run(func(context.Context) UIEvent {
				skip()
				return nil
			})
		}
	})

	tracker.quitBtn = widget.NewButtonWithIcon("Quit", theme.CancelIcon(), func() {
		if tracker.onQuitFn != nil {
			tracker.onQuitFn()
		}
	})

	tracker.actionBox = container.NewCenter(container.NewHBox(tracker.retryBtn, tracker.skipBtn, tracker.quitBtn))
	tracker.actionBox.Hide()

	tracker.subscribeEvents()

	content := container.NewVBox(
		title,
		sub,
		tracker.progress,
		tracker.downloadProg,
		tracker.statusLabel,
		NewDivider(2),
		tracker.stepConfig,
		tracker.stepAudio,
		tracker.stepTTS,
		tracker.actionBox,
	)

	w.SetContent(content)
	w.SetOnClosed(tracker.Close)
	return tracker, w
}

func (t *LaunchStateTracker) subscribeEvents() {
	t.bus.SubscribeAll(func(ev UIEvent) {
		switch e := ev.(type) {
		case launchConfigStatusEvent:
			if e.done {
				t.stepConfig.SetText("Configuration: " + e.detail)
			} else {
				t.stepConfig.SetText("Warning: Configuration: " + e.detail)
			}
		case launchAudioStatusEvent:
			if e.done {
				t.stepAudio.SetText("Audio Playback: " + e.detail)
			} else {
				t.stepAudio.SetText("Warning: Audio Playback: " + e.detail)
			}
		case launchTTSStatusEvent:
			t.downloadProg.Hide()
			if !t.progress.Visible() {
				t.progress.Show()
			}
			if e.done {
				t.stepTTS.SetText("Neural TTS: " + e.detail)
			} else {
				t.stepTTS.SetText("Error: Neural TTS: " + e.detail)
			}
		case launchBannerEvent:
			t.statusLabel.SetText(e.msg)
		case launchAttentionHandlerEvent:
			t.onRequireAttention = e.fn
		case launchDownloadModelEvent:
			t.downloadModel = e.name
			t.notifyAttentionOnce()
		case launchRequireAttentionEvent:
			t.notifyAttentionOnce()
		case launchDownloadProgressEvent:
			modelName := t.downloadModel
			if modelName == "" {
				modelName = "Voice"
			}
			curMB := float64(e.current) / (1024 * 1024)
			totMB := float64(e.total) / (1024 * 1024)
			ratio := 0.0
			if e.total > 0 {
				ratio = min(float64(e.current)/float64(e.total), 1.0)
			}
			if t.progress.Visible() {
				t.progress.Stop()
				t.progress.Hide()
			}
			if !t.downloadProg.Visible() {
				t.downloadProg.Show()
			}
			t.downloadProg.SetValue(ratio)
			t.statusLabel.SetText(fmt.Sprintf("Downloading & extracting %s models... %.1f / %.1f MB", modelName, curMB, totMB))
			t.stepTTS.SetText(fmt.Sprintf("TTS (%s): Downloading (%.0f%%)...", modelName, ratio*100))
			t.notifyAttentionOnce()
		case launchFatalErrorEvent:
			t.onRetryFn = e.onRetry
			t.onSkipFn = e.onSkip
			t.onQuitFn = e.onQuit
			t.progress.Stop()
			t.progress.Hide()
			t.downloadProg.Hide()
			if e.onSkip != nil {
				t.skipBtn.Show()
			} else {
				t.skipBtn.Hide()
			}
			t.statusLabel.SetText(e.statusMsg)
			t.stepTTS.SetText("Error: Neural TTS: " + e.ttsDetail)
			t.actionBox.Show()
			if t.onRequireAttention != nil {
				t.onRequireAttention()
			}
		}
	})
}

func (t *LaunchStateTracker) notifyAttentionOnce() {
	if t.onRequireAttention != nil && !t.attentionNotified {
		t.attentionNotified = true
		t.onRequireAttention()
	}
}

// Close releases the tracker's UIBus and cancels any pending launch retry tasks.
func (t *LaunchStateTracker) Close() {
	if t == nil {
		return
	}
	if t.tasks != nil {
		t.tasks.Close()
	}
	if t.bus != nil {
		t.bus.Close()
	}
}

// SetConfigStatus updates the configuration step message.
func (t *LaunchStateTracker) SetConfigStatus(done bool, detail string) {
	if t == nil || t.bus == nil {
		return
	}
	t.bus.Emit(launchConfigStatusEvent{done: done, detail: detail})
}

// SetAudioStatus updates the audio subsystem step message.
func (t *LaunchStateTracker) SetAudioStatus(done bool, detail string) {
	if t == nil || t.bus == nil {
		return
	}
	t.bus.Emit(launchAudioStatusEvent{done: done, detail: detail})
}

// SetDownloadModel sets the display name of the model currently being downloaded
// and requests user attention before the download request begins.
func (t *LaunchStateTracker) SetDownloadModel(name string) {
	if t == nil || t.bus == nil {
		return
	}
	t.bus.Emit(launchDownloadModelEvent{name: name})
}

// RequireAttention invokes the registered attention callback on the UI thread at most once per download cycle.
func (t *LaunchStateTracker) RequireAttention() {
	if t == nil || t.bus == nil {
		return
	}
	t.bus.Emit(launchRequireAttentionEvent{})
}

// SetOnRequireAttention registers a callback invoked on the UI thread when startup
// needs user attention (such as downloading a missing model or presenting a fatal error).
func (t *LaunchStateTracker) SetOnRequireAttention(fn func()) {
	if t == nil || t.bus == nil {
		return
	}
	t.bus.Emit(launchAttentionHandlerEvent{fn: fn})
}

// SetTTSStatus updates the neural TTS engine step message.
func (t *LaunchStateTracker) SetTTSStatus(done bool, detail string) {
	if t == nil || t.bus == nil {
		return
	}
	t.bus.Emit(launchTTSStatusEvent{done: done, detail: detail})
}

// SetDownloadProgress switches to the determinate progress bar and updates MB progress at up to 20 Hz.
func (t *LaunchStateTracker) SetDownloadProgress(current, total int64) {
	if t == nil || t.bus == nil {
		return
	}
	nowNano := time.Now().UnixNano()
	prev := t.lastProgressNano.Load()
	if current < total && prev > 0 && nowNano-prev < int64(50*time.Millisecond) {
		return
	}
	t.lastProgressNano.Store(nowNano)
	t.bus.Emit(launchDownloadProgressEvent{current: current, total: total})
}

// ShowFatalError halts startup on the launch window and presents Retry / Skip / Quit buttons.
func (t *LaunchStateTracker) ShowFatalError(statusMsg string, ttsDetail string, onRetry func(), onSkip func(), onQuit func()) {
	if t == nil || t.bus == nil {
		return
	}
	t.bus.Emit(launchFatalErrorEvent{
		statusMsg: statusMsg,
		ttsDetail: ttsDetail,
		onRetry:   onRetry,
		onSkip:    onSkip,
		onQuit:    onQuit,
	})
}

// SetStatus updates the central status banner message.
func (t *LaunchStateTracker) SetStatus(msg string) {
	if t == nil || t.bus == nil {
		return
	}
	t.bus.Emit(launchBannerEvent{msg: msg})
}
