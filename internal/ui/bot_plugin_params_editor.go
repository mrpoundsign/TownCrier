package ui

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

type pluginParamBinding struct {
	key        string
	alwaysSave bool
	read       func() string
}

// botPluginParamsEditor dynamically renders schema-driven parameters (ParamsSchema)
// for a plugin_action sub-action, falling back to key=value entry when offline or schema-less
// while always preserving internal __tc_* metadata params.
type botPluginParamsEditor struct {
	win      fyne.Window
	botVars  []TemplateVar
	onStatus func(string)

	preserved     map[string]string
	savedParams   map[string]string
	action        *pluginv1.ActionDescriptor
	bindings      []*pluginParamBinding
	fallbackEntry *widget.Entry
	root          *fyne.Container
}

func newBotPluginParamsEditor(win fyne.Window, initialParams map[string]string, botVars []TemplateVar, onStatus func(string)) *botPluginParamsEditor {
	if len(botVars) == 0 {
		botVars = BotTemplateVars()
	}
	preserved := make(map[string]string)
	saved := make(map[string]string)
	for k, v := range initialParams {
		if strings.HasPrefix(k, "__tc_") {
			preserved[k] = v
		} else {
			saved[k] = v
		}
	}
	ed := &botPluginParamsEditor{
		win:         win,
		botVars:     botVars,
		onStatus:    onStatus,
		preserved:   preserved,
		savedParams: saved,
		root:        container.NewVBox(),
	}
	return ed
}

// findPluginActionDescriptor returns the matching ActionDescriptor from st, if loaded.
func findPluginActionDescriptor(st *pluginhost.PluginStatus, actionID string) *pluginv1.ActionDescriptor {
	if st == nil || strings.TrimSpace(actionID) == "" {
		return nil
	}
	for _, ad := range st.Actions {
		if ad.GetId() == actionID {
			return ad
		}
	}
	return nil
}

// CanvasObject returns the dynamic parameter container.
func (e *botPluginParamsEditor) CanvasObject() fyne.CanvasObject {
	return e.root
}

// SetAction rebuilds parameter controls for the chosen ActionDescriptor (nil when plugin/action is offline).
func (e *botPluginParamsEditor) SetAction(ad *pluginv1.ActionDescriptor) {
	// Snapshot any in-progress field values before rebuilding controls.
	if len(e.bindings) > 0 {
		for _, b := range e.bindings {
			if b != nil && b.read != nil {
				e.savedParams[b.key] = b.read()
			}
		}
	} else if e.fallbackEntry != nil {
		for k, v := range parseKeyValueLines(e.fallbackEntry.Text) {
			if !strings.HasPrefix(k, "__tc_") {
				e.savedParams[k] = v
			}
		}
	}

	e.action = ad
	e.bindings = nil
	e.fallbackEntry = nil

	if ad == nil || len(ad.GetParamsSchema()) == 0 {
		ent := NewScrollPassMultiLineEntry()
		ent.SetMinRowsVisible(3)
		if ad == nil {
			ent.SetPlaceHolder("Plugin offline — optional key=value args (one per line)")
		} else {
			ent.SetPlaceHolder("Optional key=value args (one per line)")
		}
		if len(e.savedParams) > 0 {
			keys := slices.Sorted(maps.Keys(e.savedParams))
			lines := make([]string, 0, len(keys))
			for _, k := range keys {
				lines = append(lines, k+"="+e.savedParams[k])
			}
			ent.SetText(strings.Join(lines, "\n"))
		}
		e.fallbackEntry = &ent.Entry
		e.root.Objects = []fyne.CanvasObject{
			widget.NewForm(widget.NewFormItem("Parameters", withBotVarHelpScrollPassVars(e.win, "Plugin Action Parameters", ent, e.botVars, e.onStatus))),
		}
		e.root.Refresh()
		return
	}

	items := make([]*widget.FormItem, 0, len(ad.GetParamsSchema()))
	for _, sf := range ad.GetParamsSchema() {
		if item, bind := e.buildSchemaItem(sf); item != nil {
			items = append(items, item)
			if bind != nil {
				e.bindings = append(e.bindings, bind)
			}
		}
	}
	if len(items) == 0 {
		e.root.Objects = nil
		e.root.Refresh()
		return
	}
	e.root.Objects = []fyne.CanvasObject{widget.NewForm(items...)}
	e.root.Refresh()
}

func (e *botPluginParamsEditor) buildSchemaItem(sf *pluginv1.SettingField) (*widget.FormItem, *pluginParamBinding) {
	if sf == nil {
		return nil, nil
	}
	switch sf.GetType() {
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_INFO,
		pluginv1.SettingFieldType_SETTING_FIELD_TYPE_LINK,
		pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BUTTON:
		return nil, nil
	}

	key := strings.TrimSpace(sf.GetKey())
	if key == "" {
		return nil, nil
	}
	label := strings.TrimSpace(sf.GetLabel())
	if label == "" {
		label = key
	}

	curVal, hasSaved := e.savedParams[key]
	if !hasSaved {
		curVal = defaultSettingValueString(sf.GetDefaultValue())
	}

	var control fyne.CanvasObject
	var bind *pluginParamBinding

	switch sf.GetType() {
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT:
		opts := sf.GetOptions()
		optLabels := make([]string, 0, len(opts)+1)
		labelToVal := make(map[string]string, len(opts)+1)
		valToLabel := make(map[string]string, len(opts)+1)
		for _, o := range opts {
			lbl := strings.TrimSpace(o.GetLabel())
			val := o.GetValue()
			if lbl == "" {
				lbl = val
			}
			optLabels = append(optLabels, lbl)
			labelToVal[lbl] = val
			valToLabel[val] = lbl
		}
		sortStringsNaturalFold(optLabels)
		if curVal != "" {
			if _, ok := valToLabel[curVal]; !ok {
				customLbl := "Custom: " + curVal
				optLabels = append(optLabels, customLbl)
				labelToVal[customLbl] = curVal
				valToLabel[curVal] = customLbl
			}
		}
		sel := widget.NewSelect(optLabels, nil)
		if lbl, ok := valToLabel[curVal]; ok {
			sel.SetSelected(lbl)
		} else if len(optLabels) > 0 {
			sel.SetSelected(optLabels[0])
		}
		control = sel
		bind = &pluginParamBinding{
			key: key,
			read: func() string {
				if v, ok := labelToVal[sel.Selected]; ok {
					return v
				}
				return sel.Selected
			},
		}

	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL:
		chk := widget.NewCheck("Enabled", nil)
		trimmed := strings.ToLower(strings.TrimSpace(curVal))
		chk.SetChecked(trimmed == "true" || trimmed == "1" || trimmed == "yes" || trimmed == "on")
		control = chk
		bind = &pluginParamBinding{
			key:        key,
			alwaysSave: true,
			read: func() string {
				return strconv.FormatBool(chk.Checked)
			},
		}

	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_MULTILINE:
		ent := NewScrollPassMultiLineEntry()
		ent.SetMinRowsVisible(3)
		ent.SetPlaceHolder(sf.GetPlaceholder())
		ent.SetText(curVal)
		control = withBotVarHelpScrollPassVars(e.win, label, ent, e.botVars, e.onStatus)
		bind = &pluginParamBinding{
			key:  key,
			read: func() string { return ent.Text },
		}

	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_PASSWORD:
		ent := NewScrollPassPasswordEntry()
		ent.SetPlaceHolder(sf.GetPlaceholder())
		ent.SetText(curVal)
		control = ent
		bind = &pluginParamBinding{
			key:  key,
			read: func() string { return ent.Text },
		}

	default:
		// TEXT, NUMBER, COLOR, FILE, HOTKEY, UNSPECIFIED
		ent := NewScrollPassEntry()
		if ph := strings.TrimSpace(sf.GetPlaceholder()); ph != "" {
			ent.SetPlaceHolder(ph)
		} else if sf.GetType() == pluginv1.SettingFieldType_SETTING_FIELD_TYPE_COLOR {
			ent.SetPlaceHolder("#RRGGBB or %var%")
		}
		ent.SetText(curVal)
		control = withBotVarHelpScrollPassVars(e.win, label, ent, e.botVars, e.onStatus)
		bind = &pluginParamBinding{
			key:  key,
			read: func() string { return strings.TrimSpace(ent.Text) },
		}
	}

	if h := strings.TrimSpace(sf.GetHelp()); h != "" {
		helpLbl := widget.NewLabelWithStyle(h, fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
		helpLbl.Wrapping = fyne.TextWrapWord
		control = container.NewVBox(control, helpLbl)
	}
	return widget.NewFormItem(label, control), bind
}

// Params returns the resulting key=value parameter map while preserving __tc_* metadata keys.
func (e *botPluginParamsEditor) Params() map[string]string {
	out := maps.Clone(e.preserved)
	if out == nil {
		out = make(map[string]string)
	}

	if e.action != nil && len(e.action.GetParamsSchema()) > 0 {
		for _, b := range e.bindings {
			if b == nil || b.read == nil {
				continue
			}
			val := b.read()
			if val != "" || b.alwaysSave {
				out[b.key] = val
			}
		}
	} else if e.fallbackEntry != nil {
		for k, val := range parseKeyValueLines(e.fallbackEntry.Text) {
			if !strings.HasPrefix(k, "__tc_") {
				out[k] = val
			}
		}
	}

	if len(out) == 0 {
		return nil
	}
	return out
}

func defaultSettingValueString(sv *pluginv1.SettingValue) string {
	if sv == nil {
		return ""
	}
	switch v := sv.Kind.(type) {
	case *pluginv1.SettingValue_StringVal:
		return v.StringVal
	case *pluginv1.SettingValue_BoolVal:
		return strconv.FormatBool(v.BoolVal)
	case *pluginv1.SettingValue_NumberVal:
		return strconv.FormatFloat(v.NumberVal, 'f', -1, 64)
	case *pluginv1.SettingValue_InfoVal:
		return v.InfoVal.GetText()
	case *pluginv1.SettingValue_LinkVal:
		return v.LinkVal.GetUrl()
	default:
		return ""
	}
}
