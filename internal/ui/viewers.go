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

type viewerRowItem struct {
	key        string
	cfg        config.ViewerConfig
	title      string
	primaryID  string
	platform   string
	rowTone    badgeTone
	statusPill string
	statusTone badgeTone
	nickPill   string
	linkedPill string
	voiceText  string
	speedText  string
	silenced   bool
	linkedMeta string
}

// viewerRowWidget is a recyclable Obsidian Slate list row template used inside
// ViewersTabView's virtualized widget.List. UpdateItem mutates it in-place with
// zero widget reallocations.
type viewerRowWidget struct {
	widget.BaseWidget

	accentBar   *canvas.Rectangle
	platIcon    *canvas.Image
	platIconRes fyne.Resource
	userLbl     *canvas.Text
	statusPill  *StatusPill
	statusWrap  *fyne.Container
	nickPill    *StatusPill
	nickWrap    *fyne.Container
	linkedPill  *StatusPill
	linkedWrap  *fyne.Container
	titleRow    *fyne.Container
	voiceTxt    *canvas.Text
	metaRestTxt *canvas.Text
	metaRow     *fyne.Container
	editBtn     *widget.Button
	deleteBtn   *widget.Button
	root        fyne.CanvasObject

	onEdit   func()
	onDelete func()
}

func newViewerRowWidget() *viewerRowWidget {
	r := &viewerRowWidget{}

	r.accentBar = canvas.NewRectangle(colorSkyBlue)
	r.accentBar.CornerRadius = 2
	r.accentBar.SetMinSize(fyne.NewSize(3, 32))

	r.platIconRes = resPlatformTwitch
	r.platIcon = &canvas.Image{FillMode: canvas.ImageFillContain}
	r.platIcon.SetMinSize(fyne.NewSize(18, 18))
	bindCachedSVGImage(r.platIcon, resPlatformTwitch, fyne.NewSize(18, 18), r.platIcon)

	r.userLbl = canvas.NewText("Viewer", colorChromeWhite)
	r.userLbl.TextStyle = fyne.TextStyle{Bold: true}
	r.userLbl.TextSize = 14

	// Keep one representative StatusPill visible in CreateItem so widget.List measures
	// the full badged row height instead of clipping badges during Bind().
	r.statusPill = NewStatusPill("Allowed", badgeEmerald)
	r.statusWrap = container.NewCenter(r.statusPill)
	r.nickPill = NewStatusPill("", badgeSlate)
	r.nickWrap = container.NewCenter(r.nickPill)
	r.nickWrap.Hide()
	r.linkedPill = NewStatusPill("", badgeSky)
	r.linkedWrap = container.NewCenter(r.linkedPill)
	r.linkedWrap.Hide()

	mutedMetaCol := color.NRGBA{R: 0x94, G: 0xA3, B: 0xB8, A: 0xFF}
	r.voiceTxt = canvas.NewText("Voice", colorChromeWhite)
	r.voiceTxt.TextStyle = fyne.TextStyle{Bold: true}
	r.voiceTxt.TextSize = 13.5

	r.metaRestTxt = canvas.NewText(" • 1.00x", mutedMetaCol)
	r.metaRestTxt.TextSize = 13

	r.editBtn = widget.NewButtonWithIcon("Edit", theme.DocumentCreateIcon(), func() {
		if r.onEdit != nil {
			r.onEdit()
		}
	})
	r.editBtn.Importance = widget.MediumImportance

	r.deleteBtn = widget.NewButtonWithIcon("", resIconTrashMuted, func() {
		if r.onDelete != nil {
			r.onDelete()
		}
	})
	r.deleteBtn.Importance = widget.LowImportance

	r.titleRow = container.NewHBox(
		container.NewCenter(r.platIcon),
		container.NewCenter(r.userLbl),
		r.statusWrap,
		r.nickWrap,
		r.linkedWrap,
	)
	r.metaRow = container.NewHBox(r.voiceTxt, r.metaRestTxt)
	info := container.NewVBox(r.titleRow, r.metaRow)

	actions := container.NewCenter(container.NewHBox(
		r.editBtn,
		NewGap(10, 1),
		r.deleteBtn,
	))

	r.root = newPaddingBox(0, 3, 0, 3, NewRowCard(
		container.NewBorder(nil, nil, r.accentBar, actions, newPaddingBox(8, 0, 0, 0, info)),
	))
	r.ExtendBaseWidget(r)
	return r
}

func (r *viewerRowWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(r.root)
}

func (r *viewerRowWidget) Bind(item viewerRowItem, onEdit func(), onDelete func()) {
	r.onEdit = onEdit
	r.onDelete = onDelete

	_, _, accent := badgeToneColors(item.rowTone)
	if r.accentBar.FillColor != accent {
		r.accentBar.FillColor = accent
		r.accentBar.Refresh()
	}

	if ico := platformIconResource(item.platform); r.platIconRes != ico {
		r.platIconRes = ico
		bindCachedSVGImage(r.platIcon, ico, fyne.NewSize(18, 18), r.platIcon)
		r.platIcon.Refresh()
	}

	if r.userLbl.Text != item.primaryID {
		r.userLbl.Text = item.primaryID
		r.userLbl.Refresh()
	}

	if item.statusPill != "" {
		r.statusPill.SetState(item.statusPill, item.statusTone)
		r.statusPill.Show()
		r.statusWrap.Show()
	} else {
		r.statusWrap.Hide()
	}

	if item.nickPill != "" {
		r.nickPill.SetState(item.nickPill, badgeSlate)
		r.nickPill.Show()
		r.nickWrap.Show()
	} else {
		r.nickWrap.Hide()
	}

	if item.linkedPill != "" {
		r.linkedPill.SetState(item.linkedPill, badgeSky)
		r.linkedPill.Show()
		r.linkedWrap.Show()
	} else {
		r.linkedWrap.Hide()
	}

	if item.silenced || item.voiceText == "" {
		r.voiceTxt.Hide()
		rest := item.speedText
		if item.linkedMeta != "" {
			if rest != "" {
				rest += "  •  Linked: " + item.linkedMeta
			} else {
				rest = "Linked: " + item.linkedMeta
			}
		}
		if r.metaRestTxt.Text != rest {
			r.metaRestTxt.Text = rest
			r.metaRestTxt.Refresh()
		}
	} else {
		r.voiceTxt.Show()
		if r.voiceTxt.Text != item.voiceText {
			r.voiceTxt.Text = item.voiceText
			r.voiceTxt.Refresh()
		}
		rest := item.speedText
		if item.linkedMeta != "" {
			rest += "  •  Linked: " + item.linkedMeta
		}
		if r.metaRestTxt.Text != rest {
			r.metaRestTxt.Text = rest
			r.metaRestTxt.Refresh()
		}
	}
	r.titleRow.Refresh()
	r.metaRow.Refresh()
}

// ViewersTabView provides chatter voice override management, nickname mapping, and ignore rules.
// All state is owned exclusively by the Fyne UI thread (zero view mutexes) and rendered via
// a virtualized widget.List with recycled row templates.
type ViewersTabView struct {
	window  fyne.Window
	session *app.Session
	bus     *UIBus

	searchBar      *SearchBar
	searchEntry    *ScrollPassEntry
	viewerList     *widget.List
	emptyState     *EmptyState
	statTotalVal   *canvas.Text
	statAllowedVal *canvas.Text
	statIgnoredVal *canvas.Text
	items          []viewerRowItem

	onStatus   func(msg string)
	ttsEnabled bool
	built      bool
	visible    bool
	dirty      bool
}

var _ TabController = (*ViewersTabView)(nil)

// NewViewersTabView constructs a ViewersTabView.
func NewViewersTabView(w fyne.Window, session *app.Session) *ViewersTabView {
	ttsOn := true
	if session != nil {
		ttsOn = session.ConfigSnapshot().TTS.Enabled
	}
	return &ViewersTabView{
		window:     w,
		session:    session,
		ttsEnabled: ttsOn,
	}
}

// SetBus attaches the shared window UIBus to this view.
func (v *ViewersTabView) SetBus(bus *UIBus) {
	v.bus = bus
}

// SetStatusHandler registers a callback invoked when viewer overrides are added, edited, or deleted.
func (v *ViewersTabView) SetStatusHandler(fn func(msg string)) {
	v.onStatus = fn
}

func (v *ViewersTabView) setStatus(msg string) {
	if v.onStatus != nil {
		v.onStatus(msg)
		return
	}
	if v.bus != nil {
		v.bus.Emit(StatusTextEvent{Text: msg})
	}
}

// VisibleCount returns the number of viewer rows currently matching the active search filter.
func (v *ViewersTabView) VisibleCount() int {
	if v == nil {
		return 0
	}
	return len(v.items)
}

// Build creates the Fyne CanvasObject for the Viewers tab.
func (v *ViewersTabView) Build() fyne.CanvasObject {
	v.built = true
	v.searchBar = NewSearchBar("Search viewer overrides by name or ID...", func(_ string) {
		v.refreshTable()
	})
	v.searchEntry = v.searchBar.Entry()

	addBtn := widget.NewButtonWithIcon("Add Viewer Override", theme.ContentAddIcon(), func() {
		v.showEditDialog("", nil)
	})
	addBtn.Importance = widget.HighImportance

	var totalTile, allowedTile, ignoredTile fyne.CanvasObject
	totalTile, v.statTotalVal = NewStatTileWithValueRef("Configured Overrides", "0", "Viewer profiles saved", colorSkyBlue)
	allowedTile, v.statAllowedVal = NewStatTileWithValueRef("Always Allowed", "0", "Bypass filter restrictions", colorSuccessGreen)
	ignoredTile, v.statIgnoredVal = NewStatTileWithValueRef("Ignored / Muted", "0", "Silenced from speech output", colorDangerRed)

	statsRow := container.NewGridWithColumns(3, totalTile, allowedTile, ignoredTile)

	v.viewerList = widget.NewList(
		func() int {
			return len(v.items)
		},
		func() fyne.CanvasObject {
			return newViewerRowWidget()
		},
		func(id widget.ListItemID, obj fyne.CanvasObject) {
			if id < 0 || id >= len(v.items) {
				return
			}
			row, ok := obj.(*viewerRowWidget)
			if !ok {
				return
			}
			item := v.items[id]
			row.Bind(
				item,
				func() {
					copyVC := item.cfg
					v.showEditDialog(item.key, &copyVC)
				},
				func() {
					dialog.ShowConfirm("Delete Override", "Remove voice override for "+item.title+"?", func(ok bool) {
						if !ok {
							return
						}
						v.deleteViewer(item.key)
					}, v.window)
				},
			)
		},
	)
	v.viewerList.HideSeparators = true
	v.viewerList.OnSelected = func(_ widget.ListItemID) {
		v.viewerList.UnselectAll()
	}

	v.emptyState = NewEmptyState(
		theme.AccountIcon(),
		"No viewer overrides configured",
		"Click Add Viewer Override above to assign custom voices, spoken nicknames, or allow/ignore rules.",
	)
	v.emptyState.Hide()

	listArea := container.NewStack(v.viewerList, container.NewCenter(v.emptyState))
	callout := NewCalloutBanner("Voice Priority: Viewer Override > Event Voice > Platform Override > Global Default Voice. Click Edit on any row to link multiple platform accounts.", badgeSky)

	listCard := NewSectionCard(
		"Viewer Voice & Moderation Overrides",
		"Assign custom neural voices, spoken nicknames, or allow/ignore rules per viewer across linked platforms",
		container.NewBorder(
			newPaddingBox(0, 0, 0, 6, v.searchBar),
			newPaddingBox(6, 0, 0, 0, callout),
			nil,
			nil,
			listArea,
		),
	)
	listCard.SetHeaderRight(addBtn)

	v.refreshTable()
	v.dirty = false
	return newPaddingBox(4, 4, 4, 4, container.NewBorder(newPaddingBox(0, 0, 0, 8, statsRow), nil, nil, nil, listCard))
}

// OnShow refreshes viewer rows if configuration changed while the tab was hidden.
func (v *ViewersTabView) OnShow() {
	v.visible = true
	if v.dirty {
		v.dirty = false
		v.refreshTable()
	}
}

// OnHide marks the tab inactive so background config changes defer refresh until next visit.
func (v *ViewersTabView) OnHide() {
	v.visible = false
}

// OnEvent handles UIBus notifications relevant to the Viewers tab.
func (v *ViewersTabView) OnEvent(ev UIEvent) {
	if cc, ok := ev.(ConfigChangedEvent); ok {
		switch cc.Domain {
		case "viewers", "tts", "models", "backup":
			if !v.built || !v.visible {
				v.dirty = true
				return
			}
			v.refreshTable()
		}
	}
}

// Dispose implements TabController.
func (v *ViewersTabView) Dispose() {
	v.visible = false
}

// Refresh reloads the viewer overrides list from active session configuration.
func (v *ViewersTabView) Refresh() {
	if !v.built {
		v.dirty = true
		return
	}
	v.refreshTable()
}

// SyncTTSState synchronizes the Viewers tab with TTS enabled state.
func (v *ViewersTabView) SyncTTSState(enabled bool) {
	if v.ttsEnabled == enabled {
		return
	}
	v.ttsEnabled = enabled
	if v.built && v.visible {
		v.refreshTable()
	} else {
		v.dirty = true
	}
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

func (v *ViewersTabView) buildViewerRowItem(cfg *config.Config, key string, vc config.ViewerConfig) viewerRowItem {
	accs := vc.EffectiveAccounts()
	if len(accs) == 0 && vc.UserID != "" {
		accs = []config.ViewerAccount{{Platform: vc.Platform, UserID: vc.UserID}}
	}

	item := viewerRowItem{
		key:     key,
		cfg:     vc,
		title:   formatViewerAccountsTitle(vc),
		rowTone: badgeSky,
	}
	if len(accs) > 0 {
		item.platform = accs[0].Platform
		item.primaryID = accs[0].UserID
	}

	switch {
	case vc.Allowed:
		item.rowTone = badgeEmerald
		item.statusPill = "Allowed"
		item.statusTone = badgeEmerald
	case vc.Ignored:
		item.rowTone = badgeRose
		item.statusPill = "Ignored"
		item.statusTone = badgeRose
	}
	if vc.Nickname != "" {
		item.nickPill = "Spoken: " + vc.Nickname
	}
	if len(accs) > 1 {
		item.linkedPill = fmt.Sprintf("+%d Linked", len(accs)-1)
		linkedParts := make([]string, 0, len(accs)-1)
		for _, acc := range accs[1:] {
			linkedParts = append(linkedParts, fmt.Sprintf("%s (%s)", acc.UserID, modPlatformDisplayName(acc.Platform)))
		}
		item.linkedMeta = strings.Join(linkedParts, ", ")
	}

	if v.ttsEnabled {
		mult := vc.Speed
		if mult <= 0 {
			mult = 1.0
		}
		plat := vc.Platform
		if plat == "" && len(vc.Accounts) > 0 {
			plat = vc.Accounts[0].Platform
		}
		baseSpd := effectiveBaseSpeedFromConfig(cfg, plat)
		effSpd := chat.ResolveEffectiveSpeed(baseSpd, mult)
		voiceName := cleanVoiceDisplayName(vc.Voice)

		speedStr := fmt.Sprintf("  •  Speed: %.2fx", mult)
		if math.Abs(float64(effSpd-mult)) >= 0.005 {
			speedStr = fmt.Sprintf("  •  Speed: %.2fx (%.2fx effective)", mult, effSpd)
		}
		if pitchOff := config.ClampPitchSemitones(vc.Pitch); pitchOff != 0 {
			basePitch := effectiveBasePitchFromConfig(cfg, plat)
			effPitch := chat.ResolveEffectivePitch(basePitch, pitchOff)
			if math.Abs(float64(effPitch-pitchOff)) >= 0.05 {
				speedStr += fmt.Sprintf("  •  Pitch: %s (%s effective)", FormatPitchSemitones(pitchOff), FormatPitchSemitones(effPitch))
			} else {
				speedStr += "  •  Pitch: " + FormatPitchSemitones(pitchOff)
			}
		}
		if vc.Ignored {
			item.silenced = true
			item.speedText = "Silenced  •  Saved voice: " + voiceName + speedStr
		} else {
			item.voiceText = voiceName
			item.speedText = speedStr
		}
	}
	return item
}

func (v *ViewersTabView) refreshTable() {
	if v.session == nil {
		return
	}
	cfg := v.session.ConfigSnapshot()
	query := ""
	if v.searchEntry != nil {
		query = strings.ToLower(strings.TrimSpace(v.searchEntry.Text))
	}

	totalCount := len(cfg.Viewers)
	allowedCount, ignoredCount := 0, 0
	keys := make([]string, 0, totalCount)
	for k, vc := range cfg.Viewers {
		if vc.Allowed {
			allowedCount++
		}
		if vc.Ignored {
			ignoredCount++
		}
		if viewerMatchesQuery(k, vc, query) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	if v.statTotalVal != nil {
		s := strconv.Itoa(totalCount)
		if v.statTotalVal.Text != s {
			v.statTotalVal.Text = s
			v.statTotalVal.Refresh()
		}
	}
	if v.statAllowedVal != nil {
		s := strconv.Itoa(allowedCount)
		if v.statAllowedVal.Text != s {
			v.statAllowedVal.Text = s
			v.statAllowedVal.Refresh()
		}
	}
	if v.statIgnoredVal != nil {
		s := strconv.Itoa(ignoredCount)
		if v.statIgnoredVal.Text != s {
			v.statIgnoredVal.Text = s
			v.statIgnoredVal.Refresh()
		}
	}

	nextItems := make([]viewerRowItem, len(keys))
	for i, k := range keys {
		nextItems[i] = v.buildViewerRowItem(cfg, k, cfg.Viewers[k])
	}
	v.items = nextItems

	if v.searchBar != nil {
		v.searchBar.SetCountText(fmt.Sprintf("Showing %d of %d configured overrides", len(keys), totalCount))
	}

	if v.emptyState != nil && v.viewerList != nil {
		if len(keys) == 0 {
			if query != "" {
				v.emptyState.SetMessage("No matching viewer overrides", "Try clearing or shortening your search query.")
			} else {
				v.emptyState.SetMessage("No viewer overrides configured", "Click Add Viewer Override above to assign custom voices, spoken nicknames, or allow/ignore rules.")
			}
			v.viewerList.Hide()
			v.emptyState.Show()
		} else {
			v.emptyState.Hide()
			v.viewerList.Show()
			v.viewerList.Refresh()
		}
	}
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

func effectiveBaseSpeedFromConfig(cfg *config.Config, platform string) float32 {
	if cfg == nil {
		return 1.0
	}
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

func (v *ViewersTabView) effectiveBaseSpeed(platform string) float32 {
	if v.session == nil {
		return 1.0
	}
	return effectiveBaseSpeedFromConfig(v.session.ConfigSnapshot(), platform)
}

func effectiveBasePitchFromConfig(cfg *config.Config, platform string) float32 {
	if cfg == nil {
		return 0
	}
	if strings.TrimSpace(platform) != "" {
		return cfg.EffectiveChatPitch(strings.ToLower(strings.TrimSpace(platform)))
	}
	return config.ClampPitchSemitones(cfg.GlobalChatRules.DefaultPitch)
}

func (v *ViewersTabView) effectiveBasePitch(platform string) float32 {
	if v.session == nil {
		return 0
	}
	return effectiveBasePitchFromConfig(v.session.ConfigSnapshot(), platform)
}

func (v *ViewersTabView) showEditDialog(existingKey string, existing *config.ViewerConfig) {
	isEdit := existing != nil

	var accounts []config.ViewerAccount
	if isEdit {
		accounts = append(accounts, existing.EffectiveAccounts()...)
	}

	accountsBox := container.NewVBox()
	emptyAccLbl := widget.NewLabelWithStyle("No linked platform accounts yet — enter one below.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	var refreshAccountsUI func()
	accountsKC := NewKeyedContainer[string, config.ViewerAccount](
		accountsBox,
		func(key string, acc config.ViewerAccount) fyne.CanvasObject {
			accText := fmt.Sprintf("• [%s] %s", strings.ToUpper(acc.Platform), acc.UserID)
			rmBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				for i, a := range accounts {
					if strings.ToLower(a.Platform+":"+a.UserID) == key {
						accounts = append(accounts[:i], accounts[i+1:]...)
						break
					}
				}
				refreshAccountsUI()
			})
			rmBtn.Importance = widget.LowImportance
			return container.NewBorder(nil, nil, widget.NewLabelWithStyle(accText, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), rmBtn)
		},
		nil,
	)

	refreshAccountsUI = func() {
		items := make([]KeyedItem[string, config.ViewerAccount], 0, len(accounts))
		for _, acc := range accounts {
			items = append(items, KeyedItem[string, config.ViewerAccount]{
				Key:  strings.ToLower(acc.Platform + ":" + acc.UserID),
				Data: acc,
			})
		}
		accountsKC.Reconcile(items)
		if len(items) == 0 {
			emptyAccLbl.Show()
		} else {
			emptyAccLbl.Hide()
		}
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

	cfg := v.session.ConfigSnapshot()
	voiceLabels := tts.VoiceDisplayLabelsForModels(cfg.TTS.EffectiveEnabledModels())
	initVoice := tts.DefaultVoiceID
	if len(voiceLabels) > 0 {
		initVoice = tts.VoiceIDFromLabel(voiceLabels[0])
	}
	initSpeed := float32(1.0)
	initPitch := float32(0)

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
		initPitch = config.ClampPitchSemitones(existing.Pitch)
		ignoredCheck.SetChecked(existing.Ignored)
		allowedCheck.SetChecked(existing.Allowed)
	}

	voiceField := NewVoiceSpeedPitchField(
		v.window,
		v.session,
		"Select Chatter Voice, Speed & Pitch",
		initVoice,
		initSpeed,
		initPitch,
		nil,
		v.setStatus,
	)
	voiceField.SetBaseSpeedProvider(func() float32 {
		if len(accounts) > 0 {
			return v.effectiveBaseSpeed(accounts[0].Platform)
		}
		return v.effectiveBaseSpeed(platformSelect.Selected)
	})
	voiceField.SetBasePitchProvider(func() float32 {
		if len(accounts) > 0 {
			return v.effectiveBasePitch(accounts[0].Platform)
		}
		return v.effectiveBasePitch(platformSelect.Selected)
	})
	formElements := []fyne.CanvasObject{
		widget.NewLabelWithStyle("Linked Platform Accounts:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		emptyAccLbl,
		accountsBox,
		widget.NewLabel("Add Platform Username / Handle:"),
		addAccountRow,
		NewDivider(2),
		widget.NewLabel("Spoken Nickname:"),
		nickEntry,
	}
	if v.ttsEnabled {
		formElements = append(formElements, container.NewBorder(nil, nil, widget.NewLabel("Assigned Voice, Speed & Pitch:"), nil, voiceField.Container))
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
			Pitch:    voiceField.Pitch(),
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
		v.setStatus("Saved override for " + formatViewerAccountsTitle(vc))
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
	v.setStatus("Override removed.")
}
