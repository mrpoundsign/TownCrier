package ui

import (
	"slices"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func TestEventTemplateVarsCoverage(t *testing.T) {
	platforms := []string{"twitch", "youtube", "tiktok", "kick"}
	for _, p := range platforms {
		vars := EventTemplateVars(p, "sub")
		if len(vars) == 0 {
			t.Errorf("expected template vars for %s sub", p)
		}
		foundUser := false
		for _, v := range vars {
			if v.Var == "{user}" {
				foundUser = true
				break
			}
		}
		if !foundUser {
			t.Errorf("expected {user} in %s sub template vars", p)
		}
	}

	// Specific Twitch watch_streak vars
	wsVars := EventTemplateVars("twitch", "watch_streak")
	if len(wsVars) < 3 {
		t.Fatalf("expected at least 3 vars for twitch watch_streak, got %d", len(wsVars))
	}
	hasStreak := false
	hasAmount := false
	for _, v := range wsVars {
		if v.Var == "{count}" {
			hasStreak = true
		}
		if v.Var == "{amount}" {
			hasAmount = true
		}
	}
	if !hasStreak || !hasAmount {
		t.Errorf("expected {count} and {amount} in watch_streak vars, got %+v", wsVars)
	}
}

func TestTemplateHelpMarkerLifecycle(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	win := app.NewWindow("Test")
	defer win.Close()

	var statusMsg string
	vars := []TemplateVar{
		{Var: "{user}", Desc: "Username"},
		{Var: "{count}", Desc: "Count"},
	}
	entry := widget.NewEntry()
	marker := newTemplateHelpMarker(win, "test", "Test Alert", vars, func(msg string) {
		statusMsg = msg
	}, entry)

	if marker.minSize != fyne.NewSize(20, 20) {
		t.Errorf("unexpected minSize: %v", marker.minSize)
	}

	// MouseIn triggers status
	marker.MouseIn(nil)
	if statusMsg == "" {
		t.Error("expected onStatus to be called on MouseIn")
	}

	// Tap triggers modal dialog without panic
	marker.Tapped(nil)

	// Test insertVariable helper
	entry.SetText("Hello")
	entry.CursorColumn = 5
	insertVariable(entry, "{user}")
	if entry.Text != "Hello {user}" {
		t.Errorf("expected 'Hello {user}', got '%s'", entry.Text)
	}

	// Insert into empty entry
	emptyEntry := widget.NewEntry()
	insertVariable(emptyEntry, "{user}")
	if emptyEntry.Text != "{user}" {
		t.Errorf("expected '{user}', got '%s'", emptyEntry.Text)
	}
}

func TestBotTemplateVarsCoverage(t *testing.T) {
	vars := BotTemplateVars()
	if len(vars) < 10 {
		t.Fatalf("expected comprehensive bot template vars, got %d", len(vars))
	}
	want := map[string]bool{
		"%obs.scene%":              false,
		"%obs.previousScene%":      false,
		"%obs.previewScene%":       false,
		"%obs.connected%":          false,
		"%user%":                   false,
		"%user.streamTitle%":       false,
		"%user.category%":          false,
		"%arg0%":                   false,
		"%targetUser%":             false,
		"%targetUser.streamTitle%": false,
		"%targetUser.category%":    false,
		"%clipUrl%":                false,
		"%global.<key>%":           false,
	}
	for _, v := range vars {
		if _, ok := want[v.Var]; ok {
			want[v.Var] = true
		}
		switch v.Var {
		case "%user.streamTitle%", "%user.category%", "%targetUser.streamTitle%", "%targetUser.category%":
			if cat := botTemplateVarCategory(v); cat != "Trigger & Event" {
				t.Errorf("expected %s in Trigger & Event category, got %q", v.Var, cat)
			}
		}
	}
	for k, found := range want {
		if !found {
			t.Errorf("expected %s in BotTemplateVars()", k)
		}
	}
}

func TestBotTemplateVarsWithDeclared(t *testing.T) {
	st, err := bot.OpenStore(":memory:")
	requireNoErr := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	requireNoErr(err)
	defer func() { _ = st.Close() }()
	requireNoErr(st.SetGlobalVar("total", "int", "12", false))
	requireNoErr(st.SetGlobalVar("deaths", "int", "3", true))

	botCfg := config.BotAutomationConfig{
		Variables: []config.BotVariableDef{
			{Name: "total", Scope: "global", Kind: "int", DefaultValue: "0"},
			{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
		},
	}
	act := &config.BotActionDef{
		ID:   "a1",
		Name: "Act",
		Variables: []config.BotVariableDef{
			{Name: "tmp", Scope: "action", Kind: "string", DefaultValue: "abc"},
		},
	}

	vars := BotTemplateVarsWithDeclared(botCfg, act, st)
	if len(vars) < 3 {
		t.Fatalf("expected declared + base vars, got %d", len(vars))
	}
	if vars[0].Var != "%global.total%" || !strings.Contains(vars[0].Desc, `current="12"`) {
		t.Fatalf("unexpected first declared var: %+v", vars[0])
	}
	if vars[1].Var != "%session.deaths%" || !strings.Contains(vars[1].Desc, `current="3"`) {
		t.Fatalf("unexpected second declared var: %+v", vars[1])
	}
	if vars[2].Var != "%action.tmp%" || !strings.Contains(vars[2].Desc, `default="abc"`) {
		t.Fatalf("unexpected third declared var: %+v", vars[2])
	}
}

func TestBotTemplateVarSamplesAndDocsLinks(t *testing.T) {
	for _, tv := range BotTemplateVars() {
		sample := templateVarSampleValue(tv.Var)
		if sample == "" || sample == "Sample" {
			t.Errorf("expected realistic sample value for %s, got %q", tv.Var, sample)
		}
	}

	if got := botTemplateDocsURL("List Source"); got != "https://mrpoundsign.com/TownCrier/actions.html#lists-loops" {
		t.Errorf("unexpected List Source docs URL: %q", got)
	}
	if got := botTemplateDocsURL("Left Value"); got != "https://mrpoundsign.com/TownCrier/actions.html#conditions" {
		t.Errorf("unexpected Left Value docs URL: %q", got)
	}
	if got := botTemplateDocsURL("Right Value"); got != "https://mrpoundsign.com/TownCrier/actions.html#conditions" {
		t.Errorf("unexpected Right Value docs URL: %q", got)
	}
	if got := botTemplateDocsURL("Chat Message"); got != "https://mrpoundsign.com/TownCrier/actions.html#tokens" {
		t.Errorf("unexpected Chat Message docs URL: %q", got)
	}
}

func TestBotVarsHelpDialogLayoutAndFilter(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	app.Settings().SetTheme(NewObsidianTheme())
	win := app.NewWindow("Bot Vars Modal")
	win.Resize(fyne.NewSize(900, 700))
	win.Show()
	defer win.Close()

	entry := widget.NewEntry()
	marker := newTemplateHelpMarker(win, "bot_vars", "List Source", BotTemplateVars(), nil, entry)
	marker.Tapped(nil)

	overlays := win.Canvas().Overlays().List()
	if len(overlays) == 0 {
		t.Fatal("expected bot_vars help dialog overlay to be shown")
	}
	captureBotTabShotPNG(t, win, "shot_10_bot_vars_help.png")
	for _, ov := range overlays {
		ov.Hide()
	}
}

func TestBotListAndNumericTemplateVarsOnlyValidTypes(t *testing.T) {
	st, err := bot.OpenStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.SetGlobalVar("runtime_vips", "list", `["Bob","Carol"]`, false); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGlobalVar("streamers", "list", `["GZClayground","@Karen"]`, false); err != nil {
		t.Fatal(err)
	}

	botCfg := config.BotAutomationConfig{
		Variables: []config.BotVariableDef{
			{Name: "streamers", Scope: "global", Kind: "string", DefaultValue: "[]"},
			{Name: "user_zoom", Scope: "global", Kind: "float", DefaultValue: "0"},
			{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
			{Name: "shoutouts", Scope: "session", Kind: "list", DefaultValue: ""},
			{Name: "banner", Scope: "global", Kind: "string", DefaultValue: "hi"},
			{Name: "brb_mode", Scope: "session", Kind: "bool", DefaultValue: "false"},
		},
	}
	act := &config.BotActionDef{
		ID:   "a1",
		Name: "Act",
		Variables: []config.BotVariableDef{
			{Name: "tmp_list", Scope: "action", Kind: "list", DefaultValue: `["x"]`},
			{Name: "tmp_num", Scope: "action", Kind: "int", DefaultValue: "1"},
			{Name: "tmp_txt", Scope: "action", Kind: "string", DefaultValue: "abc"},
		},
	}

	listVars := BotListTemplateVars(botCfg, act, st)
	listTokens := make(map[string]TemplateVar, len(listVars))
	for _, tv := range listVars {
		listTokens[tv.Var] = tv
	}
	for _, want := range []string{"%global.streamers%", "%global.runtime_vips%", "%session.shoutouts%", "%action.tmp_list%", "%rawInput%", "%httpResponse%"} {
		if _, ok := listTokens[want]; !ok {
			t.Errorf("expected BotListTemplateVars to include %s, got %+v", want, listVars)
		}
	}
	for _, forbid := range []string{"%global.<list>%", "%session.<list>%", "%action.<list>%", "%user.<list>%", "%global.user_zoom%", "%session.deaths%", "%global.banner%", "%session.brb_mode%", "%action.tmp_num%", "%action.tmp_txt%", "%obs.scene%", "%amount%"} {
		if _, ok := listTokens[forbid]; ok {
			t.Errorf("expected BotListTemplateVars to exclude %s", forbid)
		}
	}

	numVars := BotNumericTemplateVars(botCfg, act, st)
	numTokens := make(map[string]TemplateVar, len(numVars))
	for _, tv := range numVars {
		numTokens[tv.Var] = tv
	}
	for _, want := range []string{"%global.user_zoom%", "%session.deaths%", "%action.tmp_num%", "%global.streamers.count%", "%global.runtime_vips.count%", "%session.shoutouts.count%", "%action.tmp_list.count%", "%amount%", "%count%", "%loopIndex%", "%httpStatus%"} {
		if _, ok := numTokens[want]; !ok {
			t.Errorf("expected BotNumericTemplateVars to include %s, got %+v", want, numVars)
		}
	}
	for _, forbid := range []string{"%global.<key>%", "%session.<key>%", "%action.<key>%", "%user.<key>%", "%global.<list>.count%", "%global.banner%", "%session.brb_mode%", "%action.tmp_txt%", "%global.streamers%", "%obs.scene%", "%user%"} {
		if _, ok := numTokens[forbid]; ok {
			t.Errorf("expected BotNumericTemplateVars to exclude %s", forbid)
		}
	}

	// Text / TTS variable helper expands list variables into readable accessors instead of raw JSON arrays.
	textVars := BotTemplateVarsWithDeclared(botCfg, act, st)
	textTokens := make(map[string]TemplateVar, len(textVars))
	for _, tv := range textVars {
		textTokens[tv.Var] = tv
	}
	for _, forbidRaw := range []string{"%global.streamers%", "%session.shoutouts%", "%action.tmp_list%"} {
		if _, ok := textTokens[forbidRaw]; ok {
			t.Errorf("expected BotTemplateVarsWithDeclared to exclude raw JSON list token %s", forbidRaw)
		}
	}
	for _, wantAcc := range []string{
		"%global.streamers.join%", "%global.streamers.count%", "%global.streamers.random%",
		"%session.shoutouts.join%", "%action.tmp_list.join%",
	} {
		tv, ok := textTokens[wantAcc]
		if !ok {
			t.Errorf("expected BotTemplateVarsWithDeclared to include %s", wantAcc)
		} else if tv.Sample == "" {
			t.Errorf("expected non-empty sample for %s", wantAcc)
		}
	}
	if got := textTokens["%global.streamers.join%"].Sample; got != "GZClayground, @Karen" {
		t.Errorf("expected join sample %q, got %q", "GZClayground, @Karen", got)
	}
	if got := textTokens["%global.streamers.count%"].Sample; got != "2" {
		t.Errorf("expected count sample %q, got %q", "2", got)
	}
}

func TestBotTemplateVarCategoriesAndFilter(t *testing.T) {
	botCfg := config.BotAutomationConfig{
		Variables: []config.BotVariableDef{
			{Name: "streamers", Scope: "global", Kind: "list", DefaultValue: `["Alice"]`},
			{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
		},
	}
	act := &config.BotActionDef{
		ID:   "a1",
		Name: "Act",
		Variables: []config.BotVariableDef{
			{Name: "tmp", Scope: "action", Kind: "string", DefaultValue: "hi"},
		},
	}
	vars := BotTemplateVarsWithDeclared(botCfg, act, nil)
	cats := botTemplateVarCategories(vars)
	if len(cats) < 5 || cats[0] != botVarCategoryAll {
		t.Fatalf("unexpected categories slice: %+v", cats)
	}
	catSet := make(map[string]bool, len(cats))
	for _, c := range cats {
		catSet[c] = true
	}
	for _, wantCat := range []string{"Global Variables", "Session Variables", "Per-Action Variables", "Platform Actions", "OBS & Media"} {
		if !catSet[wantCat] {
			t.Errorf("expected category %q in %+v", wantCat, cats)
		}
	}

	platVars := filterBotTemplateVars(vars, "Platform Actions", "")
	platSet := make(map[string]bool, len(platVars))
	for _, tv := range platVars {
		platSet[tv.Var] = true
		if botTemplateVarCategory(tv) != "Platform Actions" {
			t.Errorf("unexpected non-platform token %s in Platform Actions", tv.Var)
		}
	}
	for _, wantTok := range []string{"%lookupExists%", "%lookupUser%", "%lookupDisplayName%", "%lookupUserId%", "%clipUrl%"} {
		if !platSet[wantTok] {
			t.Errorf("expected Platform Actions category to include %s", wantTok)
		}
	}

	both := filterBotTemplateVars(vars, "Global Variables", "streamers.count")
	if len(both) != 1 || both[0].Var != "%global.streamers.count%" {
		t.Fatalf("expected combined filter match [%%global.streamers.count%%], got %+v", both)
	}

	listCats := botTemplateVarCategories(BotListTemplateVars(botCfg, act, nil))
	for _, c := range listCats {
		if c == "OBS & Media" {
			t.Errorf("expected list-only variables not to include empty OBS & Media category, got %+v", listCats)
		}
	}
}

func TestBotTemplateVarsIncludesRuntimeStoreVarsWithoutDupes(t *testing.T) {
	st, err := bot.OpenStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.SetGlobalVar("total", "int", "99", false); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGlobalVar("goxlr.mic_muted", "bool", "true", false); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGlobalVar("plugin_sess", "string", "live", true); err != nil {
		t.Fatal(err)
	}

	botCfg := config.BotAutomationConfig{
		Variables: []config.BotVariableDef{
			{Name: "total", Scope: "global", Kind: "int", DefaultValue: "0"},
		},
	}

	vars := BotTemplateVarsWithDeclared(botCfg, nil, st)
	countTotal := 0
	var sawMicMuted, sawSess bool
	for _, tv := range vars {
		switch tv.Var {
		case "%global.total%":
			countTotal++
		case "%global.goxlr.mic_muted%":
			sawMicMuted = true
			if !strings.Contains(tv.Desc, "(bool)") || !strings.Contains(tv.Desc, `current="true"`) {
				t.Fatalf("unexpected runtime var desc: %+v", tv)
			}
		case "%session.plugin_sess%":
			sawSess = true
		}
	}
	if countTotal != 1 {
		t.Fatalf("expected declared var %%global.total%% once, got %d", countTotal)
	}
	if !sawMicMuted || !sawSess {
		t.Fatalf("expected runtime store vars to appear (mic_muted=%t, sess=%t)", sawMicMuted, sawSess)
	}
}

func TestPluginTriggerTemplateVars(t *testing.T) {
	plugins := []pluginhost.PluginStatus{
		{
			UUID: "com.github.mrpoundsign.crowddj",
			Name: "CrowdDJ",
			Triggers: []*pluginv1.TriggerDescriptor{
				{
					Id:          "crowddj.song_requested",
					Name:        "Song Added to Queue",
					Description: "Fires when a song is added.",
					Args: []*pluginv1.TriggerArgDescriptor{
						{Key: "songTitle", Description: "Resolved song title", Sample: "Resonance"},
						{Key: "queuePosition", Description: "Position in queue", Sample: "1"},
					},
				},
				{
					Id:   "crowddj.track_started",
					Name: "Track Started",
					Args: []*pluginv1.TriggerArgDescriptor{
						{Key: "songTitle", Description: "Duplicate key should dedupe", Sample: "Other"},
						{Key: "songArtist", Description: "Track artist", Sample: "HOME"},
					},
				},
			},
		},
	}

	vars := PluginTriggerTemplateVars(plugins)
	if len(vars) != 3 {
		t.Fatalf("expected 3 deduplicated plugin trigger template vars, got %d (%+v)", len(vars), vars)
	}
	if vars[0].Var != "%songTitle%" || vars[0].Sample != "Resonance" || botTemplateVarCategory(vars[0]) != "Plugin Triggers" {
		t.Fatalf("unexpected first plugin trigger var: %+v", vars[0])
	}
	if !strings.Contains(vars[0].Desc, "CrowdDJ — Song Added to Queue") {
		t.Fatalf("expected plugin and trigger name in desc, got %q", vars[0].Desc)
	}
	cats := botTemplateVarCategories(append(BotTemplateVars(), vars...))
	if !slices.Contains(cats, "Plugin Triggers") {
		t.Fatalf("expected Plugin Triggers category in %+v", cats)
	}
	filtered := filterBotTemplateVars(vars, "Plugin Triggers", "artist")
	if len(filtered) != 1 || filtered[0].Var != "%songArtist%" {
		t.Fatalf("expected filtered plugin trigger var %%songArtist%%, got %+v", filtered)
	}
}
