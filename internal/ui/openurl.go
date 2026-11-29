package ui

import (
	"errors"
	"net/url"
	"strings"
)

var (
	openExternalURLFn = openExternalURLPlatform
	openLocalPathFn   = openLocalPathPlatform
)

// openExternalURL opens an external URL using the OS shell handler so Windows
// honors modern "Apps for websites" and PWA associations.
func openExternalURL(u *url.URL) error {
	if u == nil || strings.TrimSpace(u.String()) == "" {
		return errors.New("external URL is empty")
	}
	return openExternalURLFn(u)
}

// openLocalPath opens a local directory or file path in the OS file manager/shell.
func openLocalPath(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return errors.New("local path is empty")
	}
	return openLocalPathFn(trimmed)
}

// resolveWindowsShellTarget translates a parsed URL into a target string suitable
// for Win32 ShellExecuteW, converting file:// URIs to native Windows paths.
func resolveWindowsShellTarget(u *url.URL) (string, error) {
	if u == nil {
		return "", errors.New("external URL is nil")
	}
	if strings.EqualFold(u.Scheme, "file") {
		var p string
		switch {
		case len(u.Host) == 2 && u.Host[1] == ':':
			p = u.Host + u.Path
		case u.Host == "" && len(u.Path) >= 3 && u.Path[0] == '/' && u.Path[2] == ':':
			p = u.Path[1:]
		default:
			p = u.Path
		}
		p = strings.ReplaceAll(strings.TrimSpace(p), "/", "\\")
		if p == "" {
			return "", errors.New("file URL resolved to empty path")
		}
		return p, nil
	}
	target := strings.TrimSpace(u.String())
	if target == "" {
		return "", errors.New("external URL is empty")
	}
	return target, nil
}
