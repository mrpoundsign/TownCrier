//go:build docshots

package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/kick"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
	"github.com/mrpoundsign/TownCrier/pkg/queue"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// docShotsRefTime pins all displayed timestamps so repeated docshot runs are pixel-identical.
var docShotsRefTime = time.Date(2026, 3, 15, 14, 42, 0, 0, time.Local)

type docShotsFixture struct {
	tmpDir     string
	appObj     fyne.App
	session    *app.Session
	mw         *MainWindow
	emoteCache *EmoteCache
	logMgr     *eventlog.Manager
	sqlStore   *eventlog.SQLiteBackend
}

func (f *docShotsFixture) close(t *testing.T) {
	t.Helper()
	if f.mw != nil {
		if f.mw.hotkeyMgr != nil {
			f.mw.hotkeyMgr.Close()
		}
		if f.mw.modeHotkeyMgr != nil {
			f.mw.modeHotkeyMgr.Close()
		}
		f.mw.Window.Close()
	}
	if f.emoteCache != nil {
		f.emoteCache.Close()
	}
	if f.session != nil {
		_ = f.session.Close()
	}
	if f.logMgr != nil {
		_ = f.logMgr.Close()
	}
	if f.sqlStore != nil {
		_ = f.sqlStore.Close()
	}
	if f.appObj != nil {
		f.appObj.Quit()
	}
	tts.SetCustomVoiceBlends(nil)
}

func newDocShotsConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.WindowWidth = 1280
	cfg.WindowHeight = 880

	cfg.TTS.Enabled = true
	cfg.TTS.OutputMode = config.TTSModeAlwaysOn
	cfg.TTS.Preset = tts.PresetCustom
	cfg.TTS.EnabledModels = []string{tts.ModelSupertonic, tts.ModelKokoro}
	cfg.TTS.ModelFamily = tts.ModelSupertonic
	cfg.TTS.UseGPU = true
	cfg.TTS.NumThreads = 4
	cfg.TTS.IdleUnloadMinutes = 15
	cfg.TTS.CustomBlends = []config.CustomVoiceBlend{
		{
			ID:      "kokoro_blend:warm_narrator",
			Name:    "Warm Narrator",
			Family:  tts.ModelKokoro,
			VoiceA:  "af_bella",
			VoiceB:  "am_adam",
			WeightB: 0.30,
			Gender:  "f",
		},
		{
			ID:      "supertonic_blend:calm_co_host",
			Name:    "Calm Co-Host",
			Family:  tts.ModelSupertonic,
			VoiceA:  "supertonic:f1",
			VoiceB:  "supertonic:m2",
			WeightB: 0.35,
			Gender:  "n",
		},
	}

	cfg.Audio.DeviceID = "mock-vb-cable"
	cfg.Audio.DeviceName = "VB-Cable Input (VB-Audio Virtual Cable)"
	cfg.Audio.Volume = 0.85
	cfg.Audio.MicGateMode = config.MicGateModeDuck
	cfg.Audio.MicDeviceID = "mock-shure-mv7"
	cfg.Audio.MicDeviceName = "Shure MV7 USB Microphone"
	cfg.Audio.MicThresholdDB = -34.0
	cfg.Audio.MicDuckLevel = 0.20
	cfg.Audio.MicReleaseMs = 600

	cfg.Logging.Enabled = true
	cfg.Logging.ChatRetentionDays = 30
	cfg.Logging.EventRetentionDays = 90
	cfg.Logging.LiveLogs = []config.LiveLogPreset{
		{
			ID:          "default-latest-session",
			Name:        "Latest Session",
			SessionMode: "latest",
			HideBots:    true,
			ShowSummary: true,
			Platform:    platformOptionAll,
			EventType:   eventTypeAll,
			Outcome:     outcomeLabelAll,
		},
		{
			ID:          "default-all-events",
			Name:        "All Events",
			SessionMode: "all",
			HideBots:    true,
			ShowSummary: true,
			Platform:    platformOptionAll,
			EventType:   eventTypeAll,
			Outcome:     outcomeLabelAll,
		},
		{
			ID:          "preset-alerts-paid",
			Name:        "Alerts & Paid Only",
			SessionMode: "latest",
			HideBots:    true,
			ShowSummary: true,
			Platform:    platformOptionAll,
			EventType:   eventTypeAlertsOnly,
			Outcome:     outcomeLabelAll,
			ChatScale:   115,
		},
	}

	cfg.WebSocket.Enabled = true
	cfg.WebSocket.Host = config.DefaultWebSocketHost
	cfg.WebSocket.OverlayHost = config.DefaultWebSocketHost
	cfg.WebSocket.Port = config.DefaultWebSocketPort
	cfg.WebSocket.TTSOverlayEnabled = true
	cfg.WebSocket.ChatOverlayEnabled = true
	cfg.WebSocket.SubtitlesOverlayEnabled = true
	cfg.WebSocket.ChatOverlayPresetID = "default-latest-session"
	cfg.WebSocket.ChatOverlayShowSummary = true
	cfg.WebSocket.ChatOverlayFadeSeconds = 30

	cfg.Bots.IgnoreBroadcaster = true

	cfg.Translation.Enabled = true
	cfg.Translation.TargetLang = "en"
	cfg.Translation.MinConfidence = 0.65
	cfg.Translation.PlayChimeBeforeSpeak = true
	cfg.Translation.RoutingMode = config.TranslationRoutingPriority
	cfg.Translation.IgnorePhrases = []string{"gg", "lol", "[pog,poggers]", "bruh"}
	cfg.Translation.Providers = []config.TranslationProviderEntry{
		{
			Provider:     config.TranslationProviderMyMemory,
			Enabled:      true,
			ContactEmail: "streamer@example.com",
		},
		{
			Provider: config.TranslationProviderDeepL,
			Enabled:  true,
		},
		{
			Provider: config.TranslationProviderGoogle,
			Enabled:  false,
		},
		{
			Provider:    config.TranslationProviderLibreTranslate,
			Enabled:     false,
			EndpointURL: config.DefaultLibreTranslateURL,
		},
		{
			Provider:    config.TranslationProviderOllama,
			Enabled:     false,
			EndpointURL: config.DefaultOllamaURL,
			Model:       config.DefaultOllamaModel,
		},
	}

	vdEnabled := true
	wakeSound := true
	cfg.VoiceDetection = config.VoiceDetectionConfig{
		Enabled:          &vdEnabled,
		WakeWord:         "hey crier, octothorpe",
		WakeWindowSec:    8,
		WakeSoundEnabled: &wakeSound,
		ResponseVoiceID:  "supertonic:f1",
		ResponseSpeed:    1.0,
	}

	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.ModelFamily = "whisper_small"
	cfg.VoiceSubtitles.ComputeDevice = stt.ComputeDeviceIGPU
	cfg.VoiceSubtitles.UseGPU = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"en", "es", "ja"}

	cfg.Plugins.Enabled = true

	cfg.GlobalChatRules.DefaultVoice = "supertonic:f1"
	cfg.GlobalChatRules.DefaultSpeed = 1.0

	setPlatform := func(id, account string) {
		p := cfg.Platforms[id]
		p.Enabled = true
		p.EverEnabled = true
		p.AccountName = account
		cfg.Platforms[id] = p
	}
	setPlatform("twitch", "PixelStreamer")
	setPlatform("youtube", "@PixelStreamer")
	setPlatform("tiktok", "@pixelstreamer")
	setPlatform("kick", "pixelstreamer")

	cfg.Viewers = map[string]config.ViewerConfig{
		config.ViewerKey("twitch", "therealpixelknight_ttv"): {
			Platform: "twitch",
			UserID:   "therealpixelknight_ttv",
			Accounts: []config.ViewerAccount{
				{Platform: "twitch", UserID: "therealpixelknight_ttv"},
				{Platform: "youtube", UserID: "TheRealPixelKnightYT"},
			},
			Voice:    "af_bella",
			Speed:    1.05,
			Nickname: "PixelKnight",
		},
		config.ViewerKey("youtube", "soren_dev"): {
			Platform: "youtube",
			UserID:   "soren_dev",
			Voice:    "supertonic:m2",
			Speed:    0.95,
		},
		config.ViewerKey("kick", "commandcentermoderator"): {
			Platform: "kick",
			UserID:   "commandcentermoderator",
			Voice:    "am_adam",
			Speed:    1.0,
			Allowed:  true,
		},
		config.ViewerKey("twitch", "mira_k"): {
			Platform: "twitch",
			UserID:   "mira_k",
			Voice:    "supertonic:f2",
			Speed:    1.10,
			Nickname: "Mira",
		},
		config.ViewerKey("twitch", "spam_troll_99"): {
			Platform: "twitch",
			UserID:   "spam_troll_99",
			Voice:    "supertonic:m1",
			Speed:    1.0,
			Ignored:  true,
		},
	}

	cfg.Bot = config.BotAutomationConfig{
		Enabled: true,
		Queues: []config.BotQueueDef{
			{ID: "default", Name: "Default (Blocking)", Blocking: true, MaxPending: 64},
			{ID: "concurrent", Name: "Concurrent (Instant)", Blocking: false, MaxPending: 128},
		},
		OBS: config.BotOBSConfig{
			Enabled:       true,
			AutoReconnect: true,
			Host:          config.DefaultOBSHost,
			Port:          config.DefaultOBSPort,
		},
		Variables: []config.BotVariableDef{
			{Name: "session_subs", Scope: "session", Kind: "int", DefaultValue: "14"},
			{Name: "shoutout_count", Scope: "global", Kind: "int", DefaultValue: "42"},
			{Name: "current_goal", Scope: "global", Kind: "string", DefaultValue: "Boss Rush No-Hit"},
			{Name: "hype_streak", Scope: "session", Kind: "int", DefaultValue: "3"},
			{Name: "vip_streamers", Scope: "global", Kind: "list", DefaultValue: `["PixelKnight","MiraK"]`},
			{Name: "shouted_out", Scope: "session", Kind: "list", DefaultValue: `["PixelKnight"]`},
		},
		Actions: []config.BotActionDef{
			{
				ID:      "act-zoom-drama",
				Name:    "Zoom Dramatic Camera",
				Group:   "OBS & Scenes",
				Enabled: true,
				QueueID: "default",
				SubActions: []config.BotSubActionDef{
					{
						ID:            "sa-zoom-1",
						Kind:          "obs",
						Enabled:       true,
						OBSOperation:  "zoom_source",
						OBSScene:      "Gaming",
						OBSSource:     "Webcam",
						OBSZoomFactor: 1.6,
					},
					{
						ID:      "sa-zoom-2",
						Kind:    "delay",
						Enabled: true,
						DelayMs: 2500,
					},
					{
						ID:           "sa-zoom-3",
						Kind:         "obs",
						Enabled:      true,
						OBSOperation: "reset_transform",
						OBSScene:     "Gaming",
						OBSSource:    "Webcam",
					},
					{
						ID:      "sa-zoom-4",
						Kind:    "speak_tts",
						Enabled: true,
						Text:    "Zooming in for maximum drama!",
						VoiceID: "supertonic:m4",
						Speed:   1.0,
					},
				},
			},
			{
				ID:      "act-sub-celebration",
				Name:    "New Sub Celebration",
				Group:   "Community & Shoutouts",
				Enabled: true,
				QueueID: "default",
				SubActions: []config.BotSubActionDef{
					{
						ID:      "sa-sub-1",
						Kind:    "inc_var",
						Enabled: true,
						Scope:   "global_ephemeral",
						Key:     "session_subs",
						Delta:   1,
					},
					{
						ID:       "sa-sub-2",
						Kind:     "if_else",
						Enabled:  true,
						LHS:      "%obs.scene%",
						Operator: "eq",
						RHS:      "Gaming",
						ThenSubActions: []config.BotSubActionDef{
							{
								ID:           "sa-sub-2a",
								Kind:         "obs",
								Enabled:      true,
								OBSOperation: "set_source_visible",
								OBSScene:     "Gaming",
								OBSSource:    "Confetti Overlay",
								OBSVisible:   true,
							},
						},
					},
					{
						ID:       "sa-sub-3",
						Kind:     "send_chat",
						Enabled:  true,
						Platform: "twitch",
						Text:     "Welcome %user% to the Pixel Crew! Sub #%session.session_subs%",
					},
				},
			},
			{
				ID:      "act-brb-switch",
				Name:    "BRB Scene Switch",
				Group:   "OBS & Scenes",
				Enabled: true,
				QueueID: "concurrent",
				SubActions: []config.BotSubActionDef{
					{
						ID:           "sa-brb-1",
						Kind:         "obs",
						Enabled:      true,
						OBSOperation: "set_scene",
						OBSScene:     "Be Right Back",
					},
					{
						ID:           "sa-brb-2",
						Kind:         "obs",
						Enabled:      true,
						OBSOperation: "set_mute",
						OBSInput:     "Mic/Aux",
						OBSMuted:     true,
					},
					{
						ID:      "sa-brb-3",
						Kind:    "speak_tts",
						Enabled: true,
						Text:    "Stepping away for two minutes!",
						VoiceID: "supertonic:f1",
						Speed:   1.0,
					},
					{
						ID:             "sa-brb-4",
						Kind:           "run_action",
						Enabled:        true,
						TargetActionID: "act-zoom-drama",
					},
					{
						ID:        "sa-brb-5",
						Kind:      "file_io",
						Enabled:   true,
						Operation: "append_line",
						FilePath:  "vip_log.txt",
						Text:      "%user% triggered BRB",
						Value:     "0",
						SaveVar:   "lastLine",
					},
				},
			},
			{
				ID:      "act-add-streamer",
				Name:    "Add Verified Streamer",
				Group:   "Community & Shoutouts",
				Enabled: true,
				QueueID: "default",
				Variables: []config.BotVariableDef{
					{Name: "status_note", Scope: "action", Kind: "string", DefaultValue: "verified"},
				},
				TestArgs: map[string]string{
					"arg0": "@PixelKnight",
					"user": "Mod_Alex",
				},
				SubActions: []config.BotSubActionDef{
					{
						ID:        "sa-add-1",
						Kind:      "platform_action",
						Enabled:   true,
						Platform:  "twitch",
						Operation: "lookup_user",
						Target:    "%targetUser%",
					},
					{
						ID:       "sa-add-2",
						Kind:     "if_else",
						Enabled:  true,
						LHS:      "%lookupExists%",
						Operator: "eq",
						RHS:      "false",
						ThenSubActions: []config.BotSubActionDef{
							{ID: "sa-add-2b", Kind: "break", Enabled: true},
						},
					},
					{
						ID:        "sa-add-3",
						Kind:      "set_var",
						Enabled:   true,
						Scope:     "global_persistent",
						Key:       "vip_streamers",
						VarKind:   "list",
						ValueMode: "list_add_unique",
						Value:     "%lookupUser%",
					},
					{
						ID:       "sa-add-4",
						Kind:     "send_chat",
						Enabled:  true,
						Platform: "twitch",
						Text:     "Added @%lookupDisplayName% to VIP shoutouts!",
					},
				},
			},
		},
		Commands: []config.BotCommandDef{
			{
				ID:                "cmd-lurk",
				Name:              "Lurk Greeting",
				Enabled:           true,
				Trigger:           "!lurk",
				MatchMode:         "prefix",
				ConsumeTTS:        true,
				GlobalCooldownSec: 5,
				UserCooldownSec:   30,
				ActionID:          "act-sub-celebration",
			},
			{
				ID:                "cmd-so",
				Name:              "Streamer Shoutout",
				Enabled:           true,
				Trigger:           "!so",
				Aliases:           []string{"!shoutout"},
				MatchMode:         "prefix",
				AllowedRoles:      []string{"broadcaster", "mod"},
				GlobalCooldownSec: 10,
				ActionID:          "act-sub-celebration",
			},
			{
				ID:                "cmd-discord",
				Name:              "Discord Link",
				Enabled:           true,
				Trigger:           "!discord",
				MatchMode:         "exact",
				ConsumeTTS:        true,
				GlobalCooldownSec: 15,
				ActionID:          "act-brb-switch",
			},
		},
		VoiceCommands: []config.BotVoiceCommandDef{
			{
				ID:          "vc-zoom",
				Name:        "Dramatic Zoom",
				Enabled:     true,
				Phrase:      "zoom in",
				MatchMode:   "phonetic",
				CooldownSec: 5,
				ActionID:    "act-zoom-drama",
			},
			{
				ID:          "vc-brb",
				Name:        "BRB Mode",
				Enabled:     true,
				Phrase:      "be right back",
				MatchMode:   "contains",
				CooldownSec: 10,
				ActionID:    "act-brb-switch",
			},
			{
				ID:             "vc-mute",
				Name:           "Emergency Mic Mute",
				Enabled:        true,
				Phrase:         "mute my mic",
				MatchMode:      "exact",
				IgnoreWakeWord: true,
				CooldownSec:    3,
				ActionID:       "act-brb-switch",
			},
		},
		Triggers: []config.BotTriggerDef{
			{
				ID:        "trig-sub",
				Name:      "Twitch New Sub",
				Enabled:   true,
				Source:    "platform_event",
				EventKind: "sub",
				Platform:  "twitch",
				ActionID:  "act-sub-celebration",
			},
			{
				ID:        "trig-superchat",
				Name:      "YouTube Super Chat >= $5",
				Enabled:   true,
				Source:    "platform_event",
				EventKind: "super_chat",
				Platform:  "youtube",
				MinAmount: 5,
				ActionID:  "act-zoom-drama",
			},
			{
				ID:        "trig-obs-scene",
				Name:      "OBS Scene -> Just Chatting",
				Enabled:   true,
				Source:    "obs_event",
				EventKind: "scene_changed",
				ActionID:  "act-brb-switch",
			},
		},
		Timers: []config.BotTimerDef{
			{
				ID:              "timer-discord",
				Name:            "Discord & Community Reminder",
				Enabled:         true,
				IntervalSeconds: 900,
				LiveOnly:        true,
				MinChatLines:    15,
				ActionID:        "act-sub-celebration",
			},
			{
				ID:              "timer-hydrate",
				Name:            "Hydration Check",
				Enabled:         true,
				IntervalSeconds: 1800,
				LiveOnly:        true,
				MinChatLines:    10,
				ActionID:        "act-zoom-drama",
			},
		},
	}

	return cfg
}

func createStubModelFiles(t *testing.T, kokoroDir, sttDir string) {
	t.Helper()
	writeStub := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte("stub"), 0o644); err != nil {
			t.Fatalf("write stub %s: %v", path, err)
		}
	}

	// Kokoro (FP32 GPU + INT8 CPU + shared assets; 4-byte voices.bin avoids legacy v0.19 heuristic)
	for _, f := range []string{"model.int8.onnx", "model.onnx", "voices.bin", "tokens.txt"} {
		writeStub(filepath.Join(kokoroDir, f))
	}
	if err := os.MkdirAll(filepath.Join(kokoroDir, "espeak-ng-data"), 0o755); err != nil {
		t.Fatalf("mkdir espeak-ng-data: %v", err)
	}

	// Supertonic INT8
	supertonicDir := tts.ModelFamilyDir(kokoroDir, tts.ModelSupertonic)
	for _, f := range []string{
		"duration_predictor.int8.onnx",
		"text_encoder.int8.onnx",
		"vector_estimator.int8.onnx",
		"vocoder.int8.onnx",
		"tts.json",
		"unicode_indexer.bin",
		"voice.bin",
	} {
		writeStub(filepath.Join(supertonicDir, f))
	}

	// STT Silero VAD + Whisper Small GGML
	writeStub(stt.VadModelPath(sttDir))
	ggmlPath, err := stt.GGMLModelPath(sttDir, "whisper_small")
	if err != nil {
		t.Fatalf("GGMLModelPath: %v", err)
	}
	writeStub(ggmlPath)
}

func createStubNativePlugin(t *testing.T, basePluginsDir string) {
	t.Helper()
	plugDir := filepath.Join(basePluginsDir, "native", "crowddj")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	for _, bin := range []string{"crowddj", "crowddj.exe"} {
		if err := os.WriteFile(filepath.Join(plugDir, bin), []byte("stub-native-binary"), 0o755); err != nil {
			t.Fatalf("write stub plugin binary %s: %v", bin, err)
		}
	}
	manifest := map[string]any{
		"uuid":        "com.github.mrpoundsign.crowddj",
		"name":        "CrowdDJ Companion",
		"version":     "1.2.0",
		"author":      "mrpoundsign",
		"description": "Viewer song request queue, Spotify/YouTube playback bridge, and OBS Now-Playing widget.",
		"binaries": map[string]string{
			"windows/amd64": "crowddj.exe",
			"linux/amd64":   "crowddj",
			"darwin/amd64":  "crowddj",
			"darwin/arm64":  "crowddj",
		},
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("marshal plugin manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "plugin.json"), raw, 0o644); err != nil {
		t.Fatalf("write plugin.json: %v", err)
	}
}

func seedDocShotsEvents(t *testing.T, sqlStore *eventlog.SQLiteBackend) {
	t.Helper()
	ctx := context.Background()
	now := docShotsRefTime.UTC()

	sessRow, err := sqlStore.StartSession(ctx, now.Add(-47*time.Minute), "twitch", "pixelstreamer")
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if err := sqlStore.AddSessionPlatform(ctx, sessRow.ID, "youtube", "@PixelStreamer"); err != nil {
		t.Fatalf("AddSessionPlatform youtube: %v", err)
	}
	if err := sqlStore.AddSessionPlatform(ctx, sessRow.ID, "kick", "pixelstreamer"); err != nil {
		t.Fatalf("AddSessionPlatform kick: %v", err)
	}

	entries := []*eventlog.Entry{
		{
			ID:            "doc-ev-14",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-7 * time.Minute),
			UpdatedAt:     now.Add(-7 * time.Minute),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "chat",
			UserID:        "u-alex",
			UserName:      "therealpixelknight_ttv",
			DisplayName:   "TheRealPixelKnight_TTV",
			Roles:         []string{"subscriber"},
			RawText:       "Let's gooo! First try on Phase 3!",
			VoiceID:       "af_bella",
			Speed:         1.05,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-15",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-5*time.Minute - 15*time.Second),
			UpdatedAt:     now.Add(-5*time.Minute - 15*time.Second),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "chat",
			UserID:        "u-alex",
			UserName:      "therealpixelknight_ttv",
			DisplayName:   "TheRealPixelKnight_TTV",
			Roles:         []string{"subscriber"},
			RawText:       "Audio ducking kicked in right on cue, sounds super clean.",
			VoiceID:       "af_bella",
			Speed:         1.05,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-9",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-6*time.Minute - 30*time.Second),
			UpdatedAt:     now.Add(-6*time.Minute - 30*time.Second),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "cheer",
			IsPaidOrEvent: true,
			UserID:        "u-haru",
			UserName:      "haru_synth",
			DisplayName:   "HaruSynth",
			Roles:         []string{"subscriber"},
			RawText:       "Cheer500 Hype for the final stage attempt!",
			Amount:        500,
			Currency:      "Bits",
			VoiceID:       "supertonic:m1",
			Speed:         1.0,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-10",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-6 * time.Minute),
			UpdatedAt:     now.Add(-6 * time.Minute),
			Platform:      "youtube",
			Channel:       "@PixelStreamer",
			Kind:          "follow",
			IsPaidOrEvent: true,
			UserID:        "u-lena",
			UserName:      "lena_r",
			DisplayName:   "LenaR",
			RawText:       "New channel member joined!",
			VoiceID:       "af_bella",
			Speed:         1.0,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-11",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-5*time.Minute - 30*time.Second),
			UpdatedAt:     now.Add(-5*time.Minute - 30*time.Second),
			Platform:      "kick",
			Channel:       "pixelstreamer",
			Kind:          "chat",
			UserID:        "u-tomas",
			UserName:      "tomas_fps",
			DisplayName:   "TomasFPS",
			RawText:       "Subtitles look super clean at 100% scale.",
			VoiceID:       "supertonic:m3",
			Speed:         1.0,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-12",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-5 * time.Minute),
			UpdatedAt:     now.Add(-5 * time.Minute),
			Platform:      "tiktok",
			Channel:       "@pixelstreamer",
			Kind:          "chat",
			UserID:        "u-aria",
			UserName:      "aria_ch",
			DisplayName:   "AriaCH",
			RawText:       "Love the dual EN/ES captions on stream!",
			VoiceID:       "supertonic:f3",
			Speed:         1.0,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-13",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-4*time.Minute - 30*time.Second),
			UpdatedAt:     now.Add(-4*time.Minute - 30*time.Second),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "chat",
			UserID:        "u-kairo",
			UserName:      "kairo_vfx",
			DisplayName:   "KairoVFX",
			RawText:       "Check out my promo link for free followers!",
			VoiceID:       "",
			Speed:         1.0,
			PassedFilters: false,
			Spoken:        false,
			Outcome:       eventlog.OutcomeDroppedReadRules,
		},
		{
			ID:            "doc-ev-1",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-4 * time.Minute),
			UpdatedAt:     now.Add(-4 * time.Minute),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "chat",
			UserID:        "u-mira",
			UserName:      "mira_k",
			DisplayName:   "MiraK",
			Roles:         []string{"vip"},
			RawText:       "Wait did that parry actually frame-cancel the laser?!",
			VoiceID:       "supertonic:f2",
			Speed:         1.10,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-2",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-3*time.Minute - 30*time.Second),
			UpdatedAt:     now.Add(-3*time.Minute - 30*time.Second),
			Platform:      "youtube",
			Channel:       "@PixelStreamer",
			Kind:          "super_chat",
			IsPaidOrEvent: true,
			UserID:        "u-soren",
			UserName:      "soren_dev",
			DisplayName:   "SorenDev",
			Roles:         []string{"subscriber"},
			RawText:       "Cleanest boss rush run all week, keep pushing!",
			Amount:        10.00,
			Currency:      "USD",
			VoiceID:       "supertonic:m2",
			Speed:         0.95,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:             "doc-ev-3",
			SessionID:      sessRow.ID,
			CreatedAt:      now.Add(-3 * time.Minute),
			UpdatedAt:      now.Add(-3 * time.Minute),
			Platform:       "twitch",
			Channel:        "#pixelstreamer",
			Kind:           "chat",
			UserID:         "u-mateo",
			UserName:       "mateo_gg",
			DisplayName:    "MateoGG",
			RawText:        "¡Qué jugada tan increíble!",
			TranslatedText: "What an incredible play!",
			SourceLang:     "es",
			SpokenText:     "What an incredible play!",
			VoiceID:        "supertonic:m1",
			Speed:          1.0,
			PassedFilters:  true,
			Spoken:         true,
			Outcome:        eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-4",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-2*time.Minute - 15*time.Second),
			UpdatedAt:     now.Add(-2*time.Minute - 15*time.Second),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "sub",
			IsPaidOrEvent: true,
			UserID:        "u-kaia",
			UserName:      "countessvonstreamington",
			DisplayName:   "CountessVonStreamington",
			Roles:         []string{"subscriber"},
			RawText:       "Subscribed at Tier 1!",
			SubTier:       "Tier 1",
			Months:        6,
			VoiceID:       "af_bella",
			Speed:         1.0,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-5",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-90 * time.Second),
			UpdatedAt:     now.Add(-90 * time.Second),
			Platform:      "kick",
			Channel:       "pixelstreamer",
			Kind:          "chat",
			UserID:        "u-neon",
			UserName:      "commandcentermoderator",
			DisplayName:   "CommandCenterModerator",
			Roles:         []string{"mod"},
			RawText:       "Remember to hydrate! Sound mix is super crisp today.",
			VoiceID:       "am_adam",
			Speed:         1.0,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-6",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-60 * time.Second),
			UpdatedAt:     now.Add(-60 * time.Second),
			Platform:      "tiktok",
			Channel:       "@pixelstreamer",
			Kind:          "gift",
			IsPaidOrEvent: true,
			UserID:        "u-yuki",
			UserName:      "yuki_pixel",
			DisplayName:   "YukiPixel",
			RawText:       "Sent 5x Galaxy Rose!",
			ItemName:      "Galaxy Rose",
			Count:         5,
			VoiceID:       "supertonic:f3",
			Speed:         1.0,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-7",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-35 * time.Second),
			UpdatedAt:     now.Add(-35 * time.Second),
			Platform:      "youtube",
			Channel:       "@PixelStreamer",
			Kind:          "chat",
			UserID:        "u-devon",
			UserName:      "cyberpunksynthwavedev",
			DisplayName:   "CyberpunkSynthwaveDev",
			RawText:       "Voice zoom command timed right on the finisher was comedy gold.",
			VoiceID:       "supertonic:m3",
			Speed:         1.0,
			PassedFilters: true,
			Spoken:        true,
			Outcome:       eventlog.OutcomeSpoken,
		},
		{
			ID:            "doc-ev-8",
			SessionID:     sessRow.ID,
			CreatedAt:     now.Add(-10 * time.Second),
			UpdatedAt:     now.Add(-10 * time.Second),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "chat",
			UserID:        "u-alex",
			UserName:      "therealpixelknight_ttv",
			DisplayName:   "TheRealPixelKnight_TTV",
			Roles:         []string{"subscriber"},
			RawText:       "That boss fight comeback was unreal!",
			VoiceID:       "af_bella",
			Speed:         1.05,
			PassedFilters: true,
			Spoken:        false,
			Outcome:       eventlog.OutcomeQueued,
		},
	}

	for _, ev := range entries {
		if err := sqlStore.Append(ctx, ev); err != nil {
			t.Fatalf("Append %s: %v", ev.ID, err)
		}
	}
}

func newDocShotsFixture(t *testing.T) *docShotsFixture {
	t.Helper()
	tmpDir := t.TempDir()

	stt.SetGPUDeviceEnumerator(func() ([]stt.GPUDevice, error) {
		return []stt.GPUDevice{
			{
				GPUIndex:      0,
				VKIndex:       0,
				Name:          "AMD Radeon(TM) Graphics",
				Description:   "AMD Radeon(TM) Graphics",
				Type:          "igpu",
				MemoryFreeMB:  1800,
				MemoryTotalMB: 2048,
			},
			{
				GPUIndex:      1,
				VKIndex:       1,
				Name:          "NVIDIA GeForce RTX 4070",
				Description:   "NVIDIA GeForce RTX 4070",
				Type:          "dgpu",
				MemoryFreeMB:  11200,
				MemoryTotalMB: 12288,
			},
		}, nil
	})
	t.Cleanup(func() {
		stt.SetGPUDeviceEnumerator(nil)
	})

	cfg := newDocShotsConfig()
	store, err := config.NewFileStore(config.TestLocations(tmpDir))
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	if saveErr := store.Save(cfg); saveErr != nil {
		t.Fatalf("store.Save: %v", saveErr)
	}

	sqlStore, err := eventlog.NewSQLiteBackend(filepath.Join(tmpDir, "events.db"))
	if err != nil {
		t.Fatalf("NewSQLiteBackend: %v", err)
	}
	seedDocShotsEvents(t, sqlStore)

	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{
		ChatRetentionDays:  30,
		EventRetentionDays: 90,
		Now:                docShotsRefTime.UTC(),
	}, sqlStore)
	logMgr.SetEnabled(true)

	secretStore := secrets.NewMemoryStore()
	_ = secretStore.Set(config.SecretWebSocketAuthToken, "docshot-obs-token-0123456789abcdef")
	_ = secretStore.Set(twitch.SecretTwitchUserID, "123456")
	_ = secretStore.Set(twitch.SecretTwitchUserLogin, "pixelstreamer")
	_ = secretStore.Set(twitch.SecretTwitchDisplayName, "PixelStreamer")

	session := app.NewSession(cfg, secretStore, store)
	session.SetEventLogger(logMgr)
	if session.TwitchOAuth() != nil {
		_ = session.TwitchOAuth().SaveTokens(&twitch.TokenResponse{
			AccessToken:  "docshot-twitch-token",
			RefreshToken: "docshot-twitch-refresh",
			ExpiresIn:    86400,
			Scope:        twitch.DefaultTwitchScopes,
		})
	}
	if session.YouTubeOAuth() != nil {
		_ = session.YouTubeOAuth().SaveToken(&youtube.TokenData{
			AccessToken:   "docshot-youtube-token",
			RefreshToken:  "docshot-youtube-refresh",
			ExpiresAt:     time.Now().Add(24 * time.Hour),
			ChannelID:     "UCpixelstreamer",
			ChannelTitle:  "PixelStreamer",
			ChannelHandle: "@PixelStreamer",
		})
	}
	if session.KickOAuth() != nil {
		_ = session.KickOAuth().SaveToken(&kick.TokenData{
			AccessToken:       "docshot-kick-token",
			RefreshToken:      "docshot-kick-refresh",
			ExpiresAt:         time.Now().Add(24 * time.Hour),
			BroadcasterUserID: 424242,
			Slug:              "pixelstreamer",
			Username:          "PixelStreamer",
		})
	}

	kokoroDir := filepath.Join(tmpDir, "models", "kokoro")
	sttDir := filepath.Join(tmpDir, "models", "stt")
	createStubModelFiles(t, kokoroDir, sttDir)

	appObj := test.NewApp()
	mw := NewMainWindow(appObj, session)
	session.SetOnOBSStatus(nil)
	if be := session.BotEngine(); be != nil && be.OBSClient() != nil {
		be.OBSClient().Disconnect()
	}

	emoteCache := NewEmoteCache(filepath.Join(tmpDir, "emotes"), nil)
	mw.dashboardTab.SetEmoteCache(emoteCache)
	mw.chatLogsTab.SetEmoteCache(emoteCache)

	mw.settingsTab.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{
			{ID: "mock-vb-cable", Name: "VB-Cable Input (VB-Audio Virtual Cable)", IsDefault: false},
			{ID: "mock-speakers", Name: "Speakers (Realtek High Definition Audio)", IsDefault: true},
		}, nil
	})
	mw.settingsTab.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{
			{ID: "mock-shure-mv7", Name: "Shure MV7 USB Microphone", IsDefault: true},
			{ID: "mock-headset", Name: "SteelSeries Arctis Mic", IsDefault: false},
		}, nil
	})
	mw.settingsTab.SetNetworkInterfaceEnumerator(func() []ws.NetworkInterface {
		return nil
	})
	mw.settingsTab.SetModelDir(kokoroDir)
	mw.settingsTab.SetSTTModelDir(sttDir)
	mw.EnsureSettingsBuilt()
	mw.settingsTab.EnsureAllTabsBuilt()
	mw.settingsTab.refreshDeviceList()
	mw.settingsTab.refreshCaptureDeviceList()
	if srv := session.WSServer(); srv != nil {
		_ = srv.Stop()
	}
	mw.settingsTab.refreshListenSelectOptions()
	mw.settingsTab.refreshOverlayHostSelectOptions()
	mw.settingsTab.refreshWSStatusLabel()
	mw.settingsTab.refreshVoiceSubtitleModelStatus()
	if mw.settingsTab.syncTTSControls != nil {
		mw.settingsTab.syncTTSControls()
	} else if mw.settingsTab.refreshPackLabels != nil {
		mw.settingsTab.refreshPackLabels()
	}

	mw.updatePlatformBadge("twitch", "connected", "#pixelstreamer")
	mw.updatePlatformBadge("youtube", "connected", "PixelStreamer Live")
	mw.updatePlatformBadge("tiktok", "waiting", "")
	mw.updatePlatformBadge("kick", "connected", "pixelstreamer")

	mw.dashboardTab.updateCurrentlySpeaking(&queue.Item{
		Event:   &chat.Event{ID: "doc-ev-8", UserName: "TheRealPixelKnight_TTV", Platform: "twitch"},
		Text:    "That boss fight comeback was unreal!",
		VoiceID: "af_bella",
		Speed:   1.05,
	})
	mw.dashboardTab.updateQueueDepth(2)
	mw.dashboardTab.RefreshLogs()

	// Seed Bot tab live voice transcript & OBS status indicators
	now := docShotsRefTime
	mw.botTab.SyncVoiceTranscript(bot.VoiceTranscriptEvent{
		Timestamp:    now.Add(-45 * time.Second),
		RawText:      "Hey Crier, zoom in!",
		Normalized:   "hey crier zoom in",
		DetectedLang: "en",
		DecodeMs:     142,
		WakeWord:     "hey crier",
		WakeState:    "same_utterance",
		Effective:    "zoom in",
		Matches: []bot.VoiceCommandMatch{
			{
				CommandID:   "vc-zoom",
				CommandName: "Dramatic Zoom",
				Phrase:      "zoom in",
				MatchMode:   "phonetic",
				ActionID:    "act-zoom-drama",
				ActionName:  "Zoom Dramatic Camera",
				MatchedText: "zoom in",
				Fired:       true,
			},
		},
		Note: "Fired 'Dramatic Zoom' -> Zoom Dramatic Camera",
	})
	mw.botTab.SyncVoiceTranscript(bot.VoiceTranscriptEvent{
		Timestamp:    now.Add(-15 * time.Second),
		RawText:      "Hey Crier",
		Normalized:   "hey crier",
		DetectedLang: "en",
		DecodeMs:     98,
		WakeWord:     "hey crier",
		WakeState:    "armed",
		Note:         "Wake word armed for 8s",
	})
	mw.botTab.updateOBSStatusBadge(obs.ClientStatus{
		State:      obs.StateConnected,
		OBSVersion: "31.0.2",
		Address:    "127.0.0.1:4455",
	})
	if mw.botTab.obsInventoryLbl != nil {
		mw.botTab.obsInventoryLbl.SetText("Discovered: 5 scenes • 4 inputs • 3 transitions • Active scene: Gaming")
	}

	// Seed Voice Subtitles preview
	if mw.settingsTab != nil && mw.settingsTab.vsTestPhraseEntry != nil {
		mw.settingsTab.vsTestPhraseEntry.SetText("Let's try that boss phase one more time!")
	}
	mw.settingsTab.SyncVoiceSubtitlePreview(ws.SubtitleEvent{
		Kind:         "subtitle",
		Timestamp:    now,
		SourceLang:   "en",
		OriginalText: "Let's try that boss phase one more time!",
		Lines: []ws.SubtitleLine{
			{Lang: "en", Label: "EN", Text: "Let's try that boss phase one more time!", IsOriginal: true},
			{Lang: "es", Label: "ES", Text: "¡Intentemos esa fase del jefe una vez más!"},
			{Lang: "ja", Label: "JA", Text: "そのボスフェーズをもう一度やってみよう！"},
		},
	})

	mw.SetStatus("Monitoring Twitch (#pixelstreamer), YouTube, and Kick • Ready.")

	mw.Window.Show()
	mw.Window.Resize(fyne.NewSize(1280, 880))

	return &docShotsFixture{
		tmpDir:     tmpDir,
		appObj:     appObj,
		session:    session,
		mw:         mw,
		emoteCache: emoteCache,
		logMgr:     logMgr,
		sqlStore:   sqlStore,
	}
}

func flushUIAndRefresh(w fyne.Window) {
	time.Sleep(120 * time.Millisecond)
	if w != nil && w.Canvas() != nil && w.Canvas().Content() != nil {
		w.Canvas().Content().Refresh()
	}
	time.Sleep(40 * time.Millisecond)
}

func captureWindowPNG(t *testing.T, w fyne.Window, outPath string) {
	t.Helper()
	flushUIAndRefresh(w)
	img := w.Canvas().Capture()
	if img == nil {
		t.Fatalf("Canvas().Capture() returned nil for %s", outPath)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png %s: %v", outPath, err)
	}
	if existing, err := os.ReadFile(outPath); err == nil {
		if bytes.Equal(existing, buf.Bytes()) {
			return
		}
		if oldImg, decErr := png.Decode(bytes.NewReader(existing)); decErr == nil && imagesEqualRGBA(oldImg, img) {
			return
		}
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(outPath), err)
	}
	if err := os.WriteFile(outPath, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write %s: %v", outPath, err)
	}
}

func imagesEqualRGBA(a, b image.Image) bool {
	if a == nil || b == nil {
		return false
	}
	ab := a.Bounds()
	bb := b.Bounds()
	if ab != bb {
		return false
	}
	for y := ab.Min.Y; y < ab.Max.Y; y++ {
		for x := ab.Min.X; x < ab.Max.X; x++ {
			r1, g1, b1, a1 := a.At(x, y).RGBA()
			r2, g2, b2, a2 := b.At(x, y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				return false
			}
		}
	}
	return true
}

func TestGenerateDocShots(t *testing.T) {
	fix := newDocShotsFixture(t)
	defer fix.close(t)

	outDir := os.Getenv("DOCSHOTS_OUT_DIR")
	if outDir == "" {
		outDir = filepath.Join("..", "..", "docs", "screenshots")
	}

	shot := func(filename string) {
		t.Helper()
		captureWindowPNG(t, fix.mw.Window, filepath.Join(outDir, filename))
	}

	// 1. Dashboard & Chatter Moderation Modal
	fix.mw.SelectTab(TabIndexDashboard)
	shot("dashboard.png")

	if fix.mw.dashboardTab != nil && fix.mw.dashboardTab.logView != nil {
		dlg := fix.mw.dashboardTab.logView.openUserModerationModal(eventlog.Entry{
			ID:            "doc-ev-8",
			CreatedAt:     docShotsRefTime.Add(-10 * time.Second),
			Platform:      "twitch",
			Channel:       "#pixelstreamer",
			Kind:          "chat",
			UserID:        "u-alex",
			UserName:      "therealpixelknight_ttv",
			DisplayName:   "TheRealPixelKnight_TTV",
			Roles:         []string{"subscriber"},
			RawText:       "That boss fight comeback was unreal!",
			VoiceID:       "af_bella",
			Speed:         1.05,
			PassedFilters: true,
			Outcome:       eventlog.OutcomeQueued,
		})
		shot("viewer-mod-modal.png")
		if dlg != nil {
			dlg.Hide()
		}
		for _, ov := range fix.mw.Window.Canvas().Overlays().List() {
			ov.Hide()
			fix.mw.Window.Canvas().Overlays().Remove(ov)
		}
	}

	// 2. Viewers
	fix.mw.SelectTab(TabIndexViewers)
	shot("viewers.png")

	// 3-4. Logs (Live Logs & Search History)
	fix.mw.SelectTab(TabIndexLogs)
	if fix.mw.chatLogsTab != nil && fix.mw.chatLogsTab.subTabs != nil {
		fix.mw.chatLogsTab.subTabs.SelectIndex(0)
		shot("logs-live.png")

		fix.mw.chatLogsTab.subTabs.SelectIndex(1)
		fix.mw.chatLogsTab.RefreshQuery()
		shot("logs-search.png")
	}

	// 5. Live Log Pop-Out Window (ensure Twitch OAuth stays active during capture, then reset for Twitch onboarding shot)
	if fix.mw.chatLogsTab != nil && len(fix.session.Config().Logging.LiveLogs) > 0 {
		popWin := fix.mw.chatLogsTab.OpenLiveLogWindow(fix.session.Config().Logging.LiveLogs[0])
		if popWin != nil {
			popWin.Resize(fyne.NewSize(860, 514))
			captureWindowPNG(t, popWin, filepath.Join(outDir, "live-popout.png"))
			popWin.Close()
		}
	}

	// Reset Twitch OAuth before Settings -> Twitch screenshot so onboarding state stays representative.
	if fix.session.TwitchOAuth() != nil {
		_ = fix.session.TwitchOAuth().ClearTokens()
	}
	if fix.mw.settingsTab != nil && fix.mw.settingsTab.twitchTab != nil {
		fix.mw.settingsTab.twitchTab.syncOAuthState()
	}

	// 6-10. Bot Automation (all 5 sub-tabs)
	fix.mw.SelectTab(TabIndexBot)
	if botTabs, ok := fix.mw.botObj.(*container.AppTabs); ok {
		botNames := []string{
			"bot-commands-voice.png",
			"bot-actions.png",
			"bot-triggers-timers.png",
			"bot-queues-vars.png",
			"bot-obs.png",
		}
		for idx, name := range botNames {
			if idx < len(botTabs.Items) {
				botTabs.SelectIndex(idx)
				if idx == 1 && fix.mw.botTab != nil {
					if fix.mw.botTab.expandedActions == nil {
						fix.mw.botTab.expandedActions = make(map[string]bool)
					}
					fix.mw.botTab.expandedActions["act-add-streamer"] = true
					fix.mw.botTab.expandedActions["act-sub-celebration"] = true
					fix.mw.botTab.Refresh()
				}
				if idx == 4 && fix.mw.botTab != nil {
					fix.mw.botTab.updateOBSStatusBadge(obs.ClientStatus{
						State:      obs.StateConnected,
						OBSVersion: "31.0.2",
						Address:    "127.0.0.1:4455",
					})
					if fix.mw.botTab.obsInventoryLbl != nil {
						fix.mw.botTab.obsInventoryLbl.SetText("Discovered: 5 scenes • 4 inputs • 3 transitions • Active scene: Gaming")
					}
					if fix.mw.botTab.obsRefreshBtn != nil {
						fix.mw.botTab.obsRefreshBtn.Enable()
					}
				}
				shot(name)
				if idx == 1 && fix.mw.botTab != nil {
					botCfg := fix.session.Config().Bot
					actIdx := -1
					var addAct config.BotActionDef
					for ai, act := range botCfg.Actions {
						if act.ID == "act-add-streamer" {
							actIdx = ai
							addAct = act
							break
						}
					}
					if actIdx >= 0 {
						fix.mw.botTab.openActionDialog(actIdx)
						shot("bot-action-edit.png")
						for _, ov := range fix.mw.Window.Canvas().Overlays().List() {
							ov.Hide()
							fix.mw.Window.Canvas().Overlays().Remove(ov)
						}

						sampleBotEntry := widget.NewEntry()
						sampleBotEntry.SetText("Added %lookupDisplayName%!")
						botMarker := newTemplateHelpMarker(
							fix.mw.Window,
							"bot_vars",
							"TTS Speech",
							BotTemplateVarsWithDeclared(botCfg, &addAct, fix.session.BotEngine().Store()),
							fix.mw.SetStatus,
							sampleBotEntry,
						)
						botMarker.showDialog()
						shot("bot-vars-helper.png")
						for _, ov := range fix.mw.Window.Canvas().Overlays().List() {
							ov.Hide()
							fix.mw.Window.Canvas().Overlays().Remove(ov)
						}

						sampleRunRes := &bot.ActionRunResult{
							ActionID:   addAct.ID,
							ActionName: addAct.Name,
							Status:     "completed",
							StartedAt:  docShotsRefTime,
							Duration:   18 * time.Millisecond,
							InputArgs: map[string]string{
								"platform":    "twitch",
								"user":        "Mod_Alex",
								"displayName": "Mod_Alex",
								"arg0":        "@SorenDev",
								"targetUser":  "SorenDev",
								"rawInput":    "@SorenDev",
							},
							Steps: []bot.StepTrace{
								{
									Index:    1,
									Depth:    0,
									Kind:     "platform_action",
									Summary:  "Platform Action (Lookup User)",
									Detail:   `[twitch] "SorenDev" → exists=true (SorenDev)`,
									Status:   bot.StepStatusOK,
									Duration: 11 * time.Millisecond,
								},
								{
									Index:    2,
									Depth:    0,
									Kind:     "if_else",
									Summary:  "If / Else Condition",
									Detail:   `"true" eq "false" → false (Else: 0 step(s))`,
									Status:   bot.StepStatusOK,
									Duration: 200 * time.Microsecond,
								},
								{
									Index:    3,
									Depth:    0,
									Kind:     "set_var",
									Summary:  "Set Variable",
									Detail:   `global.vip_streamers (list_add_unique "sorendev") → ["PixelKnight","MiraK","sorendev"]`,
									Status:   bot.StepStatusOK,
									Duration: 2 * time.Millisecond,
								},
								{
									Index:    4,
									Depth:    0,
									Kind:     "send_chat",
									Summary:  "Send Chat",
									Detail:   `[twitch] "Added @SorenDev to VIP shoutouts!"`,
									Status:   bot.StepStatusOK,
									Duration: 4 * time.Millisecond,
								},
							},
							VarChanges: []bot.VarChange{
								{
									Scope:  "global",
									Key:    "vip_streamers",
									Kind:   "list",
									Before: `["PixelKnight","MiraK"]`,
									After:  `["PixelKnight","MiraK","sorendev"]`,
								},
							},
						}
						if resDlg := showStaticActionTestResultsDialog(fix.mw.Window, sampleRunRes); resDlg != nil {
							shot("bot-test-results.png")
							resDlg.Hide()
						}
						for _, ov := range fix.mw.Window.Canvas().Overlays().List() {
							ov.Hide()
							fix.mw.Window.Canvas().Overlays().Remove(ov)
						}
					}

					brbIdx, runStepIdx, fileStepIdx := -1, -1, -1
					for ai, act := range botCfg.Actions {
						if act.ID != "act-brb-switch" {
							continue
						}
						brbIdx = ai
						for si, sa := range act.SubActions {
							if sa.Kind == "run_action" && runStepIdx < 0 {
								runStepIdx = si
							}
							if sa.Kind == "file_io" && fileStepIdx < 0 {
								fileStepIdx = si
							}
						}
						break
					}
					if brbIdx >= 0 && runStepIdx >= 0 {
						fix.mw.botTab.openSubActionDialog(brbIdx, runStepIdx)
						shot("bot-subaction-edit.png")
						for _, ov := range fix.mw.Window.Canvas().Overlays().List() {
							ov.Hide()
							fix.mw.Window.Canvas().Overlays().Remove(ov)
						}
					}
					if brbIdx >= 0 && fileStepIdx >= 0 {
						fix.mw.botTab.openSubActionDialog(brbIdx, fileStepIdx)
						shot("bot-subaction-file-io.png")
						for _, ov := range fix.mw.Window.Canvas().Overlays().List() {
							ov.Hide()
							fix.mw.Window.Canvas().Overlays().Remove(ov)
						}
					}
					openSearchablePickerDialog(
						fix.mw.Window,
						"Pick Sub-Action Kind",
						"Search step kinds (e.g. obs, plugin, chat, var)...",
						botSubActionKindPickerItems(),
						"run_action",
						func(botPickerItem) {},
					)
					if topOv := fix.mw.Window.Canvas().Overlays().Top(); topOv != nil {
						if catSel := findFirstSelectInCanvas(topOv); catSel != nil {
							catSel.SetSelected(botPickerAllCategories)
						}
					}
					shot("bot-picker-modal.png")
					for _, ov := range fix.mw.Window.Canvas().Overlays().List() {
						ov.Hide()
						fix.mw.Window.Canvas().Overlays().Remove(ov)
					}
				}
				if idx == 3 && fix.mw.botTab != nil {
					if fix.mw.botTab.queuesVarsPanel != nil {
						fix.mw.botTab.queuesVarsPanel.ScrollTo(0)
					}
					vipKey := varCardKey("global", "vip_streamers")
					fix.mw.botTab.setVarExpanded(vipKey, true)
					if fix.mw.botTab.varsBrowser != nil {
						fix.mw.botTab.varsBrowser.selectAndRevealGroup(vipKey, "", varFallbackUngroupedKey)
					}
					fix.mw.botTab.refreshQueuesAndVars(fix.session.Config().Bot)
					shot("bot-var-edit.png")
					fix.mw.botTab.setVarExpanded(vipKey, false)
					fix.mw.botTab.refreshQueuesAndVars(fix.session.Config().Bot)
				}
			}
		}
	}

	// 11-20. Settings Sub-Tabs
	fix.mw.SelectTab(TabIndexSettings)
	st := fix.mw.settingsTab

	selectSettingsItem := func(item *container.TabItem, panel *sectionedPanel, sectionIdx int) {
		if st == nil || st.subTabs == nil || item == nil {
			return
		}
		st.subTabs.Select(item)
		flushUIAndRefresh(fix.mw.Window)
		if panel != nil && sectionIdx >= 0 {
			panel.ScrollTo(sectionIdx)
		}
	}

	selectSettingsItem(st.generalTabItem, st.generalPanel, 0)
	shot("settings-general.png")

	if st != nil && st.settingsSearchEntry != nil {
		st.settingsSearchEntry.SetText("broadcaster")
		shot("settings-search.png")
		st.settingsSearchEntry.SetText("")
		flushUIAndRefresh(fix.mw.Window)
	}

	selectSettingsItem(st.logsTabItem, st.logsPanel, 1)
	shot("settings-backups.png")

	if srv := fix.session.WSServer(); srv != nil {
		_ = srv.Stop()
	}
	st.refreshWSStatusLabel()
	selectSettingsItem(st.obsTabItem, st.obsPanel, 0)
	shot("settings-obs-overlays.png")

	selectSettingsItem(st.audioDevicesTabItem, st.audioDevicesPanel, 0)
	shot("settings-audio-input.png")

	selectSettingsItem(st.audioDevicesTabItem, st.audioDevicesPanel, 1)
	shot("settings-audio-output.png")

	selectSettingsItem(st.audioDevicesTabItem, st.audioDevicesPanel, 2)
	shot("settings-audio-sounds.png")

	selectSettingsItem(st.ttsTabItem, st.ttsPanel, 0)
	shot("settings-tts-audio.png")

	selectSettingsItem(st.ttsTabItem, st.ttsPanel, 2)
	shot("settings-tts-hardware.png")

	selectSettingsItem(st.ttsTabItem, st.ttsPanel, 4)
	shot("settings-tts-voice-blender.png")

	selectSettingsItem(st.speechRecTabItem, st.speechRecPanel, 0)
	shot("settings-speech-recognition.png")

	selectSettingsItem(st.voiceSubtitlesTabItem, st.voiceSubtitlesPanel, 0)
	shot("settings-voice-subtitles.png")

	selectSettingsItem(st.translationTabItem, st.translationPanel, 0)
	shot("settings-translation.png")

	selectSettingsItem(st.twitchSettingsItem, nil, -1)
	shot("settings-platform-twitch.png")

	selectSettingsItem(st.rulesTabItem, st.rulesPanel, 0)
	shot("settings-rules-safety.png")

	selectSettingsItem(st.logsTabItem, st.logsPanel, 0)
	shot("settings-event-logs.png")

	// 21. Template Help Modal over Settings -> Twitch
	selectSettingsItem(st.twitchSettingsItem, nil, -1)
	flushUIAndRefresh(fix.mw.Window)
	sampleEntry := widget.NewEntry()
	sampleEntry.SetText("{user} just resubscribed for {months} months! {message}")
	marker := newTemplateHelpMarker(fix.mw.Window, "resub", "Twitch Resub", EventTemplateVars("twitch", "resub"), fix.mw.SetStatus, sampleEntry)
	marker.showDialog()
	shot("template-help-modal.png")
	for _, ov := range fix.mw.Window.Canvas().Overlays().List() {
		ov.Hide()
		fix.mw.Window.Canvas().Overlays().Remove(ov)
	}

	// 22. Settings -> Plugins (seed fictional native plugin last so trust badge doesn't appear on earlier shots)
	createStubNativePlugin(t, filepath.Join(fix.tmpDir, "plugins"))
	if mgr := fix.session.PluginManager(); mgr != nil {
		if err := mgr.Reload(); err != nil {
			t.Fatalf("PluginManager.Reload: %v", err)
		}
	}
	if st.pluginsTab != nil {
		st.pluginsTab.Refresh()
	}
	selectSettingsItem(st.pluginsTabItem, nil, -1)
	shot("settings-plugins.png")
}

func showStaticActionTestResultsDialog(win fyne.Window, res *bot.ActionRunResult) dialog.Dialog {
	if win == nil || res == nil {
		return nil
	}
	contentBox := container.NewVBox(buildActionTestResultWidgets(res, nil)...)
	runAgainBtn := widget.NewButtonWithIcon("Run Again", theme.MediaPlayIcon(), func() {})
	footerLeft := container.NewHBox(container.NewThemeOverride(runAgainBtn, sharedSkyButtonTheme))

	var dlg dialog.Dialog
	closeBtn := widget.NewButtonWithIcon("Close", theme.CancelIcon(), func() {
		if dlg != nil {
			dlg.Hide()
		}
	})
	closeBtn.Importance = widget.MediumImportance

	scroll := container.NewVScroll(contentBox)
	footerSep := canvas.NewRectangle(colorCardHeaderSep)
	footerSep.SetMinSize(fyne.NewSize(1, 1))
	footer := container.NewVBox(
		newPaddingBox(0, 6, 0, 4, footerSep),
		container.NewBorder(nil, nil, footerLeft, closeBtn),
	)
	body := newPaddingBox(10, 8, 10, 8, container.NewBorder(nil, footer, nil, nil, scroll))

	dlg = dialog.NewCustomWithoutButtons("Test Run Results — "+res.ActionName, body, win)
	dlg.Resize(fyne.NewSize(760, 560))
	dlg.Show()
	return dlg
}
