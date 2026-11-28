package ui

import (
	"context"
	"fmt"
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
)

type pluginTriggerChoices struct {
	Options  []string
	OptToID  map[string]string
	IDToOpt  map[string]string
}

// botTriggerEditor builds and manages the dynamic Bot Automation Event Trigger dialog form.
type botTriggerEditor struct {
	win        fyne.Window
	session    *app.Session
	onStatus   func(string)
	ctx        context.Context
	cancel     context.CancelFunc
	actToID    map[string]string
	idToAct    map[string]string
	plugChoices pluginTriggerChoices

	mu                   sync.RWMutex
	syncing              bool
	fetchGen             atomic.Uint64
	rewardOptions        []string
	rewardDisplayToValue map[string]string
	eventLabelToKey      map[string]string
	eventKeyToLabel      map[string]string

	nameEntry        *widget.Entry
	sourceSelect     *widget.Select
	platSelect       *widget.Select
	eventSelect      *widget.Select
	pluginTrigPicker *widget.Select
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

	platRow       *fyne.Container
	eventRow      *fyne.Container
	pluginRow     *fyne.Container
	rawKindRow    *fyne.Container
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
	ed.initWidgets(cur, actLabels)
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

func (e *botTriggerEditor) initWidgets(cur config.BotTriggerDef, actLabels []string) {
	e.nameEntry = widget.NewEntry()
	e.nameEntry.SetPlaceHolder("Descriptive trigger name (optional)")
	e.nameEntry.SetText(cur.Name)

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
	e.rawKindEntry.SetPlaceHolder("Plugin trigger ID or OBS event type (e.g. CurrentProgramSceneChanged)")
	e.rawKindEntry.SetText(cur.EventKind)

	e.pluginTrigPicker = widget.NewSelect(e.plugChoices.Options, func(sel string) {
		if e.syncing {
			return
		}
		if id, ok := e.plugChoices.OptToID[sel]; ok {
			e.rawKindEntry.SetText(id)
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

	e.rewardEntry = widget.NewSelectEntry(nil)
	e.rewardEntry.SetPlaceHolder("Reward title, gift name, or Power-Up (blank = any)")
	e.rewardEntry.SetText(cur.RewardFilter)
	e.rewardEntry.OnChanged = func(val string) {
		if e.syncing {
			return
		}
		e.mu.RLock()
		mapped, ok := e.rewardDisplayToValue[val]
		e.mu.RUnlock()
		if ok && mapped != val {
			e.syncing = true
			e.rewardEntry.SetText(mapped)
			e.syncing = false
		}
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
	e.pluginRow = container.NewVBox(widget.NewForm(widget.NewFormItem("Plugin Trigger", e.pluginTrigPicker)))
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

	e.root = container.NewVBox(
		widget.NewForm(
			widget.NewFormItem("Name", e.nameEntry),
			widget.NewFormItem("Source", e.sourceSelect),
		),
		e.platRow,
		e.eventRow,
		e.pluginRow,
		e.rawKindRow,
		e.rewardSection,
		e.amountSection,
		cdGrid,
		e.consumeTTSChk,
		widget.NewForm(widget.NewFormItem("Action", e.actSelect)),
	)
}

func (e *botTriggerEditor) selectedPlatformKey() string {
	return botOptionKey(botPlatformOptions, e.platSelect.Selected)
}

func (e *botTriggerEditor) selectedSourceKey() string {
	return botOptionKey(botTriggerSourceOptions, e.sourceSelect.Selected)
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
		e.pluginRow.Show()
		e.rawKindRow.Show()
		e.rewardSection.Hide()
		e.amountSection.Hide()
	case "obs_event":
		e.platRow.Hide()
		e.eventRow.Hide()
		e.pluginRow.Hide()
		e.rawKindRow.Show()
		e.rewardSection.Hide()
		e.amountSection.Hide()
	default: // "platform_event"
		e.platRow.Show()
		e.eventRow.Show()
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
}

func (e *botTriggerEditor) setRewardSuggestions(opts []string, displayToVal map[string]string, hint string) {
	e.mu.Lock()
	e.rewardOptions = append([]string(nil), opts...)
	e.rewardDisplayToValue = displayToVal
	e.mu.Unlock()
	e.rewardEntry.SetOptions(opts)
	e.rewardHintLbl.SetText(hint)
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
		e.setRewardSuggestions(autoOpts, d2v, "🟡 Loading Twitch custom Channel Points rewards...")
		if e.session == nil {
			e.rewardRefreshBtn.Disable()
			e.rewardHintLbl.SetText("Pick an automatic Twitch reward or type a custom reward title.")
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
					e.rewardHintLbl.SetText("⚪ Connect Twitch OAuth (with broadcaster Channel Points access) to list custom rewards, or type a reward title.")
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
				e.setRewardSuggestions(opts, nextMap, fmt.Sprintf("🟢 Loaded %d Twitch custom reward(s) + automatic rewards. Type or pick one.", len(rewards)))
			})
		}()

	case evKey == "redemption" && plat == "kick":
		e.rewardRefreshBtn.Show()
		e.setRewardSuggestions(nil, map[string]string{}, "🟡 Loading Kick channel rewards...")
		if e.session == nil {
			e.rewardRefreshBtn.Disable()
			e.rewardHintLbl.SetText("Type a Kick reward title.")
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
					e.setRewardSuggestions(nil, map[string]string{}, "⚪ Connect Kick OAuth to load rewards or type a reward title.")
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
				e.setRewardSuggestions(opts, nextMap, fmt.Sprintf("🟢 Loaded %d Kick channel reward(s).", len(rewards)))
			})
		}()

	default:
		e.rewardRefreshBtn.Hide()
		e.setRewardSuggestions(nil, map[string]string{}, "Optional: filter by reward, gift, or sticker name (leave blank to match all).")
	}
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

		minAmt, _ := strconv.ParseFloat(strings.TrimSpace(e.minAmtEntry.Text), 64)
		maxAmt, _ := strconv.ParseFloat(strings.TrimSpace(e.maxAmtEntry.Text), 64)
		dst.MinAmount = max(0, minAmt)
		dst.MaxAmount = max(0, maxAmt)
	default:
		dst.Platform = ""
		dst.EventKind = strings.TrimSpace(e.rawKindEntry.Text)
		dst.RewardFilter = ""
		dst.ItemFilterMode = ""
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
	if dst.Name == "" {
		if src == "platform_event" {
			lbl := botOptionLabel(botPlatformEventOptions, dst.EventKind)
			if dst.RewardFilter != "" {
				dst.Name = fmt.Sprintf("%s (%s)", lbl, dst.RewardFilter)
			} else {
				dst.Name = lbl
			}
		} else {
			dst.Name = dst.EventKind
		}
	}
}
