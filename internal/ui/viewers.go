package ui

import (
	"errors"
	"fmt"
	"image/color"
	"math"
	"sort"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// ViewersTabView provides chatter voice override management, nickname mapping, and ignore rules.
type ViewersTabView struct {
	window  fyne.Window
	session *app.Session

	searchEntry *ScrollPassEntry
	tableList   *fyne.Container
	onStatus    func(msg string)
	ttsEnabled  bool
}

// NewViewersTabView constructs a ViewersTabView.
func NewViewersTabView(w fyne.Window, session *app.Session) *ViewersTabView {
	ttsOn := true
	if session != nil {
		ttsOn = session.Config().TTS.Enabled
	}
	return &ViewersTabView{
		window:     w,
		session:    session,
		tableList:  container.NewVBox(),
		ttsEnabled: ttsOn,
	}
}

// SetStatusHandler registers a callback invoked when viewer overrides are added, edited, or deleted.
func (v *ViewersTabView) SetStatusHandler(fn func(msg string)) {
	v.onStatus = fn
}

func (v *ViewersTabView) setStatus(msg string) {
	fyne.Do(func() {
		if v.onStatus != nil {
			v.onStatus(msg)
		}
	})
}

// Build creates the Fyne CanvasObject for the Viewers tab.
func (v *ViewersTabView) Build() fyne.CanvasObject {
	v.searchEntry = NewScrollPassEntry()
	v.searchEntry.SetPlaceHolder("Search chatter overrides by name or ID...")
	v.searchEntry.OnChanged = func(s string) {
		v.refreshTable()
	}

	addBtn := widget.NewButtonWithIcon("Add Chatter Override", theme.ContentAddIcon(), func() {
		v.showEditDialog("", nil)
	})
	addBtn.Importance = widget.HighImportance

	topBar := container.NewBorder(nil, nil, widget.NewLabel("Search:"), nil, v.searchEntry)

	v.refreshTable()

	cfg := v.session.Config()
	totalCount := len(cfg.Viewers)
	allowedCount, ignoredCount := 0, 0
	for _, vc := range cfg.Viewers {
		if vc.Allowed {
			allowedCount++
		}
		if vc.Ignored {
			ignoredCount++
		}
	}
	statsRow := container.NewGridWithColumns(3,
		NewStatTile("Configured Overrides", strconv.Itoa(totalCount), "Chatter profiles saved", colorSkyBlue),
		NewStatTile("Always Allowed", strconv.Itoa(allowedCount), "Bypass filter restrictions", colorSuccessGreen),
		NewStatTile("Ignored / Muted", strconv.Itoa(ignoredCount), "Silenced from speech output", colorDangerRed),
	)

	listCard := NewSectionCard(
		"Chatter Voice & Moderation Overrides",
		"Assign custom neural voices, spoken nicknames, or allow/ignore rules per viewer across linked platforms",
		container.NewVBox(
			topBar,
			NewSubgroupBox(v.tableList),
			NewCalloutBanner("Voice Priority: Viewer Override > Event Voice > Platform Override > Global Default Voice. Click Edit on any row to link multiple platform accounts.", badgeSky),
		),
	)
	listCard.SetHeaderRight(addBtn)

	content := container.NewVBox(
		statsRow,
		listCard,
	)
	tableScroll := newPanelVScroll(content)
	v.searchEntry.SetParentScroll(tableScroll)

	return tableScroll
}

// Refresh reloads the viewer overrides table from active session configuration.
func (v *ViewersTabView) Refresh() {
	fyne.Do(func() {
		v.refreshTable()
	})
}

// SyncTTSState synchronizes the Viewers tab with TTS enabled state.
func (v *ViewersTabView) SyncTTSState(enabled bool) {
	v.ttsEnabled = enabled
	v.Refresh()
}

func viewerMatchesQuery(key string, vc config.ViewerConfig, query string) bool {
	if query == "" {
		return true
	}
	if strings.Contains(strings.ToLower(key), query) ||
		strings.Contains(strings.ToLower(vc.Nickname), query) ||
		strings.Contains(strings.ToLower(vc.UserID), query) {
		return true
	}
	for _, acc := range vc.EffectiveAccounts() {
		if strings.Contains(strings.ToLower(acc.Platform), query) ||
			strings.Contains(strings.ToLower(acc.UserID), query) {
			return true
		}
	}
	return false
}

func (v *ViewersTabView) refreshTable() {
	v.tableList.Objects = nil

	cfg := v.session.Config()
	query := ""
	if v.searchEntry != nil {
		query = strings.ToLower(strings.TrimSpace(v.searchEntry.Text))
	}

	var keys []string
	for k := range cfg.Viewers {
		vc := cfg.Viewers[k]
		if viewerMatchesQuery(k, vc, query) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	if len(keys) == 0 {
		v.tableList.Add(widget.NewLabelWithStyle("No viewer overrides configured.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true}))
		v.tableList.Refresh()
		return
	}

	for _, k := range keys {
		key := k
		vc := cfg.Viewers[key]
		row := v.buildViewerRow(key, vc)
		v.tableList.Add(row)
	}

	v.tableList.Refresh()
}

func formatViewerAccountsTitle(vc config.ViewerConfig) string {
	accs := vc.EffectiveAccounts()
	parts := make([]string, 0, len(accs))
	for _, acc := range accs {
		parts = append(parts, fmt.Sprintf("[%s] %s", strings.ToUpper(acc.Platform), acc.UserID))
	}
	title := strings.Join(parts, "  •  ")
	if title == "" {
		title = fmt.Sprintf("[%s] %s", strings.ToUpper(vc.Platform), vc.UserID)
	}
	if vc.Nickname != "" {
		title += fmt.Sprintf(" (Spoken as: %q)", vc.Nickname)
	}
	return title
}

func (v *ViewersTabView) effectiveBaseSpeed(platform string) float32 {
	if v.session == nil || v.session.Config() == nil {
		return 1.0
	}
	cfg := v.session.Config()
	if strings.TrimSpace(platform) != "" {
		_, _, _, _, _, _, spd := cfg.EffectiveChatRules(strings.ToLower(strings.TrimSpace(platform)))
		if spd > 0 {
			return spd
		}
	}
	if cfg.GlobalChatRules.DefaultSpeed > 0 {
		return cfg.GlobalChatRules.DefaultSpeed
	}
	return 1.0
}

func (v *ViewersTabView) buildViewerRow(key string, vc config.ViewerConfig) fyne.CanvasObject {
	title := formatViewerAccountsTitle(vc)

	statusText := ""
	if vc.Ignored {
		statusText = "Ignored"
	} else if vc.Allowed {
		statusText = "Allowed"
	}

	subtitle := ""
	if v.ttsEnabled {
		mult := vc.Speed
		if mult <= 0 {
			mult = 1.0
		}
		plat := vc.Platform
		if plat == "" && len(vc.Accounts) > 0 {
			plat = vc.Accounts[0].Platform
		}
		baseSpd := v.effectiveBaseSpeed(plat)
		effSpd := chat.ResolveEffectiveSpeed(baseSpd, mult)
		voiceName := cleanVoiceDisplayName(vc.Voice)
		if math.Abs(float64(effSpd-mult)) >= 0.005 {
			subtitle = fmt.Sprintf("Voice: %s  •  Speed: %.2fx (%.2fx effective)", voiceName, mult, effSpd)
		} else {
			subtitle = fmt.Sprintf("Voice: %s  •  Speed: %.2fx", voiceName, mult)
		}
		if statusText != "" && !vc.Allowed && !vc.Ignored {
			subtitle += "  •  " + statusText
		}
	} else if statusText != "" && !vc.Allowed && !vc.Ignored {
		subtitle = statusText
	}

	accs := vc.EffectiveAccounts()
	if len(accs) == 0 && vc.UserID != "" {
		accs = []config.ViewerAccount{{Platform: vc.Platform, UserID: vc.UserID}}
	}
	var titleObjs []fyne.CanvasObject
	for i, acc := range accs {
		if i > 0 {
			titleObjs = append(titleObjs, widget.NewLabel("•"))
		}
		ico := canvas.NewImageFromResource(platformIconResource(acc.Platform))
		ico.FillMode = canvas.ImageFillContain
		ico.SetMinSize(fyne.NewSize(16, 16))
		titleObjs = append(titleObjs, container.NewCenter(ico), widget.NewLabelWithStyle(acc.UserID, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}))
	}
	if vc.Nickname != "" {
		titleObjs = append(titleObjs, widget.NewLabel(fmt.Sprintf("(Spoken as: %q)", vc.Nickname)))
	}
	var rowTone badgeTone
	switch {
	case vc.Allowed:
		rowTone = badgeEmerald
		titleObjs = append(titleObjs, NewBadgePill("Allowed", badgeEmerald))
	case vc.Ignored:
		rowTone = badgeRose
		titleObjs = append(titleObjs, NewBadgePill("Ignored", badgeRose))
	default:
		rowTone = badgeSky
		titleObjs = append(titleObjs, NewBadgePill("Custom Voice", badgeSlate))
	}
	titleRow := container.NewHBox(titleObjs...)
	subTxt := canvas.NewText(subtitle, color.NRGBA{R: 0xE2, G: 0xE8, B: 0xF0, A: 0xFF})
	subTxt.TextSize = 13

	editBtn := widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		copyVC := vc
		v.showEditDialog(key, &copyVC)
	})
	editBtn.Importance = widget.MediumImportance

	deleteBtn := widget.NewButtonWithIcon("Delete", theme.DeleteIcon(), func() {
		dialog.ShowConfirm("Delete Override", "Remove voice override for "+title+"?", func(ok bool) {
			if !ok {
				return
			}
			v.deleteViewer(key)
		}, v.window)
	})
	deleteBtn.Importance = widget.MediumImportance

	btnGap := canvas.NewRectangle(color.Transparent)
	btnGap.SetMinSize(fyne.NewSize(10, 1))
	actions := container.NewCenter(container.NewHBox(
		editBtn,
		btnGap,
		container.NewThemeOverride(deleteBtn, &dangerButtonTheme{}),
	))
	info := container.NewVBox(titleRow, newPaddingBox(0, 2, 0, 0, subTxt))

	return NewAccentRowCard(container.NewBorder(nil, nil, info, actions), rowTone)
}

func (v *ViewersTabView) showEditDialog(existingKey string, existing *config.ViewerConfig) {
	isEdit := existing != nil

	var accounts []config.ViewerAccount
	if isEdit {
		accounts = append(accounts, existing.EffectiveAccounts()...)
	}

	accountsList := container.NewVBox()
	var refreshAccountsUI func()
	refreshAccountsUI = func() {
		accountsList.Objects = nil
		if len(accounts) == 0 {
			accountsList.Add(widget.NewLabelWithStyle("No linked platform accounts yet — enter one below.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}))
		} else {
			for i, acc := range accounts {
				idx := i
				accText := fmt.Sprintf("• [%s] %s", strings.ToUpper(acc.Platform), acc.UserID)
				rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
					accounts = append(accounts[:idx], accounts[idx+1:]...)
					refreshAccountsUI()
				})
				rmBtn.Importance = widget.LowImportance
				row := container.NewBorder(nil, nil, widget.NewLabelWithStyle(accText, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), rmBtn)
				accountsList.Add(row)
			}
		}
		accountsList.Refresh()
	}
	refreshAccountsUI()

	platformSelect := widget.NewSelect([]string{"twitch", "youtube", "kick", "tiktok"}, nil)
	platformSelect.SetSelected("twitch")
	if isEdit && len(accounts) == 1 && accounts[0].Platform == "twitch" {
		platformSelect.SetSelected("youtube")
	}

	userEntry := NewScrollPassEntry()
	userEntry.SetPlaceHolder("Username or User ID (no @ needed)")

	addAccount := func() bool {
		uid := strings.TrimLeft(strings.TrimSpace(userEntry.Text), "@")
		if uid == "" {
			return false
		}
		plat := strings.ToLower(strings.TrimSpace(platformSelect.Selected))
		if plat == "" {
			plat = "twitch"
		}
		for _, a := range accounts {
			if strings.EqualFold(a.Platform, plat) && strings.EqualFold(strings.TrimPrefix(a.UserID, "@"), uid) {
				userEntry.SetText("")
				return true
			}
		}
		accounts = append(accounts, config.ViewerAccount{
			Platform: plat,
			UserID:   uid,
		})
		userEntry.SetText("")
		refreshAccountsUI()
		return true
	}

	addAccBtn := widget.NewButtonWithIcon("Add Platform", theme.ContentAddIcon(), func() {
		_ = addAccount()
	})

	addAccountRow := container.NewBorder(
		nil,
		nil,
		platformSelect,
		addAccBtn,
		userEntry,
	)

	nickEntry := NewScrollPassEntry()
	nickEntry.SetPlaceHolder("Spoken nickname (leave blank for actual name)")

	cfg := v.session.Config()
	voiceLabels := tts.VoiceDisplayLabelsForModels(cfg.TTS.EffectiveEnabledModels())
	initVoice := tts.DefaultVoiceID
	if len(voiceLabels) > 0 {
		initVoice = tts.VoiceIDFromLabel(voiceLabels[0])
	}
	initSpeed := float32(1.0)

	ignoredCheck := widget.NewCheck("Ignore Chatter (silence completely)", nil)
	allowedCheck := widget.NewCheck("Always Allow (bypass bot filter)", nil)

	if isEdit {
		nickEntry.SetText(existing.Nickname)
		if existing.Voice != "" {
			initVoice = existing.Voice
		}
		if existing.Speed > 0 {
			initSpeed = existing.Speed
		}
		ignoredCheck.SetChecked(existing.Ignored)
		allowedCheck.SetChecked(existing.Allowed)
	}

	voiceField := NewVoiceSpeedField(
		v.window,
		v.session,
		"Select Chatter Voice & Speed",
		initVoice,
		initSpeed,
		nil,
		v.setStatus,
	)
	voiceField.SetBaseSpeedProvider(func() float32 {
		if len(accounts) > 0 {
			return v.effectiveBaseSpeed(accounts[0].Platform)
		}
		return v.effectiveBaseSpeed(platformSelect.Selected)
	})
	formElements := []fyne.CanvasObject{
		widget.NewLabelWithStyle("Linked Platform Accounts:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		accountsList,
		widget.NewLabel("Add Platform Username / Handle:"),
		addAccountRow,
		widget.NewSeparator(),
		widget.NewLabel("Spoken Nickname:"),
		nickEntry,
	}
	if v.ttsEnabled {
		formElements = append(formElements, container.NewBorder(nil, nil, widget.NewLabel("Assigned Voice & Speed:"), nil, voiceField.Container))
	}
	formElements = append(formElements, ignoredCheck, allowedCheck)
	form := container.NewVBox(formElements...)

	title := "Add Chatter Override"
	if isEdit {
		title = "Edit Chatter Override"
	}

	dlg := dialog.NewCustomConfirm(title, "Save", "Cancel", newPanelVScroll(form), func(confirmed bool) {
		if !confirmed {
			return
		}
		// Include any pending text typed into userEntry before Save was clicked
		if strings.TrimSpace(userEntry.Text) != "" {
			_ = addAccount()
		}
		if len(accounts) == 0 {
			dialog.ShowError(errors.New("at least one platform username or user ID is required"), v.window)
			return
		}

		primary := accounts[0]
		key := config.ViewerKey(primary.Platform, primary.UserID)

		vc := config.ViewerConfig{
			Platform: primary.Platform,
			UserID:   primary.UserID,
			Accounts: accounts,
			Voice:    voiceField.VoiceID(),
			Speed:    voiceField.Speed(),
			Nickname: strings.TrimSpace(nickEntry.Text),
			Ignored:  ignoredCheck.Checked,
			Allowed:  allowedCheck.Checked,
		}

		_ = v.session.UpdateConfig(func(cfg *config.Config) {
			if cfg.Viewers == nil {
				cfg.Viewers = make(map[string]config.ViewerConfig)
			}
			if existingKey != "" && existingKey != key {
				delete(cfg.Viewers, existingKey)
			}
			cfg.Viewers[key] = vc
		})

		v.refreshTable()
		v.setStatus("✓ Saved override for " + formatViewerAccountsTitle(vc))
	}, v.window)
	dlg.Resize(fyne.NewSize(580, 480))
	dlg.Show()
}

func (v *ViewersTabView) deleteViewer(key string) {
	_ = v.session.UpdateConfig(func(cfg *config.Config) {
		delete(cfg.Viewers, key)
		delete(cfg.Viewers, strings.ToLower(key))
	})
	v.refreshTable()
	v.setStatus("✓ Override removed.")
}
