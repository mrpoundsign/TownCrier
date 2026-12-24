package ui

import (
	"image/color"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func newIsolatedOverlaySettingsView(t *testing.T, cfg *config.Config) (*SettingsView, *app.Session) {
	t.Helper()
	fyneApp := test.NewApp()
	t.Cleanup(fyneApp.Quit)

	win := fyneApp.NewWindow("Overlay Settings Test")
	t.Cleanup(win.Close)

	sess := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	t.Cleanup(func() { _ = sess.Close() })

	view := NewSettingsView(win, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(sess)
	view.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mock1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	view.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Mock Mic", IsDefault: true}}, nil
	})
	require.NotNil(t, view.Build())
	view.EnsureTabBuilt(view.obsTabItem)
	return view, sess
}

func TestOverlayColorFieldHexAndOpacity(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	parsed, ok := parseHexColor("#38BDF8")
	require.True(t, ok)
	require.Equal(t, color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF}, parsed)
	require.Equal(t, "#38bdf8", formatHexColor(parsed))

	_, bad := parseHexColor("not-a-color")
	require.False(t, bad)

	changed := 0
	cf := newOverlayColorField(nil, "Accent", "#38bdf8", true, 80, func() {
		changed++
	})
	require.Equal(t, "#38bdf8", cf.ColorHex())
	require.Equal(t, 80, cf.Opacity())

	cf.hexEntry.SetText("#34d399")
	require.Equal(t, "#34d399", cf.ColorHex())
	require.GreaterOrEqual(t, changed, 1)

	cf.slider.SetValue(45)
	require.Equal(t, 45, cf.Opacity())

	cf.SetColorHex("#ff00aa")
	cf.SetOpacity(25)
	require.Equal(t, "#ff00aa", cf.ColorHex())
	require.Equal(t, 25, cf.Opacity())
}

func TestOverlayColorFieldPreservesAlpha(t *testing.T) {
	fyneApp := test.NewApp()
	defer fyneApp.Quit()

	parsed, ok := parseHexColor("#38BDF880")
	require.True(t, ok)
	require.Equal(t, color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0x80}, parsed)
	require.Equal(t, "#38bdf880", formatHexColor(parsed))
	require.Equal(t, "#38bdf8", formatHexColor(color.NRGBA{R: 0x38, G: 0xBD, B: 0xF8, A: 0xFF}))
	_, bad := parseHexColor("#38bdf88")
	require.False(t, bad)

	// Plain color fields persist the picker's alpha as #rrggbbaa (regression: alpha reset to 255 on save).
	plain := newOverlayColorField(nil, "Follow", "#f43f5e", false, 100, nil)
	plain.applyPicked(color.NRGBA{R: 0xF4, G: 0x3F, B: 0x5E, A: 0x40})
	require.Equal(t, "#f43f5e40", plain.ColorHex())
	plain.SetColorHex(plain.ColorHex())
	require.Equal(t, "#f43f5e40", plain.ColorHex())
	plain.hexEntry.SetText("#10b981cc")
	require.Equal(t, "#10b981cc", plain.ColorHex())

	// Fields with a dedicated opacity slider route picker alpha to the slider and keep the hex opaque.
	withOp := newOverlayColorField(nil, "Background", "#0f172a", true, 86, nil)
	withOp.applyPicked(color.NRGBA{R: 0x11, G: 0x22, B: 0x33, A: 0x80})
	require.Equal(t, "#112233", withOp.ColorHex())
	require.Equal(t, 50, withOp.Opacity())
	withOp.hexEntry.SetText("#445566ff")
	require.Equal(t, "#445566", withOp.ColorHex())
	require.Equal(t, 100, withOp.Opacity())
}

func TestBlendNRGBAAndReadableKeepAlpha(t *testing.T) {
	opaque := blendNRGBA(color.NRGBA{A: 0xFF}, color.NRGBA{R: 200, A: 0xFF}, 0.5)
	require.Equal(t, uint8(0xFF), opaque.A)

	mixed := blendNRGBA(color.NRGBA{A: 0xFF}, color.NRGBA{R: 200, A: 0x00}, 0.5)
	require.Equal(t, uint8(100), mixed.R)
	require.Equal(t, uint8(0x80), mixed.A)

	require.Equal(t, uint8(0x40), ensureReadableOnDark(color.NRGBA{R: 0x10, G: 0x10, B: 0x10, A: 0x40}).A)
}

func TestResolveLogRowColorsKeepsAlpha(t *testing.T) {
	st := ws.DefaultChatTTSOverlayStyle()
	st.BgColor = "#0f172a80"
	st.EventTypeColors = false
	bg := resolveLogRowColors(0, eventlog.Entry{Kind: "message", Platform: "twitch"}, st)
	require.Equal(t, uint8(0x80), color.NRGBAModel.Convert(bg).(color.NRGBA).A)
	bgOdd := resolveLogRowColors(1, eventlog.Entry{Kind: "message", Platform: "twitch"}, st)
	require.Equal(t, uint8(0x80), color.NRGBAModel.Convert(bgOdd).(color.NRGBA).A)
}

func TestOBSPanelSectionsAndOptInDesignerToggle(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.VoiceSubtitles.Enabled = true
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.ChatOverlayEnabled = true
	cfg.WebSocket.SubtitlesOverlayEnabled = true

	view, sess := newIsolatedOverlaySettingsView(t, cfg)
	require.NotNil(t, view.obsPanel)

	labels := make([]string, 0, len(view.obsPanel.sections))
	for _, sec := range view.obsPanel.sections {
		labels = append(labels, sec.Label)
	}
	require.Equal(t, []string{
		"Core Overlays",
		"Stream Deck & API",
	}, labels)

	// Subtitles overlay lives inside Core Overlays alongside TTS & Chat; Plugin Overlays & Plugin Styles hide when no plugin widgets are running.
	require.True(t, view.wsSubtitlesOverlayGroup.Visible())
	require.False(t, view.wsPluginOverlaysCard.Visible())
	require.False(t, view.overlayPluginEd.Card().Visible())

	// Opt-in legacy web designer defaults to false and hides its URL section.
	require.NotNil(t, view.wsOverlayDesignerCheck)
	require.False(t, view.wsOverlayDesignerCheck.Checked)
	require.False(t, view.wsOverlayDesignerSection.Visible())

	view.wsOverlayDesignerCheck.SetChecked(true)
	require.True(t, sess.Config().WebSocket.OverlayDesignerEnabled)
	require.True(t, view.wsOverlayDesignerSection.Visible())
	require.True(t, sess.WSServer().IsOverlayDesignerEnabled())

	view.wsOverlayDesignerCheck.SetChecked(false)
	require.False(t, sess.Config().WebSocket.OverlayDesignerEnabled)
	require.False(t, view.wsOverlayDesignerSection.Visible())
	require.False(t, sess.WSServer().IsOverlayDesignerEnabled())
}

func TestChatTTSStyleEditorPersistAndReset(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	view, sess := newIsolatedOverlaySettingsView(t, cfg)

	ed := view.overlayChatTTSEd
	require.NotNil(t, ed)

	ed.bgColor.SetColorHex("#112233")
	ed.bgColor.SetOpacity(55)
	ed.platformBadgeMode.SetSelected("Hidden")
	ed.showUserAvatars.SetChecked(true)
	ed.useUserNameColors.SetChecked(true)
	ed.fontScaleSlider.SetValue(125)
	ed.cardRadiusSlider.SetValue(16)

	st := ed.readState()
	ed.persist(st.GenerateCSS(), st.MarshalJSONString(), "", false)

	gotCfg := sess.Config()
	require.Contains(t, gotCfg.WebSocket.OverlayCustomCSS, "--bg: rgba(17, 34, 51, 0.55);")
	require.Contains(t, gotCfg.WebSocket.OverlayCustomCSS, ".plat, .badge { display: none !important; }")
	require.Contains(t, gotCfg.WebSocket.OverlayCustomCSS, ".avatar { display: inline-flex !important; }")
	require.Contains(t, gotCfg.WebSocket.OverlayCustomCSS, ".user.has-user-color")
	require.Contains(t, gotCfg.WebSocket.OverlayStyleJSON, `"fontScale":125`)

	ed.platformBadgeMode.SetSelected("Platform Icon")
	stIcon := ed.readState()
	require.Equal(t, "icon", stIcon.PlatformBadgeMode)
	require.Contains(t, stIcon.GenerateCSS(), ".plat-icon, .badge-icon { display: inline-flex !important; }")

	ed.resetToDefault()
	gotReset := sess.Config()
	require.Empty(t, gotReset.WebSocket.OverlayCustomCSS)
	require.Empty(t, gotReset.WebSocket.OverlayStyleJSON)
	require.Equal(t, "#0f172a", ed.bgColor.ColorHex())
	require.Equal(t, "Text Tag (TWITCH, YOUTUBE...)", ed.platformBadgeMode.Selected)
	require.False(t, ed.showUserAvatars.Checked)
	require.False(t, ed.useUserNameColors.Checked)
}

func TestChatTTSStyleEditorPlatformAndEventColorsPersistAndNotify(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	view, sess := newIsolatedOverlaySettingsView(t, cfg)

	notified := 0
	view.SetLogStyleChangedHandler(func() {
		notified++
	})

	ed := view.overlayChatTTSEd
	require.NotNil(t, ed)
	ed.syncSave = true

	ed.platformRowColors.SetChecked(true)
	ed.platBgTwitch.SetColorHex("#2a1155")
	ed.eventTypeColors.SetChecked(true)
	ed.evColorPositive.SetColorHex("#ff1155")

	st := ed.readState()
	ed.persist(st.GenerateCSS(), st.MarshalJSONString(), "", false)

	require.GreaterOrEqual(t, notified, 1)
	gotCfg := sess.Config()
	require.Contains(t, gotCfg.WebSocket.OverlayCustomCSS, ".msg.plat-twitch { background: rgba(42, 17, 85, 0.86) !important; }")
	require.Contains(t, gotCfg.WebSocket.OverlayCustomCSS, ".msg.ev-positive { background: rgba(255, 17, 85, 0.94) !important; }")
	require.Contains(t, gotCfg.WebSocket.OverlayStyleJSON, `"platformRowColors":true`)
	require.Contains(t, gotCfg.WebSocket.OverlayStyleJSON, `"eventColorPositive":"#ff1155"`)

	ed.resetToDefault()
	require.False(t, ed.platformRowColors.Checked)
	require.True(t, ed.eventTypeColors.Checked)
	require.False(t, ed.eventColorsByPlatform.Checked)
	require.Equal(t, "#1c1433", ed.platBgTwitch.ColorHex())
	require.Equal(t, "#34d399", ed.evColorPositive.ColorHex())
}

func TestChatTTSStyleEditorPerPlatformEventColorsVisibilityAndPersist(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	tw := cfg.Platforms["twitch"]
	tw.Enabled = true
	cfg.Platforms["twitch"] = tw
	for _, p := range []string{"youtube", "kick", "tiktok"} {
		pc := cfg.Platforms[p]
		pc.Enabled = false
		cfg.Platforms[p] = pc
	}

	view, sess := newIsolatedOverlaySettingsView(t, cfg)
	ed := view.overlayChatTTSEd
	require.NotNil(t, ed)
	ed.syncSave = true

	require.True(t, ed.globalEvColorsBox.Visible())
	require.False(t, ed.platEvColorsBox.Visible())

	ed.eventColorsByPlatform.SetChecked(true)
	require.False(t, ed.globalEvColorsBox.Visible())
	require.True(t, ed.platEvColorsBox.Visible())
	require.True(t, ed.platEvGroups["twitch"].Visible())
	require.False(t, ed.platEvGroups["youtube"].Visible())
	require.False(t, ed.platEvGroups["kick"].Visible())
	require.False(t, ed.platEvGroups["tiktok"].Visible())

	ed.platEvFields["twitch"].positive.SetColorHex("#9146ff")
	st := ed.readState()
	ed.persist(st.GenerateCSS(), st.MarshalJSONString(), "", false)

	gotCfg := sess.Config()
	require.Contains(t, gotCfg.WebSocket.OverlayStyleJSON, `"eventColorsByPlatform":true`)
	require.Contains(t, gotCfg.WebSocket.OverlayStyleJSON, `"positive":"#9146ff"`)
	require.Contains(t, gotCfg.WebSocket.OverlayCustomCSS, ".msg.plat-twitch.ev-positive { background: rgba(145, 70, 255, 0.94) !important; }")

	ed.resetToDefault()
	require.False(t, ed.eventColorsByPlatform.Checked)
	require.True(t, ed.globalEvColorsBox.Visible())
	require.False(t, ed.platEvColorsBox.Visible())
}

func TestSubtitlesStyleEditorPersistAndReset(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.VoiceSubtitles.Enabled = true
	view, sess := newIsolatedOverlaySettingsView(t, cfg)

	ed := view.overlaySubtitlesEd
	require.NotNil(t, ed)

	ed.bgColor.SetColorHex("#102030")
	ed.textOutlineCheck.SetChecked(true)
	ed.outlineColor.SetColorHex("#ff0000")
	ed.outlineWidthSld.SetValue(3.0)
	ed.textAlignSel.SetSelected("Center")
	ed.overflowModeSel.SetSelected("Strict Box (Contain & Scroll)")
	ed.partialModeSel.SetSelected("Blocks (Animated)")
	require.Equal(t, "2 lines (Default)", ed.maxLinesSel.Selected)
	ed.maxLinesSel.SetSelected("4 lines")
	require.Equal(t, 4, sess.Config().VoiceSubtitles.OverlayMaxLines)
	if view.vsOverlayMaxLinesSelect != nil {
		require.Equal(t, "4 lines", view.vsOverlayMaxLinesSelect.Selected)
	}
	ed.maxLinesSel.SetSelected("Unlimited")
	require.Equal(t, -1, sess.Config().VoiceSubtitles.OverlayMaxLines)
	if view.vsOverlayMaxLinesSelect != nil {
		require.Equal(t, "Unlimited", view.vsOverlayMaxLinesSelect.Selected)
	}

	st := ed.readState()
	ed.persist(st.GenerateCSS(), st.MarshalJSONString(), "", false)

	gotCfg := sess.Config()
	require.Contains(t, gotCfg.VoiceSubtitles.OverlayCustomCSS, "--sub-text-align: center;")
	require.Contains(t, gotCfg.VoiceSubtitles.OverlayCustomCSS, "--sub-overflow: hidden;")
	require.Contains(t, gotCfg.VoiceSubtitles.OverlayCustomCSS, ".lang-text { text-shadow:")
	require.Equal(t, config.SubtitlePartialModeBlocks, gotCfg.VoiceSubtitles.EffectivePartialMode())

	ed.resetToDefault()
	gotReset := sess.Config()
	require.Empty(t, gotReset.VoiceSubtitles.OverlayCustomCSS)
	require.Empty(t, gotReset.VoiceSubtitles.OverlayStyleJSON)
	require.Equal(t, config.SubtitlePartialModeItalic, gotReset.VoiceSubtitles.EffectivePartialMode())
	require.Equal(t, config.DefaultVoiceSubtitleMaxLines, gotReset.VoiceSubtitles.OverlayMaxLines)
	require.Equal(t, "2 lines (Default)", ed.maxLinesSel.Selected)
	if view.vsOverlayMaxLinesSelect != nil {
		require.Equal(t, "2 lines (Default)", view.vsOverlayMaxLinesSelect.Selected)
	}
}

func TestOverlayCanvasEditorLayoutDragAlignZOrderAndReset(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.VoiceSubtitles.Enabled = true
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.ChatOverlayEnabled = true
	cfg.WebSocket.SubtitlesOverlayEnabled = true

	view, sess := newIsolatedOverlaySettingsView(t, cfg)
	ed := view.overlayCanvasEd
	require.NotNil(t, ed)

	// 1. Resolution preset updates config
	ed.resSelect.SetSelected("1280×720 (720p)")
	require.Equal(t, 1280, sess.Config().WebSocket.UnifiedOverlayWidth)
	require.Equal(t, 720, sess.Config().WebSocket.UnifiedOverlayHeight)

	// 2. Z-order reorder (subtitles starts at top Z=3 -> move down swaps with chat Z=2)
	orderedBefore := ed.enabledSortedDescending()
	require.Len(t, orderedBefore, 3)
	topKey := orderedBefore[0].key
	ed.moveLayer(topKey, +1)
	orderedAfter := ed.enabledSortedDescending()
	require.Equal(t, topKey, orderedAfter[1].key)

	// 3. Stage drag-move commits updated coordinates
	stage := ed.stage
	stage.Resize(fyne.NewSize(680, 400))
	pos, sz := stage.stageMetrics(stage.Size())
	ttsRect := ed.layoutMap["tts"]
	hitPos := fyne.NewPos(
		pos.X+float32((ttsRect.X+ttsRect.W/2)/100)*sz.Width,
		pos.Y+float32((ttsRect.Y+ttsRect.H/2)/100)*sz.Height,
	)
	stage.Dragged(&fyne.DragEvent{
		Position: hitPos,
		Dragged:  fyne.Delta{DX: 40, DY: 20},
	})
	stage.DragEnd()
	require.Greater(t, ed.layoutMap["tts"].X, ttsRect.X)

	// 4. Reset restores 1920x1080 and clears UnifiedLayoutJSON
	ed.resetToDefaults()
	require.Equal(t, 1920, sess.Config().WebSocket.UnifiedOverlayWidth)
	require.Equal(t, 1080, sess.Config().WebSocket.UnifiedOverlayHeight)
	require.Empty(t, sess.Config().WebSocket.UnifiedLayoutJSON)
}

func TestPluginOverlayStyleEditorPersistAndReset(t *testing.T) {
	cfg := config.DefaultConfig()
	view, sess := newIsolatedOverlaySettingsView(t, cfg)

	ed := view.overlayPluginEd
	require.NotNil(t, ed)

	// Simulate an active plugin overlay widget
	minVal := 10.0
	maxVal := 100.0
	stepVal := 5.0
	ed.widgets = []ws.PluginOverlayWidget{
		{
			Key:               "plugin:com.example.dj:now_playing",
			PluginUUID:        "com.example.dj",
			PluginName:        "CrowdDJ",
			WidgetID:          "now_playing",
			Name:              "Now Playing",
			SupportsHostTheme: true,
			AllowCustomCSS:    true,
			StyleSchema: []ws.PluginOverlayWidgetField{
				{Key: "accent_color", Label: "Accent Color", Type: "color", Default: "#38bdf8"},
				{Key: "card_opacity", Label: "Card Opacity", Type: "number", Default: 80.0, Min: &minVal, Max: &maxVal, Step: &stepVal},
				{Key: "show_art", Label: "Show Album Art", Type: "bool", Default: true},
			},
		},
	}
	ed.selectedKey = ed.widgets[0].Key
	ed.card.Show()
	ed.rebuildSelectedForm()

	ed.activeState.Values["accent_color"] = "#34d399"
	ed.activeState.UseHostTheme = true
	ed.activeState.HideCardBorders = true
	ed.activeState.CustomCSS = ".card { opacity: 0.9; }"
	ed.persist("com.example.dj", "now_playing", ed.activeState, "", false)

	saved := sess.GetPluginOverlayStyle("com.example.dj", "now_playing")
	require.Equal(t, "#34d399", saved.Values["accent_color"])
	require.True(t, saved.UseHostTheme)
	require.True(t, saved.HideCardBorders)
	require.Equal(t, ".card { opacity: 0.9; }", saved.CustomCSS)

	ed.resetSelectedToDefault()
	resetSaved := sess.GetPluginOverlayStyle("com.example.dj", "now_playing")
	require.Equal(t, "#38bdf8", resetSaved.Values["accent_color"])
	require.False(t, resetSaved.UseHostTheme)
	require.False(t, resetSaved.HideCardBorders)
	require.Empty(t, resetSaved.CustomCSS)
}

func canvasTreeContains(root, target fyne.CanvasObject) bool {
	if root == nil || target == nil {
		return false
	}
	if root == target {
		return true
	}
	switch n := root.(type) {
	case *SectionCard:
		return canvasTreeContains(n.Content, target)
	case *fyne.Container:
		for _, child := range n.Objects {
			if canvasTreeContains(child, target) {
				return true
			}
		}
	case *widget.Accordion:
		for _, item := range n.Items {
			if item != nil && canvasTreeContains(item.Detail, target) {
				return true
			}
		}
	}
	return false
}

func TestChatTTSBehaviorControlsMovedIntoStyleTab(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.ChatOverlayEnabled = true

	view, _ := newIsolatedOverlaySettingsView(t, cfg)
	require.NotNil(t, view.wsControlCard)
	require.NotNil(t, view.overlayChatTTSEd)
	require.NotNil(t, view.overlayChatTTSEd.Card())

	moved := []fyne.CanvasObject{
		view.wsChatOverlayPresetSelect,
		view.wsChatOverlayFadeSelect,
		view.wsChatOverlaySummaryCheck,
		view.wsChatOverlayTikTokLikesCounterCheck,
		view.wsChatOverlayTikTokLikesModeSelect,
		view.wsChatOverlayGroupCheck,
	}
	for i, obj := range moved {
		require.NotNil(t, obj, "moved control %d should be initialized", i)
		require.True(t, canvasTreeContains(view.overlayChatTTSEd.ChatContent(), obj), "moved control %d should live in Chat Style", i)
		require.True(t, canvasTreeContains(view.wsControlCard, obj), "moved control %d should now live in Core Overlays folding style section", i)
	}

	entries := view.buildSettingsSearchIndex()
	foundCounter := false
	for _, entry := range entries {
		if entry.Setting == "Show TikTok Live Likes Counter" {
			foundCounter = true
			require.Equal(t, "Core Overlays", entry.Subsection)
		}
	}
	require.True(t, foundCounter, "expected settings search to index Show TikTok Live Likes Counter under Core Overlays")
}

func TestOverlayModeSwitchingAndModeSpecificControls(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.VoiceSubtitles.Enabled = true
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.ChatOverlayEnabled = true
	cfg.WebSocket.SubtitlesOverlayEnabled = true

	view, sess := newIsolatedOverlaySettingsView(t, cfg)
	if view.overlayChatTTSEd != nil {
		view.overlayChatTTSEd.syncSave = true
	}
	if view.overlaySubtitlesEd != nil {
		view.overlaySubtitlesEd.syncSave = true
	}
	require.NotNil(t, view.wsOverlayModeRadio)
	require.NotNil(t, view.overlaySubtitlesEd)

	// Unified mode by default: Unified section shown, Max Lines shown, Overflow controls shown.
	require.Equal(t, "unified", sess.WSServer().OverlayMode())
	require.True(t, canvasTreeContains(view.wsModeContentBox, view.wsUnifiedSection))
	require.True(t, view.overlaySubtitlesEd.soloMaxLinesRow.Visible())
	require.True(t, view.overlaySubtitlesEd.overflowModeRow.Visible())
	require.True(t, view.overlaySubtitlesEd.overflowDirRow.Visible())
	require.True(t, view.overlaySubtitlesEd.edgeFadeCheck.Visible())

	// Switch to Individual Browser Sources mode.
	view.wsOverlayModeRadio.SetSelected("Individual Browser Sources (Separate OBS Sources)")
	require.Equal(t, "individual", sess.Config().WebSocket.OverlayMode)
	require.Equal(t, "individual", sess.WSServer().OverlayMode())
	require.False(t, canvasTreeContains(view.wsModeContentBox, view.wsUnifiedSection))
	require.True(t, canvasTreeContains(view.wsModeContentBox, view.wsIndividualOverlaysHeader))
	require.True(t, view.overlaySubtitlesEd.soloMaxLinesRow.Visible())
	require.False(t, view.overlaySubtitlesEd.overflowModeRow.Visible())
	require.False(t, view.overlaySubtitlesEd.overflowDirRow.Visible())
	require.False(t, view.overlaySubtitlesEd.edgeFadeCheck.Visible())

	// Independent override toggles for Chat, TTS, and Subtitles.
	require.False(t, view.overlayChatTTSEd.chatOverrideCheck.Checked)
	require.False(t, view.overlayChatTTSEd.chatOverrideBox.Visible())
	view.overlayChatTTSEd.chatOverrideCheck.SetChecked(true)
	require.True(t, view.overlayChatTTSEd.chatOverrideBox.Visible())

	require.False(t, view.overlayChatTTSEd.ttsOverrideCheck.Checked)
	require.False(t, view.overlayChatTTSEd.ttsOverrideBox.Visible())
	view.overlayChatTTSEd.ttsOverrideCheck.SetChecked(true)
	require.True(t, view.overlayChatTTSEd.ttsOverrideBox.Visible())

	require.False(t, view.overlaySubtitlesEd.overrideGlobalCheck.Checked)
	require.False(t, view.overlaySubtitlesEd.customStyleBox.Visible())
	view.overlaySubtitlesEd.overrideGlobalCheck.SetChecked(true)
	require.True(t, view.overlaySubtitlesEd.customStyleBox.Visible())

	// Switch back to Unified mode cleanly without widget parenting issues.
	view.wsOverlayModeRadio.SetSelected("Unified Canvas (Single OBS Browser Source)")
	require.Equal(t, "unified", sess.Config().WebSocket.OverlayMode)
	require.Equal(t, "unified", sess.WSServer().OverlayMode())
	require.True(t, canvasTreeContains(view.wsModeContentBox, view.wsUnifiedSection))
	require.True(t, view.overlaySubtitlesEd.soloMaxLinesRow.Visible())
	require.True(t, view.overlaySubtitlesEd.overflowModeRow.Visible())
}

func TestUnifiedCanvasEditorReflectsActionHiddenCoreModule(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Logging.Enabled = true
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.ChatOverlayEnabled = true
	cfg.WebSocket.UnifiedLayoutJSON = `{"tts":{"x":24,"y":4,"w":52,"h":16,"z":1,"scale":100,"visible":false},"chat":{"x":2,"y":36,"w":28,"h":60,"z":2,"scale":100,"visible":true}}`

	view, sess := newIsolatedOverlaySettingsView(t, cfg)
	require.NotNil(t, view.overlayCanvasEd)

	ttsRef := view.overlayCanvasEd.rowRefs["tts"]
	chatRef := view.overlayCanvasEd.rowRefs["chat"]
	require.NotNil(t, ttsRef)
	require.NotNil(t, chatRef)
	require.False(t, ttsRef.visCheck.Checked, "hidden core module should show unchecked in Unified Canvas Editor")
	require.True(t, chatRef.visCheck.Checked)

	_, err := sess.SetOverlayObjectVisible("tts", "show")
	require.NoError(t, err)
	view.SyncFromConfig()
	require.True(t, view.overlayCanvasEd.rowRefs["tts"].visCheck.Checked)
}
