//go:build !windows

package ui

import (
	"net/url"
	"path/filepath"

	"fyne.io/fyne/v2"
)

func openExternalURLPlatform(u *url.URL) error {
	if appInst := fyne.CurrentApp(); appInst != nil {
		return appInst.OpenURL(u)
	}
	return nil
}

func openLocalPathPlatform(path string) error {
	u := &url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(filepath.Clean(path)),
	}
	return openExternalURLPlatform(u)
}
