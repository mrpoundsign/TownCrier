package ui

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// SBImportDialog presents an interactive preview modal for importing Streamer.bot `.sb` (`SBE1`)
// files or pasted export strings into TownCrier's Bot Automation configuration.
type SBImportDialog struct {
	window     fyne.Window
	session    *app.Session
	onImported func(streamerbot.ApplySummary)
	onStatus   func(string)

	dlg dialog.Dialog

	pasteEntry *widget.Entry
	sourceLbl  *widget.Label
	errorBox   *fyne.Container

	previewSection *fyne.Container
	metaLbl        *widget.Label
	summaryBox     *fyne.Container
	actionsListBox *fyne.Container

	enableCommandsChk   *widget.Check
	enableBotChk        *widget.Check
	enableRiskyStepsChk *widget.Check
	importBtn           *widget.Button

	result                *streamerbot.MappingResult
	selectedActions       map[int]bool
	actionChecks          map[int]*widget.Check
	standaloneCmdChk      *widget.Check
	standaloneTimerChk    *widget.Check
	includeStandaloneC    bool
	includeStandaloneT    bool
	suppressSelectionSync bool
}

// NewSBImportDialog constructs a Streamer.bot `.sb` import preview dialog bound to session.
func NewSBImportDialog(
	win fyne.Window,
	session *app.Session,
	onImported func(streamerbot.ApplySummary),
	onStatus func(string),
) *SBImportDialog {
	d := &SBImportDialog{
		window:             win,
		session:            session,
		onImported:         onImported,
		onStatus:           onStatus,
		selectedActions:    make(map[int]bool),
		actionChecks:       make(map[int]*widget.Check),
		includeStandaloneC: true,
		includeStandaloneT: true,
	}
	d.build()
	return d
}

// Result returns the most recently parsed MappingResult, or nil if no export has been loaded.
func (d *SBImportDialog) Result() *streamerbot.MappingResult {
	return d.result
}

// Show displays the modal dialog on the bound window.
func (d *SBImportDialog) Show() {
	if d.dlg == nil {
		return
	}
	d.dlg.Show()
}

// LoadPayload decodes raw Streamer.bot `.sb` / `SBE1` / JSON text and updates the preview list
// without modifying Session configuration.
func (d *SBImportDialog) LoadPayload(raw string) error {
	pkg, err := streamerbot.DecodeString(raw)
	if err != nil {
		d.result = nil
		clear(d.selectedActions)
		clear(d.actionChecks)
		d.standaloneCmdChk = nil
		d.standaloneTimerChk = nil
		d.setError(err.Error())
		d.refreshPreview()
		return err
	}

	d.setError("")
	opts := streamerbot.MapOptions{}
	if d.session != nil {
		opts.CSharpPluginUUID = d.session.CSharpSidecarPluginUUID()
	}
	d.result = streamerbot.MapPackage(pkg, opts)
	clear(d.selectedActions)
	clear(d.actionChecks)
	d.standaloneCmdChk = nil
	d.standaloneTimerChk = nil
	for i, item := range d.result.Actions {
		switch item.Status {
		case streamerbot.StatusSupported, streamerbot.StatusPartial:
			d.selectedActions[i] = true
		default:
			d.selectedActions[i] = false
		}
	}
	d.includeStandaloneC = len(d.result.StandaloneCommands) > 0
	d.includeStandaloneT = len(d.result.StandaloneTimers) > 0
	if d.enableRiskyStepsChk != nil {
		d.enableRiskyStepsChk.SetChecked(false)
	}
	d.refreshPreview()
	return nil
}

// Apply commits the currently selected actions, commands, triggers, and timers to Session.
func (d *SBImportDialog) Apply() (streamerbot.ApplySummary, error) {
	if d.result == nil {
		return streamerbot.ApplySummary{}, errors.New("load a Streamer.bot export before importing")
	}
	if d.selectedCount() == 0 {
		return streamerbot.ApplySummary{}, errors.New("select at least one action, command, or timer to import")
	}

	sel := streamerbot.ImportSelection{
		SelectedActionIndices:          d.selectedActions,
		IncludeStandaloneCommands:      d.includeStandaloneC,
		IncludeStandaloneTimers:        d.includeStandaloneT,
		EnableImportedCommands:         d.enableCommandsChk != nil && d.enableCommandsChk.Checked,
		EnableImportedNetworkAndFileIO: d.enableRiskyStepsChk != nil && d.enableRiskyStepsChk.Checked,
		EnableBotEngine:                d.enableBotChk != nil && d.enableBotChk.Checked,
	}

	var summary streamerbot.ApplySummary
	if d.session != nil {
		err := d.session.UpdateConfig(func(c *config.Config) {
			summary = streamerbot.ApplySelection(&c.Bot, d.result, sel)
		})
		if err != nil {
			d.setError("Failed to save imported configuration: " + err.Error())
			return summary, err
		}
	} else {
		tmp := config.DefaultBotAutomationConfig()
		summary = streamerbot.ApplySelection(&tmp, d.result, sel)
	}

	if d.onImported != nil {
		d.onImported(summary)
	}
	if d.onStatus != nil {
		msg := fmt.Sprintf("Imported %d Streamer.bot action(s), %d command(s), %d trigger(s), %d timer(s)",
			summary.ActionsAdded, summary.CommandsAdded, summary.TriggersAdded, summary.TimersAdded)
		if summary.ScriptsAdded > 0 {
			msg += fmt.Sprintf(", %d C# script(s)", summary.ScriptsAdded)
		}
		if summary.CSharpSkipped > 0 {
			msg += fmt.Sprintf(" (%d C# step(s) flagged for sidecar/manual port)", summary.CSharpSkipped)
		}
		if summary.QuarantinedSteps > 0 {
			msg += fmt.Sprintf(" (%d HTTP/File I/O step(s) imported disabled for review)", summary.QuarantinedSteps)
		}
		d.onStatus(msg)
	}
	if d.dlg != nil {
		d.dlg.Hide()
	}
	return summary, nil
}

func (d *SBImportDialog) build() {
	d.sourceLbl = widget.NewLabel("Choose a .sb / .json export file or paste a Streamer.bot export string below.")
	d.sourceLbl.Wrapping = fyne.TextWrapWord

	d.pasteEntry = widget.NewMultiLineEntry()
	d.pasteEntry.SetPlaceHolder("Paste Streamer.bot export string (SBAE / SBE1 / U0JBR... / U0JFM... / H4sI...) or raw JSON here...")
	d.pasteEntry.SetMinRowsVisible(4)
	d.pasteEntry.Wrapping = fyne.TextWrapBreak

	browseBtn := widget.NewButtonWithIcon("Browse .sb / .json…", theme.FolderOpenIcon(), func() {
		d.openFilePicker()
	})
	previewBtn := widget.NewButtonWithIcon("Preview Export", theme.SearchIcon(), func() {
		if d.pasteEntry == nil {
			return
		}
		_ = d.LoadPayload(d.pasteEntry.Text)
	})
	previewBtn.Importance = widget.MediumImportance

	clearBtn := widget.NewButton("Clear", func() {
		if d.pasteEntry != nil {
			d.pasteEntry.SetText("")
		}
		if d.sourceLbl != nil {
			d.sourceLbl.SetText("Choose a .sb / .json export file or paste a Streamer.bot export string below.")
		}
		d.result = nil
		clear(d.selectedActions)
		clear(d.actionChecks)
		d.standaloneCmdChk = nil
		d.standaloneTimerChk = nil
		d.setError("")
		d.refreshPreview()
	})

	d.errorBox = container.NewVBox()
	d.errorBox.Hide()

	sourceBar := container.NewHBox(browseBtn, layout.NewSpacer(), clearBtn, container.NewThemeOverride(previewBtn, sharedSkyButtonTheme))
	sourceSection := container.NewVBox(
		d.sourceLbl,
		sourceBar,
		d.pasteEntry,
		d.errorBox,
	)

	d.metaLbl = widget.NewLabel("")
	d.metaLbl.Wrapping = fyne.TextWrapWord
	d.summaryBox = container.NewHBox()
	d.actionsListBox = container.NewVBox()

	selSupportedBtn := widget.NewButton("Select Supported", func() {
		d.selectByMode("supported")
	})
	selAllBtn := widget.NewButton("Select All", func() {
		d.selectByMode("all")
	})
	selNoneBtn := widget.NewButton("Select None", func() {
		d.selectByMode("none")
	})
	selectionBar := container.NewHBox(
		widget.NewLabelWithStyle("Preview Actions", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		layout.NewSpacer(),
		selSupportedBtn,
		selAllBtn,
		selNoneBtn,
	)

	listScroll := container.NewVScroll(d.actionsListBox)
	listScroll.SetMinSize(fyne.NewSize(740, 260))

	d.previewSection = container.NewBorder(
		container.NewVBox(
			d.metaLbl,
			d.summaryBox,
			selectionBar,
		),
		nil, nil, nil,
		listScroll,
	)
	d.previewSection.Hide()

	d.enableCommandsChk = widget.NewCheck("Enable imported commands immediately", nil)
	d.enableCommandsChk.SetChecked(false)

	d.enableRiskyStepsChk = widget.NewCheck("Enable imported HTTP & File I/O steps (trusted export)", nil)
	d.enableRiskyStepsChk.SetChecked(false)
	d.enableRiskyStepsChk.Hide()

	botEnabled := d.session != nil && d.session.Config().Bot.Enabled
	d.enableBotChk = widget.NewCheck("Enable Bot Automation engine", nil)
	d.enableBotChk.SetChecked(!botEnabled)
	if botEnabled {
		d.enableBotChk.Hide()
	}

	cancelBtn := widget.NewButton("Cancel", func() {
		if d.dlg != nil {
			d.dlg.Hide()
		}
	})
	d.importBtn = widget.NewButtonWithIcon("Import Selected (0)", theme.ConfirmIcon(), func() {
		_, _ = d.Apply()
	})
	d.importBtn.Importance = widget.HighImportance
	d.importBtn.Disable()

	footerSep := canvas.NewRectangle(colorCardHeaderSep)
	footerSep.SetMinSize(fyne.NewSize(1, 1))
	footerChecks := container.NewVBox(
		container.NewHBox(d.enableCommandsChk, d.enableBotChk),
		d.enableRiskyStepsChk,
	)
	footer := container.NewVBox(
		newPaddingBox(0, 6, 0, 4, footerSep),
		container.NewBorder(nil, nil, footerChecks, container.NewHBox(cancelBtn, d.importBtn)),
	)

	body := newPaddingBox(10, 8, 10, 8, container.NewBorder(sourceSection, footer, nil, nil, d.previewSection))
	if d.window != nil {
		d.dlg = dialog.NewCustomWithoutButtons("Import Streamer.bot Export (.sb / SBAE / SBE1)", body, d.window)
		d.dlg.Resize(fyne.NewSize(820, 640))
	}
}

func (d *SBImportDialog) openFilePicker() {
	if d.window == nil {
		return
	}
	openDlg := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
		if err != nil {
			d.setError("Failed to open file: " + err.Error())
			return
		}
		if reader == nil {
			return
		}
		defer func() { _ = reader.Close() }()

		raw, readErr := io.ReadAll(io.LimitReader(reader, 16<<20))
		if readErr != nil {
			d.setError("Failed to read file: " + readErr.Error())
			return
		}
		name := reader.URI().Name()
		if name == "" {
			name = reader.URI().Path()
		}
		if d.sourceLbl != nil && name != "" {
			d.sourceLbl.SetText("Loaded file: " + name)
		}
		text := string(raw)
		if d.pasteEntry != nil {
			d.pasteEntry.SetText(text)
		}
		_ = d.LoadPayload(text)
	}, d.window)
	openDlg.SetFilter(storage.NewExtensionFileFilter([]string{".sb", ".json", ".txt"}))
	openDlg.Resize(fyne.NewSize(720, 500))
	openDlg.Show()
}

func (d *SBImportDialog) setError(msg string) {
	if d.errorBox == nil {
		return
	}
	clean := strings.TrimSpace(msg)
	if clean == "" {
		d.errorBox.Objects = nil
		d.errorBox.Hide()
		d.errorBox.Refresh()
		return
	}
	d.errorBox.Objects = []fyne.CanvasObject{NewCalloutBanner(clean, badgeRose)}
	d.errorBox.Show()
	d.errorBox.Refresh()
}

func (d *SBImportDialog) selectByMode(mode string) {
	if d.result == nil {
		return
	}
	d.suppressSelectionSync = true
	for i, item := range d.result.Actions {
		var checked bool
		switch mode {
		case "all":
			checked = true
		case "supported":
			checked = item.Status == streamerbot.StatusSupported || item.Status == streamerbot.StatusPartial
		case "none":
			checked = false
		}
		d.selectedActions[i] = checked
		if chk, ok := d.actionChecks[i]; ok {
			chk.SetChecked(checked)
		}
	}
	d.includeStandaloneC = mode != "none" && len(d.result.StandaloneCommands) > 0
	d.includeStandaloneT = mode != "none" && len(d.result.StandaloneTimers) > 0
	if d.standaloneCmdChk != nil {
		d.standaloneCmdChk.SetChecked(d.includeStandaloneC)
	}
	if d.standaloneTimerChk != nil {
		d.standaloneTimerChk.SetChecked(d.includeStandaloneT)
	}
	d.suppressSelectionSync = false
	if d.enableRiskyStepsChk != nil {
		d.enableRiskyStepsChk.SetChecked(false)
	}
	d.updateImportButtonState()
}

func (d *SBImportDialog) selectedCounts() (selected, quarantined int) {
	if d.result == nil {
		return 0, 0
	}
	for i := range d.result.Actions {
		if d.selectedActions[i] {
			selected++
			quarantined += d.result.Actions[i].QuarantinedSteps
		}
	}
	if d.includeStandaloneC && len(d.result.StandaloneCommands) > 0 {
		selected++
	}
	if d.includeStandaloneT && len(d.result.StandaloneTimers) > 0 {
		selected++
	}
	return selected, quarantined
}

func (d *SBImportDialog) selectedCount() int {
	n, _ := d.selectedCounts()
	return n
}

func (d *SBImportDialog) updateImportButtonState() {
	if d.importBtn == nil || d.suppressSelectionSync {
		return
	}
	n, q := d.selectedCounts()
	d.importBtn.SetText(fmt.Sprintf("Import Selected (%d)", n))
	if n > 0 {
		d.importBtn.Enable()
	} else {
		d.importBtn.Disable()
	}
	if d.enableRiskyStepsChk != nil {
		if q > 0 {
			d.enableRiskyStepsChk.SetText(fmt.Sprintf("Enable %d imported HTTP & File I/O step(s) (trusted export)", q))
			d.enableRiskyStepsChk.Show()
		} else {
			d.enableRiskyStepsChk.SetChecked(false)
			d.enableRiskyStepsChk.Hide()
		}
	}
}

func (d *SBImportDialog) refreshPreview() {
	if d.previewSection == nil {
		return
	}
	if d.result == nil {
		d.previewSection.Hide()
		d.actionsListBox.Objects = nil
		d.actionsListBox.Refresh()
		d.updateImportButtonState()
		return
	}

	metaParts := make([]string, 0, 3)
	if name := strings.TrimSpace(d.result.Meta.Name); name != "" {
		metaParts = append(metaParts, name)
	}
	if author := strings.TrimSpace(d.result.Meta.Author); author != "" {
		metaParts = append(metaParts, "by "+author)
	}
	if sbVer := strings.TrimSpace(d.result.Meta.StreamerBotVersion); sbVer != "" {
		metaParts = append(metaParts, "Streamer.bot v"+sbVer)
	}
	if len(metaParts) == 0 {
		d.metaLbl.SetText("Decoded Streamer.bot Export")
	} else {
		d.metaLbl.SetText(strings.Join(metaParts, " • "))
	}

	s := d.result.Summary
	unsupportedLbl := fmt.Sprintf("%d Unsupported Steps", s.UnsupportedSteps)
	if s.UnsupportedSteps == 1 {
		unsupportedLbl = "1 Unsupported Step"
	}
	pills := []fyne.CanvasObject{
		NewBadgePill(fmt.Sprintf("%d Supported", s.SupportedActions), badgeEmerald),
		NewBadgePill(fmt.Sprintf("%d Partial", s.PartialActions), badgeAmber),
		NewBadgePill(fmt.Sprintf("%d C# Code", s.TotalCSharpScripts), badgeSky),
		NewBadgePill(unsupportedLbl, badgeRose),
	}
	if s.TotalCommands > 0 {
		pills = append(pills, NewBadgePill(fmt.Sprintf("%d Commands", s.TotalCommands), badgeSlate))
	}
	if s.TotalTriggers > 0 {
		pills = append(pills, NewBadgePill(fmt.Sprintf("%d Triggers", s.TotalTriggers), badgeSlate))
	}
	if s.TotalTimers > 0 {
		pills = append(pills, NewBadgePill(fmt.Sprintf("%d Timers", s.TotalTimers), badgeSlate))
	}
	d.summaryBox.Objects = pills
	d.summaryBox.Refresh()

	clear(d.actionChecks)
	d.standaloneCmdChk = nil
	d.standaloneTimerChk = nil
	cards := make([]fyne.CanvasObject, 0, len(d.result.Actions)+2)
	for i, item := range d.result.Actions {
		cards = append(cards, d.buildActionPreviewCard(i, item))
	}
	if len(d.result.StandaloneCommands) > 0 {
		chk := widget.NewCheck(fmt.Sprintf("Import %d Standalone Command(s)", len(d.result.StandaloneCommands)), nil)
		chk.Checked = d.includeStandaloneC
		chk.OnChanged = func(on bool) {
			if d.suppressSelectionSync {
				return
			}
			d.includeStandaloneC = on
			d.updateImportButtonState()
		}
		d.standaloneCmdChk = chk
		cards = append(cards, d.wrapPreviewCard(container.NewVBox(chk)))
	}
	if len(d.result.StandaloneTimers) > 0 {
		chk := widget.NewCheck(fmt.Sprintf("Import %d Standalone Timer(s)", len(d.result.StandaloneTimers)), nil)
		chk.Checked = d.includeStandaloneT
		chk.OnChanged = func(on bool) {
			if d.suppressSelectionSync {
				return
			}
			d.includeStandaloneT = on
			d.updateImportButtonState()
		}
		d.standaloneTimerChk = chk
		cards = append(cards, d.wrapPreviewCard(container.NewVBox(chk)))
	}
	if len(cards) == 0 {
		cards = append(cards, NewCalloutBanner("No actions found in this export.", badgeAmber))
	}

	d.actionsListBox.Objects = cards
	d.actionsListBox.Refresh()
	d.previewSection.Show()
	d.previewSection.Refresh()
	d.updateImportButtonState()
}

func (d *SBImportDialog) buildActionPreviewCard(idx int, item streamerbot.MappedActionItem) fyne.CanvasObject {
	chk := widget.NewCheck(item.Name, nil)
	chk.Checked = d.selectedActions[idx]
	chk.OnChanged = func(on bool) {
		if d.suppressSelectionSync {
			return
		}
		d.selectedActions[idx] = on
		if item.QuarantinedSteps > 0 && d.enableRiskyStepsChk != nil {
			d.enableRiskyStepsChk.SetChecked(false)
		}
		d.updateImportButtonState()
	}
	d.actionChecks[idx] = chk

	statusLbl, statusTone := sbStatusBadge(item.Status)
	headerRight := []fyne.CanvasObject{}
	if strings.TrimSpace(item.Group) != "" {
		headerRight = append(headerRight, NewBadgePill(item.Group, badgeSlate))
	}
	if item.HasCSharp && item.Status == streamerbot.StatusPartial {
		headerRight = append(headerRight, NewBadgePill("C# Code", badgeSky))
	}
	headerRight = append(headerRight, NewBadgePill(statusLbl, statusTone))

	header := container.NewBorder(nil, nil, chk, container.NewHBox(headerRight...))
	details := container.NewVBox()

	for _, tr := range item.TriggerReports {
		tLbl, tTone := sbStatusBadge(tr.Status)
		desc := tr.SourceName
		if tr.TargetSummary != "" {
			desc += " → " + tr.TargetSummary
		} else if tr.Note != "" {
			desc = tr.Note
		}
		lbl := widget.NewLabel("Trigger: " + desc)
		lbl.Wrapping = fyne.TextWrapWord
		details.Add(container.NewBorder(nil, nil, NewBadgePill(tLbl, tTone), nil, lbl))
	}

	for _, sa := range item.SubActionReports {
		sLbl, sTone := sbStatusBadge(sa.Status)
		desc := sa.SourceName
		switch {
		case sa.TargetKind != "" && sa.TargetKind != "csharp" && sa.Note != "":
			desc = fmt.Sprintf("%s → %s (%s)", sa.SourceName, sa.TargetKind, sa.Note)
		case sa.Note != "":
			desc = sa.Note
		case sa.TargetKind != "":
			desc = fmt.Sprintf("%s → %s", sa.SourceName, sa.TargetKind)
		}
		lbl := widget.NewLabel(fmt.Sprintf("%d. %s", sa.Index+1, desc))
		lbl.Wrapping = fyne.TextWrapWord
		details.Add(container.NewBorder(nil, nil, NewBadgePill(sLbl, sTone), nil, lbl))
	}

	return d.wrapPreviewCard(container.NewVBox(header, details))
}

func (d *SBImportDialog) wrapPreviewCard(content fyne.CanvasObject) fyne.CanvasObject {
	bg := canvas.NewRectangle(colorRowSurface)
	bg.CornerRadius = 8
	bg.StrokeColor = colorRowBorder
	bg.StrokeWidth = 1
	return container.NewStack(bg, newPaddingBox(10, 8, 10, 8, content))
}

func sbStatusBadge(st streamerbot.SupportStatus) (string, badgeTone) {
	switch st {
	case streamerbot.StatusSupported:
		return "Supported", badgeEmerald
	case streamerbot.StatusPartial:
		return "Partial", badgeAmber
	case streamerbot.StatusCSharp:
		return "C# Code", badgeSky
	default:
		return "Unsupported", badgeRose
	}
}
