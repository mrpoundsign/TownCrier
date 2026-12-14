package ui

import (
	"context"
	"encoding/json"
	"image/png"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestBotTabViewBuildTestRunAndOBSSecret(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Commands = []config.BotCommandDef{
		{
			ID:        "cmd-1",
			Name:      "Hello",
			Enabled:   true,
			Trigger:   "!hello",
			MatchMode: "prefix",
			ActionID:  "act-1",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-1",
			Name:    "Set Welcome Var",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID:      "sa-1",
					Kind:    "set_var",
					Enabled: true,
					Scope:   "global_persistent",
					Key:     "welcome_test",
					VarKind: "string",
					Value:   "ok-%user%",
				},
			},
		},
	}

	secStore := secrets.NewMemoryStore()
	sess := app.NewSession(cfg, secStore, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Bot Tab Test")
	defer win.Close()

	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) {
		lastStatus = msg
	})
	obj := view.Build()
	tabs, ok := obj.(*container.AppTabs)
	require.True(t, ok, "expected *container.AppTabs from BotTabView.Build()")
	require.Len(t, tabs.Items, 6)
	require.Equal(t, "Commands & Voice", tabs.Items[0].Text)
	require.Equal(t, "Actions & Sub-Actions", tabs.Items[1].Text)
	require.Equal(t, "Triggers & Timers", tabs.Items[2].Text)
	require.Equal(t, "Queues & Variables", tabs.Items[3].Text)
	require.Equal(t, "OBS Studio", tabs.Items[4].Text)
	require.Equal(t, "Streamer.bot", tabs.Items[5].Text)

	// Verify Test Run executes the selected action via BotEngine and writes to Store
	view.selectedActionID = "act-1"
	view.runSelectedActionTest()
	require.Contains(t, lastStatus, "Executed Test Run")
	view.waitTestRun()
	require.Eventually(t, func() bool {
		v, found := sess.BotEngine().Store().GetGlobalVar("welcome_test", false)
		return found && v.Value == "ok-tester"
	}, 2*time.Second, 20*time.Millisecond)

	// Verify OBS credentials save host/port to Config and password to OS keyring secret
	view.obsHostEntry.SetText("192.168.1.50")
	view.obsPortEntry.SetText("4466")
	view.obsPasswordEntry.SetText("supersecret")
	view.obsAutoReconnChk.SetChecked(true)
	_, _, _ = view.saveOBSSettings()

	gotCfg := sess.Config()
	require.True(t, gotCfg.Bot.OBS.Enabled)
	require.Equal(t, "192.168.1.50", gotCfg.Bot.OBS.Host)
	require.Equal(t, 4466, gotCfg.Bot.OBS.Port)

	pw, err := secStore.Get(config.SecretOBSPassword)
	require.NoError(t, err)
	require.Equal(t, "supersecret", pw)
}

func TestVoicePhraseMatchTip(t *testing.T) {
	require.Equal(t, "", voicePhraseMatchTip(nil))
	require.Equal(t, `Matches 1 phrase: "say hello"`, voicePhraseMatchTip([]string{"say hello"}))
	require.Equal(t,
		`Matches 2 phrases: "activate desktop", "switch to desktop"`,
		voicePhraseMatchTip([]string{"activate desktop", "switch to desktop"}))

	many := []string{"p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8"}
	tip := voicePhraseMatchTip(many)
	require.Equal(t, `Matches 9 phrases: "p0", "p1", "p2", "p3", "p4", "p5", ...plus 3 more`, tip)
	require.NotContains(t, tip, "\n")
}

func TestBotTabVoiceRowShowsExpansionBadgeAndHoverTip(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Wave", Enabled: true},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-1", Name: "Wave Cmd", Enabled: true, Phrase: "(activate, switch to) desktop", MatchMode: "contains", ActionID: "act-1"},
		{ID: "vc-2", Name: "Plain Cmd", Enabled: true, Phrase: "say hello", MatchMode: "contains", ActionID: "act-1"},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Bot Voice Expansion Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()

	var badgeTexts []string
	var hoverTips []string
	var walk func(obj fyne.CanvasObject)
	walk = func(obj fyne.CanvasObject) {
		if obj == nil {
			return
		}
		switch x := obj.(type) {
		case *canvas.Text:
			badgeTexts = append(badgeTexts, x.Text)
		case *hoverStatusPillWidget:
			hoverTips = append(hoverTips, x.tooltip)
			walk(x.pill)
		case *fyne.Container:
			for _, child := range x.Objects {
				walk(child)
			}
		}
	}
	walk(view.voiceCmdsBox)

	require.Contains(t, badgeTexts, "(2 phrases)")
	require.NotContains(t, badgeTexts, "(1 phrases)")
	require.Contains(t, hoverTips, `Matches 2 phrases: "activate desktop", "switch to desktop"`)
	require.Contains(t, hoverTips, `Matches 1 phrase: "say hello"`)
}

func TestBotTabWakeInfoIconTipUpdatesLive(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Bot Wake Icon Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()

	require.NotNil(t, view.voiceWakeInfoIcon)
	view.voiceWakeWordEntry.OnChanged("octo, (hey, ok) buddy")
	require.Equal(t, `Listens for 3 wake phrases: "octo", "hey buddy", "ok buddy"`, view.voiceWakeInfoIcon.tooltip)
	view.voiceWakeWordEntry.OnChanged("")
	require.Equal(t, "No wake phrase set - voice commands listen directly.", view.voiceWakeInfoIcon.tooltip)
}

func TestBotTabViewVoiceCommandAutoEnablesAndRespectsMasterToggle(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Wave", Enabled: true},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-1", Name: "Wave Cmd", Enabled: false, Phrase: "say hello", MatchMode: "contains", ActionID: "act-1"},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Bot Voice Command Test")
	defer win.Close()

	var configSyncCount int
	view := NewBotTabView(win, sess, nil)
	view.SetOnConfigChanged(func() {
		configSyncCount++
	})
	_ = view.Build()

	require.False(t, sess.Config().EffectiveVoiceDetectionEnabled())

	// Enable the voice command checkbox -> auto-enables Voice Detection
	var vcCheck *widget.Check
	var findVCCheck func(obj fyne.CanvasObject)
	findVCCheck = func(obj fyne.CanvasObject) {
		if vcCheck != nil || obj == nil {
			return
		}
		if chk, ok := obj.(*widget.Check); ok {
			vcCheck = chk
			return
		}
		if c, ok := obj.(*fyne.Container); ok {
			for _, child := range c.Objects {
				findVCCheck(child)
			}
		}
	}
	findVCCheck(view.voiceCmdsBox)
	require.NotNil(t, vcCheck, "expected voice command Enabled checkbox")
	vcCheck.SetChecked(true)

	require.True(t, sess.Config().EffectiveVoiceDetectionEnabled(), "enabling a voice command should auto-enable Voice Detection")
	require.True(t, sess.Config().EffectiveVoiceCommandsEnabled())
	require.Greater(t, configSyncCount, 0)

	// Master disable of Voice Detection shows paused banner & Enable button while keeping vc-1 enabled
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.SetVoiceDetectionEnabled(false)
	}))
	view.Refresh()
	require.False(t, sess.Config().EffectiveVoiceCommandsEnabled())
	require.True(t, sess.Config().Bot.VoiceCommands[0].Enabled)
	require.GreaterOrEqual(t, len(view.voiceCmdsBox.Objects), 3, "expected paused banner + separator + voice command row")
}

func TestBotTabViewFriendlyLabelsAndNoRawIDs(t *testing.T) {
	// 1. All human-readable option tables round-trip cleanly and contain zero underscores.
	tables := [][]botOption{
		botSubActionKindOptions,
		botOBSOperationOptions,
		botOBSSceneTargetOptions,
		botOBSVisibilityModeOptions,
		botOBSFilterModeOptions,
		botOBSMuteModeOptions,
		botOBSVolumeModeOptions,
		botOBSMediaActionOptions,
		botOBSStudioModeOptions,
		botVoiceSubtitlesOpOptions,
		botOBSEventPresetOptions,
		botOBSMuteStateFilterOptions,
		botVarScopeOptions,
		botVarKindOptions,
		botConditionOperatorOptions,
		botConditionBranchModeOptions,
		botConditionLHSPresetOptions,
		botModerationOpOptions,
		botTriggerSourceOptions,
		botCommandMatchModeOptions,
		botVoiceMatchModeOptions,
		botPlatformOptions,
		botPlatformEventOptions,
		botItemFilterModeOptions,
		botRedemptionStatusOptions,
	}
	for _, tbl := range tables {
		labels := botOptionLabels(tbl)
		require.Len(t, labels, len(tbl))
		for _, opt := range tbl {
			require.NotContains(t, opt.Label, "_", "display label %q should not contain underscores", opt.Label)
			require.Equal(t, opt.Label, botOptionLabel(tbl, opt.Key))
			require.Equal(t, opt.Key, botOptionKey(tbl, opt.Label))
		}
	}

	// 2. actionDisplayMap hides raw act-... IDs for unique names and disambiguates duplicates cleanly.
	b := config.BotAutomationConfig{
		Actions: []config.BotActionDef{
			{ID: "act-1111111", Name: "Welcome Shoutout", Enabled: true},
			{ID: "act-2222222", Name: "Alert", Enabled: true},
			{ID: "act-3333333", Name: "Alert", Enabled: true},
		},
		Queues: config.DefaultBotAutomationConfig().Queues,
	}
	view := &BotTabView{}
	labels, labelToID, idToLabel := view.actionDisplayMap(b)
	require.Equal(t, []string{"Alert (#1)", "Alert (#2)", "Welcome Shoutout"}, labels)
	require.Equal(t, "act-1111111", labelToID["Welcome Shoutout"])
	require.Equal(t, "act-2222222", labelToID["Alert (#1)"])
	require.Equal(t, "act-3333333", labelToID["Alert (#2)"])
	require.Equal(t, "Welcome Shoutout", idToLabel["act-1111111"])
	for _, lbl := range labels {
		require.False(t, strings.Contains(lbl, "act-"), "label %q leaked raw action ID", lbl)
	}

	// 3. summarizeSubAction resolves friendly action names, voice names, and human labels.
	sumRun := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "run_action", TargetActionID: "act-1111111"})
	require.Equal(t, "Run Action > Welcome Shoutout", sumRun)
	require.NotContains(t, sumRun, "act-1111111")

	sumTTS := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "speak_tts", VoiceID: "af_bella", Text: "hi"})
	require.Contains(t, sumTTS, cleanVoiceDisplayName("af_bella"))

	sumOBS := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "obs", OBSOperation: "set_scene", OBSScene: "Main"})
	require.Equal(t, "OBS: Switch Scene • Main", sumOBS)

	sumOBSMute := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "obs", OBSOperation: "set_mute", OBSInput: "Mic/Aux", OBSMode: "toggle"})
	require.Equal(t, "OBS: Toggle Mute • Mic/Aux", sumOBSMute)

	sumOBSFilter := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "obs", OBSOperation: "set_filter_enabled", OBSSource: "Camera", OBSFilter: "EnhanceMove", OBSMode: "enable"})
	require.Contains(t, sumOBSFilter, "src=Camera")
	require.Contains(t, sumOBSFilter, "filter=EnhanceMove")

	sumOBSZoom := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "obs", OBSOperation: "zoom_source", OBSSource: "Camera", OBSZoomFactor: 1.5})
	require.Contains(t, sumOBSZoom, "factor=1.5x")

	sumOBSVol := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "obs", OBSOperation: "set_volume", OBSInput: "Mic/Aux", OBSMode: "step", OBSVolumePct: -10})
	require.Contains(t, sumOBSVol, "delta=-10%")

	sumOBSCustom := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "obs", OBSOperation: "custom_request", OBSRequestType: "TriggerHotkeyByName"})
	require.Contains(t, sumOBSCustom, "req=TriggerHotkeyByName")

	sumCC := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "voice_subtitles", Operation: "pause"})
	require.Equal(t, "Voice Subtitles (CC): Pause Subtitles", sumCC)

	sumVar := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "set_var", Scope: "global_persistent", Key: "count", Value: "1"})
	require.Equal(t, `Set Var (Global): count = "1"`, sumVar)

	sumCond := view.summarizeSubAction(b, config.BotSubActionDef{Kind: "if_else", LHS: "%a%", Operator: "not_empty"})
	require.Equal(t, `If "%a%" Is Not Empty ""`, sumCond)

	sumCondBranch := view.summarizeSubAction(b, config.BotSubActionDef{
		Kind:     "if_else",
		LHS:      "%obs.scene%",
		Operator: "eq",
		RHS:      "Enhance",
		ThenSubActions: []config.BotSubActionDef{
			{Kind: "run_action", TargetActionID: "act-1111111"},
			{Kind: "break"},
		},
		ElseSubActions: []config.BotSubActionDef{
			{Kind: "break"},
		},
	})
	require.Equal(t, `If "%obs.scene%" Equals "Enhance" (Then: Run Welcome Shoutout & Stop; Else: Stop)`, sumCondBranch)

	// 4. pluginActionDisplayMap maps human action names back to canonical IDs and preserves offline fallback.
	st := &pluginhost.PluginStatus{
		UUID: "com.example.dj",
		Name: "CrowdDJ",
		Actions: []*pluginv1.ActionDescriptor{
			{Id: "skip_track", Name: "Skip Current Track", Description: "Skips to next queued song"},
		},
	}
	pActLabels, pActToID, pActFromID, descByID := pluginActionDisplayMap(st, "missing_offline_action")
	require.Contains(t, pActLabels, "Skip Current Track")
	require.Contains(t, pActLabels, "missing_offline_action (Offline)")
	require.Equal(t, "skip_track", pActToID["Skip Current Track"])
	require.Equal(t, "Skip Current Track", pActFromID["skip_track"])
	require.Equal(t, "Skips to next queued song", descByID["skip_track"])

	// 5. Test Run status uses action display name rather than raw ID.
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{{ID: "act-999", Name: "Hype Wave", Enabled: true}}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	var statusMsg string
	btv := NewBotTabView(fyneApp.NewWindow("Test"), sess, func(msg string) { statusMsg = msg })
	btv.selectedActionID = "act-999"
	btv.runSelectedActionTest()
	btv.waitTestRun()
	require.Equal(t, "Executed Test Run: Hype Wave", statusMsg)
}

func TestBotTriggerEditorOBSMutePresetAndFilters(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	win := fyneApp.NewWindow("OBS Trigger Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{{ID: "act-cc", Name: "Pause CC", Enabled: true}}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	ed := newBotTriggerEditor(
		win,
		sess,
		config.BotTriggerDef{ID: "tr-1", Enabled: true, Source: "obs_event"},
		pluginTriggerChoices{},
		[]string{"Pause CC"},
		map[string]string{"Pause CC": "act-cc"},
		map[string]string{"act-cc": "Pause CC"},
		nil,
	)
	defer ed.Close()

	require.True(t, ed.obsEventRow.Visible())
	require.True(t, ed.obsInputSection.Visible())
	require.True(t, ed.obsMuteStateRow.Visible())
	require.False(t, ed.rawKindRow.Visible())

	ed.obsInputEntry.SetText("  Mic/Aux  ")
	ed.obsMuteStateSel.SetSelected(botOptionLabel(botOBSMuteStateFilterOptions, "muted"))

	var out config.BotTriggerDef
	ed.ApplyTo(&out)
	require.Equal(t, "obs_event", out.Source)
	require.Equal(t, "InputMuteStateChanged", out.EventKind)
	require.Equal(t, "Mic/Aux", out.OBSInputFilter)
	require.Equal(t, "muted", out.OBSMuteState)
	require.Equal(t, "act-cc", out.ActionID)
	require.Equal(t, "OBS Audio Mute: Mic/Aux (Muted Only)", out.Name)

	// Switching preset to custom reveals Event ID entry and hides mute state row.
	ed.obsEventSelect.SetSelected(botOptionLabel(botOBSEventPresetOptions, "custom"))
	require.True(t, ed.rawKindRow.Visible())
	require.False(t, ed.obsInputSection.Visible())
	require.False(t, ed.obsMuteStateRow.Visible())
	ed.rawKindEntry.SetText("MediaInputPlaybackEnded")
	ed.nameEntry.SetText("")
	ed.ApplyTo(&out)
	require.Equal(t, "MediaInputPlaybackEnded", out.EventKind)
	require.Empty(t, out.OBSInputFilter)
	require.Empty(t, out.OBSMuteState)
}

func TestBotTabViewVoiceTesterAndWakeWord(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-hello", Name: "Say Hello Action", Enabled: true},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{
			ID:        "vc-octo",
			Name:      "Octo Say Hello",
			Enabled:   true,
			Phrase:    "octo say hello",
			MatchMode: "phonetic",
			ActionID:  "act-hello",
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Voice Tester")
	defer win.Close()

	var syncCount int
	view := NewBotTabView(win, sess, nil)
	view.SetOnConfigChanged(func() { syncCount++ })
	_ = view.Build()

	require.NotNil(t, view.voiceWakeWordEntry)
	require.NotNil(t, view.voiceTranscriptFeedLbl)
	require.NotNil(t, view.voiceTestEntry)
	require.NotNil(t, view.voiceTestResultLbl)

	// 1. Live Whisper transcript update populates the feed.
	sess.BotEngine().OnVoiceTranscript("Auto, say hello.")
	view.SyncVoiceTranscript(sess.BotEngine().TestVoiceTranscript("Auto, say hello.", false))
	require.Contains(t, view.voiceTranscriptFeedLbl.Text, "Auto, say hello.")

	// 2. Interactive Phrase Tester runs dry-run phonetic match diagnostics via Submit.
	view.voiceTestEntry.SetText("Otto, say hello!")
	view.voiceTestEntry.OnSubmitted(view.voiceTestEntry.Text)
	require.Contains(t, view.voiceTestResultLbl.Text, "Octo Say Hello")
	require.Contains(t, view.voiceTestResultLbl.Text, "WOULD TRIGGER")

	// 3. Submitting a global wake word persists to config.VoiceDetection and fires onConfigChanged.
	view.voiceWakeWordEntry.OnSubmitted("octo")
	require.Equal(t, "octo", sess.Config().VoiceDetection.WakeWord)
	require.Greater(t, syncCount, 0)
	require.Equal(t, "octo", view.voiceWakeWordEntry.Text)

	// 4. Wake beep checkbox defaults to true and persists changes to Session config.
	require.NotNil(t, view.voiceWakeSoundCheck)
	require.True(t, view.voiceWakeSoundCheck.Checked)
	view.voiceWakeSoundCheck.SetChecked(false)
	require.False(t, sess.Config().VoiceDetection.EffectiveWakeSoundEnabled())

	// 5. Response voice summary reflects configured ResponseVoiceID & Speed and resets cleanly.
	require.NotNil(t, view.voiceResponseLbl)
	require.Equal(t, "Global Default TTS Voice", view.voiceResponseLbl.Text)
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.VoiceDetection.ResponseVoiceID = "bm_lewis"
		c.VoiceDetection.ResponseSpeed = 1.25
	}))
	view.Refresh()
	require.Equal(t, FormatVoiceSpeedSummary("bm_lewis", 1.25), view.voiceResponseLbl.Text)
}

func TestOBSSubActionEditorLiveDiscoverySnapshotAndApply(t *testing.T) {
	obsSrv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer func() { _ = ws.Close() }()
		sendMsg := func(op int, d any) {
			rawD, _ := json.Marshal(d)
			env, _ := json.Marshal(map[string]any{"op": op, "d": json.RawMessage(rawD)})
			_ = websocket.Message.Send(ws, string(env))
		}
		sendMsg(0, map[string]any{"obsWebSocketVersion": "5.4.2", "rpcVersion": 1})
		var raw string
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			return
		}
		sendMsg(2, map[string]any{"negotiatedRpcVersion": 1})
		for {
			if err := websocket.Message.Receive(ws, &raw); err != nil {
				return
			}
			var env struct {
				Op int             `json:"op"`
				D  json.RawMessage `json:"d"`
			}
			_ = json.Unmarshal([]byte(raw), &env)
			var req struct {
				RequestType string         `json:"requestType"`
				RequestID   string         `json:"requestId"`
				RequestData map[string]any `json:"requestData"`
			}
			_ = json.Unmarshal(env.D, &req)

			resp := map[string]any{}
			switch req.RequestType {
			case "GetVersion":
				resp = map[string]any{"obsVersion": "30.2.3", "obsWebSocketVersion": "5.4.2"}
			case "GetSceneList":
				resp = map[string]any{
					"currentProgramSceneName": "Main",
					"scenes": []any{
						map[string]any{"sceneName": "Enhance"},
						map[string]any{"sceneName": "Main"},
					},
				}
			case "GetSceneItemList":
				resp = map[string]any{
					"sceneItems": []any{
						map[string]any{"sourceName": "Camera", "sceneItemId": 12, "sceneItemEnabled": true, "isGroup": false},
					},
				}
			case "GetInputList":
				resp = map[string]any{
					"inputs": []any{
						map[string]any{"inputName": "Mic/Aux", "inputKind": "wasapi_input_capture"},
						map[string]any{"inputName": "BannerText", "inputKind": "text_gdiplus_v3"},
					},
				}
			case "GetSceneTransitionList":
				resp = map[string]any{
					"transitions": []any{
						map[string]any{"transitionName": "Move"},
					},
				}
			case "GetSourceFilterList":
				resp = map[string]any{
					"filters": []any{
						map[string]any{"filterName": "EnhanceMove", "filterKind": "move_source_filter", "filterEnabled": false},
					},
				}
			case "GetSceneItemId":
				resp = map[string]any{"sceneItemId": 12}
			case "GetSceneItemTransform":
				resp = map[string]any{
					"sceneItemTransform": map[string]any{
						"positionX": 140.5, "positionY": 80.0,
						"scaleX": 1.35, "scaleY": 1.35,
						"rotation": 2.5,
						"cropLeft": 10.0, "cropRight": 10.0, "cropTop": 0.0, "cropBottom": 0.0,
						"width": 1080.0, "height": 607.5,
					},
				}
			}
			sendMsg(7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  resp,
			})
		}
	}))
	defer obsSrv.Close()

	client := obs.NewClient(nil, nil)
	host, portStr, _ := net.SplitHostPort(obsSrv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	require.NoError(t, client.Connect(context.Background(), host, port, ""))
	defer client.Disconnect()

	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	win := fyneApp.NewWindow("OBS Editor Test")
	defer win.Close()

	ed := newOBSSubActionEditor(nil, client, config.BotSubActionDef{
		Kind:         "obs",
		OBSOperation: "set_filter_enabled",
		OBSScene:     "Main",
		OBSSource:    "Camera",
	}, nil, nil)
	defer ed.Close()

	uiRenderMu.Lock()
	win.SetContent(ed.CanvasObject())
	uiRenderMu.Unlock()

	require.Eventually(t, func() bool {
		uiRenderMu.Lock()
		status := ed.statusLbl.Text
		ed.mu.RLock()
		nScenes := len(ed.scenes)
		nItems := len(ed.sceneItems)
		nFilters := len(ed.filters)
		nInputs := len(ed.inputs)
		nTrans := len(ed.transitions)
		ed.mu.RUnlock()
		uiRenderMu.Unlock()
		return strings.Contains(status, "OBS Connected") &&
			nScenes >= 2 &&
			nItems >= 1 &&
			nFilters >= 1 &&
			nInputs >= 2 &&
			nTrans >= 1
	}, 3*time.Second, 20*time.Millisecond)

	uiRenderMu.Lock()
	ed.opSelect.SetSelected(botOptionLabel(botOBSOperationOptions, "set_transform"))
	ed.snapshotTransformFromOBS()
	uiRenderMu.Unlock()

	require.Eventually(t, func() bool {
		uiRenderMu.Lock()
		snapStatus := ed.snapshotStatLbl.Text
		posX := ed.posXEntry.Text
		scaleX := ed.scaleXEntry.Text
		uiRenderMu.Unlock()
		return strings.Contains(snapStatus, "Captured") && posX == "140.5" && scaleX == "1.35"
	}, 3*time.Second, 20*time.Millisecond)

	var saved config.BotSubActionDef
	saved.Kind = "obs"
	uiRenderMu.Lock()
	ed.ApplyTo(&saved)
	uiRenderMu.Unlock()
	require.Equal(t, "set_transform", saved.OBSOperation)
	require.Equal(t, "Main", saved.OBSScene)
	require.Equal(t, "Camera", saved.OBSSource)
	require.NotNil(t, saved.OBSTransform)
	require.NotNil(t, saved.OBSTransform.PositionX)
	require.InDelta(t, 140.5, *saved.OBSTransform.PositionX, 0.001)
	require.NotNil(t, saved.OBSTransform.ScaleX)
	require.InDelta(t, 1.35, *saved.OBSTransform.ScaleX, 0.001)
}

func TestBotConditionEditorOBSScenesAndBranches(t *testing.T) {
	obsSrv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer func() { _ = ws.Close() }()
		sendMsg := func(op int, d any) {
			rawD, _ := json.Marshal(d)
			env, _ := json.Marshal(map[string]any{"op": op, "d": json.RawMessage(rawD)})
			_ = websocket.Message.Send(ws, string(env))
		}
		sendMsg(0, map[string]any{"obsWebSocketVersion": "5.4.2", "rpcVersion": 1})
		var raw string
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			return
		}
		sendMsg(2, map[string]any{"negotiatedRpcVersion": 1})
		for {
			if err := websocket.Message.Receive(ws, &raw); err != nil {
				return
			}
			var env struct {
				Op int             `json:"op"`
				D  json.RawMessage `json:"d"`
			}
			_ = json.Unmarshal([]byte(raw), &env)
			var req struct {
				RequestType string `json:"requestType"`
				RequestID   string `json:"requestId"`
			}
			_ = json.Unmarshal(env.D, &req)
			resp := map[string]any{}
			switch req.RequestType {
			case "GetVersion":
				resp = map[string]any{"obsVersion": "30.2.3", "obsWebSocketVersion": "5.4.2"}
			case "GetSceneList":
				resp = map[string]any{
					"currentProgramSceneName": "Main",
					"scenes": []any{
						map[string]any{"sceneName": "Enhance"},
						map[string]any{"sceneName": "Main"},
					},
				}
			}
			sendMsg(7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  resp,
			})
		}
	}))
	defer obsSrv.Close()

	client := obs.NewClient(nil, nil)
	host, portStr, _ := net.SplitHostPort(obsSrv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	require.NoError(t, client.Connect(context.Background(), host, port, ""))
	defer client.Disconnect()

	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	win := fyneApp.NewWindow("Condition Editor Test")
	defer win.Close()

	actLabels := []string{"Enhance Zoom"}
	actToID := map[string]string{"Enhance Zoom": "act-zoom"}
	idToAct := map[string]string{"act-zoom": "Enhance Zoom"}

	ed := newBotConditionEditor(win, client, config.BotSubActionDef{Kind: "if_else"}, actLabels, actToID, idToAct, nil, nil, nil)
	defer ed.Close()

	uiRenderMu.Lock()
	win.SetContent(ed.CanvasObject())
	// Picking Current OBS Scene preset normalizes LHS to %obs.scene% and loads OBS scenes for RHS.
	ed.lhsEntry.SetText(botOptionLabel(botConditionLHSPresetOptions, "%obs.scene%"))
	lhsText := ed.lhsEntry.Text
	uiRenderMu.Unlock()
	require.Equal(t, "%obs.scene%", lhsText)

	require.Eventually(t, func() bool {
		uiRenderMu.Lock()
		hint := ed.rhsHintLbl.Text
		ed.mu.RLock()
		n := len(ed.obsScenes)
		ed.mu.RUnlock()
		uiRenderMu.Unlock()
		return n == 2 && strings.Contains(hint, "2 OBS scenes")
	}, 3*time.Second, 20*time.Millisecond)

	var saved config.BotSubActionDef
	saved.Kind = "if_else"
	uiRenderMu.Lock()
	ed.rhsEntry.SetText("Enhance")
	ed.thenBranch.modeSelect.SetSelected(botOptionLabel(botConditionBranchModeOptions, "run_action_break"))
	ed.elseBranch.modeSelect.SetSelected(botOptionLabel(botConditionBranchModeOptions, "continue"))
	ed.ApplyTo(&saved)
	uiRenderMu.Unlock()
	require.Equal(t, "%obs.scene%", saved.LHS)
	require.Equal(t, "eq", saved.Operator)
	require.Equal(t, "Enhance", saved.RHS)
	require.Len(t, saved.ThenSubActions, 2)
	require.Equal(t, "run_action", saved.ThenSubActions[0].Kind)
	require.Equal(t, "act-zoom", saved.ThenSubActions[0].TargetActionID)
	require.Equal(t, "break", saved.ThenSubActions[1].Kind)
	require.Empty(t, saved.ElseSubActions)

	// Re-opening preserves branch mode and target action; custom multi-step branches stay intact.
	ed2 := newBotConditionEditor(win, client, saved, actLabels, actToID, idToAct, nil, nil, nil)
	defer ed2.Close()
	uiRenderMu.Lock()
	thenMode := ed2.thenBranch.modeSelect.Selected
	thenAct := ed2.thenBranch.actSelect.Selected
	uiRenderMu.Unlock()
	require.Equal(t, botOptionLabel(botConditionBranchModeOptions, "run_action_break"), thenMode)
	require.Equal(t, "Enhance Zoom", thenAct)

	customStep := saved
	customStep.ThenSubActions = []config.BotSubActionDef{
		{ID: "x1", Kind: "delay", Enabled: true, DelayMs: 250},
		{ID: "x2", Kind: "break", Enabled: true},
	}
	ed3 := newBotConditionEditor(win, client, customStep, actLabels, actToID, idToAct, nil, nil, nil)
	defer ed3.Close()
	var roundTripped config.BotSubActionDef
	uiRenderMu.Lock()
	customMode := ed3.thenBranch.modeSelect.Selected
	ed3.ApplyTo(&roundTripped)
	uiRenderMu.Unlock()
	require.True(t, strings.HasPrefix(customMode, keepCustomBranchPrefix))
	require.Len(t, roundTripped.ThenSubActions, 2)
	require.Equal(t, "delay", roundTripped.ThenSubActions[0].Kind)
	require.Equal(t, 250, roundTripped.ThenSubActions[0].DelayMs)

	// Declared variable presets normalize cleanly to %global.*%, %session.*%, %action.*%.
	presets := declaredConditionPresetsWithStore(
		config.BotAutomationConfig{
			Variables: []config.BotVariableDef{
				{Name: "wins", Scope: "global", Kind: "int"},
				{Name: "deaths", Scope: "session", Kind: "int"},
			},
		},
		&config.BotActionDef{
			Variables: []config.BotVariableDef{
				{Name: "tmp", Scope: "action", Kind: "string"},
			},
		},
		nil,
	)
	require.Len(t, presets, 3)
	ed4 := newBotConditionEditor(win, nil, config.BotSubActionDef{Kind: "if_else"}, actLabels, actToID, idToAct, nil, presets, nil)
	defer ed4.Close()
	ed4.lhsEntry.SetText(presets[1].Label)
	require.Equal(t, "%session.deaths%", ed4.lhsEntry.Text)
	ed4.lhsEntry.SetText(presets[2].Label)
	require.Equal(t, "%action.tmp%", ed4.lhsEntry.Text)
}

func TestBotTriggerEditorPlatformFilteringAndPersistence(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	win := fyneApp.NewWindow("Trigger Editor Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-1",
			Name:    "Celebrate",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "sa-1", Kind: "inc_var", Enabled: true, Scope: "session", Key: "trig_tests", Delta: 1},
			},
		},
	}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	actLabels := []string{"Celebrate"}
	actToID := map[string]string{"Celebrate": "act-1"}
	idToAct := map[string]string{"act-1": "Celebrate"}

	ed := newBotTriggerEditor(win, sess, config.BotTriggerDef{
		ID:      "tr-1",
		Enabled: true,
		Source:  "platform_event",
	}, pluginTriggerChoices{}, actLabels, actToID, idToAct, nil)
	defer ed.Close()

	uiRenderMu.Lock()
	win.SetContent(ed.CanvasObject())
	// Switching platform to TikTok filters events to TikTok-compatible ones (no Twitch redemption)
	ed.platSelect.SetSelected("TikTok")
	require.NotContains(t, ed.eventSelect.Options, botOptionLabel(botPlatformEventOptions, "redemption"))
	require.Contains(t, ed.eventSelect.Options, botOptionLabel(botPlatformEventOptions, "gift"))
	require.Contains(t, ed.eventSelect.Options, botOptionLabel(botPlatformEventOptions, "like"))

	ed.eventSelect.SetSelected(botOptionLabel(botPlatformEventOptions, "gift"))
	require.Contains(t, ed.amtUnitLbl.Text, "Diamonds")
	ed.mu.RLock()
	giftOpts := append([]string(nil), ed.rewardOptions...)
	ed.mu.RUnlock()
	require.Contains(t, giftOpts, "Rose (1 Diamonds)")

	ed.rewardEntry.SetText("Rose (1 Diamonds)")
	require.Equal(t, "Rose", ed.rewardEntry.Text)

	ed.filterModeSelect.SetSelected(botOptionLabel(botItemFilterModeOptions, "contains"))
	ed.minAmtEntry.SetText("10")
	ed.maxAmtEntry.SetText("500")
	ed.globalCDEntry.SetText("5")
	ed.userCDEntry.SetText("30")
	ed.consumeTTSChk.SetChecked(true)

	var saved config.BotTriggerDef
	saved.ID = "tr-1"
	saved.Enabled = true
	ed.ApplyTo(&saved)
	uiRenderMu.Unlock()

	require.Equal(t, "platform_event", saved.Source)
	require.Equal(t, "tiktok", saved.Platform)
	require.Equal(t, "gift", saved.EventKind)
	require.Equal(t, "Rose", saved.RewardFilter)
	require.Equal(t, "contains", saved.ItemFilterMode)
	require.Equal(t, float64(10), saved.MinAmount)
	require.Equal(t, float64(500), saved.MaxAmount)
	require.Equal(t, 5, saved.CooldownSec)
	require.Equal(t, 30, saved.UserCooldownSec)
	require.True(t, saved.ConsumeTTS)
	require.Equal(t, "act-1", saved.ActionID)

	// Verify Trigger list row includes Test button and fires TestTrigger
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.Bot.Triggers = []config.BotTriggerDef{saved}
	}))
	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) { lastStatus = msg })
	_ = view.Build()

	var testBtn *widget.Button
	var walk func(obj fyne.CanvasObject)
	walk = func(obj fyne.CanvasObject) {
		if b, ok := obj.(*widget.Button); ok && b.Text == "Test" {
			testBtn = b
			return
		}
		if c, ok := obj.(*fyne.Container); ok {
			for _, child := range c.Objects {
				walk(child)
			}
		}
	}
	walk(view.triggersBox)
	require.NotNil(t, testBtn, "expected Test button on trigger row")
	test.Tap(testBtn)
	require.Contains(t, lastStatus, "Tested trigger")
	require.Eventually(t, func() bool {
		v, ok := sess.BotEngine().Store().GetGlobalVar("trig_tests", true)
		return ok && v.Value == "1"
	}, 2*time.Second, 20*time.Millisecond)

	// Verify redemption_status sub-action summary & BotTemplateVars coverage
	viewOnly := &BotTabView{}
	sumFulfill := viewOnly.summarizeSubAction(cfg.Bot, config.BotSubActionDef{Kind: "redemption_status", RedemptionStatus: "CANCELED", Platform: "twitch"})
	require.Equal(t, "Redemption: Refund / Cancel Redemption (twitch)", sumFulfill)

	var tokenSet = make(map[string]bool)
	for _, tv := range BotTemplateVars() {
		tokenSet[tv.Var] = true
	}
	for _, want := range []string{"%currency%", "%item%", "%count%", "%unitAmount%", "%rewardId%", "%redemptionId%", "%months%", "%subTier%", "%kind%"} {
		require.True(t, tokenSet[want], "expected BotTemplateVars() to contain %s", want)
	}
}

func TestBotActionsAlphaSortedAndShowHideSubActions(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	win := fyneApp.NewWindow("Actions Sort and Collapse Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-z",
			Name:    "Zebra Alert",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "sz", Kind: "delay", Enabled: true, DelayMs: 100},
			},
		},
		{
			ID:      "act-a",
			Name:    "alpha Greeting",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "sa1", Kind: "delay", Enabled: true, DelayMs: 50},
				{ID: "sa2", Kind: "delay", Enabled: true, DelayMs: 75},
			},
		},
		{
			ID:      "act-b",
			Name:    "Beta Wave",
			Enabled: true,
		},
	}

	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-z", Name: "Zebra Voice", Enabled: true, Phrase: "zebra", ActionID: "act-z"},
		{ID: "vc-a", Name: "alpha Voice", Enabled: true, Phrase: "alpha", ActionID: "act-a"},
		{ID: "vc-b", Name: "Beta Voice", Enabled: true, Phrase: "beta", ActionID: "act-b"},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	view := NewBotTabView(win, sess, nil)
	obj := view.Build()
	tabs := obj.(*container.AppTabs)
	actionsTabContent := tabs.Items[1].Content

	// 1. Default view starts with all categories collapsed and no action selected until clicked.
	require.Len(t, view.actionsSidebarBox.Objects, 1)
	catRow := view.actionsSidebarBox.Objects[0].(*actionSidebarRow)
	require.True(t, catRow.isCategory)
	require.False(t, catRow.expanded)
	require.Equal(t, "All Actions", catRow.title)
	require.Equal(t, "3", catRow.badge)

	// Clicking the category expands it and shows indented, smaller-font action rows in alphabetical order.
	test.Tap(catRow)
	require.Len(t, view.actionsSidebarBox.Objects, 4) // 1 category + 3 actions
	catRowExpanded := view.actionsSidebarBox.Objects[0].(*actionSidebarRow)
	require.True(t, catRowExpanded.expanded)
	actRow0 := view.actionsSidebarBox.Objects[1].(*actionSidebarRow)
	actRow1 := view.actionsSidebarBox.Objects[2].(*actionSidebarRow)
	actRow2 := view.actionsSidebarBox.Objects[3].(*actionSidebarRow)
	require.False(t, actRow0.isCategory)
	require.Equal(t, "alpha Greeting", actRow0.title)
	require.Equal(t, "2", actRow0.badge)
	require.Equal(t, "Beta Wave", actRow1.title)
	require.Equal(t, "Zebra Alert", actRow2.title)
	require.Equal(t, "1", actRow2.badge)

	// Verify visual hierarchy: category title is flush left & larger font; action item is indented & smaller font.
	catRend := catRowExpanded.CreateRenderer().(*actionSidebarRowRenderer)
	catRend.Layout(fyne.NewSize(240, 26))
	actRend := actRow0.CreateRenderer().(*actionSidebarRowRenderer)
	actRend.Layout(fyne.NewSize(240, 22))
	require.Greater(t, catRend.title.TextSize, actRend.title.TextSize, "category font should be larger than action font")
	require.Greater(t, actRend.title.Position().X, catRend.title.Position().X, "action row should be indented further right than category row")

	actionHeaderText := func(rowObj fyne.CanvasObject) string {
		var texts []string
		var walkTxt func(o fyne.CanvasObject)
		walkTxt = func(o fyne.CanvasObject) {
			switch x := o.(type) {
			case *widget.Label:
				texts = append(texts, x.Text)
			case *canvas.Text:
				texts = append(texts, x.Text)
			case *fyne.Container:
				for _, ch := range x.Objects {
					walkTxt(ch)
				}
			}
		}
		walkTxt(rowObj)
		return strings.Join(texts, " ")
	}

	// 2. Verify actionDisplayMap returns alphabetical order too
	labels, _, _ := view.actionDisplayMap(cfg.Bot)
	require.Equal(t, []string{"alpha Greeting", "Beta Wave", "Zebra Alert"}, labels)

	// 3. Clicking alpha Greeting then Zebra Alert switches the right detail pane
	test.Tap(actRow0)
	require.Len(t, view.actionsBox.Objects, 1)
	require.Contains(t, actionHeaderText(view.actionsBox.Objects[0]), "alpha Greeting")
	require.Contains(t, actionHeaderText(view.actionsBox.Objects[0]), "2 steps")

	test.Tap(view.actionsSidebarBox.Objects[3].(*actionSidebarRow))
	require.Len(t, view.actionsBox.Objects, 1)
	require.Contains(t, actionHeaderText(view.actionsBox.Objects[0]), "Zebra Alert")
	require.Contains(t, actionHeaderText(view.actionsBox.Objects[0]), "1 step")

	// 4. Bulk Expand All & Collapse All buttons toggle the left sidebar categories
	var collapseBtn, expandBtn *widget.Button
	var findBtns func(o fyne.CanvasObject)
	findBtns = func(o fyne.CanvasObject) {
		switch x := o.(type) {
		case *widget.Button:
			switch x.Text {
			case "Collapse All":
				collapseBtn = x
			case "Expand All":
				expandBtn = x
			}
		case *widget.Card:
			findBtns(x.Content)
		case *SectionCard:
			findBtns(x.HeaderRight)
			findBtns(x.Content)
		case *container.Scroll:
			findBtns(x.Content)
		case *container.ThemeOverride:
			findBtns(x.Content)
		case *container.Split:
			findBtns(x.Leading)
			findBtns(x.Trailing)
		case *fyne.Container:
			for _, c := range x.Objects {
				findBtns(c)
			}
		}
	}
	findBtns(actionsTabContent)
	require.NotNil(t, collapseBtn)
	require.NotNil(t, expandBtn)

	test.Tap(collapseBtn)
	require.Len(t, view.actionsSidebarBox.Objects, 1)
	require.False(t, view.actionsSidebarBox.Objects[0].(*actionSidebarRow).expanded)

	test.Tap(expandBtn)
	require.Len(t, view.actionsSidebarBox.Objects, 4)
	require.True(t, view.actionsSidebarBox.Objects[0].(*actionSidebarRow).expanded)

	// 5. Verify Whisper Voice Commands are alphabetically sorted
	require.Len(t, view.voiceCmdsBox.Objects, 3)
	voiceRowText := func(rowObj fyne.CanvasObject) string {
		var first string
		var walkLbl func(o fyne.CanvasObject)
		walkLbl = func(o fyne.CanvasObject) {
			if first != "" || o == nil {
				return
			}
			switch x := o.(type) {
			case *widget.Label:
				first = x.Text
			case *fyne.Container:
				for _, ch := range x.Objects {
					walkLbl(ch)
				}
			}
		}
		walkLbl(rowObj)
		return first
	}
	require.True(t, strings.HasPrefix(voiceRowText(view.voiceCmdsBox.Objects[0]), "alpha Voice"))
	require.True(t, strings.HasPrefix(voiceRowText(view.voiceCmdsBox.Objects[1]), "Beta Voice"))
	require.True(t, strings.HasPrefix(voiceRowText(view.voiceCmdsBox.Objects[2]), "Zebra Voice"))
}

func captureBotTabShotPNG(t *testing.T, w fyne.Window, filename string) {
	t.Helper()
	outDir := strings.TrimSpace(os.Getenv("BOT_SCREENSHOT_DIR"))
	if outDir == "" {
		return
	}
	fyne.DoAndWait(func() {})
	img := w.Canvas().Capture()
	require.NotNil(t, img, "Canvas().Capture() returned nil for %s", filename)
	require.NoError(t, os.MkdirAll(outDir, 0o755))
	outPath := filepath.Join(outDir, filename)
	f, err := os.Create(outPath)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, f.Close())
	}()
	require.NoError(t, png.Encode(f, img))
}

func TestBotTabLongSubActionWrapsWithoutOverlap(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-so",
			Name:    "Follow GZClayground",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:       "sa-1",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     "Give a follow to @gzclayground at https://twitch.tv/gzclayground! He has been sick, so not talking right now. But he's an amazing creator sculpting, modeling, and painting miniatures on stream!",
				},
			},
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("TownCrier Bot Layout Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	view.expandedActions["act-so"] = true
	obj := view.Build()
	tabs := obj.(*container.AppTabs)
	tabs.SelectIndex(1) // Actions & Sub-Actions
	win.SetContent(tabs)
	win.Resize(fyne.NewSize(960, 540))
	win.Show()
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(tabs)
	})

	// Locate the step label and the right-hand controls inside the expanded Border row.
	var stepLbl *widget.Label
	var rightControls fyne.CanvasObject
	var findBorder func(o fyne.CanvasObject) bool
	findBorder = func(o fyne.CanvasObject) bool {
		c, ok := o.(*fyne.Container)
		if !ok {
			return false
		}
		if len(c.Objects) >= 2 {
			if lbl, okL := c.Objects[0].(*widget.Label); okL && strings.HasPrefix(lbl.Text, "1. Send Chat (Twitch):") {
				stepLbl = lbl
				rightControls = c.Objects[len(c.Objects)-1]
				return true
			}
		}
		return slices.ContainsFunc(c.Objects, findBorder)
	}
	require.Len(t, view.actionsBox.Objects, 1)
	require.True(t, findBorder(view.actionsBox.Objects[0]), "expected Border row containing long step label and right controls")
	require.NotNil(t, stepLbl)
	require.NotNil(t, rightControls)
	require.Equal(t, fyne.TextWrapWord, stepLbl.Wrapping)

	lblRightEdge := stepLbl.Position().X + stepLbl.Size().Width
	require.LessOrEqual(t, lblRightEdge, rightControls.Position().X+1, "wrapped step label should not overlap right-hand step buttons")
	require.Greater(t, stepLbl.Size().Height, float32(30), "long step summary should wrap onto multiple lines")

	captureBotTabShotPNG(t, win, "shot_1_actions_wrap.png")
}

func TestBotConditionEditorCaseInsensitiveOption(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Condition Case Sensitivity Test")
	defer win.Close()

	// Default (nil CaseInsensitive) -> checkbox starts checked.
	sa := config.BotSubActionDef{
		ID:       "cond-1",
		Kind:     "if_else",
		Enabled:  true,
		LHS:      "%arg0%",
		Operator: "eq",
		RHS:      "GZClayground",
	}
	ed := newBotConditionEditor(win, nil, sa, []string{"Welcome Shoutout"}, map[string]string{"Welcome Shoutout": "act-1"}, map[string]string{"act-1": "Welcome Shoutout"}, nil, nil, nil)
	defer ed.Close()

	require.True(t, ed.caseInsensitiveChk.Checked)
	require.False(t, ed.caseInsensitiveChk.Disabled())

	win.SetContent(container.NewPadded(ed.CanvasObject()))
	win.Resize(fyne.NewSize(580, 480))
	win.Show()
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(ed.CanvasObject())
	})
	captureBotTabShotPNG(t, win, "shot_2_condition_ci.png")

	// Switching to numeric operator disables checkbox; switching back to neq enables it.
	ed.opSelect.SetSelected(botOptionLabel(botConditionOperatorOptions, "gt"))
	require.True(t, ed.caseInsensitiveChk.Disabled())
	ed.opSelect.SetSelected(botOptionLabel(botConditionOperatorOptions, "neq"))
	require.False(t, ed.caseInsensitiveChk.Disabled())

	// Unchecking sets CaseInsensitive = false and updates summary text.
	ed.caseInsensitiveChk.SetChecked(false)
	out := config.BotSubActionDef{Kind: "if_else"}
	ed.ApplyTo(&out)
	require.NotNil(t, out.CaseInsensitive)
	require.False(t, *out.CaseInsensitive)

	view := NewBotTabView(win, nil, nil)
	sumCS := view.summarizeSubAction(config.DefaultBotAutomationConfig(), out)
	require.Equal(t, `If "%arg0%" Does Not Equal (case-sensitive) "GZClayground"`, sumCS)
}

func TestBotSetVarEditorRegexAndArgScope(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Set Variable Regex Test")
	defer win.Close()

	cfg := config.DefaultBotAutomationConfig()
	sa := config.BotSubActionDef{
		ID:           "sv-1",
		Kind:         "set_var",
		Enabled:      true,
		Scope:        "arg",
		Key:          "arg0",
		Value:        "%arg0%",
		ValueMode:    "regex_extract",
		RegexPattern: `^@?gzclayground$`,
		RegexOutput:  "GZClayground",
	}

	ed := newBotSetVarEditor(win, cfg, &config.BotActionDef{ID: "act-1", Name: "Shoutout"}, sa, BotTemplateVars(), nil)
	require.Equal(t, "Argument (Current Run)", ed.scopeSelect.Selected)
	require.Equal(t, "arg0", ed.argKeyEntry.Text)
	require.Equal(t, "Regex Extract (Match → Output)", ed.modeSelect.Selected)
	require.True(t, ed.caseInsensitiveChk.Checked)

	win.SetContent(container.NewPadded(ed.CanvasObject()))
	win.Resize(fyne.NewSize(580, 440))
	win.Show()
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(ed.CanvasObject())
	})
	captureBotTabShotPNG(t, win, "shot_3_setvar_regex.png")

	ed.caseInsensitiveChk.SetChecked(false)
	out := config.BotSubActionDef{Kind: "set_var"}
	ed.ApplyTo(&out)
	require.Equal(t, "arg", out.Scope)
	require.Equal(t, "arg0", out.Key)
	require.Equal(t, "regex_extract", out.ValueMode)
	require.Equal(t, `^@?gzclayground$`, out.RegexPattern)
	require.Equal(t, "GZClayground", out.RegexOutput)
	require.NotNil(t, out.CaseInsensitive)
	require.False(t, *out.CaseInsensitive)

	view := NewBotTabView(win, nil, nil)
	sum := view.summarizeSubAction(cfg, out)
	require.Equal(t, `Set Var (Argument): arg0 = regex extract /^@?gzclayground$/ -> "GZClayground" on "%arg0%"`, sum)

	// Switching to Direct Value clears regex fields on ApplyTo.
	ed.modeSelect.SetSelected(botOptionLabel(botSetVarModeOptions, "direct"))
	ed.valEntry.SetText("custom")
	outDirect := config.BotSubActionDef{Kind: "set_var"}
	ed.ApplyTo(&outDirect)
	require.Empty(t, outDirect.ValueMode)
	require.Empty(t, outDirect.RegexPattern)
	require.Empty(t, outDirect.RegexOutput)
	require.Nil(t, outDirect.CaseInsensitive)
	require.Equal(t, `Set Var (Argument): arg0 = "custom"`, view.summarizeSubAction(cfg, outDirect))
}

func TestBotPlatformActionEditorAndSummary(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Platform Action Test")
	defer win.Close()

	// 1. Shoutout editor round-trip + screenshot
	sa := config.BotSubActionDef{
		ID:        "pa-1",
		Kind:      "platform_action",
		Enabled:   true,
		Platform:  "twitch",
		Operation: "shoutout",
		Target:    "%arg0%",
		SendAs:    "auto",
	}
	ed := newBotPlatformActionEditor(win, sa, BotTemplateVars(), nil, nil)
	win.SetContent(container.NewPadded(ed.CanvasObject()))
	win.Resize(fyne.NewSize(580, 320))
	win.Show()
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(ed.CanvasObject())
	})
	captureBotTabShotPNG(t, win, "shot_4_platform_action.png")

	ed.sendAsSelect.SetSelected("Broadcaster Account")
	outSO := config.BotSubActionDef{Kind: "platform_action"}
	ed.ApplyTo(&outSO)
	require.Equal(t, "twitch", outSO.Platform)
	require.Equal(t, "shoutout", outSO.Operation)
	require.Equal(t, "%arg0%", outSO.Target)
	require.Equal(t, "broadcaster", outSO.SendAs)

	// 2. Create Clip round-trip
	ed.opSelect.SetSelected(botOptionLabel(botTwitchActionOpOptions, "create_clip"))
	ed.saveVarEntry.SetText("clip_url")
	outClip := config.BotSubActionDef{Kind: "platform_action"}
	ed.ApplyTo(&outClip)
	require.Equal(t, "create_clip", outClip.Operation)
	require.Equal(t, "clip_url", outClip.SaveVar)

	// 3. Stream Marker round-trip
	ed.opSelect.SetSelected(botOptionLabel(botTwitchActionOpOptions, "stream_marker"))
	ed.markerEntry.SetText("Epic boss clear")
	outMarker := config.BotSubActionDef{Kind: "platform_action"}
	ed.ApplyTo(&outMarker)
	require.Equal(t, "stream_marker", outMarker.Operation)
	require.Equal(t, "Epic boss clear", outMarker.Text)

	// 4. Update Channel Info round-trip
	ed.opSelect.SetSelected(botOptionLabel(botTwitchActionOpOptions, "update_channel_info"))
	ed.titleEntry.SetText("Chill Painting")
	ed.categoryEntry.SetText("Art")
	ed.tagsEntry.SetText("Miniatures, Cozy")
	outChan := config.BotSubActionDef{Kind: "platform_action"}
	ed.ApplyTo(&outChan)
	require.Equal(t, "update_channel_info", outChan.Operation)
	require.Equal(t, "Chill Painting", outChan.Text)
	require.Equal(t, "Art", outChan.ChannelCategory)
	require.Equal(t, []string{"Miniatures", "Cozy"}, outChan.ChannelTags)

	// 5. Summaries & full workflow screenshot combining all 4 tickets
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-so-full",
			Name:    "Shoutout Command (!so)",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:           "s1",
					Kind:         "set_var",
					Enabled:      true,
					Scope:        "arg",
					Key:          "arg0",
					Value:        "%arg0%",
					ValueMode:    "regex_extract",
					RegexPattern: `^@?gzclayground$`,
					RegexOutput:  "GZClayground",
				},
				outSO,
				{
					ID:       "s3",
					Kind:     "if_else",
					Enabled:  true,
					LHS:      "%arg0%",
					Operator: "eq",
					RHS:      "GZClayground",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "t1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "Give a follow to @GZClayground at https://twitch.tv/GZClayground! He is an amazing creator sculpting, modeling, and painting miniatures on stream!"},
					},
				},
				{
					ID:       "s4",
					Kind:     "send_chat",
					Enabled:  true,
					Platform: "twitch",
					Text:     "Go check out @%arg0% over at https://twitch.tv/%arg0%! Thank you for hanging out with us today!",
				},
			},
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	view := NewBotTabView(win, sess, nil)
	view.expandedActions["act-so-full"] = true
	tabs := view.Build().(*container.AppTabs)
	tabs.SelectIndex(1)
	win.SetContent(tabs)
	win.Resize(fyne.NewSize(980, 620))
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(tabs)
	})
	captureBotTabShotPNG(t, win, "shot_5_full_workflow.png")

	require.Equal(t, "Platform (Twitch): Shoutout %arg0%", view.summarizeSubAction(cfg.Bot, outSO))
	require.Equal(t, "Platform (Twitch): Create Clip → %clip_url%", view.summarizeSubAction(cfg.Bot, outClip))
	require.Equal(t, `Platform (Twitch): Stream Marker "Epic boss clear"`, view.summarizeSubAction(cfg.Bot, outMarker))
	require.Equal(t, `Platform (Twitch): Update Channel (title="Chill Painting", category=Art, tags=Miniatures,Cozy)`, view.summarizeSubAction(cfg.Bot, outChan))
}

func TestBotListVariablesEditorConditionAndWorkflow(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("List Variables Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "vip_shoutouts", Scope: "global", Kind: "list", DefaultValue: "GZClayground, FriendTwo"},
		{Name: "shouted_out", Scope: "session", Kind: "list", DefaultValue: ""},
	}
	config.NormalizeBotAutomationConfig(&cfg.Bot)

	// 1. Set Variable editor in List: Add Unique Item mode + screenshot
	saSet := config.BotSubActionDef{
		ID:        "sv-list-1",
		Kind:      "set_var",
		Enabled:   true,
		Scope:     "session",
		Key:       "shouted_out",
		VarKind:   "list",
		ValueMode: "list_add_unique",
		Value:     "%user%",
	}
	setEd := newBotSetVarEditor(win, cfg.Bot, &config.BotActionDef{ID: "act-1", Name: "Auto Shoutout"}, saSet, BotTemplateVarsWithDeclared(cfg.Bot, nil, nil), nil)
	win.SetContent(container.NewPadded(setEd.CanvasObject()))
	win.Resize(fyne.NewSize(580, 380))
	win.Show()
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(setEd.CanvasObject())
	})
	captureBotTabShotPNG(t, win, "shot_6_list_setvar.png")

	var outSet config.BotSubActionDef
	outSet.Kind = "set_var"
	setEd.ApplyTo(&outSet)
	require.Equal(t, "session", outSet.Scope)
	require.Equal(t, "shouted_out", outSet.Key)
	require.Equal(t, "list_add_unique", outSet.ValueMode)
	require.Equal(t, "%user%", outSet.Value)
	require.NotNil(t, outSet.CaseInsensitive)
	require.True(t, *outSet.CaseInsensitive)

	// 2. If / Else Condition editor in Contains Item (List) mode + screenshot
	saCond := config.BotSubActionDef{
		ID:       "cond-list-1",
		Kind:     "if_else",
		Enabled:  true,
		LHS:      "%session.shouted_out%",
		Operator: "list_contains",
		RHS:      "%user%",
		ThenSubActions: []config.BotSubActionDef{
			{ID: "brk-1", Kind: "break", Enabled: true},
		},
	}
	condEd := newBotConditionEditor(win, nil, saCond, nil, nil, nil, BotTemplateVarsWithDeclared(cfg.Bot, nil, nil), declaredConditionPresetsWithStore(cfg.Bot, nil, nil), nil)
	defer condEd.Close()
	require.False(t, condEd.caseInsensitiveChk.Disabled())
	win.SetContent(container.NewPadded(condEd.CanvasObject()))
	win.Resize(fyne.NewSize(580, 480))
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(condEd.CanvasObject())
	})
	captureBotTabShotPNG(t, win, "shot_7_list_condition.png")

	outCond := config.BotSubActionDef{Kind: "if_else"}
	condEd.ApplyTo(&outCond)
	require.Equal(t, "list_contains", outCond.Operator)
	require.Equal(t, "%session.shouted_out%", outCond.LHS)
	require.Equal(t, "%user%", outCond.RHS)

	// 3. Full Auto-Shoutout workflow & Queues & Variables display screenshot
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-vip-so",
			Name:    "VIP First-Time Chatter Shoutout",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:             "s1",
					Kind:           "if_else",
					Enabled:        true,
					LHS:            "%global.vip_shoutouts%",
					Operator:       "list_not_contains",
					RHS:            "%user%",
					ThenSubActions: []config.BotSubActionDef{{ID: "b1", Kind: "break", Enabled: true}},
				},
				outCond,
				{ID: "s3", Kind: "platform_action", Enabled: true, Platform: "twitch", Operation: "shoutout", Target: "%user%"},
				outSet,
				{ID: "s5", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "Welcome in @%user%! Check them out at https://twitch.tv/%user%!"},
			},
		},
	}
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	view := NewBotTabView(win, sess, nil)
	view.expandedActions["act-vip-so"] = true
	tabs := view.Build().(*container.AppTabs)
	tabs.SelectIndex(3) // Queues & Variables
	win.SetContent(tabs)
	win.Resize(fyne.NewSize(980, 680))
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(tabs)
	})
	captureBotTabShotPNG(t, win, "shot_8_list_workflow.png")

	require.Equal(t, `Set Var (Session): shouted_out += unique "%user%"`, view.summarizeSubAction(cfg.Bot, outSet))
	require.Equal(t, `Set Var (Session): shouted_out = [] (Clear List)`, view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{Kind: "set_var", Scope: "session", Key: "shouted_out", ValueMode: "list_clear"}))
}

func TestBotTabQueuesAndVarsLiveRefreshOnListMutation(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "shouted_out", Scope: "session", Kind: "list", DefaultValue: ""},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-add-so",
			Name:    "Add Shoutout User",
			Enabled: true,
			QueueID: "default",
			SubActions: []config.BotSubActionDef{
				{
					ID:        "sa-add",
					Kind:      "set_var",
					Enabled:   true,
					Scope:     "session",
					Key:       "shouted_out",
					VarKind:   "list",
					ValueMode: "list_add_unique",
					Value:     "%user%",
				},
			},
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Live Refresh Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	tabs := view.Build().(*container.AppTabs)
	tabs.SelectIndex(3) // Queues & Variables
	win.SetContent(tabs)
	win.Resize(fyne.NewSize(960, 620))

	varsText := func() string {
		var parts []string
		var walk func(o fyne.CanvasObject)
		walk = func(o fyne.CanvasObject) {
			switch x := o.(type) {
			case *widget.Label:
				parts = append(parts, x.Text)
			case *canvas.Text:
				parts = append(parts, x.Text)
			case *container.ThemeOverride:
				walk(x.Content)
			case *fyne.Container:
				for _, ch := range x.Objects {
					walk(ch)
				}
			}
		}
		uiRenderMu.Lock()
		walk(view.varsBox)
		uiRenderMu.Unlock()
		return strings.Join(parts, " | ")
	}

	require.Contains(t, varsText(), "Current: 0 items")

	// Run action in background; Queues & Variables must update automatically without manual v.Refresh() or tab switch.
	require.NoError(t, sess.BotEngine().RunActionByID("act-add-so", map[string]string{"user": "GZClayground"}, false))
	require.Eventually(t, func() bool {
		return strings.Contains(varsText(), "Current: 1 items: GZClayground")
	}, 2*time.Second, 20*time.Millisecond)

	// Switching away and back to Queues & Variables also refreshes cleanly from store.
	tabs.SelectIndex(1)
	_, err := sess.BotEngine().Store().MutateGlobalListVar("shouted_out", "list_add_unique", "FriendTwo", true, true)
	require.NoError(t, err)
	tabs.SelectIndex(3)
	require.Eventually(t, func() bool {
		return strings.Contains(varsText(), "Current: 2 items: GZClayground, FriendTwo")
	}, 2*time.Second, 20*time.Millisecond)
}

func TestBotForEachEditorAndSummary(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("For Each Editor")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "vip_shoutouts", Scope: "global", Kind: "list", DefaultValue: `["GZClayground"]`},
		{Name: "shouted_out", Scope: "session", Kind: "list", DefaultValue: ""},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-shout", Name: "Shoutout User", Enabled: true},
	}

	view := NewBotTabView(win, nil, nil)
	targetActLabels, targetMap, targetRevMap := view.actionDisplayMap(cfg.Bot)

	cur := config.BotSubActionDef{
		ID:             "fe-1",
		Kind:           "foreach",
		Enabled:        true,
		ListSource:     "%global.vip_shoutouts%",
		TargetActionID: "act-shout",
		ItemVar:        "item",
		DelayMs:        0,
		StopOnBreak:    false,
	}
	botVars := BotTemplateVarsWithDeclared(cfg.Bot, nil, nil)
	ed := newBotForEachEditor(win, cfg.Bot, nil, cur, targetActLabels, targetMap, targetRevMap, botVars, nil)

	require.Equal(t, []string{"%global.vip_shoutouts%", "%session.shouted_out%"}, declaredListTokens(cfg.Bot, nil))
	require.NotNil(t, ed.listSourceSelect)
	require.Equal(t, &ed.listSourceSelect.Entry, ed.listSourceEntry)
	require.LessOrEqual(t, len(ed.listSourceEntry.PlaceHolder), 30)
	require.Contains(t, ed.listHintLbl.Text, "2 declared List / Array variable(s)")
	require.Equal(t, "%global.vip_shoutouts%", ed.listSourceEntry.Text)
	require.Equal(t, "item", ed.itemVarEntry.Text)

	ed.listSourceEntry.SetText("%session.shouted_out%")
	ed.itemVarEntry.SetText("arg0")
	ed.delayEntry.SetText("500")
	ed.stopOnBreakChk.SetChecked(true)

	win.SetContent(container.NewPadded(ed.CanvasObject()))
	win.Resize(fyne.NewSize(580, 380))
	win.Show()
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(ed.CanvasObject())
	})
	captureBotTabShotPNG(t, win, "shot_9_foreach_editor.png")

	out := config.BotSubActionDef{Kind: "foreach"}
	ed.ApplyTo(&out)
	require.Equal(t, "%session.shouted_out%", out.ListSource)
	require.Equal(t, "act-shout", out.TargetActionID)
	require.Equal(t, "arg0", out.ItemVar)
	require.Equal(t, 500, out.DelayMs)
	require.True(t, out.StopOnBreak)

	require.Equal(
		t,
		`For Each %arg0% in "%session.shouted_out%" -> Shoutout User (500ms delay, stop on break)`,
		view.summarizeSubAction(cfg.Bot, out),
	)
}

func TestBotForEachEditorEmptyListVarsAndTyping(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("For Each Empty Lists")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	// Declare non-list variables only; List Source should NOT mount an empty SelectEntry dropdown.
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "shoutouts", Scope: "session", Kind: "string", DefaultValue: ""},
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-shout", Name: "Shoutout", Enabled: true},
	}

	view := NewBotTabView(win, nil, nil)
	targetActLabels, targetMap, targetRevMap := view.actionDisplayMap(cfg.Bot)
	ed := newBotForEachEditor(win, cfg.Bot, nil, config.BotSubActionDef{Kind: "foreach"}, targetActLabels, targetMap, targetRevMap, nil, nil)

	require.Nil(t, ed.listSourceSelect)
	require.NotNil(t, ed.listSourceEntry)
	require.LessOrEqual(t, len(ed.listSourceEntry.PlaceHolder), 30)
	require.Contains(t, ed.listHintLbl.Text, "No List / Array variables declared yet")

	win.SetContent(container.NewPadded(ed.CanvasObject()))
	win.Resize(fyne.NewSize(540, 420))
	win.Show()

	test.Type(ed.listSourceEntry, "%session.shoutouts%")
	require.Equal(t, "%session.shoutouts%", ed.listSourceEntry.Text)

	out := config.BotSubActionDef{Kind: "foreach"}
	ed.ApplyTo(&out)
	require.Equal(t, "%session.shoutouts%", out.ListSource)
}

func TestBotForEachEditorDropdownSelection(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("For Each Dropdown")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "streamers", Scope: "global", Kind: "list", DefaultValue: `["Alice","Bob"]`},
		{Name: "shoutouts", Scope: "session", Kind: "list", DefaultValue: ""},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-shout", Name: "Shoutout", Enabled: true},
	}

	view := NewBotTabView(win, nil, nil)
	targetActLabels, targetMap, targetRevMap := view.actionDisplayMap(cfg.Bot)
	ed := newBotForEachEditor(win, cfg.Bot, nil, config.BotSubActionDef{Kind: "foreach"}, targetActLabels, targetMap, targetRevMap, nil, nil)

	require.NotNil(t, ed.listSourceSelect)
	win.SetContent(container.NewPadded(ed.CanvasObject()))
	win.Resize(fyne.NewSize(540, 420))
	win.Show()

	// Verify both dropdown tap and direct typing work cleanly.
	if btn, ok := ed.listSourceSelect.ActionItem.(fyne.Tappable); ok {
		test.Tap(btn)
		require.NotEmpty(t, win.Canvas().Overlays().List())
		for _, ov := range win.Canvas().Overlays().List() {
			ov.Hide()
		}
	}
	test.Type(ed.listSourceEntry, "%session.shoutouts%")
	out := config.BotSubActionDef{Kind: "foreach"}
	ed.ApplyTo(&out)
	require.Equal(t, "%session.shoutouts%", out.ListSource)
}

func TestBotTypedVariableSelectorsFilterInvalidTypes(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Typed Bot Selectors")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "user_zoom", Scope: "global", Kind: "float", DefaultValue: "0"},
		{Name: "banner_text", Scope: "global", Kind: "string", DefaultValue: "hello"},
		{Name: "vip_list", Scope: "global", Kind: "list", DefaultValue: `["Alice"]`},
		{Name: "deaths", Scope: "session", Kind: "int", DefaultValue: "0"},
		{Name: "active_flag", Scope: "session", Kind: "bool", DefaultValue: "false"},
		{Name: "shoutouts", Scope: "session", Kind: "list", DefaultValue: ""},
	}
	act := &config.BotActionDef{
		ID:      "act-1",
		Name:    "Test",
		Enabled: true,
		Variables: []config.BotVariableDef{
			{Name: "tmp_list", Scope: "action", Kind: "list", DefaultValue: ""},
			{Name: "tmp_int", Scope: "action", Kind: "int", DefaultValue: "1"},
		},
	}

	// 1. For Each List Source ? helper only exposes real List / Array variables & list-capable tokens.
	feEd := newBotForEachEditor(win, cfg.Bot, act, config.BotSubActionDef{Kind: "foreach"}, []string{"Test"}, map[string]string{"Test": "act-1"}, map[string]string{"act-1": "Test"}, BotListTemplateVars(cfg.Bot, act, nil), nil)
	feTokens := make(map[string]bool, len(feEd.listHelpVars))
	for _, tv := range feEd.listHelpVars {
		feTokens[tv.Var] = true
	}
	require.True(t, feTokens["%global.vip_list%"])
	require.True(t, feTokens["%session.shoutouts%"])
	require.True(t, feTokens["%action.tmp_list%"])
	require.True(t, feTokens["%rawInput%"])
	require.True(t, feTokens["%httpResponse%"])
	require.False(t, feTokens["%global.<list>%"])
	require.False(t, feTokens["%session.<list>%"])
	require.False(t, feTokens["%action.<list>%"])
	require.False(t, feTokens["%user.<list>%"])
	require.False(t, feTokens["%global.user_zoom%"])
	require.False(t, feTokens["%global.banner_text%"])
	require.False(t, feTokens["%session.deaths%"])
	require.False(t, feTokens["%obs.scene%"])

	// 2. Set Variable keeps all declared scope variables selectable and filters Value Mode to match the chosen variable's type.
	setEd := newBotSetVarEditor(win, cfg.Bot, act, config.BotSubActionDef{Kind: "set_var", Scope: "global_persistent"}, nil, nil)
	allGlobalOpts := []string{"banner_text (Text)", "user_zoom (Decimal (Float))", "vip_list (List / Array)"}
	require.Equal(t, allGlobalOpts, setEd.varKeySelect.Options)

	// Selecting user_zoom (Float) restricts Value Mode to Direct Value and locks VarKind=float.
	setEd.varKeySelect.SetSelected("user_zoom (Decimal (Float))")
	require.Equal(t, []string{"Direct Value"}, setEd.modeSelect.Options)
	var outFloat config.BotSubActionDef
	setEd.ApplyTo(&outFloat)
	require.Equal(t, "user_zoom", outFloat.Key)
	require.Equal(t, "float", outFloat.VarKind)

	// Selecting vip_list (List) restricts Value Mode to List ops + Direct Value (no Regex) and locks VarKind=list.
	setEd.varKeySelect.SetSelected("vip_list (List / Array)")
	require.Equal(t, []string{
		"Direct Value",
		"List: Add Item (Append)",
		"List: Add Unique Item",
		"List: Clear All Items",
		"List: Remove Item",
	}, setEd.modeSelect.Options)
	setEd.modeSelect.SetSelected("List: Add Item (Append)")
	require.Equal(t, allGlobalOpts, setEd.varKeySelect.Options)
	var outList config.BotSubActionDef
	setEd.ApplyTo(&outList)
	require.Equal(t, "vip_list", outList.Key)
	require.Equal(t, "list", outList.VarKind)
	require.Equal(t, "list_append", outList.ValueMode)

	// Selecting banner_text (String) restricts Value Mode to Direct + Regex Extract/Replace (no List ops) and locks VarKind=string.
	setEd.varKeySelect.SetSelected("banner_text (Text)")
	require.Equal(t, []string{"Direct Value", "Regex Extract (Match → Output)", "Regex Replace (Pattern → Output)"}, setEd.modeSelect.Options)
	var outStr config.BotSubActionDef
	setEd.ApplyTo(&outStr)
	require.Equal(t, "banner_text", outStr.Key)
	require.Equal(t, "string", outStr.VarKind)

	// Switching to Per-User scope exposes Type and changing Type updates Value Mode options.
	setEd.scopeSelect.SetSelected(botOptionLabel(botVarScopeOptions, "user_persistent"))
	setEd.varKindSelect.SetSelected(botOptionLabel(botVarKindOptions, "list"))
	require.Equal(t, []string{
		"Direct Value",
		"List: Add Item (Append)",
		"List: Add Unique Item",
		"List: Clear All Items",
		"List: Remove Item",
	}, setEd.modeSelect.Options)

	// 3. Increment Variable selector (allowedKinds = int, float) excludes lists, strings, and bools.
	incSel := widget.NewSelect(nil, nil)
	incHint := widget.NewLabel("")
	incKindSel := widget.NewSelect(botOptionLabels(botVarKindOptions), nil)
	var syncing bool
	optToKey, _ := populateBotVarKeyChoices(cfg.Bot, act, "global_persistent", "", []string{"int", "float"}, incSel, incHint, incKindSel, &syncing)
	require.Equal(t, []string{"user_zoom (Decimal (Float))"}, incSel.Options)
	require.Equal(t, "user_zoom", optToKey[incSel.Selected])

	optToKeySess, _ := populateBotVarKeyChoices(cfg.Bot, act, "session", "", []string{"int", "float"}, incSel, incHint, incKindSel, &syncing)
	require.Equal(t, []string{"deaths (Whole Number (Int))"}, incSel.Options)
	require.Equal(t, "deaths", optToKeySess[incSel.Selected])

	// 4. If / Else Condition filters Left Value presets & ? helper by operator without clearing typed LHS text.
	condEd := newBotConditionEditor(win, nil, config.BotSubActionDef{Kind: "if_else", LHS: "%session.shoutouts%", Operator: "eq"}, nil, nil, nil, BotTemplateVarsWithDeclared(cfg.Bot, act, nil), declaredConditionPresetsWithStore(cfg.Bot, act, nil), nil)
	defer condEd.Close()
	condEd.SetTypedChoices(
		declaredListConditionPresetsWithStore(cfg.Bot, act, nil),
		declaredNumericConditionPresetsWithStore(cfg.Bot, act, nil),
		BotListTemplateVars(cfg.Bot, act, nil),
		BotNumericTemplateVars(cfg.Bot, act, nil),
	)

	condEd.opSelect.SetSelected(botOptionLabel(botConditionOperatorOptions, "list_contains"))
	require.Equal(t, "%session.shoutouts%", condEd.lhsEntry.Text)
	lhsLabels := botOptionLabels(condEd.lhsPresets)
	require.Contains(t, lhsLabels, "Global List: vip_list (%global.vip_list%)")
	require.NotContains(t, lhsLabels, "Global: user_zoom (%global.user_zoom%)")
	require.NotContains(t, lhsLabels, "Current OBS Scene (%obs.scene%)")
	require.NotEmpty(t, condEd.lhsHelp.vars)
	condListTokens := make(map[string]bool, len(condEd.lhsHelp.vars))
	for _, tv := range condEd.lhsHelp.vars {
		condListTokens[tv.Var] = true
		require.NotEqual(t, "%obs.scene%", tv.Var)
		require.NotEqual(t, "%global.user_zoom%", tv.Var)
	}
	require.True(t, condListTokens["%global.vip_list%"])
	require.True(t, condListTokens["%session.shoutouts%"])
	require.False(t, condListTokens["%global.<list>%"])
	require.False(t, condListTokens["%session.<list>%"])
	require.False(t, condListTokens["%action.<list>%"])
	require.False(t, condListTokens["%user.<list>%"])

	condEd.opSelect.SetSelected(botOptionLabel(botConditionOperatorOptions, "gt"))
	numLabels := botOptionLabels(condEd.lhsPresets)
	require.Contains(t, numLabels, "Global: user_zoom (%global.user_zoom%)")
	require.Contains(t, numLabels, "Session List Count: shoutouts (%session.shoutouts.count%)")
	require.NotContains(t, numLabels, "Global: banner_text (%global.banner_text%)")
	require.NotContains(t, numLabels, "Current OBS Scene (%obs.scene%)")
	condNumTokens := make(map[string]bool, len(condEd.lhsHelp.vars))
	for _, tv := range condEd.lhsHelp.vars {
		condNumTokens[tv.Var] = true
		require.NotEqual(t, "%obs.scene%", tv.Var)
		require.NotEqual(t, "%global.banner_text%", tv.Var)
	}
	require.True(t, condNumTokens["%global.user_zoom%"])
	require.True(t, condNumTokens["%session.deaths%"])
	require.True(t, condNumTokens["%session.shoutouts.count%"])
	require.False(t, condNumTokens["%global.<key>%"])
	require.False(t, condNumTokens["%session.<key>%"])
	require.False(t, condNumTokens["%action.<key>%"])
	require.False(t, condNumTokens["%user.<key>%"])
	require.False(t, condNumTokens["%global.<list>.count%"])
}

func TestBuildActionTestRunArgsAndLookupUserEditor(t *testing.T) {
	// 1. Default Test Run args when no action overrides exist.
	defArgs := buildActionTestRunArgs(nil)
	require.Equal(t, "twitch", defArgs["platform"])
	require.Equal(t, "tester", defArgs["user"])
	require.Equal(t, "test", defArgs["arg0"])
	require.Equal(t, "test", defArgs["targetUser"])
	require.Equal(t, "test", defArgs["rawInput"])

	// 2. Setting %arg0% derives %targetUser% (with @ stripped) and %rawInput%, unless explicitly overridden.
	derivedArgs := buildActionTestRunArgs(&config.BotActionDef{
		ID: "act-1",
		TestArgs: map[string]string{
			"%arg0%": "@KarenChauDesigns",
			"user":   "MrPoundsign",
		},
	})
	require.Equal(t, "@KarenChauDesigns", derivedArgs["arg0"])
	require.Equal(t, "KarenChauDesigns", derivedArgs["targetUser"])
	require.Equal(t, "@KarenChauDesigns", derivedArgs["rawInput"])
	require.Equal(t, "MrPoundsign", derivedArgs["user"])
	require.Equal(t, "MrPoundsign", derivedArgs["displayName"])

	// 3. Explicit targetUser & displayName overrides are respected.
	explicitArgs := buildActionTestRunArgs(&config.BotActionDef{
		ID: "act-2",
		TestArgs: map[string]string{
			"arg0":        "@Alice",
			"targetUser":  "Bob",
			"user":        "alice",
			"displayName": "AliceDisplay",
		},
	})
	require.Equal(t, "Bob", explicitArgs["targetUser"])
	require.Equal(t, "AliceDisplay", explicitArgs["displayName"])

	// 4. Platform Action -> Lookup User UI, ApplyTo, summary, and boolean %lookupExists% condition options.
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())
	win := fyneApp.NewWindow("Lookup User Test")
	defer win.Close()

	ed := newBotPlatformActionEditor(win, config.BotSubActionDef{
		Kind:      "platform_action",
		Platform:  "twitch",
		Operation: "lookup_user",
		Target:    "%targetUser%",
	}, nil, nil, nil)
	require.Equal(t, "Lookup User (Check If Exists)", ed.opSelect.Selected)
	require.Equal(t, "%targetUser%", ed.targetEntry.Text)

	outSA := config.BotSubActionDef{Kind: "platform_action"}
	ed.ApplyTo(&outSA)
	require.Equal(t, "twitch", outSA.Platform)
	require.Equal(t, "lookup_user", outSA.Operation)
	require.Equal(t, "%targetUser%", outSA.Target)
	require.Empty(t, outSA.SendAs)

	view := NewBotTabView(win, nil, nil)
	require.Equal(t, "Platform (Twitch): Lookup User %targetUser%", view.summarizeSubAction(config.BotAutomationConfig{}, outSA))

	condEd := newBotConditionEditor(win, nil, config.BotSubActionDef{
		Kind:     "if_else",
		LHS:      "%lookupExists%",
		Operator: "eq",
		RHS:      "false",
	}, nil, nil, nil, nil, nil, nil)
	defer condEd.Close()
	require.False(t, condEd.rhsRefreshBtn.Visible())
	require.Equal(t, "Choose true/false or enter a %value%.", condEd.rhsHintLbl.Text)
}

func TestBotActionGroupsFoldingAndSelectors(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Action Groups Test")
	defer win.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "a-ungrp", Name: "Quick Ping", Enabled: true},
		{ID: "a-so", Name: "Send Shoutout", Group: "Shoutouts", Enabled: true},
		{ID: "a-add", Name: "Add Streamer", Group: "Shoutouts", Enabled: false},
		{ID: "a-obs", Name: "Zoom Cam", Group: "OBS", Enabled: true},
	}

	// 1. actionGroupNames sorts & deduplicates case-insensitively.
	require.Equal(t, []string{"OBS", "Shoutouts"}, actionGroupNames(cfg.Bot.Actions))

	// 2. actionDisplayMap puts grouped actions in Group / Name order before ungrouped actions.
	view := NewBotTabView(win, nil, nil)
	labels, labelToID, idToLabel := view.actionDisplayMap(cfg.Bot)
	require.Equal(t, []string{
		"OBS / Zoom Cam",
		"Shoutouts / Add Streamer",
		"Shoutouts / Send Shoutout",
		"Quick Ping",
	}, labels)
	require.Equal(t, "a-so", labelToID["Shoutouts / Send Shoutout"])
	require.Equal(t, "Shoutouts / Send Shoutout", idToLabel["a-so"])
	require.Equal(t, "Shoutouts / Send Shoutout", view.actionName(cfg.Bot, "a-so"))
	require.Equal(t, "Quick Ping", view.actionName(cfg.Bot, "a-ungrp"))

	// 3. refreshActions renders collapsible category rows collapsed by default on the left.
	view.actionsSummaryBox = container.NewHBox()
	view.actionsSidebarBox = container.NewVBox()
	view.actionsBox = container.NewVBox()
	view.refreshActions(cfg.Bot)
	require.Len(t, view.actionsSidebarBox.Objects, 3) // OBS, Shoutouts, Ungrouped (all collapsed)
	require.Equal(t, "OBS", view.actionsSidebarBox.Objects[0].(*actionSidebarRow).title)
	require.Equal(t, "1", view.actionsSidebarBox.Objects[0].(*actionSidebarRow).badge)
	require.False(t, view.actionsSidebarBox.Objects[0].(*actionSidebarRow).expanded)
	require.Equal(t, "Shoutouts", view.actionsSidebarBox.Objects[1].(*actionSidebarRow).title)
	require.Equal(t, "2", view.actionsSidebarBox.Objects[1].(*actionSidebarRow).badge)
	require.Equal(t, "Ungrouped", view.actionsSidebarBox.Objects[2].(*actionSidebarRow).title)

	view.expandedActionGroups["obs"] = true
	view.refreshActions(cfg.Bot)
	require.Len(t, view.actionsSidebarBox.Objects, 4) // OBS + 1 child + Shoutouts + Ungrouped
	require.True(t, view.actionsSidebarBox.Objects[0].(*actionSidebarRow).expanded)
	require.False(t, view.actionsSidebarBox.Objects[1].(*actionSidebarRow).isCategory)

	// 4. Ungrouped-only configs render a single All Actions category row (collapsed by default).
	clear(view.expandedActionGroups)
	flatBot := config.BotAutomationConfig{
		Actions: []config.BotActionDef{
			{ID: "f1", Name: "Beta", Enabled: true},
			{ID: "f2", Name: "Alpha", Enabled: true},
		},
	}
	view.refreshActions(flatBot)
	require.Len(t, view.actionsSidebarBox.Objects, 1)
	require.Equal(t, "All Actions", view.actionsSidebarBox.Objects[0].(*actionSidebarRow).title)
	require.Equal(t, "2", view.actionsSidebarBox.Objects[0].(*actionSidebarRow).badge)
	require.False(t, view.actionsSidebarBox.Objects[0].(*actionSidebarRow).expanded)
}

func TestBotTabView_VariableResetAndDeleteRequireConfirmation(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "vip_streamers", Scope: "global_persistent", Kind: "list", DefaultValue: "[]"},
		{Name: "stream_note", Scope: "session", Kind: "string", DefaultValue: "offline"},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	st := sess.BotEngine().Store()
	require.NoError(t, st.SetGlobalVar("vip_streamers", "list", `["Alice","Bob"]`, false))
	require.NoError(t, st.SetGlobalVar("stream_note", "string", "live now", true))
	require.NoError(t, st.SetGlobalVar("temp_runtime", "string", "runtime_val", false))
	require.NoError(t, st.SetUserVar("twitch", "u-123", "points", "int", "42"))

	win := fyneApp.NewWindow("Var Confirm Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	tabs := view.Build().(*container.AppTabs)
	queuesTab := tabs.Items[3].Content

	findButtons := func(root fyne.CanvasObject, pred func(*widget.Button) bool) []*widget.Button {
		var out []*widget.Button
		var walk func(fyne.CanvasObject)
		walk = func(obj fyne.CanvasObject) {
			if obj == nil {
				return
			}
			if btn, ok := obj.(*widget.Button); ok {
				if pred(btn) {
					out = append(out, btn)
				}
				return
			}
			if c, ok := obj.(*fyne.Container); ok {
				for _, child := range c.Objects {
					walk(child)
				}
				return
			}
			if s, ok := obj.(*container.Scroll); ok {
				walk(s.Content)
				return
			}
			if w, ok := obj.(fyne.Widget); ok {
				for _, child := range test.WidgetRenderer(w).Objects() {
					walk(child)
				}
			}
		}
		walk(root)
		return out
	}

	// 1. Real Fyne Confirm overlay is shown (and does NOT reset on click alone).
	declaredResets := findButtons(view.varsBox, func(b *widget.Button) bool {
		return b.Text == "Reset" && !b.Disabled()
	})
	require.Len(t, declaredResets, 2)
	test.Tap(declaredResets[0]) // Global vip_streamers Reset
	overlays := win.Canvas().Overlays().List()
	require.NotEmpty(t, overlays, "expected confirmation dialog overlay before resetting variable")
	gv, ok := st.GetGlobalVar("vip_streamers", false)
	require.True(t, ok)
	require.Equal(t, `["Alice","Bob"]`, gv.Value)
	for _, ov := range overlays {
		win.Canvas().Overlays().Remove(ov)
	}

	type confirmCall struct {
		title   string
		message string
		label   string
		confirm func()
	}
	var prompts []confirmCall
	view.confirmActionFn = func(title, message, confirmLabel string, onConfirm func()) {
		prompts = append(prompts, confirmCall{title: title, message: message, label: confirmLabel, confirm: onConfirm})
	}
	popLastPrompt := func() confirmCall {
		require.NotEmpty(t, prompts)
		last := prompts[len(prompts)-1]
		prompts = prompts[:len(prompts)-1]
		return last
	}

	// 2. Per-variable Reset (Global): Cancel keeps value, Confirm resets to default.
	declaredResets = findButtons(view.varsBox, func(b *widget.Button) bool {
		return b.Text == "Reset" && !b.Disabled()
	})
	require.Len(t, declaredResets, 2)
	test.Tap(declaredResets[0])
	p := popLastPrompt()
	require.Equal(t, "Reset Global Variable", p.title)
	require.Equal(t, "Reset", p.label)
	require.Contains(t, p.message, "%global.vip_streamers%")
	require.Contains(t, p.message, "Alice, Bob")
	gv, _ = st.GetGlobalVar("vip_streamers", false)
	require.Equal(t, `["Alice","Bob"]`, gv.Value) // not reset before Confirm

	p.confirm()
	gv, _ = st.GetGlobalVar("vip_streamers", false)
	require.Equal(t, "[]", gv.Value)

	// Re-populate global var to verify Reset Session Vars leaves globals untouched.
	require.NoError(t, st.SetGlobalVar("vip_streamers", "list", `["Alice"]`, false))
	view.Refresh()

	// 3. Footer Reset Session Vars: Cancel keeps session var, Confirm resets session only.
	resetSessBtns := findButtons(queuesTab, func(b *widget.Button) bool {
		return b.Text == "Reset Session Vars"
	})
	require.Len(t, resetSessBtns, 1)
	test.Tap(resetSessBtns[0])
	p = popLastPrompt()
	require.Equal(t, "Reset Session Variables", p.title)
	require.Equal(t, "Reset All", p.label)
	sv, ok := st.GetGlobalVar("stream_note", true)
	require.True(t, ok)
	require.Equal(t, "live now", sv.Value)

	p.confirm()
	sv, _ = st.GetGlobalVar("stream_note", true)
	require.Equal(t, "offline", sv.Value)
	gv, _ = st.GetGlobalVar("vip_streamers", false)
	require.Equal(t, `["Alice"]`, gv.Value)

	// 4. Declared variable Delete: Cancel keeps declaration & store value, Confirm deletes both.
	allDeletes := findButtons(view.varsBox, func(b *widget.Button) bool {
		return b.Text == "" && b.Icon == resIconTrashMuted
	})
	require.Len(t, allDeletes, 4) // vip_streamers, stream_note, temp_runtime, twitch/u-123 points
	test.Tap(allDeletes[0])
	p = popLastPrompt()
	require.Equal(t, "Delete Global Variable", p.title)
	require.Equal(t, "Delete", p.label)
	require.Contains(t, p.message, "%global.vip_streamers%")
	require.Len(t, sess.Config().Bot.Variables, 2)

	p.confirm()
	require.Len(t, sess.Config().Bot.Variables, 1)
	_, ok = st.GetGlobalVar("vip_streamers", false)
	require.False(t, ok)

	// 5. Runtime and User variable Delete: Cancel keeps entries, Confirm removes them.
	// Remaining delete buttons: [0]=stream_note (declared), [1]=temp_runtime (runtime), [2]=points (user).
	allDeletes = findButtons(view.varsBox, func(b *widget.Button) bool {
		return b.Text == "" && b.Icon == resIconTrashMuted
	})
	require.Len(t, allDeletes, 3)

	test.Tap(allDeletes[1])
	p = popLastPrompt()
	require.Equal(t, "Delete Runtime Variable", p.title)
	require.Contains(t, p.message, "temp_runtime")
	_, ok = st.GetGlobalVar("temp_runtime", false)
	require.True(t, ok)
	p.confirm()
	_, ok = st.GetGlobalVar("temp_runtime", false)
	require.False(t, ok)

	// Remaining delete buttons: [0]=stream_note (declared), [1]=points (user).
	allDeletes = findButtons(view.varsBox, func(b *widget.Button) bool {
		return b.Text == "" && b.Icon == resIconTrashMuted
	})
	require.Len(t, allDeletes, 2)
	test.Tap(allDeletes[1])
	p = popLastPrompt()
	require.Equal(t, "Delete User Variable", p.title)
	require.Contains(t, p.message, "points")
	require.Contains(t, p.message, "twitch/u-123")
	_, ok = st.GetUserVar("twitch", "u-123", "points")
	require.True(t, ok)
	p.confirm()
	_, ok = st.GetUserVar("twitch", "u-123", "points")
	require.False(t, ok)
}

func TestBotTabLongCommandTriggerDoesNotOverlapName(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Commands = []config.BotCommandDef{
		{
			ID:        "cmd-enhance",
			Name:      "Enhance",
			Trigger:   "!enhance",
			MatchMode: "exact",
			Enabled:   true,
		},
		{
			ID:        "cmd-addstreamer",
			Name:      "Add Streamer",
			Trigger:   "!addstreamer",
			MatchMode: "prefix",
			Enabled:   true,
		},
		{
			ID:        "cmd-long",
			Name:      "Very Long Command",
			Trigger:   "!averylongcustomcommandtriggername",
			MatchMode: "prefix",
			Enabled:   true,
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("TownCrier Command Trigger Layout Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	obj := view.Build()
	tabs := obj.(*container.AppTabs)
	tabs.SelectIndex(0) // Commands & Voice
	win.SetContent(tabs)
	win.Resize(fyne.NewSize(960, 540))
	win.Show()
	fyne.DoAndWait(func() {
		win.Canvas().Refresh(tabs)
	})

	require.Len(t, view.commandsBox.Objects, 3)

	findTriggerAndName := func(rowObj fyne.CanvasObject) (trigSlot *fyne.Container, trigLbl *canvas.Text, nameLbl *widget.Label) {
		var walk func(o fyne.CanvasObject) bool
		walk = func(o fyne.CanvasObject) bool {
			c, ok := o.(*fyne.Container)
			if !ok {
				return false
			}
			if len(c.Objects) >= 2 {
				if slot, okSlot := c.Objects[0].(*fyne.Container); okSlot {
					if lbl, okLbl := c.Objects[1].(*widget.Label); okLbl {
						var findText func(x fyne.CanvasObject) *canvas.Text
						findText = func(x fyne.CanvasObject) *canvas.Text {
							switch v := x.(type) {
							case *canvas.Text:
								return v
							case *fyne.Container:
								for _, ch := range v.Objects {
									if t := findText(ch); t != nil {
										return t
									}
								}
							}
							return nil
						}
						if txt := findText(slot); txt != nil {
							trigSlot = slot
							trigLbl = txt
							nameLbl = lbl
							return true
						}
					}
				}
			}
			return slices.ContainsFunc(c.Objects, walk)
		}
		require.True(t, walk(rowObj), "expected command row top HBox with trigger slot and name label")
		return trigSlot, trigLbl, nameLbl
	}

	var nameX [3]float32
	for i, rowObj := range view.commandsBox.Objects {
		trigSlot, trigLbl, nameLbl := findTriggerAndName(rowObj)
		require.GreaterOrEqual(t, trigSlot.Size().Width, trigLbl.MinSize().Width+10-0.5, "row %d trigger %q should not be truncated", i, trigLbl.Text)
		require.Less(t, trigSlot.Position().X+trigLbl.MinSize().Width, nameLbl.Position().X, "row %d trigger %q overlaps command name %q", i, trigLbl.Text, nameLbl.Text)
		nameX[i] = nameLbl.Position().X
	}
	require.InDelta(t, nameX[0], nameX[1], 0.5, "normal-length command names should stay aligned")
}

func TestBotTabVoiceCommandWakeBadgeCompact(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceDetection.WakeWord = "octothorpe, hey octo, dr thorpe, mr octo, dr octo"
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{
			ID:             "vc-camera",
			Name:           "Camera",
			Phrase:         "activate Camera",
			MatchMode:      "phonetic",
			Enabled:        true,
			IgnoreWakeWord: false,
		},
		{
			ID:             "vc-mute",
			Name:           "Emergency Mute",
			Phrase:         "panic mute",
			MatchMode:      "exact",
			Enabled:        true,
			IgnoreWakeWord: true,
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("TownCrier Voice Command Wake Badge Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	_ = view.Build()
	require.Len(t, view.voiceCmdsBox.Objects, 2)

	collectRowTexts := func(rowObj fyne.CanvasObject) []string {
		var texts []string
		var walk func(o fyne.CanvasObject)
		walk = func(o fyne.CanvasObject) {
			if o == nil {
				return
			}
			switch x := o.(type) {
			case *canvas.Text:
				texts = append(texts, x.Text)
			case *fyne.Container:
				for _, ch := range x.Objects {
					walk(ch)
				}
			}
		}
		walk(rowObj)
		return texts
	}

	row0 := strings.Join(collectRowTexts(view.voiceCmdsBox.Objects[0]), " | ")
	require.Contains(t, row0, "Requires Wake Phrase")
	require.NotContains(t, row0, "octothorpe")
	require.NotContains(t, row0, "hey octo")

	row1 := strings.Join(collectRowTexts(view.voiceCmdsBox.Objects[1]), " | ")
	require.Contains(t, row1, "Always Listens")
	require.NotContains(t, row1, "Requires Wake Phrase")
}

func findStackedSectionCards(root fyne.CanvasObject, upperTitle string) (upper *SectionCard, lowerWrap fyne.CanvasObject) {
	var walk func(obj fyne.CanvasObject) bool
	walk = func(obj fyne.CanvasObject) bool {
		if obj == nil {
			return false
		}
		switch x := obj.(type) {
		case *fyne.Container:
			if len(x.Objects) >= 2 {
				if card, ok := x.Objects[0].(*SectionCard); ok && card.Title == upperTitle {
					upper = card
					lowerWrap = x.Objects[1]
					return true
				}
			}
			if slices.ContainsFunc(x.Objects, walk) {
				return true
			}
		case *container.Scroll:
			return walk(x.Content)
		case *SectionCard:
			return walk(x.Content)
		case *container.ThemeOverride:
			return walk(x.Content)
		}
		return false
	}
	walk(root)
	return upper, lowerWrap
}

func TestBotTabViewStackedCardLayoutRefreshesWithoutWindowResize(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Announce", Enabled: true},
	}
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{ID: "tr-1", Name: "Enhance", Enabled: true, Source: "platform_event", Platform: "twitch", EventKind: "channel_point", RewardFilter: "Enhance!", ActionID: "act-1"},
		{ID: "tr-2", Name: "Dishance!", Enabled: true, Source: "platform_event", Platform: "twitch", EventKind: "channel_point", RewardFilter: "Dishance!", ActionID: "act-1"},
	}
	cfg.Bot.Timers = []config.BotTimerDef{
		{ID: "tm-1", Name: "Discord", Enabled: true, IntervalSeconds: 600, MinChatLines: 10, LiveOnly: true, ActionID: "act-1"},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-1", Name: "Hello", Enabled: true, Trigger: "!hello", MatchMode: "prefix", ActionID: "act-1"},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-1", Name: "Wave", Enabled: true, Phrase: "wave", MatchMode: "contains", ActionID: "act-1"},
	}
	cfg.Bot.Queues = []config.BotQueueDef{
		{ID: "default", Name: "Default", Blocking: true},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Bot Tab Stacked Card Layout Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	obj := view.Build()
	tabs, ok := obj.(*container.AppTabs)
	require.True(t, ok)

	win.SetContent(tabs)
	win.Resize(fyne.NewSize(1100, 900))
	win.Show()

	// 1. Triggers & Timers: adding/deleting triggers must grow/shrink Event Triggers card and shift Interval Timers without overlap.
	fyne.DoAndWait(func() {
		tabs.SelectIndex(2)
		win.Canvas().Refresh(tabs)
	})

	trigsCard, timersWrap := findStackedSectionCards(tabs.Items[2].Content, "Event Triggers")
	require.NotNil(t, trigsCard)
	require.NotNil(t, timersWrap)

	initialTrigH := trigsCard.Size().Height
	initialTimerY := timersWrap.Position().Y
	require.GreaterOrEqual(t, initialTimerY, trigsCard.Position().Y+initialTrigH)

	fyne.DoAndWait(func() {
		require.NoError(t, view.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.Triggers = append(b.Triggers, config.BotTriggerDef{
				ID:        "tr-3",
				Name:      "Third Trigger",
				Enabled:   true,
				Source:    "platform_event",
				Platform:  "twitch",
				EventKind: "follow",
				ActionID:  "act-1",
			})
		}))
	})

	expandedTrigH := trigsCard.Size().Height
	expandedTimerY := timersWrap.Position().Y
	require.Greater(t, expandedTrigH, initialTrigH, "Event Triggers card height should grow after adding a trigger without resizing the window")
	require.GreaterOrEqual(t, expandedTrigH, trigsCard.MinSize().Height)
	require.GreaterOrEqual(t, expandedTimerY, trigsCard.Position().Y+expandedTrigH, "Interval Timers card must shift below expanded Event Triggers card with zero overlap")
	require.Greater(t, expandedTimerY, initialTimerY)

	// Delete 2 triggers and verify the card shrinks and Interval Timers shifts back up cleanly.
	fyne.DoAndWait(func() {
		require.NoError(t, view.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.Triggers = b.Triggers[:1]
		}))
	})

	shrunkTrigH := trigsCard.Size().Height
	shrunkTimerY := timersWrap.Position().Y
	require.Less(t, shrunkTrigH, initialTrigH, "Event Triggers card height should shrink after deleting triggers")
	require.Less(t, shrunkTimerY, initialTimerY, "Interval Timers card should shift back up after deleting triggers")
	require.GreaterOrEqual(t, shrunkTimerY, trigsCard.Position().Y+shrunkTrigH)

	// 2. Commands & Voice: adding a chat command must grow Chat Commands card and shift Whisper Voice Commands down.
	fyne.DoAndWait(func() {
		tabs.SelectIndex(0)
		win.Canvas().Refresh(tabs)
	})

	cmdsCard, voiceWrap := findStackedSectionCards(tabs.Items[0].Content, "Chat Commands")
	require.NotNil(t, cmdsCard)
	require.NotNil(t, voiceWrap)

	initialCmdH := cmdsCard.Size().Height
	initialVoiceY := voiceWrap.Position().Y
	require.GreaterOrEqual(t, initialVoiceY, cmdsCard.Position().Y+initialCmdH)

	fyne.DoAndWait(func() {
		require.NoError(t, view.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.Commands = append(b.Commands, config.BotCommandDef{
				ID:        "cmd-2",
				Name:      "Discord",
				Enabled:   true,
				Trigger:   "!discord",
				MatchMode: "exact",
				ActionID:  "act-1",
			})
		}))
	})

	expandedCmdH := cmdsCard.Size().Height
	expandedVoiceY := voiceWrap.Position().Y
	require.Greater(t, expandedCmdH, initialCmdH)
	require.GreaterOrEqual(t, expandedCmdH, cmdsCard.MinSize().Height)
	require.GreaterOrEqual(t, expandedVoiceY, cmdsCard.Position().Y+expandedCmdH)
	require.Greater(t, expandedVoiceY, initialVoiceY)

	// 3. Queues & Variables: adding an execution queue must grow Execution Queues card and shift Declared Variables down.
	fyne.DoAndWait(func() {
		tabs.SelectIndex(3)
		win.Canvas().Refresh(tabs)
	})

	queuesCard, varsWrap := findStackedSectionCards(tabs.Items[3].Content, "Execution Queues")
	require.NotNil(t, queuesCard)
	require.NotNil(t, varsWrap)

	initialQueuesH := queuesCard.Size().Height
	initialVarsY := varsWrap.Position().Y
	require.GreaterOrEqual(t, initialVarsY, queuesCard.Position().Y+initialQueuesH)

	fyne.DoAndWait(func() {
		require.NoError(t, view.updateBotConfig(func(b *config.BotAutomationConfig) {
			b.Queues = append(b.Queues, config.BotQueueDef{
				ID:       "q-extra",
				Name:     "Extra Queue",
				Blocking: false,
			})
		}))
	})

	expandedQueuesH := queuesCard.Size().Height
	expandedVarsY := varsWrap.Position().Y
	require.Greater(t, expandedQueuesH, initialQueuesH)
	require.GreaterOrEqual(t, expandedQueuesH, queuesCard.MinSize().Height)
	require.GreaterOrEqual(t, expandedVarsY, queuesCard.Position().Y+expandedQueuesH)
	require.Greater(t, expandedVarsY, initialVarsY)
}

func findWidgetsInTree(root fyne.CanvasObject, visit func(fyne.CanvasObject)) {
	var walk func(fyne.CanvasObject)
	walk = func(obj fyne.CanvasObject) {
		if obj == nil {
			return
		}
		visit(obj)
		switch x := obj.(type) {
		case *fyne.Container:
			for _, ch := range x.Objects {
				walk(ch)
			}
		case *container.Scroll:
			walk(x.Content)
		case *container.ThemeOverride:
			walk(x.Content)
		case fyne.Widget:
			for _, ch := range test.WidgetRenderer(x).Objects() {
				walk(ch)
			}
		}
	}
	walk(root)
}

func TestBotTabView_ExpandableVariableEditingAndRenameRefactor(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "vip_list", Scope: "global", Kind: "list", DefaultValue: `["Alice"]`},
		{Name: "stream_note", Scope: "session", Kind: "string", DefaultValue: "offline"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-1",
			Name:    "Greet VIP",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID: "sa-1", Kind: "set_var", Enabled: true,
					Scope: "global_persistent", Key: "vip_list", VarKind: "list",
					ValueMode: "list_add_unique", Value: "%user%",
				},
				{
					ID: "sa-2", Kind: "if_else", Enabled: true,
					LHS: "%global.vip_list%", Operator: "list_contains", RHS: "%user%",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "sa-2a", Kind: "send_chat", Enabled: true, Text: "VIPs (%global.vip_list.count%): %global.vip_list.join%"},
					},
				},
			},
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	st := sess.BotEngine().Store()
	require.NoError(t, st.SetGlobalVar("vip_list", "list", `["Alice","Bob"]`, false))

	win := fyneApp.NewWindow("Var Edit Test")
	defer win.Close()

	var statusMu sync.Mutex
	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) {
		statusMu.Lock()
		lastStatus = msg
		statusMu.Unlock()
	})
	tabs := view.Build().(*container.AppTabs)
	tabs.SelectIndex(3)
	win.SetContent(tabs)
	win.Resize(fyne.NewSize(960, 700))

	// 1. Expand vip_list card and verify list items render individually, add/remove items, rename + move to session.
	var editBtns []*widget.Button
	findWidgetsInTree(view.varsBox, func(o fyne.CanvasObject) {
		if b, ok := o.(*widget.Button); ok && b.Text == "Edit" {
			editBtns = append(editBtns, b)
		}
	})
	require.Len(t, editBtns, 2)
	test.Tap(editBtns[0])

	var labels []string
	var entries []*widget.Entry
	var selects []*widget.Select
	var btns []*widget.Button
	findWidgetsInTree(view.varsBox, func(o fyne.CanvasObject) {
		switch x := o.(type) {
		case *widget.Label:
			labels = append(labels, x.Text)
		case *ScrollPassEntry:
			entries = append(entries, &x.Entry)
		case *widget.Entry:
			entries = append(entries, x)
		case *widget.Select:
			selects = append(selects, x)
		case *widget.Button:
			btns = append(btns, x)
		}
	})
	require.Contains(t, labels, "Alice")
	require.Contains(t, labels, "Bob")

	var addItemEntry *widget.Entry
	for _, e := range entries {
		if e.PlaceHolder == "Add list item…" {
			addItemEntry = e
			break
		}
	}
	require.NotNil(t, addItemEntry)
	addItemEntry.SetText("Charlie")
	for _, b := range btns {
		if b.Text == "Add" {
			test.Tap(b)
			break
		}
	}

	// Re-scan buttons after Add rebuilt the list, then remove first item ("✕").
	btns = nil
	findWidgetsInTree(view.varsBox, func(o fyne.CanvasObject) {
		if b, ok := o.(*widget.Button); ok {
			btns = append(btns, b)
		}
	})
	for _, b := range btns {
		if b.Text == "×" {
			test.Tap(b)
			break
		}
	}

	// Duplicate-name check: try renaming vip_list -> stream_note in Session scope and verify it's rejected.
	var nameEntry *widget.Entry
	for _, e := range entries {
		if e.PlaceHolder == "variable name" {
			nameEntry = e
			break
		}
	}
	require.NotNil(t, nameEntry)
	require.GreaterOrEqual(t, len(selects), 2)
	scopeSel := selects[0]

	nameEntry.SetText("stream_note")
	scopeSel.SetSelected(botOptionLabel(botGlobalVarScopeOptions, "session"))
	for _, b := range btns {
		if b.Text == "Save Changes" {
			test.Tap(b)
			break
		}
	}
	_, stillExists := st.GetGlobalVar("vip_list", false)
	require.True(t, stillExists)

	// Now rename to "shoutouts" in Session scope and Save Changes.
	nameEntry.SetText("shoutouts")
	for _, b := range btns {
		if b.Text == "Save Changes" {
			test.Tap(b)
			break
		}
	}

	_, oldStillThere := st.GetGlobalVar("vip_list", false)
	require.False(t, oldStillThere)
	newVar, newOk := st.GetGlobalVar("shoutouts", true)
	require.True(t, newOk)
	require.Equal(t, "list", newVar.Kind)
	require.Equal(t, `["Bob","Charlie"]`, newVar.Value)

	gotBot := sess.Config().Bot
	require.Equal(t, "session", gotBot.Actions[0].SubActions[0].Scope)
	require.Equal(t, "shoutouts", gotBot.Actions[0].SubActions[0].Key)
	require.Equal(t, "%session.shoutouts%", gotBot.Actions[0].SubActions[1].LHS)
	require.Equal(t, "VIPs (%session.shoutouts.count%): %session.shoutouts.join%", gotBot.Actions[0].SubActions[1].ThenSubActions[0].Text)

	statusMu.Lock()
	require.Contains(t, lastStatus, "updated 4 reference(s) across 1 action(s)")
	statusMu.Unlock()

	// 2. Expand stream_note (string) and verify multi-line word-wrapped entry edits & saves.
	editBtns = nil
	findWidgetsInTree(view.varsBox, func(o fyne.CanvasObject) {
		if b, ok := o.(*widget.Button); ok && b.Text == "Edit" {
			editBtns = append(editBtns, b)
		}
	})
	require.Len(t, editBtns, 2)
	test.Tap(editBtns[1])

	var multiEntries []*widget.Entry
	var saveBtns []*widget.Button
	findWidgetsInTree(view.varsBox, func(o fyne.CanvasObject) {
		if e, ok := o.(*widget.Entry); ok && e.MultiLine {
			multiEntries = append(multiEntries, e)
		}
		if b, ok := o.(*widget.Button); ok && b.Text == "Save Changes" {
			saveBtns = append(saveBtns, b)
		}
	})
	if len(multiEntries) == 0 {
		test.Tap(editBtns[1])
		test.Tap(editBtns[0])
		findWidgetsInTree(view.varsBox, func(o fyne.CanvasObject) {
			if e, ok := o.(*widget.Entry); ok && e.MultiLine {
				multiEntries = append(multiEntries, e)
			}
			if b, ok := o.(*widget.Button); ok && b.Text == "Save Changes" {
				saveBtns = append(saveBtns, b)
			}
		})
	}
	require.NotEmpty(t, multiEntries)
	require.Equal(t, fyne.TextWrapWord, multiEntries[0].Wrapping)
	multiEntries[0].SetText("Welcome to the cozy stream!\nHave fun.")
	require.NotEmpty(t, saveBtns)
	test.Tap(saveBtns[len(saveBtns)-1])

	noteVar, ok := st.GetGlobalVar("stream_note", true)
	require.True(t, ok)
	require.Equal(t, "Welcome to the cozy stream!\nHave fun.", noteVar.Value)

	// 3. Per-action variable edit dialog saves edited name, type, and value.
	existingActionVars := []config.BotVariableDef{
		{Name: "tmp", Scope: "action", Kind: "string", DefaultValue: "hello"},
	}
	var updatedActionVar config.BotVariableDef
	openEditActionVarDialog(win, existingActionVars, 0, func(uv config.BotVariableDef) {
		updatedActionVar = uv
	})
	overlays := win.Canvas().Overlays().List()
	require.NotEmpty(t, overlays)
	var dlgEntries []*widget.Entry
	var dlgSave *widget.Button
	findWidgetsInTree(overlays[len(overlays)-1], func(o fyne.CanvasObject) {
		if e, ok := o.(*widget.Entry); ok {
			dlgEntries = append(dlgEntries, e)
		}
		if b, ok := o.(*widget.Button); ok && b.Text == "Save" {
			dlgSave = b
		}
	})
	require.GreaterOrEqual(t, len(dlgEntries), 2)
	require.NotNil(t, dlgSave)
	dlgEntries[0].SetText("greeting_msg")
	dlgEntries[1].SetText("Hi there!")
	test.Tap(dlgSave)
	require.Equal(t, "greeting_msg", updatedActionVar.Name)
	require.Equal(t, "Hi there!", updatedActionVar.DefaultValue)
}

func TestBotTabView_TestRunResultsDialog(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "shoutouts", Scope: "session", Kind: "list", DefaultValue: "[]"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-traced",
			Name:    "Test Trace Action",
			Enabled: true,
			TestArgs: map[string]string{
				"arg0": "@KarenChauDesigns",
			},
			SubActions: []config.BotSubActionDef{
				{
					ID: "sa-1", Kind: "set_var", Enabled: true,
					Scope: "session", Key: "shoutouts", VarKind: "list",
					ValueMode: "list_add_unique", Value: "%targetUser%",
				},
				{
					ID: "sa-2", Kind: "if_else", Enabled: true,
					LHS: "%session.shoutouts%", Operator: "list_contains", RHS: "KarenChauDesigns",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "sa-2a", Kind: "speak_tts", Enabled: true, Text: "Hello %targetUser%"},
					},
				},
			},
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Test Results Dialog")
	defer win.Close()

	var statusMu sync.Mutex
	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) {
		statusMu.Lock()
		lastStatus = msg
		statusMu.Unlock()
	})
	_ = view.Build()
	view.selectedActionID = "act-traced"
	view.runSelectedActionTest()
	view.waitTestRun()

	statusMu.Lock()
	require.Contains(t, lastStatus, "Executed Test Run")
	statusMu.Unlock()

	require.Eventually(t, func() bool {
		overlays := win.Canvas().Overlays().List()
		if len(overlays) == 0 {
			return false
		}
		var texts []string
		uiRenderMu.Lock()
		for _, ov := range overlays {
			findWidgetsInTree(ov, func(o fyne.CanvasObject) {
				switch x := o.(type) {
				case *widget.Label:
					texts = append(texts, x.Text)
				case *canvas.Text:
					texts = append(texts, x.Text)
				}
			})
		}
		uiRenderMu.Unlock()
		joined := strings.Join(texts, " | ")
		upper := strings.ToUpper(joined)
		return strings.Contains(joined, "Completed") &&
			strings.Contains(upper, "EXECUTION STEPS") &&
			strings.Contains(upper, "VARIABLE CHANGES") &&
			strings.Contains(joined, "KarenChauDesigns")
	}, 2*time.Second, 20*time.Millisecond)
}

func TestBotTimerPacingAndResetSettings(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.TimerMinGapSeconds = 45
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Promo", Enabled: true},
	}
	cfg.Bot.Timers = []config.BotTimerDef{
		{
			ID:                  "tm-1",
			Name:                "Discord",
			Enabled:             true,
			IntervalSeconds:     300,
			InitialDelaySeconds: 90,
			LiveOnly:            true,
			MinChatLines:        5,
			ResetOnManualRun:    true,
			IgnoreMinGap:        true,
			ActionID:            "act-1",
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Bot Timer Pacing Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	obj := view.Build()
	tabs, ok := obj.(*container.AppTabs)
	require.True(t, ok)

	fyne.DoAndWait(func() {
		tabs.SelectIndex(2)
	})

	require.NotNil(t, view.timerMinGapEntry)
	require.Equal(t, "45", view.timerMinGapEntry.Text)

	var texts []string
	findWidgetsInTree(view.timersBox, func(o fyne.CanvasObject) {
		if lbl, ok := o.(*widget.Label); ok {
			texts = append(texts, lbl.Text)
		}
	})
	joined := strings.Join(texts, " | ")
	require.Contains(t, joined, "Start after 90s")
	require.Contains(t, joined, "Resets on manual run")
	require.Contains(t, joined, "Ignores min gap")

	fyne.DoAndWait(func() {
		view.timerMinGapEntry.SetText("100")
	})
	require.Equal(t, 100, sess.Config().Bot.TimerMinGapSeconds)

	fyne.DoAndWait(func() {
		view.timerMinGapEntry.SetText("")
	})
	require.Equal(t, 0, sess.Config().Bot.TimerMinGapSeconds)
}

func TestBotSendChatEditorMultiSelectAndPlatformOptions(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Send Chat Editor Test")
	defer win.Close()

	var ed *botSendChatEditor
	fyne.DoAndWait(func() {
		ed = newBotSendChatEditor(win, config.BotSubActionDef{
			ID:   "sa-1",
			Kind: "send_chat",
			Text: "Draw on my stream!",
		}, nil, nil)
		win.SetContent(ed.CanvasObject())
		win.Show()
	})

	// Initial empty platform: Triggering Platform (Auto) checked, Twitch Send As visible.
	require.True(t, ed.autoChk.Checked)
	require.False(t, ed.twitchChk.Checked)
	require.False(t, ed.youtubeChk.Checked)
	require.False(t, ed.kickChk.Checked)
	require.True(t, ed.twitchApplicable())
	require.Len(t, ed.optionsBox.Objects, 1)

	// Selecting YouTube alone unchecks Auto and hides Twitch Send As options.
	fyne.DoAndWait(func() {
		ed.youtubeChk.SetChecked(true)
	})
	require.False(t, ed.autoChk.Checked)
	require.False(t, ed.twitchApplicable())
	require.Len(t, ed.optionsBox.Objects, 1) // YouTube & Kick note only

	// Adding Twitch alongside YouTube brings back Twitch Send As options.
	fyne.DoAndWait(func() {
		ed.twitchChk.SetChecked(true)
		ed.sendAsSel.SetSelected("Broadcaster Account")
		ed.textEntry.SetText("Promo!")
	})
	require.True(t, ed.twitchApplicable())
	require.Len(t, ed.optionsBox.Objects, 2) // Twitch Form + YouTube & Kick note

	var out config.BotSubActionDef
	ed.ApplyTo(&out)
	require.Equal(t, []string{"twitch", "youtube"}, out.Platforms)
	require.Empty(t, out.Platform)
	require.Equal(t, "Promo!", out.Text)
	require.False(t, out.AsAnnouncement)
	require.Empty(t, out.AnnouncementColor)
	require.Equal(t, "broadcaster", out.SendAs)

	// Single explicit non-Twitch platform mirrors Platform and clears Twitch-only options.
	fyne.DoAndWait(func() {
		ed.twitchChk.SetChecked(false)
		ed.youtubeChk.SetChecked(false)
		ed.kickChk.SetChecked(true)
	})
	ed.ApplyTo(&out)
	require.Equal(t, []string{"kick"}, out.Platforms)
	require.Equal(t, "kick", out.Platform)
	require.False(t, out.AsAnnouncement)
	require.Empty(t, out.AnnouncementColor)
	require.Empty(t, out.SendAs)

	// Unchecking last explicit platform restores Triggering Platform (Auto).
	fyne.DoAndWait(func() {
		ed.kickChk.SetChecked(false)
	})
	require.True(t, ed.autoChk.Checked)
	ed.ApplyTo(&out)
	require.Nil(t, out.Platforms)
	require.Empty(t, out.Platform)
}

func TestBotPlatformActionEditorAnnouncement(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Platform Action Announcement Test")
	defer win.Close()

	var ed *botPlatformActionEditor
	fyne.DoAndWait(func() {
		ed = newBotPlatformActionEditor(win, config.BotSubActionDef{
			ID:                "sa-pa",
			Kind:              "platform_action",
			Platform:          "twitch",
			Operation:         "announcement",
			Text:              "Old banner",
			AnnouncementColor: "blue",
			SendAs:            "bot",
		}, nil, nil, nil)
		win.SetContent(ed.CanvasObject())
		win.Show()
	})

	require.Equal(t, "Old banner", ed.announceEntry.Text)
	require.Equal(t, "Blue", ed.colorSelect.Selected)
	require.Equal(t, "Bot Account", ed.sendAsSelect.Selected)

	fyne.DoAndWait(func() {
		ed.announceEntry.SetText("New announcement banner!")
		ed.colorSelect.SetSelected("Purple")
		ed.sendAsSelect.SetSelected("Broadcaster Account")
	})

	var out config.BotSubActionDef
	ed.ApplyTo(&out)
	require.Equal(t, "twitch", out.Platform)
	require.Equal(t, "announcement", out.Operation)
	require.Equal(t, "New announcement banner!", out.Text)
	require.Equal(t, "purple", out.AnnouncementColor)
	require.Equal(t, "broadcaster", out.SendAs)
}

func TestBotPlatformActionEditorMultiPlatformAndScopeWarning(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Multi-Platform Action Editor Test")
	defer win.Close()

	var collectTexts func(obj fyne.CanvasObject, selects *[]*widget.Select, labels *[]string)
	collectTexts = func(obj fyne.CanvasObject, selects *[]*widget.Select, labels *[]string) {
		switch o := obj.(type) {
		case *widget.Select:
			*selects = append(*selects, o)
		case *widget.Label:
			if o.Visible() && strings.TrimSpace(o.Text) != "" {
				*labels = append(*labels, o.Text)
			}
		case *widget.RichText:
			if o.Visible() {
				if s := strings.TrimSpace(o.String()); s != "" {
					*labels = append(*labels, s)
				}
			}
		case *fyne.Container:
			if !o.Visible() {
				return
			}
			for _, child := range o.Objects {
				collectTexts(child, selects, labels)
			}
		case fyne.Widget:
			if !o.Visible() {
				return
			}
			if r := test.WidgetRenderer(o); r != nil {
				for _, child := range r.Objects() {
					collectTexts(child, selects, labels)
				}
			}
		}
	}

	missingFn := func(platform, operation string) []string {
		if platform == "twitch" && operation == "raid" {
			return []string{"channel:manage:raids"}
		}
		return nil
	}

	// 1. Twitch Raid shows inline missing-scope banner when scope is missing.
	var ed *botPlatformActionEditor
	var selects []*widget.Select
	var labels []string
	fyne.DoAndWait(func() {
		ed = newBotPlatformActionEditor(win, config.BotSubActionDef{
			ID:        "sa-raid",
			Kind:      "platform_action",
			Platform:  "twitch",
			Operation: "raid",
			Mode:      "start",
			Target:    "partnerstream",
		}, nil, nil, missingFn)
		win.SetContent(ed.CanvasObject())
		win.Show()
		collectTexts(ed.CanvasObject(), &selects, &labels)
	})

	require.NotEmpty(t, selects)
	require.Contains(t, selects[0].Options, "Twitch")
	require.Contains(t, selects[0].Options, "YouTube")
	require.Contains(t, selects[0].Options, "Kick")
	require.True(t, slices.ContainsFunc(labels, func(s string) bool {
		return strings.Contains(s, "channel:manage:raids")
	}), "expected visible missing-scope warning mentioning channel:manage:raids, got labels=%v", labels)

	var raidOut config.BotSubActionDef
	ed.ApplyTo(&raidOut)
	require.Equal(t, "twitch", raidOut.Platform)
	require.Equal(t, "raid", raidOut.Operation)
	require.Equal(t, "start", raidOut.Mode)
	require.Equal(t, "partnerstream", raidOut.Target)

	// 2. Switching to YouTube updates operation options and hides Twitch scope warning.
	fyne.DoAndWait(func() {
		selects[0].SetSelected("YouTube")
		selects = nil
		labels = nil
		collectTexts(ed.CanvasObject(), &selects, &labels)
	})
	require.Contains(t, ed.opSelect.Options, "Update Broadcast Title / Description")
	require.Contains(t, ed.opSelect.Options, "Insert Ad Break Cuepoint")
	opTxt, _ := ed.opTrigger.displayText()
	require.Equal(t, "Update Broadcast Title / Description", opTxt)
	require.False(t, slices.ContainsFunc(labels, func(s string) bool {
		return strings.Contains(s, "channel:manage:raids")
	}))

	// 3. YouTube update_broadcast and Kick toggle_reward round-trip cleanly.
	var ytEd *botPlatformActionEditor
	fyne.DoAndWait(func() {
		ytEd = newBotPlatformActionEditor(win, config.BotSubActionDef{
			ID:        "sa-yt",
			Kind:      "platform_action",
			Platform:  "youtube",
			Operation: "update_broadcast",
			Text:      "Afternoon Coding",
			Reason:    "Building bot tools",
		}, nil, nil, missingFn)
	})
	var ytOut config.BotSubActionDef
	ytEd.ApplyTo(&ytOut)
	require.Equal(t, "youtube", ytOut.Platform)
	require.Equal(t, "update_broadcast", ytOut.Operation)
	require.Equal(t, "Afternoon Coding", ytOut.Text)
	require.Equal(t, "Building bot tools", ytOut.Reason)

	var kickEd *botPlatformActionEditor
	fyne.DoAndWait(func() {
		kickEd = newBotPlatformActionEditor(win, config.BotSubActionDef{
			ID:        "sa-kick",
			Kind:      "platform_action",
			Platform:  "kick",
			Operation: "toggle_reward",
			RewardID:  "Hydrate",
			Mode:      "enable",
		}, nil, nil, missingFn)
	})
	var kickOut config.BotSubActionDef
	kickEd.ApplyTo(&kickOut)
	require.Equal(t, "kick", kickOut.Platform)
	require.Equal(t, "toggle_reward", kickOut.Operation)
	require.Equal(t, "Hydrate", kickOut.RewardID)
	require.Equal(t, "enable", kickOut.Mode)

	var kickAdEd *botPlatformActionEditor
	fyne.DoAndWait(func() {
		kickAdEd = newBotPlatformActionEditor(win, config.BotSubActionDef{
			ID:              "sa-kick-ad",
			Kind:            "platform_action",
			Platform:        "kick",
			Operation:       "ad_break",
			DurationSeconds: 90,
		}, nil, nil, missingFn)
	})
	var kickAdOut config.BotSubActionDef
	kickAdEd.ApplyTo(&kickAdOut)
	require.Equal(t, "kick", kickAdOut.Platform)
	require.Equal(t, "ad_break", kickAdOut.Operation)
	require.Equal(t, 90, kickAdOut.DurationSeconds)
}

func TestBotDeckVisualAndPluginParamsEditors(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := fyneApp.NewWindow("Deck Visual & Plugin Params Test")
	defer win.Close()

	require.True(t, isBooleanConditionToken("%obs.muted(Mic/Aux)%"))
	require.True(t, isBooleanConditionToken("%OBS.MUTED(Audio)%"))
	require.True(t, isBooleanConditionToken("%obs.streaming%"))
	require.True(t, isBooleanConditionToken("%obs.recording%"))

	// 1. botActionDefaultDeckEditor leaves DeckVisual nil at default and saves overrides when customized.
	var defEd *botActionDefaultDeckEditor
	fyne.DoAndWait(func() {
		defEd = newBotActionDefaultDeckEditor(win, nil, nil, nil)
	})
	require.False(t, defEd.HasCustom())
	act := config.BotActionDef{ID: "act-mic", Name: "Unified Mic"}
	defEd.ApplyTo(&act)
	require.Nil(t, act.DeckVisual)

	fyne.DoAndWait(func() {
		defEd.titleEntry.SetText("MIC")
		defEd.subtitleEntry.SetText("LIVE")
		defEd.iconSelect.SetSelected(botOptionLabel(botDeckIconOptions, "mic"))
		defEd.colorEntry.SetText("#22C55E")
		defEd.bgEntry.SetText("#111827")
	})
	defEd.ApplyTo(&act)
	require.NotNil(t, act.DeckVisual)
	require.Equal(t, "MIC", act.DeckVisual.Title)
	require.Equal(t, "LIVE", act.DeckVisual.Subtitle)
	require.Equal(t, "mic", act.DeckVisual.Icon)
	require.Equal(t, "#22C55E", act.DeckVisual.Color)
	require.Equal(t, "#111827", act.DeckVisual.BackgroundColor)

	// 2. botDeckVisualEditor persists custom visual fields and reset mode.
	var dvEd *botDeckVisualEditor
	fyne.DoAndWait(func() {
		dvEd = newBotDeckVisualEditor(
			win,
			config.BotSubActionDef{Kind: "deck_visual"},
			[]string{"Unified Mic"},
			map[string]string{"Unified Mic": "act-mic"},
			map[string]string{"act-mic": "Unified Mic"},
			nil,
			nil,
		)
		dvEd.targetSelect.SetSelected("Unified Mic")
		dvEd.titleEntry.SetText("MIC")
		dvEd.subtitleEntry.SetText("MUTED")
		dvEd.colorEntry.SetText("#EF4444")
		dvEd.iconSelect.SetSelected(botOptionLabel(dvEd.iconOpts, "mic_off"))
		dvEd.stateSelect.SetSelected(deckVisualStateActiveLabel)
	})
	var dvOut config.BotSubActionDef
	dvOut.Kind = "deck_visual"
	dvEd.ApplyTo(&dvOut)
	require.Equal(t, "act-mic", dvOut.TargetActionID)
	require.NotNil(t, dvOut.DeckVisual)
	require.Equal(t, "#EF4444", dvOut.DeckVisual.Color)
	require.Equal(t, "mic_off", dvOut.DeckVisual.Icon)
	require.Equal(t, 1, dvOut.DeckVisual.State)

	fyne.DoAndWait(func() {
		dvEd.resetChk.SetChecked(true)
	})
	dvEd.ApplyTo(&dvOut)
	require.True(t, dvOut.DeckVisual.Reset)

	// 3. botPluginParamsEditor renders ParamsSchema, supports fallback when nil, and preserves __tc_*.
	schema := &pluginv1.ActionDescriptor{
		Id:   "set_mic_mute",
		Name: "Set Mic Mute",
		ParamsSchema: []*pluginv1.SettingField{
			{
				Key:          "mode",
				Label:        "Mode",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT,
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_StringVal{StringVal: "toggle"}},
				Options: []*pluginv1.SelectOption{
					{Label: "Toggle", Value: "toggle"},
					{Label: "Unmute", Value: "unmute"},
				},
			},
			{
				Key:   "persist",
				Label: "Persist",
				Type:  pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL,
			},
			{
				Key:   "note",
				Label: "Note",
				Type:  pluginv1.SettingFieldType_SETTING_FIELD_TYPE_TEXT,
			},
			{
				Key:   "ignored_info",
				Label: "Info",
				Type:  pluginv1.SettingFieldType_SETTING_FIELD_TYPE_INFO,
			},
		},
	}

	var pEd *botPluginParamsEditor
	fyne.DoAndWait(func() {
		pEd = newBotPluginParamsEditor(win, map[string]string{
			"__tc_csharp_inline": "1",
			"mode":               "unmute",
			"note":               "%user%",
		}, nil, nil)
		pEd.SetAction(schema)
	})
	params := pEd.Params()
	require.Equal(t, "1", params["__tc_csharp_inline"])
	require.Equal(t, "unmute", params["mode"])
	require.Equal(t, "false", params["persist"])
	require.Equal(t, "%user%", params["note"])
	require.NotContains(t, params, "ignored_info")

	// Switching to nil (offline plugin) retains fallback key=value lines and __tc_* keys.
	fyne.DoAndWait(func() {
		pEd.SetAction(nil)
	})
	require.NotNil(t, pEd.fallbackEntry)
	offParams := pEd.Params()
	require.Equal(t, "1", offParams["__tc_csharp_inline"])
	require.Equal(t, "unmute", offParams["mode"])

	// 4. summarizeSubAction formats deck_visual and plugin_action params concisely.
	view := NewBotTabView(win, nil, nil)
	bCfg := config.BotAutomationConfig{Actions: []config.BotActionDef{act}}
	require.Equal(t, "Set Deck Visual: Unified Mic (Reset to Default)", view.summarizeSubAction(bCfg, dvOut))
	sumPA := view.summarizeSubAction(bCfg, config.BotSubActionDef{
		Kind:           "plugin_action",
		PluginUUID:     "goxlr",
		PluginActionID: "set_mic_mute",
		Params:         map[string]string{"__tc_internal": "x", "mode": "unmute"},
	})
	require.Contains(t, sumPA, "(mode=unmute)")
	require.NotContains(t, sumPA, "__tc_internal")

	// 5. Runtime store bool vars appear in condition presets and auto-suggest true/false RHS options.
	store, err := bot.OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	require.NoError(t, store.SetGlobalVar("goxlr.mic_muted", "bool", "true", false))
	require.NoError(t, store.SetGlobalVar("runtime_flag", "bool", "false", true))

	rtBotCfg := config.BotAutomationConfig{}
	rtBotVars := BotTemplateVarsWithDeclared(rtBotCfg, nil, store)
	rtPresets := declaredConditionPresetsWithStore(rtBotCfg, nil, store)
	require.True(t, slices.ContainsFunc(rtPresets, func(o botOption) bool {
		return o.Key == "%global.goxlr.mic_muted%"
	}))
	require.True(t, slices.ContainsFunc(rtPresets, func(o botOption) bool {
		return o.Key == "%session.runtime_flag%"
	}))

	var condEd *botConditionEditor
	fyne.DoAndWait(func() {
		condEd = newBotConditionEditor(win, nil, config.BotSubActionDef{
			Kind:     "if_else",
			LHS:      "%global.goxlr.mic_muted%",
			Operator: "eq",
		}, nil, nil, nil, rtBotVars, rtPresets, nil)
	})
	defer condEd.Close()
	require.True(t, condEd.isBooleanLHS("%global.goxlr.mic_muted%"))
	require.Equal(t, "Choose true/false or enter a %value%.", condEd.rhsHintLbl.Text)
}

func TestBotTabView_ActionsSearchFilter(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	win := test.NewWindow(nil)
	defer win.Close()
	win.Resize(fyne.NewSize(1100, 720))

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "a-obs", Name: "Zoom Cam", Group: "OBS", Enabled: true, SubActions: []config.BotSubActionDef{{Kind: "delay", DelayMs: 100}}},
		{ID: "a-so1", Name: "Send Shoutout", Group: "Shoutouts", Enabled: true},
		{ID: "a-so2", Name: "Add Streamer", Group: "Shoutouts", Enabled: false},
		{ID: "a-ungrp", Name: "Quick Ping", Enabled: true},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	view := NewBotTabView(win, sess, nil)
	win.SetContent(view.Build())

	collectText := func(obj fyne.CanvasObject) string {
		var parts []string
		var walk func(o fyne.CanvasObject)
		walk = func(o fyne.CanvasObject) {
			switch x := o.(type) {
			case *widget.Label:
				parts = append(parts, x.Text)
			case *canvas.Text:
				parts = append(parts, x.Text)
			case *widget.Button:
				if x.Text != "" {
					parts = append(parts, x.Text)
				}
			case *container.ThemeOverride:
				walk(x.Content)
			case *fyne.Container:
				for _, ch := range x.Objects {
					walk(ch)
				}
			}
		}
		walk(obj)
		return strings.Join(parts, " ")
	}

	// 1. Search bar starts empty with leading SearchIcon, hidden clear button ActionItem in renderer, and categories collapsed.
	require.NotNil(t, view.actionsSearchEntry)
	require.Empty(t, view.actionsSearchEntry.Text)
	require.NotNil(t, view.actionsSearchEntry.Icon)
	clearBtn, isClearBtn := view.actionsSearchEntry.ActionItem.(*widget.Button)
	require.True(t, isClearBtn, "search bar should configure clear button ActionItem upfront")
	require.False(t, clearBtn.Visible(), "clear button should be hidden when search bar is empty")
	require.Contains(t, test.WidgetRenderer(view.actionsSearchEntry).Objects(), fyne.CanvasObject(clearBtn),
		"clear button ActionItem must be part of the Entry renderer's object list")
	require.Len(t, view.actionsSidebarBox.Objects, 3) // OBS, Shoutouts, Ungrouped
	require.False(t, view.actionsSidebarBox.Objects[0].(*actionSidebarRow).expanded)
	require.False(t, view.actionsSidebarBox.Objects[1].(*actionSidebarRow).expanded)
	require.False(t, view.actionsSidebarBox.Objects[2].(*actionSidebarRow).expanded)

	// 2. Single-word query filters sidebar, shows clear button, auto-expands matching category without mutating expandedActionGroups, and updates summary pill.
	view.actionsSearchEntry.SetText("zoom")
	require.True(t, clearBtn.Visible(), "clear button should become visible when search bar has text")
	require.Empty(t, view.expandedActionGroups, "searching must not mutate expandedActionGroups")
	require.Len(t, view.actionsSidebarBox.Objects, 2) // OBS (expanded) + Zoom Cam
	obsCat := view.actionsSidebarBox.Objects[0].(*actionSidebarRow)
	require.True(t, obsCat.isCategory)
	require.True(t, obsCat.expanded)
	require.Equal(t, "OBS", obsCat.title)
	require.Equal(t, "1", obsCat.badge)
	zoomRow := view.actionsSidebarBox.Objects[1].(*actionSidebarRow)
	require.False(t, zoomRow.isCategory)
	require.Equal(t, "Zoom Cam", zoomRow.title)
	require.Contains(t, collectText(view.actionsSummaryBox), "1 of 4 Matching")

	// Multi-word query matches across category + action name.
	view.actionsSearchEntry.SetText("shoutouts send")
	require.Len(t, view.actionsSidebarBox.Objects, 2) // Shoutouts (expanded) + Send Shoutout
	soCat := view.actionsSidebarBox.Objects[0].(*actionSidebarRow)
	require.True(t, soCat.isCategory)
	require.True(t, soCat.expanded)
	require.Equal(t, "Shoutouts", soCat.title)
	require.Equal(t, "1", soCat.badge)
	soRow := view.actionsSidebarBox.Objects[1].(*actionSidebarRow)
	require.Equal(t, "Send Shoutout", soRow.title)

	// 3. Pressing Enter (OnSubmitted) selects the top matching action into actionsBox.
	view.actionsSearchEntry.OnSubmitted(view.actionsSearchEntry.Text)
	require.Equal(t, "a-so1", view.selectedActionID)
	require.Len(t, view.actionsBox.Objects, 1)
	require.Contains(t, collectText(view.actionsBox.Objects[0]), "Send Shoutout")

	// 4. Pressing Escape clears the search query, hides clear button, restores prior collapsed state, and preserves selection.
	view.actionsSearchEntry.TypedKey(&fyne.KeyEvent{Name: fyne.KeyEscape})
	require.Empty(t, view.actionsSearchEntry.Text)
	require.False(t, clearBtn.Visible())
	require.Len(t, view.actionsSidebarBox.Objects, 3)
	require.False(t, view.actionsSidebarBox.Objects[0].(*actionSidebarRow).expanded)
	require.False(t, view.actionsSidebarBox.Objects[1].(*actionSidebarRow).expanded)
	require.False(t, view.actionsSidebarBox.Objects[2].(*actionSidebarRow).expanded)
	require.Equal(t, "a-so1", view.selectedActionID)
	require.Contains(t, collectText(view.actionsBox.Objects[0]), "Send Shoutout")
	require.NotContains(t, collectText(view.actionsSummaryBox), "Matching")

	// 5. Non-matching query shows empty-state label + Clear Search button, and tapping Clear Search restores sidebar.
	view.actionsSearchEntry.SetText("doesnotexist")
	require.Contains(t, collectText(view.actionsSummaryBox), "0 of 4 Matching")
	require.Contains(t, collectText(view.actionsSidebarBox), `No actions match "doesnotexist".`)
	var emptyClearBtn *widget.Button
	var findBtn func(o fyne.CanvasObject)
	findBtn = func(o fyne.CanvasObject) {
		if emptyClearBtn != nil || o == nil {
			return
		}
		switch x := o.(type) {
		case *widget.Button:
			if x.Text == "Clear Search" {
				emptyClearBtn = x
			}
		case *fyne.Container:
			for _, ch := range x.Objects {
				findBtn(ch)
			}
		}
	}
	findBtn(view.actionsSidebarBox)
	require.NotNil(t, emptyClearBtn)
	test.Tap(emptyClearBtn)
	require.Empty(t, view.actionsSearchEntry.Text)
	require.Len(t, view.actionsSidebarBox.Objects, 3)

	// 6. Clicking the ActionItem clear button clears the query, hides the button, and restores the sidebar.
	view.actionsSearchEntry.SetText("ping")
	require.Len(t, view.actionsSidebarBox.Objects, 2) // Ungrouped + Quick Ping
	require.True(t, clearBtn.Visible())
	test.Tap(clearBtn)
	require.Empty(t, view.actionsSearchEntry.Text)
	require.False(t, clearBtn.Visible())
	require.Len(t, view.actionsSidebarBox.Objects, 3)
}

func TestOverlayVisibilitySubActionSummaryAndTokens(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	win := fyneApp.NewWindow("Overlay Visibility UI Test")
	defer win.Close()

	view := NewBotTabView(win, sess, nil)
	require.Equal(t, "Unified Overlay: Toggle • Now Speaking (tts)", view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:   "overlay_visibility",
		Target: "tts",
		Mode:   "toggle",
	}))
	require.Equal(t, "Unified Overlay: Hide (Disable) • Live Chat (chat)", view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:   "overlay_visibility",
		Target: "chat",
		Mode:   "hide",
	}))
	require.Equal(t, "Unified Overlay: Show (Enable) • plugin:com.ex.dj:card", view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:   "overlay_visibility",
		Target: "plugin:com.ex.dj:card",
		Mode:   "show",
	}))

	require.True(t, isBooleanConditionToken("%overlay.visible(tts)%"))
	require.True(t, isBooleanConditionToken("%overlay.visible:chat%"))
	require.True(t, isBooleanConditionToken("%overlayObjectVisible%"))
	require.Equal(t, "Plugin Action: unknown — catchup [stop on error]", view.summarizeSubAction(cfg.Bot, config.BotSubActionDef{
		Kind:           "plugin_action",
		PluginUUID:     "unknown",
		PluginActionID: "catchup",
		StopOnError:    true,
	}))
}

func TestBotActionCardDeckToggleAndBadge(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:           "act-1",
			Name:         "Library Helper",
			Enabled:      true,
			ExposeToDeck: false,
		},
	}

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	require.NoError(t, sess.Start())

	win := fyneApp.NewWindow("Deck Toggle Test")
	defer win.Close()

	var lastStatus string
	view := NewBotTabView(win, sess, func(msg string) {
		lastStatus = msg
	})
	_ = view.Build()

	require.Empty(t, sess.ListExternalActions().BotActions)
	card := view.buildActionRowCard(sess.Config().Bot, 0, botLinkIndex{})

	var deckChk *widget.Check
	var findCheck func(o fyne.CanvasObject)
	findCheck = func(o fyne.CanvasObject) {
		if deckChk != nil || o == nil {
			return
		}
		switch x := o.(type) {
		case *widget.Check:
			if x.Text == "Deck" {
				deckChk = x
			}
		case *fyne.Container:
			for _, ch := range x.Objects {
				findCheck(ch)
			}
		}
	}
	findCheck(card)
	require.NotNil(t, deckChk)
	require.False(t, deckChk.Checked)

	deckChk.SetChecked(true)
	require.True(t, sess.Config().Bot.Actions[0].ExposeToDeck)
	require.Contains(t, lastStatus, "Exported action")
	require.Len(t, sess.ListExternalActions().BotActions, 1)

	exportedCard := view.buildActionRowCard(sess.Config().Bot, 0, botLinkIndex{})
	hasDeckBadge := false
	var walkText func(o fyne.CanvasObject)
	walkText = func(o fyne.CanvasObject) {
		if hasDeckBadge || o == nil {
			return
		}
		switch x := o.(type) {
		case *canvas.Text:
			if x.Text == "Deck" {
				hasDeckBadge = true
			}
		case *container.ThemeOverride:
			walkText(x.Content)
		case *fyne.Container:
			for _, ch := range x.Objects {
				walkText(ch)
			}
		}
	}
	walkText(exportedCard)
	require.True(t, hasDeckBadge, "expected Deck badge pill on exported action card")
}

func TestBotTriggerEditorPluginHintsAndDefaultName(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	win := fyneApp.NewWindow("Plugin Trigger Editor Test")
	defer win.Close()

	choices := pluginTriggerChoices{
		Options: []string{"CrowdDJ — Song Added to Queue"},
		OptToID: map[string]string{"CrowdDJ — Song Added to Queue": "crowddj.song_requested"},
		IDToOpt: map[string]string{"crowddj.song_requested": "CrowdDJ — Song Added to Queue"},
		IDToDesc: map[string]string{
			"crowddj.song_requested": "Fires when a song request is added to the queue.",
		},
		IDToArgs: map[string][]*pluginv1.TriggerArgDescriptor{
			"crowddj.song_requested": {
				{Key: "songTitle", Description: "Song title", Sample: "Resonance"},
				{Key: "queuePosition", Description: "Queue position", Sample: "1"},
			},
		},
	}

	ed := newBotTriggerEditor(
		win,
		nil,
		config.BotTriggerDef{ID: "tr-p1", Enabled: true, Source: "platform_event"},
		choices,
		[]string{"Reply in Chat"},
		map[string]string{"Reply in Chat": "act-1"},
		map[string]string{"act-1": "Reply in Chat"},
		nil,
	)
	defer ed.Close()

	uiRenderMu.Lock()
	win.SetContent(ed.CanvasObject())
	ed.sourceSelect.SetSelected(botOptionLabel(botTriggerSourceOptions, "plugin_trigger"))
	ed.pluginTrigPicker.SetSelected("CrowdDJ — Song Added to Queue")

	require.Equal(t, "crowddj.song_requested", ed.rawKindEntry.Text)
	require.Contains(t, ed.pluginHintLbl.Text, "Fires when a song request is added to the queue.")
	require.Contains(t, ed.pluginHintLbl.Text, "%songTitle%")
	require.Contains(t, ed.pluginHintLbl.Text, "%queuePosition%")

	var saved config.BotTriggerDef
	ed.ApplyTo(&saved)
	uiRenderMu.Unlock()

	require.Equal(t, "plugin_trigger", saved.Source)
	require.Equal(t, "crowddj.song_requested", saved.EventKind)
	require.Equal(t, "CrowdDJ — Song Added to Queue", saved.Name)
}

func TestBotTriggerEditorPluginHintNoOverlap(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()
	fyneApp.Settings().SetTheme(NewObsidianTheme())

	const trigID = "crowddj_request_rejected"
	const trigLabel = "CrowdDJ — Song Request Rejected / Not Found"
	choices := pluginTriggerChoices{
		Options: []string{trigLabel},
		OptToID: map[string]string{trigLabel: trigID},
		IDToOpt: map[string]string{trigID: trigLabel},
		IDToDesc: map[string]string{
			trigID: "Fires when a song request is not found, hits filters/limits, or arrives while requests are closed.",
		},
		IDToArgs: map[string][]*pluginv1.TriggerArgDescriptor{
			trigID: {
				{Key: "platform"}, {Key: "channel"}, {Key: "user"}, {Key: "displayName"},
				{Key: "userId"}, {Key: "messageId"}, {Key: "trackId"}, {Key: "title"},
				{Key: "artist"}, {Key: "url"}, {Key: "duration"}, {Key: "durationSec"},
				{Key: "queueLength"}, {Key: "rewardId"}, {Key: "rewardTitle"}, {Key: "redemptionId"},
				{Key: "status"}, {Key: "outcome"}, {Key: "reason"}, {Key: "query"}, {Key: "reply"},
			},
		},
	}

	assertNoVerticalOverlap := func(t *testing.T, ed *botTriggerEditor) {
		t.Helper()
		hintMinH := ed.pluginHintLbl.MinSize().Height
		hintSizeH := ed.pluginHintLbl.Size().Height
		require.GreaterOrEqual(t, hintSizeH, hintMinH-1, "pluginHintLbl height should accommodate wrapped lines")
		require.Greater(t, hintSizeH, float32(50), "expected multi-line wrapping height > 50px, got %v", hintSizeH)

		hintBottom := ed.pluginHintLbl.Position().Y + hintSizeH
		require.GreaterOrEqual(t, ed.pluginRow.Size().Height, hintBottom-1, "pluginRow container should grow to enclose wrapped pluginHintLbl")

		var prev fyne.CanvasObject
		for _, obj := range ed.root.Objects {
			if obj == nil || !obj.Visible() {
				continue
			}
			if prev != nil {
				prevBottom := prev.Position().Y + prev.Size().Height
				require.GreaterOrEqual(t, obj.Position().Y, prevBottom-1, "trigger editor row at Y=%v overlaps previous row bottom=%v", obj.Position().Y, prevBottom)
			}
			prev = obj
		}
	}

	t.Run("AddFlow", func(t *testing.T) {
		win := fyneApp.NewWindow("Add Trigger Layout Test")
		defer win.Close()

		ed := newBotTriggerEditor(
			win,
			nil,
			config.BotTriggerDef{ID: "tr-add", Enabled: true, Source: "platform_event"},
			choices,
			[]string{"Reply in Chat"},
			map[string]string{"Reply in Chat": "act-1"},
			map[string]string{"act-1": "Reply in Chat"},
			nil,
		)
		defer ed.Close()

		scroll := newPanelVScroll(ed.CanvasObject())
		scroll.SetMinSize(fyne.NewSize(380, 280))
		ed.SetOnLayoutChanged(func() { refreshPanelVScroll(scroll) })

		uiRenderMu.Lock()
		win.SetContent(container.NewThemeOverride(scroll, sharedCompactActionsTheme))
		win.Resize(fyne.NewSize(600, 520))
		win.Show()

		ed.sourceSelect.SetSelected(botOptionLabel(botTriggerSourceOptions, "plugin_trigger"))
		ed.pluginTrigPicker.SetSelected(trigLabel)
		win.Canvas().Refresh(scroll)
		assertNoVerticalOverlap(t, ed)
		uiRenderMu.Unlock()
	})

	t.Run("EditFlow", func(t *testing.T) {
		win := fyneApp.NewWindow("Edit Trigger Layout Test")
		defer win.Close()

		ed := newBotTriggerEditor(
			win,
			nil,
			config.BotTriggerDef{ID: "tr-edit", Enabled: true, Source: "plugin_trigger", EventKind: trigID},
			choices,
			[]string{"Reply in Chat"},
			map[string]string{"Reply in Chat": "act-1"},
			map[string]string{"act-1": "Reply in Chat"},
			nil,
		)
		defer ed.Close()

		scroll := newPanelVScroll(ed.CanvasObject())
		scroll.SetMinSize(fyne.NewSize(380, 280))
		ed.SetOnLayoutChanged(func() { refreshPanelVScroll(scroll) })

		uiRenderMu.Lock()
		win.SetContent(container.NewThemeOverride(scroll, sharedCompactActionsTheme))
		win.Resize(fyne.NewSize(600, 520))
		win.Show()
		ed.Relayout()
		win.Canvas().Refresh(scroll)
		assertNoVerticalOverlap(t, ed)
		uiRenderMu.Unlock()
	})
}
