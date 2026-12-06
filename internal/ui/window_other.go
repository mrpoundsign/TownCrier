//go:build !windows

package ui

import "fyne.io/fyne/v2"

func isWindowMaximized(_ fyne.Window) bool {
	return false
}

func restoreMaximizedWindow(_ fyne.Window) {}

func maximizeWindow(_ fyne.Window) {}

func bringWindowToForeground(w fyne.Window) {
	BringWindowToForeground(w)
}

// BringWindowToForeground requests focus for the given Fyne window.
func BringWindowToForeground(w fyne.Window) {
	if w != nil {
		w.RequestFocus()
	}
}
