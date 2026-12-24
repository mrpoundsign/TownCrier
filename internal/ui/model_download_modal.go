package ui

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type modelDownloadProgressEvent struct {
	hasTotal bool
	ratio    float64
	text     string
}

func (modelDownloadProgressEvent) uiEvent()            {}
func (modelDownloadProgressEvent) CoalesceKey() string { return "model_download.progress" }

// ModelDownloadModal manages a blocking modal dialog overlay shown during voice model downloads.
// It intercepts all mouse and keyboard interactions across the parent window until downloading
// and extracting finish, fail, or are cancelled.
type ModelDownloadModal struct {
	bus            *UIBus
	tasks          *TaskRunner
	win            fyne.Window
	dlg            dialog.Dialog
	titleLbl       *widget.Label
	stepLbl        *widget.Label
	progress       *widget.ProgressBar
	progressLbl    *widget.Label
	noticeLbl      *widget.Label
	cancelBtn      *widget.Button
	onCancel       func()
	lastUpdateNano atomic.Int64
	dismissed      atomic.Bool
	cancelling     atomic.Bool
}

// NewModelDownloadModal constructs and displays a modal download dialog attached to the given window.
func NewModelDownloadModal(win fyne.Window, initialModelName string, initialSizeMB int, onCancel func()) *ModelDownloadModal {
	bus := NewUIBus()
	m := &ModelDownloadModal{
		bus:      bus,
		tasks:    NewTaskRunner(context.Background(), bus),
		win:      win,
		onCancel: onCancel,
	}
	bus.SubscribeAll(func(ev UIEvent) {
		if m.dismissed.Load() {
			return
		}
		if pe, ok := ev.(modelDownloadProgressEvent); ok {
			if m.progress != nil && pe.hasTotal {
				m.progress.SetValue(pe.ratio)
			}
			if m.progressLbl != nil {
				m.progressLbl.SetText(pe.text)
			}
		}
	})

	m.titleLbl = widget.NewLabelWithStyle("Downloading Voice Model Files", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	stepText := fmt.Sprintf("Downloading %s (~%d MB)...", initialModelName, initialSizeMB)
	if initialSizeMB <= 0 {
		stepText = fmt.Sprintf("Downloading %s...", initialModelName)
	}
	m.stepLbl = widget.NewLabelWithStyle(stepText, fyne.TextAlignCenter, fyne.TextStyle{})
	m.stepLbl.Wrapping = fyne.TextWrapWord

	m.progress = widget.NewProgressBar()
	m.progress.Min = 0.0
	m.progress.Max = 1.0
	m.progress.SetValue(0.0)

	m.progressLbl = widget.NewLabelWithStyle("Starting download...", fyne.TextAlignCenter, fyne.TextStyle{Italic: true})

	m.noticeLbl = widget.NewLabelWithStyle("TownCrier settings and navigation are paused until downloads finish.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true})
	m.noticeLbl.Wrapping = fyne.TextWrapWord

	m.cancelBtn = widget.NewButtonWithIcon("Cancel Download", theme.CancelIcon(), func() {
		if m.dismissed.Load() || !m.cancelling.CompareAndSwap(false, true) {
			return
		}
		cancelFn := m.onCancel
		m.cancelBtn.Disable()
		m.cancelBtn.SetText("Cancelling download...")
		m.stepLbl.SetText("Cancelling download and cleaning up temporary files...")

		if cancelFn != nil {
			m.tasks.Run(func(context.Context) UIEvent {
				cancelFn()
				return nil
			})
		}
	})

	icon := widget.NewIcon(theme.DownloadIcon())
	header := container.NewHBox(icon, m.titleLbl)
	headerCenter := container.NewCenter(header)

	content := container.NewVBox(
		headerCenter,
		widget.NewSeparator(),
		m.stepLbl,
		m.progress,
		m.progressLbl,
		widget.NewSeparator(),
		m.noticeLbl,
		container.NewCenter(m.cancelBtn),
	)

	padded := container.NewPadded(content)

	if win != nil {
		m.dlg = dialog.NewCustomWithoutButtons("Voice Model Downloader", padded, win)
		m.dlg.Resize(fyne.NewSize(460, 260))
		m.dlg.Show()
	}

	return m
}

// SetStep updates the current step description and resets the progress bar for a new model pack.
func (m *ModelDownloadModal) SetStep(currentStep, totalSteps int, modelName string, sizeMB int) {
	if m.dismissed.Load() || m.cancelling.Load() {
		return
	}

	var stepText string
	if totalSteps > 1 {
		if sizeMB > 0 {
			stepText = fmt.Sprintf("Model %d of %d: Downloading %s (~%d MB)...", currentStep, totalSteps, modelName, sizeMB)
		} else {
			stepText = fmt.Sprintf("Model %d of %d: Downloading %s...", currentStep, totalSteps, modelName)
		}
	} else {
		if sizeMB > 0 {
			stepText = fmt.Sprintf("Downloading %s (~%d MB)...", modelName, sizeMB)
		} else {
			stepText = fmt.Sprintf("Downloading %s...", modelName)
		}
	}

	m.bus.Post(func() {
		if m.dismissed.Load() || m.cancelling.Load() {
			return
		}
		if m.stepLbl != nil {
			m.stepLbl.SetText(stepText)
		}
		if m.progress != nil {
			m.progress.SetValue(0.0)
		}
		if m.progressLbl != nil {
			m.progressLbl.SetText("Connecting to server...")
		}
	})
}

// UpdateProgress updates the progress bar and byte progress label at up to ~30 Hz.
func (m *ModelDownloadModal) UpdateProgress(current, total int64) {
	if m.dismissed.Load() || m.cancelling.Load() {
		return
	}

	nowNano := time.Now().UnixNano()
	lastNano := m.lastUpdateNano.Load()
	// Throttle UI refreshes to ~30Hz (33ms) unless completed (including unknown-length streams where total <= 0)
	if (total <= 0 || current < total) && nowNano-lastNano < int64(33*time.Millisecond) {
		return
	}
	m.lastUpdateNano.Store(nowNano)

	ratio := 0.0
	var text string
	if total > 0 {
		ratio = float64(current) / float64(total)
		if ratio > 1.0 {
			ratio = 1.0
		}
		curMB := float64(current) / (1024 * 1024)
		totMB := float64(total) / (1024 * 1024)
		pct := int(ratio * 100)
		text = fmt.Sprintf("%.1f / %.1f MB (%d%%)", curMB, totMB, pct)
	} else {
		curMB := float64(current) / (1024 * 1024)
		text = fmt.Sprintf("%.1f MB downloaded", curMB)
	}

	m.bus.Emit(modelDownloadProgressEvent{
		hasTotal: total > 0,
		ratio:    ratio,
		text:     text,
	})
}

// Dismiss closes and dismisses the modal dialog thread-safely.
func (m *ModelDownloadModal) Dismiss() {
	if !m.dismissed.CompareAndSwap(false, true) {
		return
	}
	dlg := m.dlg
	if dlg != nil && m.bus != nil {
		m.bus.Post(func() {
			dlg.Hide()
			if m.tasks != nil {
				m.tasks.Close()
			}
			m.bus.Close()
		})
		return
	}
	if m.tasks != nil {
		m.tasks.Close()
	}
	if m.bus != nil {
		m.bus.Close()
	}
}

// IsDismissed reports whether the modal has been dismissed.
func (m *ModelDownloadModal) IsDismissed() bool {
	return m.dismissed.Load()
}

// IsCancelling reports whether user clicked cancel.
func (m *ModelDownloadModal) IsCancelling() bool {
	return m.cancelling.Load()
}
