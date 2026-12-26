package ui

import (
	"context"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"

	"github.com/mrpoundsign/appinstaller/pkg/updater"
	"github.com/mrpoundsign/appinstaller/pkg/updaterui"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// NewTownCrierUpdater returns a GitHub Releases Checker configured for mrpoundsign/TownCrier.
func NewTownCrierUpdater() *updater.Checker {
	return updater.NewChecker("mrpoundsign", "TownCrier")
}

var (
	reLinkedMarkdownImage = regexp.MustCompile(`\[!\[([^\]]*)\]\([^)]*\)\]\(([^)]*)\)`)
	reMarkdownImage       = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	reHTMLImageTag        = regexp.MustCompile(`(?i)<img\b[^>]*>`)
	reMultiBlankLines     = regexp.MustCompile(`\n{3,}`)
)

func isPipeTableLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return len(trimmed) >= 2 && strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|")
}

func lineContainsImage(line string) bool {
	return strings.Contains(line, "![") || reHTMLImageTag.MatchString(line)
}

func stripImagesFromLine(line string) string {
	cleaned := reLinkedMarkdownImage.ReplaceAllStringFunc(line, func(match string) string {
		parts := reLinkedMarkdownImage.FindStringSubmatch(match)
		if len(parts) == 3 && strings.TrimSpace(parts[1]) != "" {
			return "[" + parts[1] + "](" + parts[2] + ")"
		}
		return ""
	})
	cleaned = reMarkdownImage.ReplaceAllString(cleaned, "")
	cleaned = reHTMLImageTag.ReplaceAllString(cleaned, "")
	return strings.TrimRight(cleaned, " \t")
}

// sanitizeReleaseNotesForDialog strips Markdown images, HTML <img> tags, and image-containing
// Markdown pipe tables so Fyne's compact update dialog renders clean, readable text without
// clipped or broken images.
func sanitizeReleaseNotesForDialog(md string) string {
	normalized := strings.ReplaceAll(md, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(lines))

	for i := 0; i < len(lines); {
		if isPipeTableLine(lines[i]) {
			start := i
			hasImage := false
			for i < len(lines) && isPipeTableLine(lines[i]) {
				if lineContainsImage(lines[i]) {
					hasImage = true
				}
				i++
			}
			if !hasImage {
				for _, tblLine := range lines[start:i] {
					out = append(out, stripImagesFromLine(tblLine))
				}
			}
			continue
		}
		out = append(out, stripImagesFromLine(lines[i]))
		i++
	}

	joined := strings.Join(out, "\n")
	joined = reMultiBlankLines.ReplaceAllString(joined, "\n\n")
	return strings.TrimSpace(joined)
}

// ShowTownCrierUpdateDialog opens the Fyne Update Available dialog for a discovered release.
func ShowTownCrierUpdateDialog(parent fyne.Window, session *app.Session, rel *updater.ReleaseInfo) {
	if parent == nil || rel == nil {
		return
	}
	sanitizedRel := *rel
	sanitizedRel.Body = sanitizeReleaseNotesForDialog(rel.Body)
	checker := NewTownCrierUpdater()
	updaterui.ShowUpdateDialog(updaterui.DialogConfig{
		Parent:         parent,
		AppName:        "TownCrier",
		CurrentVersion: AppVersion,
		Release:        &sanitizedRel,
		Checker:        checker,
		OnSkipVersion: func(ver string) {
			if session != nil {
				_ = session.UpdateConfig(func(c *config.Config) {
					c.Update.SkippedVersion = ver
				})
			}
		},
		OnQuitApp: func() {
			if session != nil {
				_ = session.Close()
			}
			if a := fyne.CurrentApp(); a != nil {
				a.Quit()
			}
		},
	})
}

var (
	manualUpdateCheckInFlight atomic.Bool
	manualUpdateCheckEnabled  = true
)

// TriggerManualUpdateCheck queries GitHub Releases asynchronously and either notifies the user
// that TownCrier is up to date or opens the Update Available dialog.
func TriggerManualUpdateCheck(parent fyne.Window, session *app.Session, onStatus func(msg string)) {
	if !manualUpdateCheckEnabled {
		return
	}
	if !manualUpdateCheckInFlight.CompareAndSwap(false, true) {
		if onStatus != nil {
			onStatus("Update check already in progress...")
		}
		return
	}
	if onStatus != nil {
		onStatus("Checking GitHub Releases for updates...")
	}

	bus := NewUIBus()
	tasks := NewTaskRunner(context.Background(), bus)
	finish := func() {
		manualUpdateCheckInFlight.Store(false)
		tasks.Close()
		bus.Close()
	}
	tasks.Run(func(parentCtx context.Context) UIEvent {
		ctx, cancel := context.WithTimeout(parentCtx, 12*time.Second)
		defer cancel()

		checker := NewTownCrierUpdater()
		rel, isNewer, err := checker.CheckLatest(ctx, AppVersion)
		return uiPostEvent{
			fn: func() {
				defer finish()
				if err != nil {
					msg := "Warning: Update check failed: " + err.Error()
					if onStatus != nil {
						onStatus(msg)
					}
					return
				}
				if !isNewer || rel == nil {
					msg := "TownCrier " + AppVersion + " is up to date."
					if onStatus != nil {
						onStatus(msg)
					} else if parent != nil {
						dialog.ShowInformation("Up to Date", msg, parent)
					}
					return
				}

				if onStatus != nil {
					onStatus("↑ Update available: TownCrier v" + rel.Version)
				}
				ShowTownCrierUpdateDialog(parent, session, rel)
			},
			onDrop: finish,
		}
	})
}
