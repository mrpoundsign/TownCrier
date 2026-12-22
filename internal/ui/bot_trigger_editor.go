package ui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

type pluginTriggerChoices struct {
	Options  []string
	OptToID  map[string]string
	IDToOpt  map[string]string
	IDToDesc map[string]string
	IDToArgs map[string][]*pluginv1.TriggerArgDescriptor
}

// botTriggerEditor builds and manages the dynamic Bot Automation Event Trigger dialog form.
type botTriggerEditor struct {
	win         fyne.Window
	session     *app.Session
	onStatus    func(string)
	ctx         context.Context
	cancel      context.CancelFunc
	actToID         map[string]string
	idToAct         map[string]string
	plugChoices     pluginTriggerChoices
	onLayoutChanged func()

	mu                   sync.RWMutex
	syncing              bool
	fetchGen             atomic.Uint64
	allOBSInputOpts      []string
	rewardOptions        []string
	rewardDisplayToValue map[string]string
	eventLabelToKey      map[string]string
	eventKeyToLabel      map[string]string

	nameEntry        *widget.Entry
	groupEntry       *widget.Entry
	sourceSelect     *widget.Select
	platSelect       *widget.Select
	eventSelect      *widget.Select
	obsEventSelect   *widget.Select
	obsInputEntry    *widget.SelectEntry
	obsInputRefBtn   *widget.Button
	obsInputHintLbl  *widget.Label
	obsMuteStateSel  *widget.Select
	pluginTrigPicker *widget.Select
	pluginHintLbl    *widget.Label
	rawKindEntry     *widget.Entry

	rewardEntry      *widget.SelectEntry
	rewardRefreshBtn *widget.Button
	rewardHintLbl    *widget.Label
	filterModeSelect *widget.Select

	minAmtEntry *widget.Entry
	maxAmtEntry *widget.Entry
	amtUnitLbl  *widget.Label

	globalCDEntry *widget.Entry
	userCDEntry   *widget.Entry
	consumeTTSChk *widget.Check
	actSelect     *widget.Select

	platRow         *fyne.Container
	eventRow        *fyne.Container
	obsEventRow     *fyne.Container
	obsInputSection *fyne.Container
	obsMuteStateRow *fyne.Container
	pluginRow       *fyne.Container
	rawKindRow      *fyne.Container
	rewardSection *fyne.Container
	amountSection *fyne.Container
	root          *fyne.Container
}

func newBotTriggerEditor(
	win fyne.Window,
	sess *app.Session,
	cur config.BotTriggerDef,
	plugChoices pluginTriggerChoices,
	actLabels []string,
	actLabelToID, actIDToLabel map[string]string,
	existingGroups []string,
	onStatus func(string),
) *botTriggerEditor {
	ctx, cancel := context.WithCancel(context.Background())
	ed := &botTriggerEditor{
		win:                  win,
		session:              sess,
		onStatus:             onStatus,
		ctx:                  ctx,
		cancel:               cancel,
		actToID:              actLabelToID,
		idToAct:              actIDToLabel,
		plugChoices:          plugChoices,
		rewardDisplayToValue: make(map[string]string),
		eventLabelToKey:      make(map[string]string),
		eventKeyToLabel:      make(map[string]string),
	}
	ed.initWidgets(cur, actLabels, existingGroups)
	ed.syncSectionVisibility(false)
	return ed
}

// Close cancels any in-flight reward discovery request and waits for active fyne.Do renders.
func (e *botTriggerEditor) Close() {
	if e.cancel != nil {
		e.cancel()
	}
	uiRenderMu.Lock()
	uiRenderMu.Unlock() //nolint:staticcheck // barrier ensuring any in-flight fyne.Do batch completes before Close returns
}

// CanvasObject returns the trigger editor UI container.
func (e *botTriggerEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

// SetOnLayoutChanged registers a callback invoked after dynamic sections or wrapped hints resize.
func (e *botTriggerEditor) SetOnLayoutChanged(fn func()) {
	e.onLayoutChanged = fn
}

// Relayout performs a two-pass refresh so word-wrapped labels recompute height at the active width
// before sibling rows and enclosing scroll containers reposition.
func (e *botTriggerEditor) Relayout() {
	if e.root == nil {
		return
	}
	e.root.Refresh()
	if e.onLayoutChanged != nil {
		e.onLayoutChanged()
	}
	for _, sec := range []*fyne.Container{e.pluginRow, e.obsInputSection, e.rewardSection, e.amountSection} {
		if sec != nil {
			sec.Refresh()
		}
	}
	e.root.Refresh()
	if e.onLayoutChanged != nil {
		e.onLayoutChanged()
	}
}

func (e *botTriggerEditor) initWidgets(cur config.BotTriggerDef, actLabels, existingGroups []string) {
	e.nameEntry = widget.NewEntry()
	e.nameEntry.SetPlaceHolder("Descriptive trigger name (optional)")
	e.nameEntry.SetText(cur.Name)

	groupWidget, groupEntry := newBotGroupSelectEntry(existingGroups, cur.Group, "Optional group (e.g. Alerts, OBS)")
	e.groupEntry = groupEntry

	src := strings.TrimSpace(cur.Source)
	if src == "" {
		src = "platform_event"
	}

	e.sourceSelect = widget.NewSelect(botOptionLabels(botTriggerSourceOptions), func(_ string) {
		if e.syncing {
			return
		}
		e.syncSectionVisibility(false)
	})
	e.syncing = true
	e.sourceSelect.SetSelected(botOptionLabel(botTriggerSourceOptions, src))
	e.syncing = false

	e.platSelect = widget.NewSelect(botOptionLabels(botPlatformOptions), func(_ string) {
		if e.syncing {
			return
		}
		e.syncEventOptions("")
		e.syncSectionVisibility(false)
	})
	e.syncing = true
	e.platSelect.SetSelected(botOptionLabel(botPlatformOptions, cur.Platform))
	e.syncing = false

	e.eventSelect = widget.NewSelect(nil, func(_ string) {
		if e.syncing {
			return
		}
		e.syncSectionVisibility(false)
	})
	e.syncEventOptions(cur.EventKind)

	e.rawKindEntry = widget.NewEntry()
	e.rawKindEntry.SetPlaceHolder("Plugin trigger ID or OBS event type (e.g. MediaInputPlaybackEnded)")
	e.rawKindEntry.SetText(cur.EventKind)
	e.rawKindEntry.OnChanged = func(_ string) {
		if e.syncing {
			return
		}
		if e.selectedSourceKey() == "plugin_trigger" {
			e.updatePluginTriggerHint()
		}
	}

	e.obsEventSelect = widget.NewSelect(botOptionLabels(botOBSEventPresetOptions), func(_ string) {
		if e.syncing {
			return
		}
		e.syncSectionVisibility(false)
	})
	e.syncing = true
	obsPresetKey := "InputMuteStateChanged"
	if strings.EqualFold(src, "obs_event") && strings.TrimSpace(cur.EventKind) != "" {
		foundPreset := false
		for _, opt := range botOBSEventPresetOptions {
			if opt.Key != "custom" && strings.EqualFold(opt.Key, strings.TrimSpace(cur.EventKind)) {
				obsPresetKey = opt.Key
				foundPreset = true
				break
			}
		}
		if !foundPreset {
			obsPresetKey = "custom"
		}
	}
	e.obsEventSelect.SetSelected(botOptionLabel(botOBSEventPresetOptions, obsPresetKey))
	e.syncing = false

	e.obsInputEntry = widget.NewSelectEntry(nil)
	e.obsInputEntry.SetPlaceHolder("Blank = any source / scene")
	e.obsInputEntry.SetText(cur.OBSInputFilter)
	e.obsInputEntry.OnChanged = func(val string) {
		if e.syncing {
			return
		}
		e.mu.RLock()
		all := slices.Clone(e.allOBSInputOpts)
		e.mu.RUnlock()
		e.syncing = true
		e.obsInputEntry.SetOptions(filterSelectOptions(all, val))
		e.syncing = false
	}
	e.obsInputRefBtn = widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		e.refreshOBSTriggerSuggestions(true)
	})
	e.obsInputRefBtn.Importance = widget.LowImportance
	e.obsInputHintLbl = widget.NewLabel("")
	e.obsInputHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	e.obsInputHintLbl.Wrapping = fyne.TextWrapWord

	e.obsMuteStateSel = widget.NewSelect(botOptionLabels(botOBSMuteStateFilterOptions), nil)
	muteKey := strings.ToLower(strings.TrimSpace(cur.OBSMuteState))
	if muteKey == "" {
		muteKey = "any"
	}
	e.obsMuteStateSel.SetSelected(botOptionLabel(botOBSMuteStateFilterOptions, muteKey))

	e.pluginTrigPicker = widget.NewSelect(e.plugChoices.Options, func(sel string) {
		if e.syncing {
			return
		}
		if id, ok := e.plugChoices.OptToID[sel]; ok {
			e.syncing = true
			e.rawKindEntry.SetText(id)
			e.syncing = false
			e.updatePluginTriggerHint()
		}
	})
	e.pluginTrigPicker.PlaceHolder = "Pick an exported plugin trigger..."
	if lbl, ok := e.plugChoices.IDToOpt[cur.EventKind]; ok {
		e.syncing = true
		e.pluginTrigPicker.SetSelected(lbl)
		e.syncing = false
	}
	if len(e.plugChoices.Options) == 0 {
		e.pluginTrigPicker.Disable()
	}
	e.pluginHintLbl = widget.NewLabel("")
	e.pluginHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	e.pluginHintLbl.Wrapping = fyne.TextWrapWord

	e.rewardEntry = widget.NewSelectEntry(nil)
	e.rewardEntry.SetPlaceHolder("Reward title, gift name, or Power-Up (blank = any)")
	e.rewardEntry.SetText(cur.RewardFilter)
	e.rewardEntry.OnChanged = func(val string) {
		if e.syncing {
			return
		}
		e.mu.RLock()
		mapped, ok := e.rewardDisplayToValue[val]
		all := slices.Clone(e.rewardOptions)
		e.mu.RUnlock()
		if ok && mapped != val {
			e.syncing = true
			e.rewardEntry.SetText(mapped)
			e.rewardEntry.SetOptions(filterSelectOptions(all, mapped))
			e.syncing = false
			return
		}
		e.syncing = true
		e.rewardEntry.SetOptions(filterSelectOptions(all, val))
		e.syncing = false
	}

	e.rewardRefreshBtn = widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		e.refreshItemSuggestions(true)
	})
	e.rewardRefreshBtn.Importance = widget.LowImportance

	e.rewardHintLbl = widget.NewLabel("")
	e.rewardHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	e.rewardHintLbl.Wrapping = fyne.TextWrapWord

	e.filterModeSelect = widget.NewSelect(botOptionLabels(botItemFilterModeOptions), nil)
	modeKey := strings.TrimSpace(cur.ItemFilterMode)
	if modeKey == "" {
		modeKey = "exact"
	}
	e.filterModeSelect.SetSelected(botOptionLabel(botItemFilterModeOptions, modeKey))

	e.minAmtEntry = widget.NewEntry()
	e.minAmtEntry.SetPlaceHolder("0 (any)")
	if cur.MinAmount > 0 {
		e.minAmtEntry.SetText(strconv.FormatFloat(cur.MinAmount, 'f', -1, 64))
	}
	e.maxAmtEntry = widget.NewEntry()
	e.maxAmtEntry.SetPlaceHolder("0 (no limit)")
	if cur.MaxAmount > 0 {
		e.maxAmtEntry.SetText(strconv.FormatFloat(cur.MaxAmount, 'f', -1, 64))
	}
	e.amtUnitLbl = widget.NewLabel("")
	e.amtUnitLbl.TextStyle = fyne.TextStyle{Italic: true}
	e.amtUnitLbl.Wrapping = fyne.TextWrapWord

	e.globalCDEntry = widget.NewEntry()
	e.globalCDEntry.SetText(strconv.Itoa(cur.CooldownSec))
	e.userCDEntry = widget.NewEntry()
	e.userCDEntry.SetText(strconv.Itoa(cur.UserCooldownSec))

	e.consumeTTSChk = widget.NewCheck("Suppress default TTS alert when this trigger matches", nil)
	e.consumeTTSChk.SetChecked(cur.ConsumeTTS)

	e.actSelect = widget.NewSelect(actLabels, nil)
	if lbl, ok := e.idToAct[cur.ActionID]; ok {
		e.actSelect.SetSelected(lbl)
	} else if len(actLabels) > 0 {
		e.actSelect.SetSelected(actLabels[0])
	}
	if len(actLabels) == 0 {
		e.actSelect.PlaceHolder = "No actions created yet"
		e.actSelect.Disable()
	}

	e.platRow = container.NewVBox(widget.NewForm(widget.NewFormItem("Platform", e.platSelect)))
	e.eventRow = container.NewVBox(widget.NewForm(widget.NewFormItem("Event Type", e.eventSelect)))
	e.obsEventRow = container.NewVBox(widget.NewForm(widget.NewFormItem("OBS Event", e.obsEventSelect)))
	obsInputPickerRow := container.NewBorder(nil, nil, nil, e.obsInputRefBtn, e.obsInputEntry)
	e.obsInputSection = container.NewVBox(
		widget.NewForm(widget.NewFormItem("Source Filter", obsInputPickerRow)),
		e.obsInputHintLbl,
	)
	e.obsMuteStateRow = container.NewVBox(widget.NewForm(widget.NewFormItem("Mute State", e.obsMuteStateSel)))
	pluginTrigRow := newSearchableSelectTrigger(e.pluginTrigPicker, "Pick an exported plugin trigger...", func() {
		items := make([]botPickerItem, 0, len(e.plugChoices.Options))
		for _, lbl := range e.plugChoices.Options {
			grp := "Plugin"
			if pName, _, ok := strings.Cut(lbl, " — "); ok && strings.TrimSpace(pName) != "" {
				grp = strings.TrimSpace(pName)
			}
			id := e.plugChoices.OptToID[lbl]
			items = append(items, botPickerItem{
				Key:      lbl,
				Label:    lbl,
				Group:    grp,
				Keywords: lbl + " " + id,
			})
		}
		openSearchablePickerDialog(
			e.win,
			"Pick Plugin Trigger",
			"Search triggers across plugins (e.g. goxlr mic, song)...",
			items,
			e.pluginTrigPicker.Selected,
			func(it botPickerItem) {
				e.pluginTrigPicker.SetSelected(it.Label)
			},
		)
	})
	e.pluginRow = container.NewVBox(
		widget.NewForm(widget.NewFormItem("Plugin Trigger", pluginTrigRow)),
		e.pluginHintLbl,
	)
	e.rawKindRow = container.NewVBox(widget.NewForm(widget.NewFormItem("Event ID", e.rawKindEntry)))

	rewardPickerRow := container.NewBorder(nil, nil, nil, e.rewardRefreshBtn, e.rewardEntry)
	e.rewardSection = container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Reward / Gift Filter", rewardPickerRow),
			widget.NewFormItem("Filter Match Mode", e.filterModeSelect),
		),
		e.rewardHintLbl,
	)

	amtGrid := container.NewGridWithColumns(2,
		widget.NewForm(widget.NewFormItem("Min Amount", e.minAmtEntry)),
		widget.NewForm(widget.NewFormItem("Max Amount", e.maxAmtEntry)),
	)
	e.amountSection = container.NewVBox(amtGrid, e.amtUnitLbl)

	cdGrid := container.NewGridWithColumns(2,
		widget.NewForm(widget.NewFormItem("Global CD (s)", e.globalCDEntry)),
		widget.NewForm(widget.NewFormItem("Per-User CD (s)", e.userCDEntry)),
	)

	actPickerRow := newSearchableSelectTrigger(e.actSelect, "Select Bot action...", func() {
		openSearchablePickerDialog(
			e.win,
			"Pick Bot Action",
			"Search Bot actions...",
			botActionLabelsToPickerItems(actLabels, e.actToID),
			e.actToID[e.actSelect.Selected],
			func(it botPickerItem) {
				e.actSelect.SetSelected(it.Label)
			},
		)
	})

	e.root = container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Name", e.nameEntry),
			widget.NewFormItem("Group", groupWidget),
			widget.NewFormItem("Source", e.sourceSelect),
		),
		e.platRow,
		e.eventRow,
		e.obsEventRow,
		e.pluginRow,
		e.rawKindRow,
		e.obsInputSection,
		e.obsMuteStateRow,
		e.rewardSection,
		e.amountSection,
		cdGrid,
		e.consumeTTSChk,
		widget.NewForm(widget.NewFormItem("Action", actPickerRow)),
	)
}

func (e *botTriggerEditor) selectedPlatformKey() string {
	return botOptionKey(botPlatformOptions, e.platSelect.Selected)
}

func (e *botTriggerEditor) selectedSourceKey() string {
	return botOptionKey(botTriggerSourceOptions, e.sourceSelect.Selected)
}

func (e *botTriggerEditor) selectedOBSEventKey() string {
	if e.obsEventSelect == nil {
		return ""
	}
	return botOptionKey(botOBSEventPresetOptions, e.obsEventSelect.Selected)
}

func (e *botTriggerEditor) selectedEventKey() string {
	e.mu.RLock()
	k, ok := e.eventLabelToKey[e.eventSelect.Selected]
	e.mu.RUnlock()
	if ok {
		return k
	}
	return strings.TrimSpace(e.eventSelect.Selected)
}

func (e *botTriggerEditor) syncEventOptions(preferredKey string) {
	plat := e.selectedPlatformKey()
	specs := platformEventsForPlatform(plat)

	opts := make([]string, 0, len(specs)+1)
	l2k := make(map[string]string, len(specs)+1)
	k2l := make(map[string]string, len(specs)+1)
	for _, sp := range specs {
		opts = append(opts, sp.Label)
		l2k[sp.Label] = sp.Key
		k2l[strings.ToLower(sp.Key)] = sp.Label
	}

	targetKey := strings.TrimSpace(preferredKey)
	if targetKey == "" {
		targetKey = e.selectedEventKey()
	}
	if targetKey != "" {
		if _, exists := k2l[strings.ToLower(targetKey)]; !exists {
			if sp, ok := findPlatformEventSpec(targetKey); ok {
				opts = append(opts, sp.Label)
				l2k[sp.Label] = sp.Key
				k2l[strings.ToLower(sp.Key)] = sp.Label
			} else {
				opts = append(opts, targetKey)
				l2k[targetKey] = targetKey
				k2l[strings.ToLower(targetKey)] = targetKey
			}
		}
	}

	sortStringsNaturalFold(opts)
	e.mu.Lock()
	e.eventLabelToKey = l2k
	e.eventKeyToLabel = k2l
	e.mu.Unlock()

	e.syncing = true
	e.eventSelect.Options = opts
	if lbl, ok := k2l[strings.ToLower(targetKey)]; ok {
		e.eventSelect.SetSelected(lbl)
	} else if len(opts) > 0 {
		e.eventSelect.SetSelected(opts[0])
	}
	e.eventSelect.Refresh()
	e.syncing = false
}

func (e *botTriggerEditor) syncSectionVisibility(forceRefresh bool) {
	src := e.selectedSourceKey()
	switch src {
	case "plugin_trigger":
		e.platRow.Hide()
		e.eventRow.Hide()
		e.obsEventRow.Hide()
		e.obsInputSection.Hide()
		e.obsMuteStateRow.Hide()
		e.pluginRow.Show()
		e.rawKindRow.Show()
		e.rewardSection.Hide()
		e.amountSection.Hide()
		e.updatePluginTriggerHint()
	case "obs_event":
		e.platRow.Hide()
		e.eventRow.Hide()
		e.obsEventRow.Show()
		e.pluginRow.Hide()
		e.rewardSection.Hide()
		e.amountSection.Hide()

		obsKey := e.selectedOBSEventKey()
		if obsKey == "custom" {
			e.rawKindRow.Show()
		} else {
			e.rawKindRow.Hide()
		}
		if obsKey == "InputMuteStateChanged" || obsKey == "CurrentProgramSceneChanged" || obsKey == "CurrentPreviewSceneChanged" {
			e.obsInputSection.Show()
			e.refreshOBSTriggerSuggestions(forceRefresh)
		} else {
			e.obsInputSection.Hide()
		}
		if obsKey == "InputMuteStateChanged" {
			e.obsMuteStateRow.Show()
		} else {
			e.obsMuteStateRow.Hide()
		}
	default: // "platform_event"
		e.platRow.Show()
		e.eventRow.Show()
		e.obsEventRow.Hide()
		e.obsInputSection.Hide()
		e.obsMuteStateRow.Hide()
		e.pluginRow.Hide()
		e.rawKindRow.Hide()

		evKey := e.selectedEventKey()
		plat := e.selectedPlatformKey()
		spec, known := findPlatformEventSpec(evKey)
		if !known || spec.HasItemFilter {
			e.rewardSection.Show()
			e.refreshItemSuggestions(forceRefresh)
		} else {
			e.rewardSection.Hide()
		}

		if !known || spec.HasAmount {
			unit := platformEventAmountUnit(spec, plat)
			if unit == "" {
				unit = "Amount"
			}
			e.amtUnitLbl.SetText(fmt.Sprintf("Unit: %s (leave Max = 0 for no upper limit; set Min = Max for an exact value).", unit))
			e.amountSection.Show()
		} else {
			e.amountSection.Hide()
		}
	}
	e.Relayout()
}

func (e *botTriggerEditor) setRewardSuggestions(opts []string, displayToVal map[string]string, hint string) {
	sortedOpts := slices.Clone(opts)
	sortStringsNaturalFold(sortedOpts)
	e.mu.Lock()
	e.rewardOptions = sortedOpts
	e.rewardDisplayToValue = displayToVal
	e.mu.Unlock()
	prevSync := e.syncing
	e.syncing = true
	e.rewardEntry.SetOptions(filterSelectOptions(sortedOpts, e.rewardEntry.Text))
	e.syncing = prevSync
	e.rewardHintLbl.SetText(hint)
	e.Relayout()
}

func (e *botTriggerEditor) refreshItemSuggestions(forceRefresh bool) {
	plat := strings.ToLower(strings.TrimSpace(e.selectedPlatformKey()))
	evKey := strings.ToLower(strings.TrimSpace(e.selectedEventKey()))
	gen := e.fetchGen.Add(1)

	switch {
	case evKey == "cheer":
		presets := []string{
			"On-Screen Celebration",
			"Gigantified Emote",
			"Message Effects",
			"Bits Combo",
		}
		d2v := make(map[string]string, len(presets))
		for _, p := range presets {
			d2v[p] = p
		}
		e.rewardRefreshBtn.Hide()
		e.setRewardSuggestions(presets, d2v, "Optional: filter by Twitch Power-Up / Bits Combo name, or leave blank for all Bits cheers.")

	case evKey == "gift" && plat == "tiktok":
		e.rewardRefreshBtn.Show()
		e.rewardRefreshBtn.Enable()
		var opts []string
		d2v := make(map[string]string)
		if e.session != nil {
			for _, g := range e.session.ListTikTokGifts() {
				lbl := fmt.Sprintf("%s (%d Diamonds)", g.Name, g.Diamonds)
				opts = append(opts, lbl)
				d2v[lbl] = g.Name
			}
		}
		if len(opts) == 0 {
			opts = []string{"Heart Me", "Rose"}
			d2v["Heart Me"] = "Heart Me"
			d2v["Rose"] = "Rose"
		}
		e.setRewardSuggestions(opts, d2v, fmt.Sprintf("Pick from %d cataloged TikTok gifts (connect to a live stream for full room gifts) or type a gift name.", len(opts)))

	case evKey == "gift" && plat == "youtube":
		e.rewardRefreshBtn.Hide()
		presets := []string{"100", "Heart", "Rose", "Donut", "Pizza", "Crown", "Rocket"}
		d2v := make(map[string]string, len(presets))
		for _, p := range presets {
			d2v[p] = p
		}
		e.setRewardSuggestions(presets, d2v, "Pick a common YouTube Jewels gift or type any gift name.")

	case evKey == "redemption" && (plat == "twitch" || plat == ""):
		e.rewardRefreshBtn.Show()
		autoOpts := []string{
			"Highlight My Message",
			"Send a Message in Sub-Only Mode",
			"Unlock a Random Sub Emote",
			"Choose an Emote to Unlock",
			"Modify a Single Emote",
		}
		d2v := make(map[string]string, len(autoOpts))
		for _, a := range autoOpts {
			d2v[a] = a
		}
		e.setRewardSuggestions(autoOpts, d2v, "Loading Twitch custom Channel Points rewards...")
		if e.session == nil {
			e.rewardRefreshBtn.Disable()
			e.rewardHintLbl.SetText("Pick an automatic Twitch reward or type a custom reward title.")
			e.Relayout()
			return
		}
		e.rewardRefreshBtn.Enable()
		go func() {
			reqCtx, cancel := context.WithTimeout(e.ctx, 4*time.Second)
			defer cancel()
			rewards, err := e.session.ListTwitchCustomRewards(reqCtx)
			if e.ctx.Err() != nil || e.fetchGen.Load() != gen {
				return
			}
			if err != nil {
				fyne.Do(func() {
					uiRenderMu.Lock()
					defer uiRenderMu.Unlock()
					if e.ctx.Err() != nil || e.fetchGen.Load() != gen {
						return
					}
					if forceRefresh && e.onStatus != nil {
						e.onStatus("Could not fetch Twitch custom rewards: " + err.Error())
					}
					e.rewardHintLbl.SetText("Connect Twitch OAuth (with broadcaster Channel Points access) to list custom rewards, or type a reward title.")
					e.Relayout()
				})
				return
			}
			opts := make([]string, 0, len(rewards)+len(autoOpts))
			nextMap := make(map[string]string, len(rewards)+len(autoOpts))
			for _, rw := range rewards {
				lbl := fmt.Sprintf("%s (%d pts)", rw.Title, rw.Cost)
				opts = append(opts, lbl)
				nextMap[lbl] = rw.Title
			}
			for _, a := range autoOpts {
				opts = append(opts, a)
				nextMap[a] = a
			}
			fyne.Do(func() {
				uiRenderMu.Lock()
				defer uiRenderMu.Unlock()
				if e.ctx.Err() != nil || e.fetchGen.Load() != gen {
					return
				}
				e.setRewardSuggestions(opts, nextMap, fmt.Sprintf("Loaded %d Twitch custom reward(s) + automatic rewards. Type or pick one.", len(rewards)))
			})
		}()

	case evKey == "redemption" && plat == "kick":
		e.rewardRefreshBtn.Show()
		e.setRewardSuggestions(nil, map[string]string{}, "Loading Kick channel rewards...")
		if e.session == nil {
			e.rewardRefreshBtn.Disable()
			e.rewardHintLbl.SetText("Type a Kick reward title.")
			e.Relayout()
			return
		}
		e.rewardRefreshBtn.Enable()
		go func() {
			reqCtx, cancel := context.WithTimeout(e.ctx, 4*time.Second)
			defer cancel()
			rewards, err := e.session.ListKickCustomRewards(reqCtx)
			if e.ctx.Err() != nil || e.fetchGen.Load() != gen {
				return
			}
			fyne.Do(func() {
				uiRenderMu.Lock()
				defer uiRenderMu.Unlock()
				if e.ctx.Err() != nil || e.fetchGen.Load() != gen {
					return
				}
				if err != nil {
					if forceRefresh && e.onStatus != nil {
						e.onStatus("Could not fetch Kick rewards: " + err.Error())
					}
					e.setRewardSuggestions(nil, map[string]string{}, "Connect Kick OAuth to load rewards or type a reward title.")
					return
				}
				if len(rewards) == 0 {
					e.setRewardSuggestions(nil, map[string]string{}, "No Kick channel rewards returned — type a reward title manually.")
					return
				}
				opts := make([]string, 0, len(rewards))
				nextMap := make(map[string]string, len(rewards))
				for _, rw := range rewards {
					lbl := fmt.Sprintf("%s (%d pts)", rw.Title, rw.Cost)
					opts = append(opts, lbl)
					nextMap[lbl] = rw.Title
				}
				e.setRewardSuggestions(opts, nextMap, fmt.Sprintf("Loaded %d Kick channel reward(s).", len(rewards)))
			})
		}()

	default:
		e.rewardRefreshBtn.Hide()
		e.setRewardSuggestions(nil, map[string]string{}, "Optional: filter by reward, gift, or sticker name (leave blank to match all).")
	}
}

func (e *botTriggerEditor) setOBSInputOptions(opts []string) {
	e.mu.Lock()
	e.allOBSInputOpts = slices.Clone(opts)
	e.mu.Unlock()
	if e.obsInputEntry == nil {
		return
	}
	prevSync := e.syncing
	e.syncing = true
	e.obsInputEntry.SetOptions(filterSelectOptions(opts, e.obsInputEntry.Text))
	e.syncing = prevSync
}

func (e *botTriggerEditor) refreshOBSTriggerSuggestions(forceRefresh bool) {
	if e.obsInputEntry == nil {
		return
	}
	obsKey := e.selectedOBSEventKey()
	isScene := obsKey == "CurrentProgramSceneChanged" || obsKey == "CurrentPreviewSceneChanged"
	if e.session == nil || e.session.OBSClient() == nil || !e.session.OBSClient().IsConnected() {
		e.setOBSInputOptions(nil)
		if isScene {
			e.obsInputHintLbl.SetText("Optional: filter by OBS scene name (connect to OBS to pick from your scenes, or leave blank for any).")
		} else {
			e.obsInputHintLbl.SetText("Optional: filter by OBS audio input name such as Mic/Aux (connect to OBS to list inputs, or leave blank for any).")
		}
		e.Relayout()
		return
	}

	client := e.session.OBSClient()
	applySnap := func() {
		snap := client.DiscoverySnapshot()
		if isScene {
			scenes := slices.Clone(snap.Scenes)
			sortStringsNaturalFold(scenes)
			e.setOBSInputOptions(scenes)
			e.obsInputHintLbl.SetText(fmt.Sprintf("Loaded %d OBS scene(s). Leave blank to match any scene change.", len(scenes)))
		} else {
			opts := sortedOBSInputNames(snap.Inputs, true)
			e.setOBSInputOptions(opts)
			e.obsInputHintLbl.SetText(fmt.Sprintf("Loaded %d OBS input(s) (audio sources first). Leave blank to match any input.", len(opts)))
		}
		e.Relayout()
	}

	if !forceRefresh {
		applySnap()
		return
	}

	gen := e.fetchGen.Add(1)
	go func() {
		reqCtx, cancel := context.WithTimeout(e.ctx, 4*time.Second)
		defer cancel()
		if isScene {
			_, _ = client.ListScenes(reqCtx, true)
		} else {
			_, _ = client.ListInputs(reqCtx, true)
		}
		if e.ctx.Err() != nil || e.fetchGen.Load() != gen {
			return
		}
		fyne.Do(func() {
			uiRenderMu.Lock()
			defer uiRenderMu.Unlock()
			if e.ctx.Err() != nil || e.fetchGen.Load() != gen {
				return
			}
			applySnap()
		})
	}()
}

// ApplyTo writes the trigger configuration from the editor widgets onto dst.
func (e *botTriggerEditor) ApplyTo(dst *config.BotTriggerDef) {
	if dst == nil {
		return
	}
	src := e.selectedSourceKey()
	dst.Source = src

	switch src {
	case "platform_event":
		dst.Platform = e.selectedPlatformKey()
		dst.EventKind = e.selectedEventKey()

		rawFilter := strings.TrimSpace(e.rewardEntry.Text)
		e.mu.RLock()
		if mapped, ok := e.rewardDisplayToValue[rawFilter]; ok {
			rawFilter = mapped
		}
		e.mu.RUnlock()
		dst.RewardFilter = strings.TrimSpace(rawFilter)
		dst.ItemFilterMode = botOptionKey(botItemFilterModeOptions, e.filterModeSelect.Selected)
		if dst.ItemFilterMode == "" {
			dst.ItemFilterMode = "exact"
		}
		dst.OBSInputFilter = ""
		dst.OBSMuteState = ""

		minAmt, _ := strconv.ParseFloat(strings.TrimSpace(e.minAmtEntry.Text), 64)
		maxAmt, _ := strconv.ParseFloat(strings.TrimSpace(e.maxAmtEntry.Text), 64)
		dst.MinAmount = max(0, minAmt)
		dst.MaxAmount = max(0, maxAmt)
	case "obs_event":
		dst.Platform = ""
		obsKey := e.selectedOBSEventKey()
		if obsKey == "custom" {
			dst.EventKind = strings.TrimSpace(e.rawKindEntry.Text)
		} else {
			dst.EventKind = obsKey
		}
		if obsKey == "InputMuteStateChanged" || obsKey == "CurrentProgramSceneChanged" || obsKey == "CurrentPreviewSceneChanged" {
			dst.OBSInputFilter = strings.TrimSpace(e.obsInputEntry.Text)
		} else {
			dst.OBSInputFilter = ""
		}
		if obsKey == "InputMuteStateChanged" {
			dst.OBSMuteState = botOptionKey(botOBSMuteStateFilterOptions, e.obsMuteStateSel.Selected)
		} else {
			dst.OBSMuteState = ""
		}
		dst.RewardFilter = ""
		dst.ItemFilterMode = ""
		dst.MinAmount = 0
		dst.MaxAmount = 0
	default:
		dst.Platform = ""
		dst.EventKind = strings.TrimSpace(e.rawKindEntry.Text)
		dst.RewardFilter = ""
		dst.ItemFilterMode = ""
		dst.OBSInputFilter = ""
		dst.OBSMuteState = ""
		dst.MinAmount = 0
		dst.MaxAmount = 0
	}

	cd, _ := strconv.Atoi(strings.TrimSpace(e.globalCDEntry.Text))
	ucd, _ := strconv.Atoi(strings.TrimSpace(e.userCDEntry.Text))
	dst.CooldownSec = max(0, cd)
	dst.UserCooldownSec = max(0, ucd)
	dst.ConsumeTTS = e.consumeTTSChk.Checked
	dst.ActionID = e.actToID[e.actSelect.Selected]

	dst.Name = strings.TrimSpace(e.nameEntry.Text)
	if e.groupEntry != nil {
		dst.Group = strings.TrimSpace(e.groupEntry.Text)
	}
	if dst.Name == "" {
		switch src {
		case "platform_event":
			lbl := botOptionLabel(botPlatformEventOptions, dst.EventKind)
			if dst.RewardFilter != "" {
				dst.Name = fmt.Sprintf("%s (%s)", lbl, dst.RewardFilter)
			} else {
				dst.Name = lbl
			}
		case "obs_event":
			lbl := botOptionLabel(botOBSEventPresetOptions, dst.EventKind)
			if strings.EqualFold(dst.EventKind, "InputMuteStateChanged") {
				lbl = "OBS Audio Mute"
				if dst.OBSInputFilter != "" {
					lbl += ": " + dst.OBSInputFilter
				}
				if ms := strings.ToLower(strings.TrimSpace(dst.OBSMuteState)); ms == "muted" || ms == "unmuted" {
					lbl += " (" + botOptionLabel(botOBSMuteStateFilterOptions, ms) + ")"
				}
			} else if dst.OBSInputFilter != "" {
				lbl = fmt.Sprintf("%s (%s)", lbl, dst.OBSInputFilter)
			}
			dst.Name = lbl
		default:
			if lbl, ok := e.plugChoices.IDToOpt[dst.EventKind]; ok && strings.TrimSpace(lbl) != "" {
				dst.Name = lbl
			} else {
				dst.Name = dst.EventKind
			}
		}
	}
}

func (e *botTriggerEditor) updatePluginTriggerHint() {
	if e.pluginHintLbl == nil {
		return
	}
	setHint := func(text string) {
		e.pluginHintLbl.SetText(text)
		e.Relayout()
	}
	trigID := strings.TrimSpace(e.rawKindEntry.Text)
	if trigID == "" {
		if len(e.plugChoices.Options) == 0 {
			setHint("No running plugins currently export custom triggers. You can still type a custom Event ID below.")
		} else {
			setHint("Pick a plugin trigger above or enter a custom Event ID.")
		}
		return
	}
	desc := strings.TrimSpace(e.plugChoices.IDToDesc[trigID])
	args := e.plugChoices.IDToArgs[trigID]
	var parts []string
	if desc != "" {
		parts = append(parts, desc)
	}
	if len(args) > 0 {
		tokens := make([]string, 0, len(args))
		for _, a := range args {
			if k := strings.TrimSpace(a.GetKey()); k != "" {
				tokens = append(tokens, "%"+k+"%")
			}
		}
		if len(tokens) > 0 {
			parts = append(parts, "Variables: "+strings.Join(tokens, ", "))
		}
	}
	if len(parts) == 0 {
		setHint("Fires when a plugin emits " + trigID + ".")
		return
	}
	setHint(strings.Join(parts, "\n"))
}
