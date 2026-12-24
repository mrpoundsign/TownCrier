package ui

import (
	"context"
	"fmt"
	"image/color"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func formatHTTPHeaderLines(headers map[string]string) string {
	if len(headers) == 0 {
		return ""
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		if strings.TrimSpace(k) != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	slices.Sort(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, strings.TrimSpace(k)+": "+headers[k])
	}
	return strings.Join(lines, "\n")
}

func parseHTTPHeaderLines(raw string) map[string]string {
	var out map[string]string
	for line := range strings.SplitSeq(raw, "\n") {
		clean := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if clean == "" {
			continue
		}
		k, v, ok := strings.Cut(clean, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		key = http.CanonicalHeaderKey(key)
		out[key] = strings.TrimSpace(v)
	}
	return out
}

func (v *BotTabView) openSubActionDialog(actIdx, stepIdx int) {
	v.openSubActionDialogAt(actIdx, nil, stepIdx)
}

func (v *BotTabView) openSubActionDialogAt(actIdx int, path []subActionBranchRef, stepIdx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig().Bot
	if actIdx < 0 || actIdx >= len(cfg.Actions) {
		return
	}
	targetSlice, ok := resolveSubActionSlice(&cfg.Actions[actIdx], path)
	if !ok {
		return
	}
	editing := stepIdx >= 0 && stepIdx < len(*targetSlice)
	var cur config.BotSubActionDef
	if editing {
		cur = (*targetSlice)[stepIdx]
		if isCSharpSidecarStep(cur) {
			v.openCSharpStepEditorDialog(actIdx, cfg.Actions[actIdx].ID, path, stepIdx)
			return
		}
	} else {
		cur = config.BotSubActionDef{ID: newBotItemID("step"), Kind: "send_chat", Enabled: true}
	}
	targetPath := slices.Clone(path)

	kindSelect := widget.NewSelect(botOptionLabels(botSubActionKindOptions), nil)
	kindSelect.SetSelected(botOptionLabel(botSubActionKindOptions, cur.Kind))
	if kindSelect.Selected == "" {
		kindSelect.SetSelected(botOptionLabel(botSubActionKindOptions, "send_chat"))
	}

	textEntry := widget.NewMultiLineEntry()
	textEntry.SetMinRowsVisible(2)
	textEntry.SetText(cur.Text)

	notifTitleEntry := widget.NewEntry()
	notifTitleEntry.SetPlaceHolder("TownCrier")
	notifTitleEntry.SetText(cur.Title)

	fullCfg := v.currentConfig()
	var cfgVal config.Config
	if fullCfg != nil {
		cfgVal = *fullCfg
	}
	outLabels, outLabelToID, outIDToLabel := v.audioOutputDisplayMap(cfgVal, cur.AudioOutputID)
	selectedOutLabel := outIDToLabel[""]
	if lbl, ok := outIDToLabel[strings.TrimSpace(cur.AudioOutputID)]; ok {
		selectedOutLabel = lbl
	}

	const (
		soundSrcPreset = "Built-in Alert / Beep"
		soundSrcFile   = "Custom Audio File (.wav / .mp3)"
	)
	presets := audio.BuiltinSoundPresets()
	presetLabels := make([]string, 0, len(presets))
	presetLabelToID := make(map[string]string, len(presets))
	presetIDToLabel := make(map[string]string, len(presets))
	for _, p := range presets {
		presetLabels = append(presetLabels, p.Name)
		presetLabelToID[p.Name] = p.ID
		presetIDToLabel[p.ID] = p.Name
	}
	sortStringsNaturalFold(presetLabels)
	soundPresetSelect := widget.NewSelect(presetLabels, nil)
	if lbl, ok := presetIDToLabel[strings.ToLower(strings.TrimSpace(cur.SoundPreset))]; ok {
		soundPresetSelect.SetSelected(lbl)
	} else if len(presetLabels) > 0 {
		soundPresetSelect.SetSelected(presetLabels[0])
	}

	soundPathEntry := widget.NewEntry()
	soundPathEntry.SetPlaceHolder("Path to .wav or .mp3 audio file (supports %variables%)")
	soundPathEntry.SetText(cur.SoundPath)

	soundOutputSelect := widget.NewSelect(outLabels, nil)
	soundOutputSelect.SetSelected(selectedOutLabel)

	initSoundVol := cur.SoundVolume
	if initSoundVol <= 0 {
		initSoundVol = 1.0
	}
	initSoundVolPct := min(200, max(10, int(initSoundVol*100+0.5)))
	soundVolLbl := widget.NewLabel(fmt.Sprintf("%d%%", initSoundVolPct))
	soundVolSlider := widget.NewSlider(10, 200)
	soundVolSlider.Step = 5
	soundVolSlider.SetValue(float64(initSoundVolPct))
	soundVolSlider.OnChanged = func(val float64) {
		soundVolLbl.SetText(fmt.Sprintf("%d%%", int(val+0.5)))
	}
	soundVolRow := container.NewBorder(nil, nil, nil, soundVolLbl, soundVolSlider)

	soundSourceBox := container.NewVBox()
	var soundSourceSelect *widget.Select
	syncSoundSourceFields := func(src string) {
		if src == soundSrcFile {
			soundSourceBox.Objects = []fyne.CanvasObject{
				widget.NewForm(widget.NewFormItem("Audio File Path", soundPathEntry)),
			}
		} else {
			soundSourceBox.Objects = []fyne.CanvasObject{
				widget.NewForm(widget.NewFormItem("Built-in Sound", soundPresetSelect)),
			}
		}
		soundSourceBox.Refresh()
	}
	soundSourceSelect = widget.NewSelect([]string{soundSrcPreset, soundSrcFile}, syncSoundSourceFields)
	if strings.TrimSpace(cur.SoundPreset) != "" || strings.TrimSpace(cur.SoundPath) == "" {
		soundSourceSelect.SetSelected(soundSrcPreset)
	} else {
		soundSourceSelect.SetSelected(soundSrcFile)
	}
	syncSoundSourceFields(soundSourceSelect.Selected)

	testSoundBtn := widget.NewButtonWithIcon("Test Sound", theme.MediaPlayIcon(), func() {
		if v.session == nil {
			v.reportStatus("Audio test requires an active session.")
			return
		}
		outID := outLabelToID[soundOutputSelect.Selected]
		vol := float32(soundVolSlider.Value) / 100.0
		var presetID, pathStr string
		if soundSourceSelect.Selected == soundSrcPreset {
			presetID = presetLabelToID[soundPresetSelect.Selected]
		} else {
			pathStr = strings.TrimSpace(soundPathEntry.Text)
		}
		sess := v.session
		outLabel := soundOutputSelect.Selected
		v.ensureTasks().Run(func(ctx context.Context) UIEvent {
			_, err := sess.PlaySoundWithOptions(ctx, outID, presetID, pathStr, vol, false)
			return uiPostEvent{fn: func() {
				if v.closed.Load() {
					return
				}
				if err != nil {
					v.reportStatus("Warning: Sound test failed: " + err.Error())
				} else {
					v.reportStatus("Played test sound on " + outLabel)
				}
			}}
		})
	})

	eventNameEntry := widget.NewEntry()
	eventNameEntry.SetPlaceHolder("e.g. alert_triggered")
	eventNameEntry.SetText(cur.EventName)

	payloadEntry := widget.NewMultiLineEntry()
	payloadEntry.SetMinRowsVisible(2)
	payloadEntry.SetPlaceHolder(`e.g. {"user":"%user%"}`)
	payloadEntry.SetText(cur.Payload)

	platEntry := widget.NewEntry()
	platEntry.SetPlaceHolder("blank = triggering platform")
	platEntry.SetText(cur.Platform)

	opSelect := widget.NewSelect(botOptionLabels(botModerationOpOptions), nil)
	if cur.Operation != "" {
		opSelect.SetSelected(botOptionLabel(botModerationOpOptions, cur.Operation))
	} else {
		opSelect.SetSelected(botOptionLabel(botModerationOpOptions, "timeout"))
	}
	vsOpSelect := widget.NewSelect(botOptionLabels(botVoiceSubtitlesOpOptions), nil)
	if strings.EqualFold(cur.Kind, "voice_subtitles") && strings.TrimSpace(cur.Operation) != "" {
		vsOpSelect.SetSelected(botOptionLabel(botVoiceSubtitlesOpOptions, cur.Operation))
	} else {
		vsOpSelect.SetSelected(botOptionLabel(botVoiceSubtitlesOpOptions, "toggle"))
	}
	vsHintLbl := widget.NewLabelWithStyle("Pauses, resumes, or clears live Voice Subtitles (CC) while keeping Bot Voice Commands active.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	vsHintLbl.Wrapping = fyne.TextWrapWord
	targetEntry := widget.NewEntry()
	targetEntry.SetText(cur.Target)
	durEntry := widget.NewEntry()
	durEntry.SetText(strconv.Itoa(cur.DurationSeconds))

	fileOpSelect := widget.NewSelect(botOptionLabels(botFileIOOpOptions), nil)
	if strings.EqualFold(cur.Kind, "file_io") && strings.TrimSpace(cur.Operation) != "" {
		fileOpSelect.SetSelected(botOptionLabel(botFileIOOpOptions, cur.Operation))
	} else {
		fileOpSelect.SetSelected(botOptionLabel(botFileIOOpOptions, "read_random_line"))
	}
	filePathEntry := widget.NewEntry()
	filePathEntry.SetPlaceHolder("Path to .txt file (supports %variables%)")
	filePathEntry.SetText(cur.FilePath)
	fileLineIdxEntry := widget.NewEntry()
	fileLineIdxEntry.SetPlaceHolder("0-based line index (for Read Specific Line)")
	fileLineIdxEntry.SetText(cur.Value)
	fileSaveVarEntry := widget.NewEntry()
	fileSaveVarEntry.SetPlaceHolder("rawLine (default)")
	fileSaveVarEntry.SetText(cur.SaveVar)

	bcOpSelect := widget.NewSelect(botOptionLabels(botBotControlOpOptions), nil)
	if strings.EqualFold(cur.Kind, "bot_control") && strings.TrimSpace(cur.Operation) != "" {
		bcOpSelect.SetSelected(botOptionLabel(botBotControlOpOptions, cur.Operation))
	} else {
		bcOpSelect.SetSelected(botOptionLabel(botBotControlOpOptions, "set_action_enabled"))
	}
	bcOpTrigger := newSearchableSelectTrigger(bcOpSelect, "Select bot control operation...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Bot Control Operation",
			"Search bot control operations...",
			botBotControlOpPickerItems(),
			botOptionKey(botBotControlOpOptions, bcOpSelect.Selected),
			func(it botPickerItem) {
				bcOpSelect.SetSelected(it.Label)
			},
		)
	})
	bcModeEntry := widget.NewEntry()
	bcModeEntry.SetPlaceHolder("enable / disable / toggle / clear")
	bcModeEntry.SetText(cur.Mode)
	bcUserKeyEntry := widget.NewEntry()
	bcUserKeyEntry.SetPlaceHolder("blank = triggering %user%")
	bcUserKeyEntry.SetText(cur.Key)

	breakModeSelect := widget.NewSelect(botOptionLabels(botBreakModeOptions), nil)
	breakModeSelect.SetSelected(botOptionLabel(botBreakModeOptions, cur.BreakMode()))
	breakHintLbl := widget.NewLabel("Stop Action halts the entire action. Break Loop exits only the enclosing Repeat/For Each/While loop. Continue Loop skips to the next iteration.")
	breakHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	breakHintLbl.Wrapping = fyne.TextWrapWord

	commentLogSelect := widget.NewSelect([]string{"Comment (trace note only)", "Log Message (write to bot log)"}, nil)
	if strings.EqualFold(cur.Kind, "comment") && strings.EqualFold(strings.TrimSpace(cur.Operation), "log") {
		commentLogSelect.SetSelected("Log Message (write to bot log)")
	} else {
		commentLogSelect.SetSelected("Comment (trace note only)")
	}

	defaultCommentSwatchCol := color.NRGBA{R: 0x64, G: 0x74, B: 0x8B, A: 0xFF}
	initCommentHex := config.NormalizeCommentColor(cur.CommentColor)
	initCommentCol := defaultCommentSwatchCol
	if parsedCol, ok := parseHexColor(initCommentHex); ok {
		initCommentCol = parsedCol
	}
	commentColorEntry := widget.NewEntry()
	commentColorEntry.SetPlaceHolder("#0080ff (optional — blank for default)")
	commentColorEntry.SetText(initCommentHex)
	var commentColorSwatch *colorSwatchButton
	commentColorSwatch = newColorSwatchButton(initCommentCol, func() {
		if v.window == nil {
			return
		}
		curCol := defaultCommentSwatchCol
		if parsedCol, ok := parseHexColor(config.NormalizeCommentColor(commentColorEntry.Text)); ok {
			curCol = parsedCol
		}
		picker := dialog.NewColorPicker("Comment Highlight Color", "Select highlight color", func(picked color.Color) {
			if picked == nil {
				return
			}
			n := color.NRGBAModel.Convert(picked).(color.NRGBA)
			n.A = 0xFF
			hex := formatHexColor(n)
			commentColorEntry.SetText(hex)
			commentColorSwatch.SetFill(n)
		}, v.window)
		picker.Advanced = true
		picker.SetColor(curCol)
		picker.Show()
	})
	commentColorEntry.OnChanged = func(txt string) {
		if parsedCol, ok := parseHexColor(config.NormalizeCommentColor(txt)); ok {
			commentColorSwatch.SetFill(parsedCol)
		} else {
			commentColorSwatch.SetFill(defaultCommentSwatchCol)
		}
	}
	clearCommentColorBtn := widget.NewButton("Clear", func() {
		commentColorEntry.SetText("")
	})
	clearCommentColorBtn.Importance = widget.LowImportance
	commentColorRow := container.NewBorder(nil, nil, commentColorSwatch, clearCommentColorBtn, commentColorEntry)

	redemptionStatusSelect := widget.NewSelect(botOptionLabels(botRedemptionStatusOptions), nil)
	if strings.TrimSpace(cur.RedemptionStatus) != "" {
		redemptionStatusSelect.SetSelected(botOptionLabel(botRedemptionStatusOptions, cur.RedemptionStatus))
	} else {
		redemptionStatusSelect.SetSelected(botOptionLabel(botRedemptionStatusOptions, "FULFILLED"))
	}
	rewardIDEntry := widget.NewEntry()
	rewardIDEntry.SetPlaceHolder("blank = %rewardId% (from triggering redemption)")
	rewardIDEntry.SetText(cur.RewardID)
	redemptionIDEntry := widget.NewEntry()
	redemptionIDEntry.SetPlaceHolder("blank = %redemptionId% (from triggering redemption)")
	redemptionIDEntry.SetText(cur.RedemptionID)

	curAction := &cfg.Actions[actIdx]
	botVars := v.botTemplateVars(cfg, curAction)
	condPresets := declaredConditionPresetsWithStore(cfg, curAction, v.botStore())

	incScopeOpts := botVarScopeOptions[:4]
	initScope := canonicalBotVarScope(cur.Scope)
	if initScope == "arg" {
		initScope = "global_persistent"
	}
	scopeSelect := widget.NewSelect(botOptionLabels(incScopeOpts), nil)
	scopeSelect.SetSelected(botOptionLabel(incScopeOpts, initScope))

	varKindSelect := widget.NewSelect(botOptionLabels(botVarKindOptions), nil)
	varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, cur.VarKind))

	userKeyEntry := widget.NewEntry()
	userKeyEntry.SetPlaceHolder("Per-user variable name")
	userKeyEntry.SetText(cur.Key)

	varKeyHintLbl := widget.NewLabel("")
	varKeyHintLbl.TextStyle = fyne.TextStyle{Italic: true}
	varKeyHintLbl.Wrapping = fyne.TextWrapWord

	var varOptionToKey map[string]string
	var varKeyToKind map[string]string
	var syncingVarKey bool
	varKeySelect := widget.NewSelect(nil, func(sel string) {
		if syncingVarKey {
			return
		}
		if k, ok := varOptionToKey[sel]; ok {
			if kind, hasKind := varKeyToKind[k]; hasKind && kind != "" {
				varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, kind))
			}
		}
	})
	varKeyBox := container.NewVBox(varKeySelect, varKeyHintLbl)

	syncVarKeyOptions := func(scopeKey, preferredKey string) {
		if scopeKey == "user_persistent" {
			varKeyBox.Objects = []fyne.CanvasObject{userKeyEntry}
			varKeyBox.Refresh()
			return
		}
		varOptionToKey, varKeyToKind = populateBotVarKeyChoices(cfg, curAction, scopeKey, preferredKey, []string{"int", "float"}, varKeySelect, varKeyHintLbl, varKindSelect, &syncingVarKey)
		varKeyBox.Objects = []fyne.CanvasObject{varKeySelect, varKeyHintLbl}
		varKeyBox.Refresh()
	}

	syncVarKeyOptions(initScope, cur.Key)
	scopeSelect.OnChanged = func(sel string) {
		nextScope := botOptionKey(incScopeOpts, sel)
		pref := strings.TrimSpace(cur.Key)
		if k, ok := varOptionToKey[varKeySelect.Selected]; ok {
			pref = k
		}
		syncVarKeyOptions(nextScope, pref)
	}

	setVarEditor := newBotSetVarEditor(v.window, cfg, curAction, cur, botVars, v.onStatus)
	var missingScopesFn func(platform, operation string) []string
	if v.session != nil {
		missingScopesFn = v.session.MissingPlatformActionScopes
	}
	platformEditor := newBotPlatformActionEditor(v.window, cur, botVars, v.onStatus, missingScopesFn)

	deltaEntry := widget.NewEntry()
	if cur.Delta != 0 {
		deltaEntry.SetText(strconv.FormatFloat(cur.Delta, 'f', -1, 64))
	} else {
		deltaEntry.SetText("1")
	}

	delayEntry := widget.NewEntry()
	delayEntry.SetPlaceHolder("Milliseconds (e.g. 500) or %var% / $math(...)$")
	if strings.TrimSpace(cur.DelayExpr) != "" {
		delayEntry.SetText(cur.DelayExpr)
	} else {
		delayEntry.SetText(strconv.Itoa(cur.DelayMs))
	}

	httpMethodSelect := widget.NewSelect([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, nil)
	if m := strings.ToUpper(strings.TrimSpace(cur.Method)); m != "" {
		httpMethodSelect.SetSelected(m)
	} else {
		httpMethodSelect.SetSelected("GET")
	}
	httpURLEntry := widget.NewEntry()
	httpURLEntry.SetText(cur.URL)
	httpHeadersEntry := widget.NewMultiLineEntry()
	httpHeadersEntry.SetMinRowsVisible(2)
	httpHeadersEntry.SetPlaceHolder("Optional headers (one per line), e.g.\nContent-Type: application/json\nAuthorization: Bearer %var%")
	httpHeadersEntry.SetText(formatHTTPHeaderLines(cur.Headers))
	httpBodyEntry := widget.NewMultiLineEntry()
	httpBodyEntry.SetMinRowsVisible(3)
	httpBodyEntry.SetPlaceHolder("Optional body (JSON bodies default to Content-Type: application/json)")
	httpBodyEntry.SetText(cur.Body)
	httpSaveVarEntry := widget.NewEntry()
	httpSaveVarEntry.SetText(cur.SaveVar)
	httpParseJSONCheck := widget.NewCheck("Flatten JSON response fields into args (e.g. %var.field%)", nil)
	httpParseJSONCheck.SetChecked(cur.ParseJSON)

	obsEditor := newOBSSubActionEditor(v.window, v.obsClient(), cur, botVars, v.onStatus)

	// Cascading Plugin -> Action pickers (no raw UUIDs or Action IDs exposed in UI)
	pluginLabels, pluginLabelToUUID, pluginUUIDToLabel, pluginByUUID := v.pluginDisplayMap(cur.PluginUUID)
	selectedPluginUUID := strings.TrimSpace(cur.PluginUUID)
	selectedPluginActionID := strings.TrimSpace(cur.PluginActionID)

	pluginParamsEditor := newBotPluginParamsEditor(v.window, cur.Params, botVars, v.onStatus)
	syncPluginActionParams := func() {
		var pPtr *pluginhost.PluginStatus
		if st, ok := pluginByUUID[selectedPluginUUID]; ok {
			pPtr = &st
		}
		pluginParamsEditor.SetAction(findPluginActionDescriptor(pPtr, selectedPluginActionID))
	}

	var actLabelToID map[string]string
	var actDescByID map[string]string
	pluginActDescLbl := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	pluginActDescLbl.Wrapping = fyne.TextWrapWord

	pluginActSelect := widget.NewSelect(nil, func(sel string) {
		if id, ok := actLabelToID[sel]; ok {
			selectedPluginActionID = id
			pluginActDescLbl.SetText(actDescByID[id])
		} else {
			selectedPluginActionID = ""
			pluginActDescLbl.SetText("")
		}
		syncPluginActionParams()
	})
	pluginActSelect.PlaceHolder = "Select an action..."

	allPluginActionItems := func() []botPickerItem {
		var items []botPickerItem
		for _, pLbl := range pluginLabels {
			uuid := pluginLabelToUUID[pLbl]
			st, ok := pluginByUUID[uuid]
			if !ok {
				continue
			}
			actLbls, actToID, _, actDescs := pluginActionDisplayMap(&st, "")
			for _, aLbl := range actLbls {
				actID := actToID[aLbl]
				items = append(items, botPickerItem{
					Key:      uuid + "\x00" + actID,
					Label:    aLbl,
					Group:    st.Name,
					Detail:   st.Name,
					Keywords: strings.TrimSpace(actDescs[actID] + " " + actID + " " + st.Name + " " + uuid),
				})
			}
		}
		return items
	}

	var pluginActTrigger *searchableSelectTrigger
	syncPluginActions := func(pluginUUID, preferredActionID string) {
		var pPtr *pluginhost.PluginStatus
		if st, ok := pluginByUUID[pluginUUID]; ok {
			pPtr = &st
		}
		var actLabels []string
		var actIDToLabel map[string]string
		actLabels, actLabelToID, actIDToLabel, actDescByID = pluginActionDisplayMap(pPtr, preferredActionID)
		pluginActSelect.Options = actLabels
		if len(actLabels) == 0 {
			pluginActSelect.ClearSelected()
			pluginActSelect.Disable()
			selectedPluginActionID = ""
			pluginActDescLbl.SetText("Selected plugin exports no actions.")
			pluginActSelect.Refresh()
			if pluginActTrigger != nil {
				pluginActTrigger.Refresh()
			}
			syncPluginActionParams()
			return
		}
		pluginActSelect.Enable()
		if lbl, ok := actIDToLabel[preferredActionID]; ok {
			pluginActSelect.SetSelected(lbl)
		} else {
			pluginActSelect.SetSelected(actLabels[0])
		}
		pluginActSelect.Refresh()
		if pluginActTrigger != nil {
			pluginActTrigger.Refresh()
		}
		syncPluginActionParams()
	}

	pluginSelect := widget.NewSelect(pluginLabels, func(sel string) {
		if uuid, ok := pluginLabelToUUID[sel]; ok {
			prevUUID := selectedPluginUUID
			selectedPluginUUID = uuid
			prefAct := ""
			if prevUUID == uuid {
				prefAct = selectedPluginActionID
			}
			syncPluginActions(uuid, prefAct)
		}
	})
	pluginSelect.PlaceHolder = "No plugins installed"
	pluginActTrigger = newSearchableSelectTrigger(pluginActSelect, "Select plugin action...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Plugin Action",
			"Search across all plugins (e.g. goxlr mute, spotify, obs)...",
			allPluginActionItems(),
			selectedPluginUUID+"\x00"+selectedPluginActionID,
			func(it botPickerItem) {
				parts := strings.SplitN(it.Key, "\x00", 2)
				if len(parts) != 2 {
					return
				}
				uuid, actID := parts[0], parts[1]
				selectedPluginActionID = actID
				if selectedPluginUUID != uuid {
					selectedPluginUUID = uuid
					if pLbl, ok := pluginUUIDToLabel[uuid]; ok {
						pluginSelect.SetSelected(pLbl)
						return
					}
				}
				syncPluginActions(uuid, actID)
			},
		)
	}).SetAllowWhenEmpty(len(allPluginActionItems()) > 0)
	if len(pluginLabels) == 0 {
		pluginSelect.Disable()
		pluginActSelect.Disable()
		pluginActTrigger.Refresh()
		pluginParamsEditor.SetAction(nil)
	} else {
		if lbl, ok := pluginUUIDToLabel[selectedPluginUUID]; ok {
			pluginSelect.SetSelected(lbl)
		} else {
			pluginSelect.SetSelected(pluginLabels[0])
		}
	}

	overlayPluginLabels, overlayPluginLabelToUUID, overlayPluginUUIDToLabel, _ := v.pluginDisplayMap(cur.PluginUUID)
	selectedOverlayPluginUUID := strings.TrimSpace(cur.PluginUUID)
	overlayPluginSelect := widget.NewSelect(overlayPluginLabels, func(sel string) {
		if uuid, ok := overlayPluginLabelToUUID[sel]; ok {
			selectedOverlayPluginUUID = uuid
		}
	})
	overlayPluginSelect.PlaceHolder = "No plugins installed"
	if len(overlayPluginLabels) == 0 {
		overlayPluginSelect.Disable()
	} else if lbl, ok := overlayPluginUUIDToLabel[selectedOverlayPluginUUID]; ok {
		overlayPluginSelect.SetSelected(lbl)
	} else {
		overlayPluginSelect.SetSelected(overlayPluginLabels[0])
	}

	overlayObjOpts := v.overlayObjectOptions()
	const customOverlayObjLabel = "Custom / Template..."
	overlayObjLabels := append(botOptionLabels(overlayObjOpts), customOverlayObjLabel)
	overlayObjTargetEntry := widget.NewEntry()
	overlayObjTargetEntry.SetPlaceHolder("e.g. tts, chat, subtitles, plugin:uuid:widget, or %var%")
	if strings.EqualFold(cur.Kind, "overlay_visibility") && strings.TrimSpace(cur.Target) != "" {
		overlayObjTargetEntry.SetText(cur.Target)
	} else {
		overlayObjTargetEntry.SetText("tts")
	}
	var syncingOverlayObj bool
	var overlayObjSelect *widget.Select
	syncOverlayObjSelectFromEntry := func(txt string) {
		if overlayObjSelect == nil || syncingOverlayObj {
			return
		}
		syncingOverlayObj = true
		defer func() { syncingOverlayObj = false }()
		clean := strings.TrimSpace(txt)
		for _, opt := range overlayObjOpts {
			if strings.EqualFold(opt.Key, clean) {
				overlayObjSelect.SetSelected(opt.Label)
				return
			}
		}
		overlayObjSelect.SetSelected(customOverlayObjLabel)
	}
	overlayObjSelect = widget.NewSelect(overlayObjLabels, func(sel string) {
		if syncingOverlayObj || sel == "" || sel == customOverlayObjLabel {
			return
		}
		syncingOverlayObj = true
		overlayObjTargetEntry.SetText(botOptionKey(overlayObjOpts, sel))
		syncingOverlayObj = false
	})
	overlayObjTargetEntry.OnChanged = syncOverlayObjSelectFromEntry
	syncOverlayObjSelectFromEntry(overlayObjTargetEntry.Text)

	overlayObjModeSelect := widget.NewSelect(botOptionLabels(botOverlayVisibilityModeOptions), nil)
	if strings.EqualFold(cur.Kind, "overlay_visibility") && strings.TrimSpace(cur.Mode) != "" {
		overlayObjModeSelect.SetSelected(botOptionLabel(botOverlayVisibilityModeOptions, cur.Mode))
	} else {
		overlayObjModeSelect.SetSelected(botOptionLabel(botOverlayVisibilityModeOptions, "toggle"))
	}
	overlayObjHintLbl := widget.NewLabelWithStyle("Shows, hides, or toggles a widget on the Unified OBS Overlay (/overlay). Check state with %overlay.visible(tts)% or %overlayObjectVisible%.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	overlayObjHintLbl.Wrapping = fyne.TextWrapWord

	targetActLabels, targetMap, targetRevMap := v.actionDisplayMap(cfg)
	targetActSelect := widget.NewSelect(targetActLabels, nil)
	if lbl, ok := targetRevMap[cur.TargetActionID]; ok {
		targetActSelect.SetSelected(lbl)
	} else if len(targetActLabels) > 0 {
		targetActSelect.SetSelected(targetActLabels[0])
	}
	targetActPickerRow := newSearchableSelectTrigger(targetActSelect, "Select target action...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Target Action",
			"Search Bot actions...",
			botActionPickerItems(cfg, ""),
			targetMap[targetActSelect.Selected],
			func(it botPickerItem) {
				if lbl, ok := targetRevMap[it.Key]; ok {
					targetActSelect.SetSelected(lbl)
				}
			},
		)
	})

	sbTargetEntry := widget.NewEntry()
	sbTargetEntry.SetPlaceHolder("Remote Streamer.bot Action Name or GUID")
	if cur.Kind == "streamerbot_action" {
		sbTargetEntry.SetText(cur.TargetActionID)
	}
	sbParamsEntry := widget.NewMultiLineEntry()
	sbParamsEntry.SetPlaceHolder("Optional key=value args (one per line), e.g. target=%targetUser%")
	sbParamsEntry.SetMinRowsVisible(3)
	if len(cur.Params) > 0 {
		var pLines []string
		for k, val := range cur.Params {
			pLines = append(pLines, k+"="+val)
		}
		slices.Sort(pLines)
		sbParamsEntry.SetText(strings.Join(pLines, "\n"))
	}
	var sbRemoteTrigger fyne.CanvasObject
	if v.session != nil && v.session.StreamerBotBridge() != nil {
		if remoteActs := v.session.StreamerBotBridge().CachedActions(); len(remoteActs) > 0 {
			opts := make([]string, 0, len(remoteActs))
			sbItems := make([]botPickerItem, 0, len(remoteActs))
			for _, ra := range remoteActs {
				lbl := ra.Name
				if lbl == "" {
					lbl = ra.ID
				}
				if lbl == "" {
					continue
				}
				opts = append(opts, lbl)
				grp := strings.TrimSpace(ra.Group)
				if grp == "" {
					grp = "Streamer.bot"
				}
				detail := ""
				if !ra.Enabled {
					detail = "disabled"
				}
				sbItems = append(sbItems, botPickerItem{
					Key:      lbl,
					Label:    lbl,
					Group:    grp,
					Detail:   detail,
					Keywords: strings.TrimSpace(ra.Name + " " + ra.Group + " " + ra.ID),
				})
			}
			sbRemoteSelect := widget.NewSelect(func() []string {
				sortStringsNaturalFold(opts)
				return opts
			}(), func(sel string) {
				if sel != "" {
					sbTargetEntry.SetText(sel)
				}
			})
			sbRemoteSelect.PlaceHolder = "Pick from connected Streamer.bot..."
			sbRemoteTrigger = newSearchableSelectTrigger(sbRemoteSelect, "Pick from connected Streamer.bot...", func() {
				openSearchablePickerDialog(
					v.window,
					"Pick Remote Streamer.bot Action",
					"Search remote Streamer.bot actions...",
					sbItems,
					sbRemoteSelect.Selected,
					func(it botPickerItem) {
						sbRemoteSelect.SetSelected(it.Label)
					},
				)
			})
		}
	}

	listBotVars := BotListTemplateVars(cfg, curAction, v.botStore())
	numericBotVars := BotNumericTemplateVars(cfg, curAction, v.botStore())
	listCondPresets := declaredListConditionPresetsWithStore(cfg, curAction, v.botStore())
	numericCondPresets := declaredNumericConditionPresetsWithStore(cfg, curAction, v.botStore())

	defaultToBotVoice := strings.TrimSpace(cfgVal.VoiceDetection.ResponseVoiceID) != "" &&
		config.NormalizeTTSVoiceMode(cur.VoiceMode) == "" &&
		strings.TrimSpace(cur.VoiceID) == "" &&
		v.isActionExclusivelyVoiceLinked(cfg, curAction.ID)
	speakTTSEditor := newBotSpeakTTSEditor(v.window, v.session, cfgVal, cur, defaultToBotVoice, botVars, v.onStatus)
	sendChatEditor := newBotSendChatEditor(v.window, cur, botVars, v.onStatus)
	condEditor := newBotConditionEditor(v.window, v.obsClient(), cur, targetActLabels, targetMap, targetRevMap, botVars, condPresets, v.onStatus)
	condEditor.SetTypedChoices(listCondPresets, numericCondPresets, listBotVars, numericBotVars)
	forEachEditor := newBotForEachEditor(v.window, cfg, curAction, cur, targetActLabels, targetMap, targetRevMap, listBotVars, v.onStatus)
	repeatEditor := newBotRepeatEditor(v.window, cur, targetActLabels, targetMap, targetRevMap, numericBotVars, v.onStatus)
	deckVisualEditor := newBotDeckVisualEditor(v.window, cur, targetActLabels, targetMap, targetRevMap, botVars, v.onStatus)

	stopOnStepErrorChk := widget.NewCheck("Stop action if this step errors", nil)
	stopOnStepErrorChk.SetChecked(cur.StopOnError)

	detailsBox := container.NewVBox()
	rebuildDetails := func(selectedLabel string) {
		k := botOptionKey(botSubActionKindOptions, selectedLabel)
		if isNonFailingSubActionKind(k) {
			stopOnStepErrorChk.Hide()
		} else {
			stopOnStepErrorChk.Show()
		}
		var items []*widget.FormItem
		switch k {
		case "send_chat":
			detailsBox.Objects = []fyne.CanvasObject{sendChatEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "speak_tts":
			detailsBox.Objects = []fyne.CanvasObject{speakTTSEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "play_sound":
			detailsBox.Objects = []fyne.CanvasObject{
				container.NewVBox(
					widget.NewForm(widget.NewFormItem("Sound Source", soundSourceSelect)),
					soundSourceBox,
					widget.NewForm(
						widget.NewFormItem("Audio Output", soundOutputSelect),
						widget.NewFormItem("Volume", soundVolRow),
					),
					container.NewHBox(testSoundBtn, layout.NewSpacer()),
				),
			}
			detailsBox.Refresh()
			return
		case "platform_action":
			detailsBox.Objects = []fyne.CanvasObject{platformEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "moderate":
			items = append(items,
				widget.NewFormItem("Platform", platEntry),
				widget.NewFormItem("Operation", opSelect),
				widget.NewFormItem("Target User/Msg", targetEntry),
				widget.NewFormItem("Duration (s)", durEntry),
			)
		case "redemption_status":
			items = append(items,
				widget.NewFormItem("Action", redemptionStatusSelect),
				widget.NewFormItem("Platform", platEntry),
				widget.NewFormItem("Reward ID", withBotVarHelpVars(v.window, "Reward ID", rewardIDEntry, botVars, v.onStatus)),
				widget.NewFormItem("Redemption ID", withBotVarHelpVars(v.window, "Redemption ID", redemptionIDEntry, botVars, v.onStatus)),
			)
		case "set_var":
			detailsBox.Objects = []fyne.CanvasObject{setVarEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "inc_var":
			items = append(items,
				widget.NewFormItem("Scope", scopeSelect),
				widget.NewFormItem("Variable", varKeyBox),
				widget.NewFormItem("Delta", deltaEntry),
			)
		case "delay":
			items = append(items, widget.NewFormItem("Delay (ms)", withBotVarHelpVars(v.window, "Delay (ms)", delayEntry, botVars, v.onStatus)))
		case "http_request":
			items = append(items,
				widget.NewFormItem("Method", httpMethodSelect),
				widget.NewFormItem("URL", withBotVarHelpVars(v.window, "HTTP URL", httpURLEntry, botVars, v.onStatus)),
				widget.NewFormItem("Headers", withBotVarHelpVars(v.window, "HTTP Headers", httpHeadersEntry, botVars, v.onStatus)),
				widget.NewFormItem("Body", withBotVarHelpVars(v.window, "HTTP Body", httpBodyEntry, botVars, v.onStatus)),
				widget.NewFormItem("Save Response Var", httpSaveVarEntry),
				widget.NewFormItem("Parse JSON", httpParseJSONCheck),
			)
		case "obs":
			detailsBox.Objects = []fyne.CanvasObject{obsEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "voice_subtitles":
			items = append(items,
				widget.NewFormItem("Action", vsOpSelect),
				widget.NewFormItem("", vsHintLbl),
			)
		case "plugin_action":
			detailsBox.Objects = []fyne.CanvasObject{
				container.NewVBox(
					widget.NewForm(
						widget.NewFormItem("Plugin", pluginSelect),
						widget.NewFormItem("Action", pluginActTrigger),
						widget.NewFormItem("", pluginActDescLbl),
					),
					pluginParamsEditor.CanvasObject(),
				),
			}
			detailsBox.Refresh()
			return
		case "deck_visual":
			detailsBox.Objects = []fyne.CanvasObject{deckVisualEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "streamerbot_action":
			if sbRemoteTrigger != nil {
				items = append(items, widget.NewFormItem("Connected Actions", sbRemoteTrigger))
			}
			items = append(items,
				widget.NewFormItem("Remote Action", sbTargetEntry),
				widget.NewFormItem("Arguments", sbParamsEntry),
			)
		case "overlay_broadcast":
			items = append(items,
				widget.NewFormItem("Plugin", overlayPluginSelect),
				widget.NewFormItem("Event Name", eventNameEntry),
				widget.NewFormItem("JSON Payload", payloadEntry),
			)
		case "overlay_visibility":
			items = append(items,
				widget.NewFormItem("Overlay Object", overlayObjSelect),
				widget.NewFormItem("Target Key / Token", withBotVarHelpVars(v.window, "Overlay Object Key", overlayObjTargetEntry, botVars, v.onStatus)),
				widget.NewFormItem("Action", overlayObjModeSelect),
				widget.NewFormItem("", overlayObjHintLbl),
			)
		case "run_action":
			items = append(items, widget.NewFormItem("Target Action", targetActPickerRow))
		case "foreach":
			detailsBox.Objects = []fyne.CanvasObject{forEachEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "repeat":
			detailsBox.Objects = []fyne.CanvasObject{repeatEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "if_else":
			detailsBox.Objects = []fyne.CanvasObject{condEditor.CanvasObject()}
			detailsBox.Refresh()
			return
		case "while":
			whileHint := widget.NewLabel(fmt.Sprintf("Repeats %d nested step(s) while condition is true (capped at 1000 iterations).", len(cur.SubActions)))
			whileHint.TextStyle = fyne.TextStyle{Italic: true}
			whileHint.Wrapping = fyne.TextWrapWord
			detailsBox.Objects = []fyne.CanvasObject{container.NewVBox(condEditor.CanvasObject(), whileHint)}
			detailsBox.Refresh()
			return
		case "notification":
			items = append(items,
				widget.NewFormItem("Title", withBotVarHelpVars(v.window, "Notification Title", notifTitleEntry, botVars, v.onStatus)),
				widget.NewFormItem("Message", withBotVarHelpVars(v.window, "Notification Message", textEntry, botVars, v.onStatus)),
			)
		case "file_io":
			items = append(items,
				widget.NewFormItem("File Operation", fileOpSelect),
				widget.NewFormItem("File Path", filePathEntry),
				widget.NewFormItem("Write Text", withBotVarHelpVars(v.window, "File Write Text", textEntry, botVars, v.onStatus)),
				widget.NewFormItem("Line Index", fileLineIdxEntry),
				widget.NewFormItem("Save Var", fileSaveVarEntry),
			)
		case "bot_control":
			items = append(items,
				widget.NewFormItem("Operation", bcOpTrigger),
				widget.NewFormItem("Target (ID/Name/Group/Queue)", targetEntry),
				widget.NewFormItem("Mode", bcModeEntry),
				widget.NewFormItem("User (Group ops)", bcUserKeyEntry),
				widget.NewFormItem("Platform (Group ops)", platEntry),
			)
		case "random_group":
			rgInfo := widget.NewLabel(fmt.Sprintf("Picks one enabled branch at random (%d branch(es) configured).", len(cur.SubActions)))
			rgInfo.Wrapping = fyne.TextWrapWord
			detailsBox.Objects = []fyne.CanvasObject{rgInfo}
			detailsBox.Refresh()
			return
		case "comment":
			if strings.HasPrefix(commentLogSelect.Selected, "Log") {
				items = append(items,
					widget.NewFormItem("Mode", commentLogSelect),
					widget.NewFormItem("Log Text", withBotVarHelpVars(v.window, "Log Text", textEntry, botVars, v.onStatus)),
				)
			} else {
				items = append(items,
					widget.NewFormItem("Mode", commentLogSelect),
					widget.NewFormItem("Highlight Color", commentColorRow),
					widget.NewFormItem("Comment", textEntry),
				)
			}
		case "break":
			items = append(items,
				widget.NewFormItem("Behavior", breakModeSelect),
				widget.NewFormItem("", breakHintLbl),
			)
		}
		if len(items) == 0 {
			detailsBox.Objects = []fyne.CanvasObject{widget.NewLabel("No extra parameters required.")}
		} else {
			detailsBox.Objects = []fyne.CanvasObject{widget.NewForm(items...)}
		}
		detailsBox.Refresh()
	}
	commentLogSelect.OnChanged = func(_ string) {
		if botOptionKey(botSubActionKindOptions, kindSelect.Selected) == "comment" {
			rebuildDetails(kindSelect.Selected)
		}
	}
	kindSelect.OnChanged = rebuildDetails
	rebuildDetails(kindSelect.Selected)
	kindPickerRow := newSearchableSelectTrigger(kindSelect, "Select step kind...", func() {
		openSearchablePickerDialog(
			v.window,
			"Pick Sub-Action Kind",
			"Search step kinds (e.g. obs, plugin, chat, var)...",
			botSubActionKindPickerItems(),
			botOptionKey(botSubActionKindOptions, kindSelect.Selected),
			func(it botPickerItem) {
				kindSelect.SetSelected(it.Label)
			},
		)
	})

	body := container.NewVScroll(container.NewVBox(
		widget.NewForm(widget.NewFormItem("Step Kind", kindPickerRow)),
		detailsBox,
		stopOnStepErrorChk,
	))
	body.SetMinSize(fyne.NewSize(400, 300))

	title := "Add Sub-Action"
	if editing {
		title = "Edit Sub-Action"
	}
	showCompactBotConfirm(title, "Save", "Cancel", body, func(ok bool) {
		defer obsEditor.Close()
		defer condEditor.Close()
		if !ok {
			return
		}
		cur.Kind = botOptionKey(botSubActionKindOptions, kindSelect.Selected)
		if isNonFailingSubActionKind(cur.Kind) {
			cur.StopOnError = false
		} else {
			cur.StopOnError = stopOnStepErrorChk.Checked
		}
		cur.Platform = strings.TrimSpace(platEntry.Text)
		cur.Platforms = nil
		cur.AsAnnouncement = false
		cur.AnnouncementColor = ""
		cur.SendAs = ""
		switch cur.Kind {
		case "send_chat":
			sendChatEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "speak_tts":
			speakTTSEditor.ApplyTo(&cur)
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "play_sound":
			cur.AudioOutputID = outLabelToID[soundOutputSelect.Selected]
			cur.SoundVolume = float32(soundVolSlider.Value) / 100.0
			if soundSourceSelect.Selected == soundSrcPreset {
				cur.SoundPreset = presetLabelToID[soundPresetSelect.Selected]
				cur.SoundPath = ""
			} else {
				cur.SoundPreset = ""
				cur.SoundPath = strings.TrimSpace(soundPathEntry.Text)
			}
		case "overlay_broadcast":
			cur.Payload = payloadEntry.Text
			cur.EventName = strings.TrimSpace(eventNameEntry.Text)
			cur.PluginUUID = selectedOverlayPluginUUID
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "overlay_visibility":
			cur.Mode = botOptionKey(botOverlayVisibilityModeOptions, overlayObjModeSelect.Selected)
			cur.Target = strings.TrimSpace(overlayObjTargetEntry.Text)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "plugin_action":
			cur.PluginUUID = selectedPluginUUID
			cur.PluginActionID = selectedPluginActionID
			cur.Params = pluginParamsEditor.Params()
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "deck_visual":
			deckVisualEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "streamerbot_action":
			cur.Params = parseKeyValueLines(sbParamsEntry.Text)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "obs":
			obsEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "if_else":
			condEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		case "while":
			condEditor.ApplyTo(&cur)
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		default:
			cur.Text = textEntry.Text
			cur.AudioOutputID = ""
			cur.SoundPreset = ""
			cur.SoundVolume = 0
		}
		if cur.Kind != "speak_tts" {
			cur.VoiceMode = ""
			cur.VoiceID = ""
			cur.Speed = 0
		}
		switch cur.Kind {
		case "moderate":
			cur.Operation = botOptionKey(botModerationOpOptions, opSelect.Selected)
		case "voice_subtitles":
			cur.Operation = botOptionKey(botVoiceSubtitlesOpOptions, vsOpSelect.Selected)
		case "file_io":
			cur.Operation = botOptionKey(botFileIOOpOptions, fileOpSelect.Selected)
		case "bot_control":
			cur.Operation = botOptionKey(botBotControlOpOptions, bcOpSelect.Selected)
		case "comment":
			if strings.HasPrefix(commentLogSelect.Selected, "Log") {
				cur.Operation = "log"
				cur.CommentColor = ""
			} else {
				cur.Operation = ""
				cur.CommentColor = config.NormalizeCommentColor(commentColorEntry.Text)
			}
		default:
			cur.Operation = ""
			cur.CommentColor = ""
		}
		cur.FilePath = strings.TrimSpace(filePathEntry.Text)
		switch cur.Kind {
		case "bot_control":
			cur.Mode = strings.TrimSpace(bcModeEntry.Text)
		case "break":
			cur.Mode = botOptionKey(botBreakModeOptions, breakModeSelect.Selected)
		case "platform_action", "obs", "overlay_visibility":
		default:
			cur.Mode = ""
		}
		if cur.Kind != "overlay_visibility" {
			cur.Target = strings.TrimSpace(targetEntry.Text)
		}
		cur.DurationSeconds, _ = strconv.Atoi(strings.TrimSpace(durEntry.Text))
		if cur.Kind == "redemption_status" {
			cur.RedemptionStatus = botOptionKey(botRedemptionStatusOptions, redemptionStatusSelect.Selected)
			cur.RewardID = strings.TrimSpace(rewardIDEntry.Text)
			cur.RedemptionID = strings.TrimSpace(redemptionIDEntry.Text)
		} else {
			cur.RedemptionStatus = ""
			cur.RewardID = ""
			cur.RedemptionID = ""
		}
		cur.Scope = botOptionKey(incScopeOpts, scopeSelect.Selected)
		switch {
		case cur.Kind == "bot_control":
			cur.Key = strings.TrimSpace(bcUserKeyEntry.Text)
		case cur.Scope == "user_persistent":
			cur.Key = strings.TrimSpace(userKeyEntry.Text)
		default:
			cur.Key = strings.TrimSpace(varOptionToKey[varKeySelect.Selected])
		}
		cur.VarKind = botOptionKey(botVarKindOptions, varKindSelect.Selected)
		if cur.Kind == "file_io" {
			cur.Value = strings.TrimSpace(fileLineIdxEntry.Text)
		} else {
			cur.Value = ""
		}
		cur.ValueMode = ""
		cur.RegexPattern = ""
		cur.RegexOutput = ""
		cur.Delta, _ = strconv.ParseFloat(strings.TrimSpace(deltaEntry.Text), 64)
		if cur.Kind == "delay" {
			rawDelay := strings.TrimSpace(delayEntry.Text)
			if n, err := strconv.Atoi(rawDelay); err == nil {
				cur.DelayMs = max(0, n)
				cur.DelayExpr = ""
			} else {
				cur.DelayMs = 0
				cur.DelayExpr = rawDelay
			}
		} else {
			cur.DelayMs, _ = strconv.Atoi(strings.TrimSpace(delayEntry.Text))
			cur.DelayExpr = ""
		}
		if cur.Kind == "notification" {
			cur.Title = strings.TrimSpace(notifTitleEntry.Text)
		} else {
			cur.Title = ""
		}
		if cur.Kind == "http_request" {
			cur.Method = httpMethodSelect.Selected
			cur.URL = strings.TrimSpace(httpURLEntry.Text)
			cur.Headers = parseHTTPHeaderLines(httpHeadersEntry.Text)
			cur.Body = httpBodyEntry.Text
			cur.ParseJSON = httpParseJSONCheck.Checked
		} else {
			cur.Method = ""
			cur.URL = ""
			cur.Headers = nil
			cur.Body = ""
			if cur.Kind != "obs" {
				cur.ParseJSON = false
			}
		}
		if cur.Kind == "file_io" {
			cur.SaveVar = strings.TrimSpace(fileSaveVarEntry.Text)
		} else {
			cur.SaveVar = strings.TrimSpace(httpSaveVarEntry.Text)
		}
		switch cur.Kind {
		case "streamerbot_action":
			cur.TargetActionID = strings.TrimSpace(sbTargetEntry.Text)
		case "deck_visual":
			cur.Params = nil
		default:
			cur.TargetActionID = targetMap[targetActSelect.Selected]
			if cur.Kind != "plugin_action" {
				cur.Params = nil
			}
		}
		if cur.Kind != "deck_visual" {
			cur.DeckVisual = nil
		}
		switch cur.Kind {
		case "foreach":
			forEachEditor.ApplyTo(&cur)
			cur.RepeatCount = ""
		case "repeat":
			repeatEditor.ApplyTo(&cur)
			cur.ListSource = ""
			cur.ItemVar = ""
		default:
			cur.ListSource = ""
			cur.ItemVar = ""
			cur.RepeatCount = ""
			cur.StopOnBreak = false
		}
		if cur.Kind == "set_var" {
			setVarEditor.ApplyTo(&cur)
		}
		if cur.Kind == "platform_action" {
			platformEditor.ApplyTo(&cur)
		} else {
			cur.ChannelCategory = ""
			cur.ChannelTags = nil
		}
		if cur.Kind != "if_else" && cur.Kind != "while" && cur.Kind != "set_var" {
			cur.CaseInsensitive = nil
		}
		if cur.Kind != "if_else" && cur.Kind != "while" {
			cur.LHS = ""
			cur.Operator = ""
			cur.RHS = ""
		}

		_ = v.updateBotConfig(func(b *config.BotAutomationConfig) {
			if actIdx < 0 || actIdx >= len(b.Actions) {
				return
			}
			sl, ok := resolveSubActionSlice(&b.Actions[actIdx], targetPath)
			if !ok {
				return
			}
			if editing && stepIdx >= 0 && stepIdx < len(*sl) {
				(*sl)[stepIdx] = cur
			} else {
				newIdx := len(*sl)
				*sl = append(*sl, cur)
				if cur.Kind == "if_else" || cur.HasBodyBlock() {
					if v.expandedIfSteps == nil {
						v.expandedIfSteps = make(map[string]bool)
					}
					v.expandedIfSteps[v.ifStepExpandKey(b.Actions[actIdx].ID, targetPath, cur, newIdx)] = true
				}
			}
		})
	}, v.window, 660, 560)
}

