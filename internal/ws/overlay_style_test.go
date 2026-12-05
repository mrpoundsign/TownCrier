package ws

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestChatTTSOverlayStyleParseAndCSS(t *testing.T) {
	def := DefaultChatTTSOverlayStyle()
	require.Equal(t, "#0f172a", def.BgColor)
	require.Equal(t, 86.0, def.BgOpacity)
	require.True(t, def.ShowCardBorders)
	require.Equal(t, "tag", def.PlatformBadgeMode)
	require.False(t, def.ShowUserAvatars)
	require.False(t, def.UseUserNameColors)

	parsed := ParseChatTTSOverlayStyle(`{
		"bgColor": "#112233",
		"bgOpacity": 150,
		"paidBgOpacity": -5,
		"borderColor": "invalid",
		"showPlatformTag": false,
		"platformNameColors": true,
		"showStatusIcon": false,
		"showOriginalTrans": false,
		"showVoicePill": false,
		"showCardBorders": false,
		"fontScale": 250,
		"cardRadius": 99
	}`)
	require.Equal(t, "#112233", parsed.BgColor)
	require.Equal(t, 100.0, parsed.BgOpacity)
	require.Equal(t, 0.0, parsed.PaidBgOpacity)
	require.Equal(t, "#38bdf8", parsed.BorderColor)
	require.Equal(t, 200.0, parsed.FontScale)
	require.Equal(t, 24.0, parsed.CardRadius)
	require.False(t, parsed.ShowPlatformTag)
	require.Equal(t, "off", parsed.PlatformBadgeMode)
	require.True(t, parsed.PlatformNameColors)
	require.False(t, parsed.ShowCardBorders)

	css := parsed.GenerateCSS()
	require.Contains(t, css, "--bg: rgba(17, 34, 51, 1.00);")
	require.Contains(t, css, "--bg-paid: rgba(30, 41, 59, 0.00);")
	require.Contains(t, css, "--font-scale: 2.00;")
	require.Contains(t, css, "--card-radius: 24px;")
	require.Contains(t, css, ".plat, .badge { display: none !important; }")
	require.Contains(t, css, ".plat-icon, .badge-icon { display: none !important; }")
	require.Contains(t, css, ".avatar { display: none !important; }")
	require.Contains(t, css, ".user.twitch, .speaker.twitch { color: #B983FF !important; }")
	require.Contains(t, css, ".status { display: none !important; }")
	require.Contains(t, css, ".trans { display: none !important; }")
	require.Contains(t, css, ".voice-pill { display: none !important; }")
	require.Contains(t, css, "border-color: transparent !important; box-shadow: none !important;")
	require.Contains(t, css, ".msg.paid { backdrop-filter: none !important; }")

	raw := parsed.MarshalJSONString()
	roundTrip := ParseChatTTSOverlayStyle(raw)
	require.Equal(t, parsed, roundTrip)

	// Test icon/both badge modes, avatars, and user name color cascade order
	iconBoth := ParseChatTTSOverlayStyle(`{
		"platformBadgeMode": "icon",
		"showUserAvatars": true,
		"platformNameColors": true,
		"useUserNameColors": true
	}`)
	require.Equal(t, "icon", iconBoth.PlatformBadgeMode)
	require.True(t, iconBoth.ShowPlatformTag)
	iconCSS := iconBoth.GenerateCSS()
	require.Contains(t, iconCSS, ".plat, .badge { display: none !important; }")
	require.Contains(t, iconCSS, ".plat-icon, .badge-icon { display: inline-flex !important; }")
	require.Contains(t, iconCSS, ".avatar { display: inline-flex !important; }")
	platIdx := strings.Index(iconCSS, ".user.twitch")
	userIdx := strings.Index(iconCSS, ".user.has-user-color")
	require.Greater(t, platIdx, -1)
	require.Greater(t, userIdx, platIdx, "user chat color rule must follow platform color rule in CSS cascade")

	bothMode := ParseChatTTSOverlayStyle(`{"platformBadgeMode": "both"}`)
	bothCSS := bothMode.GenerateCSS()
	require.Contains(t, bothCSS, ".plat, .badge { display: inline-block !important; }")
	require.Contains(t, bothCSS, ".plat-icon, .badge-icon { display: inline-flex !important; }")
}

func TestResolveHostThemeVarsParity(t *testing.T) {
	vars := ResolveHostThemeVars(`{"nameColor":"#22D3EE","cardRadius":16,"bgOpacity":50,"showCardBorders":false}`)
	require.Equal(t, "#22D3EE", vars["--tc-accent"])
	require.Equal(t, "16px", vars["--tc-radius"])
	require.Equal(t, "0.50", vars["--tc-bg-opacity"])
	require.Equal(t, "transparent", vars["--tc-border"])
	require.Equal(t, "0px", vars["--tc-border-width"])
	require.Equal(t, "none", vars["--tc-shadow"])
}

func TestSubtitlesOverlayStyleParseAndCSS(t *testing.T) {
	// Legacy fallback: when subShowCardBg is absent, subShowCardBorders controls it.
	legacy := ParseSubtitlesOverlayStyle(`{"subShowCardBorders":false}`)
	require.False(t, legacy.SubShowCardBorders)
	require.False(t, legacy.SubShowCardBg)
	legacyCSS := legacy.GenerateCSS()
	require.Contains(t, legacyCSS, ".card { background: transparent !important; backdrop-filter: none !important; }")
	require.Contains(t, legacyCSS, "text-shadow: 0 2px 6px rgba(0,0,0,0.95)")

	custom := ParseSubtitlesOverlayStyle(`{
		"subBgColor":"#101828",
		"subBgOpacity":75,
		"subShowMicPill":false,
		"subShowLangBadges":false,
		"subShowDividers":false,
		"subHighlightOriginal":false,
		"subTextOutline":true,
		"subOutlineColor":"#111111",
		"subOutlineWidth":3.5,
		"subFontScale":140,
		"subCardRadius":18,
		"subPartialMode":"blocks",
		"subTextAlign":"center",
		"subOverflowMode":"strict",
		"subOverflowDir":"down",
		"subEdgeFade":false
	}`)
	require.Equal(t, "blocks", custom.SubPartialMode)
	require.Equal(t, "center", custom.SubTextAlign)
	require.Equal(t, "strict", custom.SubOverflowMode)
	require.Equal(t, "down", custom.SubOverflowDir)
	require.False(t, custom.SubEdgeFade)

	css := custom.GenerateCSS()
	require.Contains(t, css, "--sub-text-align: center;")
	require.Contains(t, css, "--sub-flex-dir: column-reverse;")
	require.Contains(t, css, "--sub-overflow: hidden;")
	require.Contains(t, css, "--sub-rows-overflow-y: auto;")
	require.Contains(t, css, ".mic-pill { display: none !important; }")
	require.Contains(t, css, ".lang-badge { display: none !important; }")
	require.Contains(t, css, ".lang-row { border-top-color: transparent !important; }")
	require.Contains(t, css, ".lang-text { text-shadow:")
	require.Contains(t, css, "3.50px")

	roundTrip := ParseSubtitlesOverlayStyle(custom.MarshalJSONString())
	require.Equal(t, custom, roundTrip)
}

func TestUnifiedLayoutParseAndMarshal(t *testing.T) {
	plugins := []PluginOverlayWidget{
		{
			Key:            "plugin:com.example.dj:deck",
			PluginUUID:     "com.example.dj",
			WidgetID:       "deck",
			DefaultX:       10,
			DefaultY:       10,
			DefaultW:       40,
			DefaultH:       25,
			MinW:           15,
			MinH:           12,
			DefaultVisible: true,
		},
	}

	parsed := ParseUnifiedLayout(`{
		"tts":{"x":95,"y":5,"w":30,"h":20,"z":5,"scale":250,"visible":false},
		"plugin:com.example.dj:deck":{"w":5,"h":5,"z":2},
		"plugin:other:saved":{"x":50,"y":50,"w":20,"h":20,"z":9,"scale":90,"visible":true}
	}`, plugins)

	require.Equal(t, 30.0, parsed["tts"].W)
	require.Equal(t, 70.0, parsed["tts"].X) // clamped to 100 - W
	require.Equal(t, 200, parsed["tts"].Scale)
	require.False(t, parsed["tts"].Visible)
	require.Equal(t, 15.0, parsed["plugin:com.example.dj:deck"].W) // clamped to MinW
	require.Equal(t, 12.0, parsed["plugin:com.example.dj:deck"].H) // clamped to MinH
	require.True(t, parsed["plugin:other:saved"].Visible)          // preserved extra slot

	marshaled := MarshalUnifiedLayout(parsed)
	reParsed := ParseUnifiedLayout(marshaled, plugins)
	require.Equal(t, parsed, reParsed)
}

func TestOverlayEventsForwardsPluginStyleSSE(t *testing.T) {
	ctrl := newMockController()
	srv := NewServer(ctrl)
	srv.SetFeatures(false, true, false)
	require.NoError(t, srv.Start("127.0.0.1", 0, ""))
	defer func() { _ = srv.Stop() }()

	base := "http://" + srv.Addr()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/overlay/events", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	reader := bufio.NewReader(resp.Body)
	connLine, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Contains(t, connLine, ": connected")
	_, _ = reader.ReadString('\n')

	srv.BroadcastPluginStyle("com.example.dj", "now_playing", config.PluginOverlayStyle{
		Values:          map[string]any{"accent_color": "#34D399"},
		UseHostTheme:    true,
		HideCardBorders: true,
	}, map[string]string{"--tc-accent": "#34D399"})

	var buf strings.Builder
	for range 6 {
		line, rErr := reader.ReadString('\n')
		require.NoError(t, rErr)
		buf.WriteString(line)
		if strings.Contains(buf.String(), "#34D399") {
			break
		}
	}
	require.Contains(t, buf.String(), "event: plugin_style")
	require.Contains(t, buf.String(), `"plugin_uuid":"com.example.dj"`)
	require.Contains(t, buf.String(), `"--tc-accent":"#34D399"`)
}

func TestGlobalThemeOverridesAndSubtitlesInheritance(t *testing.T) {
	raw := `{
		"bgColor": "#111111",
		"bgOpacity": 80,
		"paidBgColor": "#222222",
		"paidBgOpacity": 90,
		"borderColor": "#333333",
		"nameColor": "#444444",
		"textColor": "#555555",
		"transColor": "#666666",
		"showCardBorders": true,
		"fontScale": 110,
		"cardRadius": 12,
		"chatOverride": {
			"enabled": true,
			"bgColor": "#aa0000",
			"bgOpacity": 50,
			"paidBgColor": "#bb0000",
			"paidBgOpacity": 75,
			"borderColor": "#cc0000",
			"nameColor": "#dd0000",
			"textColor": "#ee0000",
			"transColor": "#ff0000",
			"showCardBorders": false,
			"fontScale": 130,
			"cardRadius": 4
		}
	}`
	st := ParseChatTTSOverlayStyle(raw)
	chatCSS := st.GenerateChatCSS()
	ttsCSS := st.GenerateTTSCSS()

	require.Contains(t, chatCSS, "--bg: rgba(170, 0, 0, 0.50);")
	require.Contains(t, chatCSS, "--font-scale: 1.30;")
	require.Contains(t, chatCSS, "--card-radius: 4px;")
	require.Contains(t, ttsCSS, "--bg: rgba(17, 17, 17, 0.80);")
	require.Contains(t, ttsCSS, "--font-scale: 1.10;")
	require.Contains(t, ttsCSS, "--card-radius: 12px;")

	// Empty subtitles JSON defaults UseGlobalTheme = true
	subDefault := ParseSubtitlesOverlayStyle("")
	require.True(t, subDefault.UseGlobalTheme)
	subCSS := subDefault.GenerateCSSWithTheme(st)
	require.Contains(t, subCSS, "--bg: rgba(17, 17, 17, 0.80);")
	require.Contains(t, subCSS, "--text: #555555;")
	require.Contains(t, subCSS, "--scale: 1.10;")
	require.Contains(t, subCSS, "--card-radius: 12px;")

	// Legacy subtitles JSON without useGlobalTheme preserves custom colors (UseGlobalTheme = false)
	subLegacy := ParseSubtitlesOverlayStyle(`{"subBgColor":"#123456","subBgOpacity":70}`)
	require.False(t, subLegacy.UseGlobalTheme)
	legacyCSS := subLegacy.GenerateCSSWithTheme(st)
	require.Contains(t, legacyCSS, "--bg: rgba(18, 52, 86, 0.70);")
}

func TestChatOverlayPlatformBackgroundsAndEventColors(t *testing.T) {
	// Category mapping covers all stream event kinds cleanly across 3 categories
	require.Equal(t, "", EventColorCategory("message"))
	require.Equal(t, "", EventColorCategory(""))
	require.Equal(t, "", EventColorCategory("announcement"))
	require.Equal(t, "positive", EventColorCategory("follow"))
	require.Equal(t, "positive", EventColorCategory("share"))
	require.Equal(t, "positive", EventColorCategory("sub"))
	require.Equal(t, "positive", EventColorCategory("gift_sub"))
	require.Equal(t, "positive", EventColorCategory("giftsub"))
	require.Equal(t, "positive", EventColorCategory("gift_membership"))
	require.Equal(t, "positive", EventColorCategory("cheer"))
	require.Equal(t, "positive", EventColorCategory("gift"))
	require.Equal(t, "positive", EventColorCategory("super_chat"))
	require.Equal(t, "positive", EventColorCategory("charity_donation"))
	require.Equal(t, "positive", EventColorCategory("raid"))
	require.Equal(t, "positive", EventColorCategory("watch_streak"))
	require.Equal(t, "positive", EventColorCategory("like"))
	require.Equal(t, "actionable", EventColorCategory("redemption"))
	require.Equal(t, "actionable", EventColorCategory("held_for_review"))
	require.Equal(t, "moderation", EventColorCategory("moderation"))

	require.Equal(t, "#0f172a", BlendHexColors("#0f172a", "#38bdf8", 0))
	require.Equal(t, "#38bdf8", BlendHexColors("#0f172a", "#38bdf8", 100))
	require.Equal(t, "#38bdf800", BlendHexColors("#0f172a", "#38bdf800", 100))
	require.Equal(t, "#0f172a80", BlendHexColors("#0f172a80", "#38bdf8", 0))

	// #rrggbbaa colors survive parse/normalize and multiply into rgba() output.
	alphaSt := ParseChatTTSOverlayStyle(`{"eventColorPositive":"#34d39980","bgColor":"#0f172a40","platformBgTwitch":"#1c1433zz"}`)
	require.Equal(t, "#34d39980", alphaSt.EventColorPositive)
	require.Equal(t, "#0f172a40", alphaSt.BgColor)
	require.Equal(t, "#1c1433", alphaSt.PlatformBgTwitch)
	require.Equal(t, "rgba(15, 23, 42, 0.50)", hexToRGBA("#0f172a80", 100))
	require.Equal(t, "rgba(15, 23, 42, 0.25)", hexToRGBA("#0f172a80", 50))
	require.Equal(t, "rgba(15, 23, 42, 0.86)", hexToRGBA("#0f172a", 86))

	// Legacy JSON without eventTypeColors/eventTintOpacity preserves new defaults (true, 18, platformRowColors=false)
	legacy := ParseChatTTSOverlayStyle(`{"bgColor":"#101828"}`)
	require.True(t, legacy.EventTypeColors)
	require.Equal(t, 18.0, legacy.EventTintOpacity)
	require.False(t, legacy.PlatformRowColors)
	require.Equal(t, "#1c1433", legacy.PlatformBgTwitch)
	require.Equal(t, "#34d399", legacy.EventColorPositive)
	require.Equal(t, "#f59e0b", legacy.EventColorActionable)
	require.Equal(t, "#ef4444", legacy.EventColorMod)

	// Explicit false / 0 values are honored
	disabled := ParseChatTTSOverlayStyle(`{"eventTypeColors":false,"eventTintOpacity":0,"platformRowColors":true,"platformBgTwitch":"#221144"}`)
	require.False(t, disabled.EventTypeColors)
	require.Equal(t, 0.0, disabled.EventTintOpacity)
	require.True(t, disabled.PlatformRowColors)
	require.Equal(t, "#221144", disabled.PlatformBgTwitch)

	disabledCSS := disabled.GenerateCSS()
	require.Contains(t, disabledCSS, ".msg.plat-twitch { background: rgba(34, 17, 68, 0.86) !important; }")
	require.NotContains(t, disabledCSS, ".msg.ev-positive")

	// Platform backgrounds + event type colors cascade order + border-less stripe preservation + combined plat+ev blend
	both := ParseChatTTSOverlayStyle(`{
		"platformRowColors":true,
		"eventTypeColors":true,
		"eventTintOpacity":25,
		"showCardBorders":false,
		"eventColorPositive":"#ff0044"
	}`)
	bothCSS := both.GenerateCSS()
	platIdx := strings.Index(bothCSS, ".msg.plat-twitch")
	noBorderIdx := strings.Index(bothCSS, "border-color: transparent !important; box-shadow: none !important;")
	evIdx := strings.Index(bothCSS, ".msg.ev-positive")
	platEvIdx := strings.Index(bothCSS, ".msg.plat-twitch.ev-positive")
	require.Greater(t, platIdx, -1)
	require.Greater(t, noBorderIdx, -1)
	require.Greater(t, evIdx, platIdx, "event rules must follow platform background rules")
	require.Greater(t, evIdx, noBorderIdx, "event left accent stripe must follow borderless reset rule")
	require.Greater(t, platEvIdx, evIdx, "combined platform+event tint rule must follow base event rule")
	require.Contains(t, bothCSS, "border-left: 3px solid #ff0044 !important;")
	require.Contains(t, bothCSS, ".msg.plat-twitch.ev-positive { background: rgba(")

	// Per-platform event colors override global event accents when eventColorsByPlatform is true,
	// falling back per-field to global colors and preserving global mode when disabled.
	byPlat := ParseChatTTSOverlayStyle(`{
		"eventTypeColors":true,
		"eventColorsByPlatform":true,
		"eventTintOpacity":25,
		"eventColorPositive":"#34d399",
		"platformEventColors":{
			"twitch":{"positive":"#9146ff"},
			"youtube":{"actionable":"#ff000080"},
			"unknown":{"positive":"#123456"}
		}
	}`)
	require.True(t, byPlat.EventColorsByPlatform)
	_, hasUnknown := byPlat.PlatformEventColors["unknown"]
	require.False(t, hasUnknown)

	posTw, ok := byPlat.EventAccentForPlatform("twitch", "follow")
	require.True(t, ok)
	require.Equal(t, "#9146ff", posTw)

	posYt, ok := byPlat.EventAccentForPlatform("youtube", "follow")
	require.True(t, ok)
	require.Equal(t, "#34d399", posYt)

	actYt, ok := byPlat.EventAccentForPlatform("youtube", "redemption")
	require.True(t, ok)
	require.Equal(t, "#ff000080", actYt)

	byPlatCSS := byPlat.GenerateCSS()
	require.Contains(t, byPlatCSS, ".msg.plat-twitch.ev-positive { background: rgba(")
	require.Contains(t, byPlatCSS, "border-left: 3px solid #9146ff !important;")
	require.Contains(t, byPlatCSS, "border-left: 3px solid #ff000080 !important;")

	byPlat.PlatformRowColors = true
	byPlat.PlatformBgTwitch = "#221144"
	byPlatWithBgCSS := byPlat.GenerateCSS()
	require.Contains(t, byPlatWithBgCSS, ".msg.plat-twitch.ev-positive { background: rgba(62, 30, 115, 0.94) !important;")

	byPlat.EventColorsByPlatform = false
	globalTw, ok := byPlat.EventAccentForPlatform("twitch", "follow")
	require.True(t, ok)
	require.Equal(t, "#34d399", globalTw)
}
