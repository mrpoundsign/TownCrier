//go:build ignore

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/ws/controlv1"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func must(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "parity_go error: %v\n", err)
		os.Exit(1)
	}
}

func boolPtr(v bool) *bool          { return &v }
func float64Ptr(v float64) *float64 { return &v }

func writeF32(path string, samples []float32) {
	buf := make([]byte, len(samples)*4)
	for i, s := range samples {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(s))
	}
	must(os.WriteFile(path, buf, 0o644))
}

func removeSQLiteFiles(dbPath string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		err := os.Remove(dbPath + suffix)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			must(err)
		}
	}
}

func buildFullGoConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Version = config.CurrentVersion
	cfg.UIScale = "1.25"
	cfg.WindowWidth = 1440
	cfg.WindowHeight = 900
	cfg.WindowMaximized = true

	cfg.Tray = config.TrayConfig{
		KeepInTrayOnClose:    boolPtr(false),
		StartMinimizedToTray: true,
	}
	cfg.Update = config.UpdateConfig{
		CheckOnStartup: false,
		SkippedVersion: "v9.9.9",
	}

	cfg.Audio = config.AudioConfig{
		DeviceID:   "wasapi-main-01",
		DeviceName: "OBS Virtual Cable",
		Volume:     0.85,
		Outputs: []config.AudioOutputDef{
			{
				ID:         "headphones",
				Name:       "Private Headphones",
				DeviceID:   "wasapi-hp-02",
				DeviceName: "Headphones (DAC)",
				Volume:     0.7,
			},
			{
				ID:         "stream-alerts",
				Name:       "Stream Alerts Bus",
				DeviceID:   "wasapi-alerts-03",
				DeviceName: "VB-Cable B",
				Volume:     0.9,
			},
		},
		SpatialAudio: config.SpatialAudioConfig{
			Enabled:          true,
			StageWidthDeg:    55.0,
			DistanceM:        3.2,
			RoomAmbience:     0.4,
			SpatializeAlerts: true,
		},
		MicGateMode:           config.MicGateModeDuck,
		MicDeviceID:           "mic-usb-01",
		MicDeviceName:         "Shure MV7",
		MicThresholdDB:        -32.5,
		MicDuckLevel:          0.25,
		MicReleaseMs:          750,
		OBSMicMuteSyncEnabled: true,
		OBSMicMuteSyncInput:   "Mic/Aux",
	}

	cfg.TTS = config.TTSConfig{
		Enabled:               false,
		OutputMode:            config.TTSModeAutoIdle,
		IdleTimeoutSeconds:    45,
		PlayAlertWhenDisabled: false,
		AlertSoundPath:        `C:\Sounds\alert.wav`,
		AlertCooldownMs:       2500,
		Preset:                "custom",
		EnabledModels:         []string{"kokoro", "supertonic", "piper"},
		ModelFamily:           "kokoro",
		ModelPath:             `C:\Models\kokoro`,
		NumThreads:            6,
		UseGPU:                true,
		KokoroComputeMode:     "cpu_fast",
		MaxClauseWords:        18,
		IdleUnloadMinutes:     15,
		CustomBlends: []config.CustomVoiceBlend{
			{
				ID:      "kokoro_blend:warm_host",
				Name:    "Warm Host",
				Family:  "kokoro",
				VoiceA:  "kokoro:af_heart",
				VoiceB:  "kokoro:am_adam",
				WeightB: 0.35,
				Gender:  "n",
				Pitch:   -0.5,
			},
			{
				ID:      "supertonic_blend:night_owl",
				Name:    "Night Owl",
				Family:  "supertonic",
				VoiceA:  "supertonic:f1",
				VoiceB:  "supertonic:m1",
				WeightB: 0.6,
				Gender:  "m",
				Pitch:   1.5,
			},
		},
	}

	cfg.Safety = config.SafetyConfig{
		PanicHotkey:          "Ctrl+Alt+P",
		ModeToggleHotkey:     "Ctrl+Alt+T",
		BlockDefaultBadWords: false,
		BlockedWords:         []string{"spoiler", "badword1"},
	}

	cfg.Queue = config.QueueConfig{
		MaxAgeSeconds:    45,
		CatchupThreshold: 8,
		CatchupSpeed:     1.45,
	}

	cfg.Bots = config.BotConfig{
		IgnoreKnownBots:   false,
		IgnoreBroadcaster: true,
		AutoUpdate:        true,
		CustomBots:        []string{"myhelperbot", "streamelements2"},
	}

	cfg.Logging = config.LoggingConfig{
		Enabled:                    true,
		LogSTT:                     boolPtr(false),
		LogSTTWhenOffline:          true,
		Backend:                    "sqlite",
		DBPath:                     `C:\TownCrier\custom_events.db`,
		ChatRetentionDays:          60,
		EventRetentionDays:         180,
		ChatScale:                  125,
		ChatScrollDirection:        config.ScrollDirectionUp,
		SummaryPosition:            config.SummaryPositionBottom,
		AnimateEmotes:              false,
		ShowChatInput:              true,
		GroupConsecutiveMessages:   true,
		SessionResumeWindowMinutes: 90,
		UseChatOverlayStyle:        boolPtr(false),
		LogStyleJSON:               `{"font":"Inter","size":15}`,
		LiveLogs: []config.LiveLogPreset{
			{
				ID:              "vip-alerts",
				Name:            "VIP & Alerts",
				SessionMode:     "latest",
				HideBots:        false,
				ShowSummary:     false,
				ShowChatInput:   true,
				ShowSTT:         true,
				Platform:        "twitch",
				EventType:       "sub",
				Outcome:         "spoken",
				UserQuery:       "alice",
				TextQuery:       "hype",
				ChatScale:       115,
				ScrollDirection: config.ScrollDirectionUp,
				SummaryPosition: config.SummaryPositionBottom,
				GroupMessages:   config.PresetToggleOn,
			},
			{
				ID:              "all-history",
				Name:            "All History",
				SessionMode:     "all",
				HideBots:        true,
				ShowSummary:     true,
				ShowChatInput:   false,
				ShowSTT:         false,
				Platform:        "All Platforms",
				EventType:       "All Types",
				Outcome:         "All Statuses",
				ChatScale:       90,
				ScrollDirection: config.ScrollDirectionDown,
				SummaryPosition: config.SummaryPositionTop,
				GroupMessages:   config.PresetToggleOff,
			},
		},
	}

	cfg.WebSocket = config.WebSocketConfig{
		Enabled:                           true,
		OverlayMode:                       "individual",
		TTSOverlayEnabled:                 true,
		TTSOverlayPosition:                "top",
		ChatOverlayEnabled:                true,
		ChatOverlayPresetID:               "vip-alerts",
		ChatOverlayShowSummary:            true,
		ChatOverlaySummaryPosition:        config.SummaryPositionTop,
		ChatOverlayScrollDirection:        config.ScrollDirectionDown,
		ChatOverlayShowTikTokLikesCounter: true,
		ChatOverlayShowTikTokLikesFeed:    true,
		ChatOverlayTikTokLikesMode:        config.TikTokLikesModeFeed,
		ChatOverlayFadeSeconds:            25,
		ChatOverlayGroupMessages:          true,
		SubtitlesOverlayEnabled:           true,
		UnifiedOverlayWidth:               2560,
		UnifiedOverlayHeight:              1440,
		UnifiedLayoutJSON:                 `{"tts":{"x":20,"y":40}}`,
		OverlayCustomCSS:                  `.card { border-radius: 12px; }`,
		OverlayStyleJSON:                  `{"accent":"#38bdf8"}`,
		OverlayDesignerEnabled:            true,
		PluginOverlayStyles: map[string]config.PluginOverlayStyle{
			"plugin-alpha:now-playing": {
				Values: map[string]any{
					"theme":       "neon",
					"font_size":   18,
					"opacity":     0.92,
					"show_cover":  true,
					"tags":        []any{"music", "vinyl"},
					"empty_field": nil,
					"border": map[string]any{
						"width": 2,
						"color": "#38BDF8",
					},
				},
				CustomCSS:       `.np { padding: 8px; }`,
				UseHostTheme:    true,
				HideCardBorders: true,
			},
			"plugin-beta:counter": {
				Values: map[string]any{
					"label": "Deaths",
					"scale": 1.25,
				},
				UseHostTheme: false,
			},
		},
		Host:        "0.0.0.0",
		OverlayHost: "192.168.1.50",
		Port:        9876,
	}

	cfg.Remote = config.RemoteConfig{
		Enabled:          true,
		EndpointURL:      "https://gpu.lan:8443",
		OffloadTTS:       true,
		TTSModels:        []string{"kokoro", "supertonic"},
		OffloadSTT:       false,
		OffloadTranslate: true,
		FallbackToLocal:  false,
		TranslateModel:   "gemma4:12b",
	}

	cfg.Translation = config.TranslationConfig{
		Enabled:              true,
		RoutingMode:          config.TranslationRoutingRoundRobin,
		PlayChimeBeforeSpeak: false,
		ChimeSoundPath:       `C:\Sounds\trans.wav`,
		Providers: []config.TranslationProviderEntry{
			{
				Provider:    config.TranslationProviderOllama,
				Enabled:     true,
				EndpointURL: "http://192.168.1.10:11434",
				Model:       "gemma4:12b",
			},
			{
				Provider:     config.TranslationProviderMyMemory,
				Enabled:      true,
				ContactEmail: "test@example.com",
			},
			{
				Provider: config.TranslationProviderGoogle,
				Enabled:  false,
			},
			{
				Provider: config.TranslationProviderDeepL,
				Enabled:  false,
			},
			{
				Provider:    config.TranslationProviderLibreTranslate,
				Enabled:     true,
				EndpointURL: "http://192.168.1.11:5000",
			},
		},
		Provider:      config.TranslationProviderOllama,
		TargetLang:    "ja",
		MinConfidence: 0.78,
		IgnorePhrases: []string{"gg", "wp", "lfg"},
		ContactEmail:  "test@example.com",
		EndpointURL:   "http://192.168.1.10:11434",
		Model:         "gemma4:12b",
	}

	cfg.VoiceDetection = config.VoiceDetectionConfig{
		Enabled:          boolPtr(true),
		WakeWord:         "hey crier",
		WakeWindowSec:    12,
		WakeSoundEnabled: boolPtr(false),
		ResponseVoiceID:  "kokoro:af_heart",
		ResponseSpeed:    1.15,
		ResponsePitch:    2.5,
		ResponseOutputID: "headphones",
	}

	cfg.VoiceSubtitles = config.VoiceSubtitlesConfig{
		Enabled:           true,
		ModelFamily:       "whisper_small",
		ComputeDevice:     "vulkan:0",
		UseGPU:            true,
		NumThreads:        8,
		VadThreshold:      0.62,
		MinSilenceMs:      600,
		MaxSpeechSeconds:  20,
		LivePartials:      boolPtr(false),
		PartialMode:       config.SubtitlePartialModeOff,
		PartialIntervalMs: 900,
		IdleUnloadMinutes: 10,
		SpokenLanguages:   []string{"en", "ja", "es"},
		TargetLanguages:   []string{"en", "tl", "fr", "de"},
		VocabularyTerms:   []string{"TownCrier", "Kokoro", "Hearsay"},
		VocabularyAliases: []config.STTVocabularyAlias{
			{Spoken: "town crier", Canonical: "TownCrier"},
			{Spoken: "hear say", Canonical: "Hearsay"},
		},
		AutoSeedChatters:      boolPtr(false),
		AutoSeedVoiceCommands: boolPtr(false),
		RollingPromptContext:  true,
		OverlayPosition:       "top",
		OverlayAlign:          "left",
		OverlayFadeSeconds:    20,
		OverlayScale:          135,
		OverlayMaxLines:       4,
		OverlayCustomCSS:      `.sub { color: #38bdf8; }`,
		OverlayStyleJSON:      `{"bg":"rgba(0,0,0,0.6)"}`,
	}

	cfg.Plugins = config.PluginsConfig{
		Enabled:         true,
		ExtraPaths:      []string{`C:\Plugins\Extra`, `D:\StreamPlugins`},
		DisabledPlugins: []string{"legacy-demo-plugin"},
		TrustedNative: map[string]config.TrustedNativePlugin{
			"plugin-native-1": {
				PackageSHA256: "aaaa1111bbbb2222",
				SHA256:        "cccc3333dddd4444",
				DirSHA256:     "eeee5555ffff6666",
				ApprovedAt:    "2026-12-31T12:00:00Z",
				BinaryPath:    `C:\Plugins\crowddj.exe`,
			},
			"plugin-native-2": {
				SHA256:     "1111222233334444",
				ApprovedAt: "2026-12-31T13:00:00Z",
				BinaryPath: `C:\Plugins\sidecar.exe`,
			},
		},
		PluginSettings: map[string]map[string]any{
			"plugin-alpha": {
				"volume":      0.65,
				"max_items":   12,
				"enabled":     true,
				"greeting":    "Welcome!",
				"channels":    []any{"main", "vip"},
				"empty_value": nil,
				"nested": map[string]any{
					"mode":  "auto",
					"retry": 3,
				},
			},
			"plugin-beta": {
				"api_endpoint": "https://example.invalid/hook",
				"timeout_ms":   1500,
			},
		},
		ApprovedExportPaths: map[string]map[string]string{
			"plugin-alpha": {
				"daily_csv": `C:\Exports\alpha\daily.csv`,
			},
			"plugin-beta": {
				"backup_json": `D:\Backups\beta.json`,
			},
		},
	}

	cfg.Bot = config.BotAutomationConfig{
		Enabled:            true,
		AllowRunProgram:    true,
		TimerMinGapSeconds: 15,
		DeckExportMigrated: true,
		Queues: []config.BotQueueDef{
			{ID: "default", Name: "Default (Blocking)", Blocking: true, MaxPending: 64},
			{ID: "concurrent", Name: "Concurrent (Instant)", Blocking: false, MaxPending: 128},
			{ID: "alerts", Name: "Alerts Queue", Blocking: true, MaxPending: 32},
		},
		Variables: []config.BotVariableDef{
			{Name: "stream_title_prefix", Group: "General", Scope: "global", Kind: "string", DefaultValue: "[LIVE]", Sensitive: false},
			{Name: "session_deaths", Group: "Counters", Scope: "session", Kind: "int", DefaultValue: "0", Sensitive: false},
			{Name: "webhook_key", Group: "Secrets", Scope: "global", Kind: "string", DefaultValue: "", Sensitive: true},
			{Name: "featured_tags", Group: "Lists", Scope: "global", Kind: "list", DefaultValue: `["cozy","dev"]`, Sensitive: false},
		},
		CSharpScripts: []config.BotCSharpScriptDef{
			{
				ID:         "cs-1",
				Name:       "Shoutout Helper",
				ActionID:   "act-shoutout",
				ActionName: "Shoutout",
				Code:       `public class CPHInline { public bool Execute() { return true; } }`,
				References: []string{"System.dll", "System.Core.dll"},
			},
		},
		Commands: []config.BotCommandDef{
			{
				ID:                "cmd-so",
				Name:              "Shoutout",
				Group:             "Moderation",
				Enabled:           true,
				Trigger:           "!so",
				Aliases:           []string{"!shoutout", "!raidso"},
				MatchMode:         "prefix",
				CaseSensitive:     true,
				ConsumeTTS:        true,
				GlobalCooldownSec: 10,
				UserCooldownSec:   30,
				AllowedRoles:      []string{"broadcaster", "mod"},
				AllowedGroups:     []string{"VIPs"},
				Platforms:         []string{"twitch", "youtube"},
				ActionID:          "act-shoutout",
			},
		},
		Triggers: []config.BotTriggerDef{
			{
				ID:              "trg-raid",
				Name:            "Big Raid",
				Group:           "Alerts",
				Enabled:         true,
				Source:          "platform_event",
				EventKind:       "raid",
				Platform:        "twitch",
				MinAmount:       5,
				MaxAmount:       500,
				RewardFilter:    "hydrate",
				ItemFilterMode:  "contains",
				OBSInputFilter:  "Desktop Audio",
				OBSMuteState:    "muted",
				CooldownSec:     15,
				UserCooldownSec: 60,
				ConsumeTTS:      true,
				ActionID:        "act-shoutout",
			},
		},
		Timers: []config.BotTimerDef{
			{
				ID:                  "tmr-socials",
				Name:                "Social Links",
				Group:               "Info",
				Enabled:             true,
				IntervalSeconds:     900,
				InitialDelaySeconds: 120,
				LiveOnly:            true,
				MinChatLines:        5,
				ResetOnManualRun:    true,
				IgnoreMinGap:        true,
				ActionID:            "act-shoutout",
			},
		},
		VoiceCommands: []config.BotVoiceCommandDef{
			{
				ID:             "vc-brb",
				Name:           "Switch to BRB",
				Group:          "Scenes",
				Enabled:        true,
				Phrase:         "switching to be right back",
				MatchMode:      "phonetic",
				IgnoreWakeWord: true,
				CooldownSec:    20,
				ActionID:       "act-scene-ops",
			},
		},
		Actions: []config.BotActionDef{
			{
				ID:           "act-shoutout",
				Name:         "Shoutout",
				Group:        "Moderation",
				Enabled:      true,
				ExposeToDeck: true,
				QueueID:      "alerts",
				StopOnError:  true,
				DeckVisual: &config.BotDeckVisualDef{
					Title:           "SO",
					Subtitle:        "Shoutout",
					Color:           "#38BDF8",
					BackgroundColor: "#0F172A",
					Icon:            "broadcast",
					State:           1,
					Reset:           false,
				},
				Variables: []config.BotVariableDef{
					{Name: "target_user", Scope: "action", Kind: "string", DefaultValue: "guest", Sensitive: false},
				},
				TestArgs: map[string]string{
					"user": "Alice",
					"msg":  "hello",
				},
				SubActions: []config.BotSubActionDef{
					{
						ID:              "sa-if-1",
						Kind:            "if_else",
						Enabled:         true,
						StopOnError:     true,
						LHS:             "%user%",
						Operator:        "neq",
						RHS:             "",
						CaseInsensitive: boolPtr(false),
						ThenSubActions: []config.BotSubActionDef{
							{
								ID:            "sa-tts-1",
								Kind:          "speak_tts",
								Enabled:       true,
								Title:         "Say SO",
								Text:          "Check out %user%!",
								CommentColor:  "#38bdf8",
								VoiceMode:     config.TTSVoiceModeCustom,
								VoiceID:       "kokoro:af_heart",
								Speed:         1.1,
								Pitch:         -1.0,
								Priority:      2,
								AudioOutputID: "stream-alerts",
							},
							{
								ID:                "sa-chat-1",
								Kind:              "send_chat",
								Enabled:           true,
								Platforms:         []string{"twitch", "youtube"},
								Channel:           "mrpoundsign",
								ReplyToMessageID:  "msg-42",
								Text:              "Follow %user%!",
								AsAnnouncement:    true,
								AnnouncementColor: "blue",
								SendAs:            "bot",
							},
							{
								ID:        "sa-http-1",
								Kind:      "http_request",
								Enabled:   true,
								Method:    "POST",
								URL:       "https://example.invalid/so",
								Headers:   map[string]string{"Content-Type": "application/json", "X-Source": "TownCrier"},
								Body:      `{"user":"%user%"}`,
								SaveVar:   "so_resp",
								ParseJSON: true,
								Prefix:    "so_",
							},
						},
						ElseSubActions: []config.BotSubActionDef{
							{
								ID:             "sa-obs-1",
								Kind:           "obs",
								Enabled:        true,
								OBSOperation:   "set_transform",
								OBSMode:        "apply",
								OBSScene:       "Main",
								OBSSource:      "Webcam",
								OBSVisible:     true,
								OBSFilter:      "ColorGrade",
								OBSInput:       "Mic/Aux",
								OBSMuted:       false,
								OBSVolumePct:   85.5,
								OBSTransition:  "Fade",
								OBSDurationMs:  350,
								OBSZoomFactor:  1.25,
								OBSRequestType: "SetSceneItemTransform",
								OBSRequestData: `{"sceneItemEnabled":true}`,
								OBSTransform: &config.BotOBSTransform{
									PositionX:  float64Ptr(120.5),
									PositionY:  float64Ptr(64.0),
									ScaleX:     float64Ptr(1.1),
									ScaleY:     float64Ptr(1.1),
									Rotation:   float64Ptr(2.5),
									CropLeft:   float64Ptr(10),
									CropRight:  float64Ptr(12),
									CropTop:    float64Ptr(4),
									CropBottom: float64Ptr(8),
								},
							},
							{
								ID:             "sa-plugin-1",
								Kind:           "plugin_action",
								Enabled:        true,
								PluginUUID:     "plugin-alpha",
								PluginActionID: "flash",
								EventName:      "shoutout",
								Payload:        `{"ok":true}`,
								Params:         map[string]string{"color": "#38bdf8", "ms": "500"},
								DeckVisual: &config.BotDeckVisualDef{
									Title: "FLASH",
									Color: "#22C55E",
									Reset: true,
								},
							},
						},
					},
				},
			},
			{
				ID:      "act-scene-ops",
				Name:    "Scene Ops",
				Group:   "Scenes",
				Enabled: true,
				QueueID: "concurrent",
				SubActions: []config.BotSubActionDef{
					{
						ID:               "sa-loop-1",
						Kind:             "repeat",
						Enabled:          true,
						Mode:             "inline",
						RepeatCount:      "3",
						DelayMs:          250,
						DelayExpr:        "250",
						StopOnBreak:      true,
						TargetActionID:   "act-shoutout",
						ListSource:       "featured_tags",
						ItemVar:          "tag",
						Count:            3,
						FilePath:         `C:\Exports\log.txt`,
						ProgramArgs:      "--quiet",
						WorkingDir:       `C:\Exports`,
						WaitForExit:      true,
						Approved:         true,
						Operation:        "append_line",
						Target:           "target_user",
						DurationSeconds:  60,
						Reason:           "automated test",
						RedemptionStatus: "FULFILLED",
						RewardID:         "reward-hydrate",
						RedemptionID:     "redemp-9",
						ChannelCategory:  "Software and Game Development",
						ChannelTags:      []string{"Go", "Blood"},
						Scope:            "global_persistent",
						Key:              "counter",
						VarKind:          "int",
						Value:            "1",
						DefaultValue:     "0",
						ValueMode:        "regex_extract",
						RegexPattern:     `(\d+)`,
						RegexOutput:      "$1",
						Delta:            1.5,
						Delete:           false,
						SoundPreset:      "gentle_chime",
						SoundPath:        `C:\Sounds\beep.wav`,
						SoundVolume:      0.8,
						Platform:         "twitch",
						Weight:           2.5,
						SubActions: []config.BotSubActionDef{
							{
								ID:      "sa-inner-1",
								Kind:    "comment",
								Enabled: true,
								Text:    "nested child",
							},
						},
					},
				},
			},
		},
		OBS: config.BotOBSConfig{
			Enabled:       true,
			AutoReconnect: false,
			Host:          "192.168.1.20",
			Port:          4456,
		},
		StreamerBot: config.BotStreamerBotConfig{
			ServerEnabled:               true,
			DedicatedListener:           true,
			ServerHost:                  "127.0.0.1",
			ServerPort:                  8081,
			BridgeEnabled:               true,
			BridgeAutoReconnect:         false,
			BridgeHost:                  "192.168.1.21",
			BridgePort:                  8082,
			BridgeEndpoint:              "/sb",
			BridgeForwardEvents:         true,
			DebugLogging:                true,
			AllowCSharpOAuthCredentials: true,
		},
	}

	cfg.GlobalChatRules = config.GlobalChatRules{
		SpeakNames:                        false,
		NaturalizeNames:                   false,
		CoalesceConsecutiveSeconds:        35,
		SpeakEmotes:                       true,
		DeduplicateEmotes:                 false,
		StripEmotePrefixes:                false,
		MaxDuplicateWords:                 3,
		StripZalgo:                        false,
		StripASCIIArt:                     false,
		DeduplicateCopypastaWindowSeconds: 45,
		SpeakPlatformName:                 true,
		IgnoreMentionsMode:                config.IgnoreMentionsRepliesAndLeading,
		AllowBroadcasterMentions:          true,
		PlayAlertOnIgnoredMention:         true,
		HashChatterVoices:                 true,
		SmartGenderVoices:                 false,
		UnknownGenderPolicy:               config.UnknownGenderPreferNeutral,
		DisabledChatterVoices:             []string{"kokoro:af_sky", "supertonic:m2"},
		AutoBlendCount:                    20,
		AvoidReservedChatterVoices:        true,
		DefaultVoice:                      "kokoro:af_heart",
		DefaultSpeed:                      1.15,
		DefaultPitch:                      -1.5,
	}

	cfg.Viewers = map[string]config.ViewerConfig{
		"twitch:alice": {
			Platform: "twitch",
			UserID:   "alice",
			Accounts: []config.ViewerAccount{
				{Platform: "twitch", UserID: "alice"},
				{Platform: "youtube", UserID: "UCAliceChannel"},
				{Platform: "kick", UserID: "alice_kick"},
			},
			Voice:    "kokoro:af_bella",
			Speed:    1.1,
			Pitch:    2.0,
			Nickname: "Ali",
			Ignored:  false,
			Allowed:  true,
		},
		"tiktok:bob": {
			Platform: "tiktok",
			UserID:   "bob",
			Accounts: []config.ViewerAccount{
				{Platform: "tiktok", UserID: "bob"},
				{Platform: "twitch", UserID: "bob_ttv"},
			},
			Voice:    "supertonic:m1",
			Speed:    0.95,
			Pitch:    -2.5,
			Nickname: "Bobby",
			Ignored:  true,
			Allowed:  false,
		},
	}

	makeOverrides := func(overrideRules bool, voice string, speed, pitch float32) config.PlatformOverrides {
		return config.PlatformOverrides{
			OverrideRules:                 overrideRules,
			SpeakNamesMode:                config.OverrideModeOff,
			NaturalizeNamesMode:           config.OverrideModeOn,
			CoalesceConsecutiveMode:       "15",
			SpeakEmotesMode:               config.OverrideModeOn,
			DeduplicateEmotesMode:         config.OverrideModeOff,
			StripEmotePrefixesMode:        config.OverrideModeOn,
			MaxDuplicateWordsMode:         "1",
			StripZalgoMode:                config.OverrideModeOff,
			StripASCIIArtMode:             config.OverrideModeOn,
			DeduplicateCopypastaMode:      "60",
			SpeakPlatformNameMode:         config.OverrideModeOn,
			IgnoreMentionsOverride:        config.IgnoreMentionsAll,
			AllowBroadcasterMentionsMode:  config.OverrideModeOn,
			PlayAlertOnIgnoredMentionMode: config.OverrideModeOff,
			HashChatterVoicesMode:         config.OverrideModeOn,
			SmartGenderVoicesMode:         config.OverrideModeOff,
			TranslateMode:                 config.OverrideModeOn,
			VoiceOverrideMode:             config.OverrideModeCustom,
			SpeakNames:                    false,
			NaturalizeNames:               false,
			CoalesceConsecutiveSeconds:    15,
			SpeakEmotes:                   true,
			DeduplicateEmotes:             false,
			StripEmotePrefixes:            false,
			MaxDuplicateWords:             1,
			SpeakPlatformName:             true,
			IgnoreMentionsMode:            config.IgnoreMentionsAll,
			AllowBroadcasterMentions:      true,
			PlayAlertOnIgnoredMention:     true,
			HashChatterVoices:             true,
			SmartGenderVoices:             true,
			DefaultVoice:                  voice,
			DefaultSpeed:                  speed,
			DefaultPitch:                  pitch,
		}
	}

	cfg.Platforms = map[string]config.PlatformConfig{
		"twitch": {
			Enabled:                  true,
			EverEnabled:              true,
			AccountName:              "mrpoundsign",
			TikFinityOutboundEnabled: false,
			ReadRules: config.ReadRules{
				AllChat:         false,
				Prefix:          "!say",
				PrefixOnly:      true,
				IgnorePrefixes:  true,
				IgnoredPrefixes: []string{"!", "/"},
				RoleGated:       true,
				Roles:           []string{"broadcaster", "mod", "vip"},
				MinFanClubLevel: 2,
				PaidOnly:        true,
			},
			CustomRewardID:     "reward-tts-1",
			ModCommandsEnabled: true,
			Notifications: map[string]config.NotificationEventConfig{
				"follow": {
					Enabled:   true,
					Template:  "{user} followed!",
					Voice:     "kokoro:af_heart",
					Pitch:     1.0,
					SoundFile: `C:\Sounds\follow.wav`,
					Threshold: 1,
				},
				"cheer": {
					Enabled:   true,
					Template:  "{user} cheered {bits}: {message}",
					Voice:     "supertonic:m1",
					Pitch:     -1.0,
					SoundFile: `C:\Sounds\cheer.wav`,
					Threshold: 250,
				},
				"raid": {
					Enabled:   true,
					Template:  "{user} raided with {viewers}!",
					Voice:     "kokoro:am_adam",
					Pitch:     0.5,
					SoundFile: `C:\Sounds\raid.wav`,
					Threshold: 10,
				},
			},
			Overrides: makeOverrides(true, "kokoro:af_bella", 1.2, 1.5),
		},
		"youtube": {
			Enabled:                  true,
			EverEnabled:              true,
			AccountName:              "@mrpoundsign",
			TikFinityOutboundEnabled: false,
			ReadRules: config.ReadRules{
				AllChat:         true,
				Prefix:          "!yt",
				PrefixOnly:      false,
				IgnorePrefixes:  true,
				IgnoredPrefixes: []string{"!", "."},
				RoleGated:       true,
				Roles:           []string{"broadcaster", "mod", "subscriber"},
				MinFanClubLevel: 1,
				PaidOnly:        false,
			},
			CustomRewardID:     "yt-member-tts",
			ModCommandsEnabled: true,
			Notifications: map[string]config.NotificationEventConfig{
				"super_chat": {
					Enabled:   true,
					Template:  "{user} sent {amount} {currency}: {message}",
					Voice:     "kokoro:af_heart",
					Pitch:     0.5,
					SoundFile: `C:\Sounds\superchat.wav`,
					Threshold: 5.0,
				},
				"sub": {
					Enabled:   true,
					Template:  "{user} joined!",
					Voice:     "supertonic:f1",
					Pitch:     -0.5,
					SoundFile: `C:\Sounds\yt_sub.wav`,
					Threshold: 0,
				},
			},
			Overrides: makeOverrides(false, "supertonic:f1", 1.05, -0.5),
		},
		"tiktok": {
			Enabled:                  true,
			EverEnabled:              true,
			AccountName:              "@mrpou_tt",
			TikFinityOutboundEnabled: true,
			ReadRules: config.ReadRules{
				AllChat:         false,
				Prefix:          "!tt",
				PrefixOnly:      false,
				IgnorePrefixes:  false,
				IgnoredPrefixes: []string{"#"},
				RoleGated:       true,
				Roles:           []string{"broadcaster", "subscriber"},
				MinFanClubLevel: 5,
				PaidOnly:        true,
			},
			CustomRewardID:     "tt-gift-1",
			ModCommandsEnabled: false,
			Notifications: map[string]config.NotificationEventConfig{
				"gift": {
					Enabled:   true,
					Template:  "{user} sent {count} {gift}!",
					Voice:     "kokoro:af_bella",
					Pitch:     2.0,
					SoundFile: `C:\Sounds\gift.wav`,
					Threshold: 10,
				},
				"share": {
					Enabled:   true,
					Template:  "{user} shared!",
					Voice:     "supertonic:m1",
					Pitch:     0,
					SoundFile: `C:\Sounds\share.wav`,
					Threshold: 1,
				},
			},
			Overrides: makeOverrides(false, "kokoro:af_heart", 1.15, 2.0),
		},
		"kick": {
			Enabled:                  true,
			EverEnabled:              true,
			AccountName:              "mrpou_kick",
			TikFinityOutboundEnabled: false,
			ReadRules: config.ReadRules{
				AllChat:         true,
				Prefix:          "!k",
				PrefixOnly:      false,
				IgnorePrefixes:  true,
				IgnoredPrefixes: []string{"!"},
				RoleGated:       false,
				Roles:           []string{"broadcaster", "mod", "vip", "og", "subscriber"},
				MinFanClubLevel: 3,
				PaidOnly:        false,
			},
			CustomRewardID:     "kick-reward-1",
			ModCommandsEnabled: true,
			Notifications: map[string]config.NotificationEventConfig{
				"sub": {
					Enabled:   true,
					Template:  "{user} subbed on Kick!",
					Voice:     "kokoro:am_adam",
					Pitch:     -1.5,
					SoundFile: `C:\Sounds\kick_sub.wav`,
					Threshold: 1,
				},
				"raid": {
					Enabled:   true,
					Template:  "{user} hosted with {viewers}!",
					Voice:     "supertonic:f1",
					Pitch:     1.0,
					SoundFile: `C:\Sounds\kick_raid.wav`,
					Threshold: 3,
				},
			},
			Overrides: makeOverrides(false, "supertonic:m1", 0.9, -1.5),
		},
	}

	return cfg
}

func writeFullGoConfig(path string) {
	cfg := buildFullGoConfig()
	raw, err := json.Marshal(cfg)
	must(err)

	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	must(dec.Decode(&doc))

	// Inject unknown top-level and nested keys to verify lossless preservation.
	doc["_future_go_field"] = map[string]any{"keep": true}
	if audioMap, ok := doc["audio"].(map[string]any); ok {
		audioMap["_future_audio_field"] = map[string]any{"nested": 42, "tag": "preserve"}
	}
	if pluginsMap, ok := doc["plugins"].(map[string]any); ok {
		pluginsMap["_future_plugins_field"] = []any{"keep-me", true}
	}

	pretty, err := json.MarshalIndent(doc, "", "  ")
	must(err)
	must(os.WriteFile(path, append(pretty, '\n'), 0o644))
}

func writeNullSlicesGoConfig(path string) {
	doc := map[string]any{
		"version": config.CurrentVersion,
		"tray": map[string]any{
			"keep_in_tray_on_close": nil,
		},
		"update": map[string]any{
			"check_on_startup": true,
		},
		"audio": map[string]any{
			"device_id":   "",
			"device_name": "",
			"volume":      1.0,
			"outputs":     nil,
			"spatial_audio": map[string]any{
				"room_ambience": 0.25,
			},
		},
		"tts": map[string]any{
			"enabled":        true,
			"model_family":   "supertonic",
			"model_path":     "",
			"num_threads":    4,
			"use_gpu":        false,
			"enabled_models": nil,
			"custom_blends":  nil,
		},
		"safety": map[string]any{
			"panic_hotkey":            "Ctrl+Shift+M",
			"block_default_bad_words": true,
			"blocked_words":           nil,
		},
		"queue": map[string]any{
			"max_age_seconds":   30,
			"catchup_threshold": 5,
			"catchup_speed":     1.3,
		},
		"bots": map[string]any{
			"ignore_known_bots":  true,
			"ignore_broadcaster": false,
			"auto_update":        false,
			"custom_bots":        nil,
		},
		"logging": map[string]any{
			"enabled":              true,
			"backend":              "sqlite",
			"chat_retention_days":  30,
			"event_retention_days": 90,
			"animate_emotes":       true,
			"live_logs":            nil,
		},
		"websocket": map[string]any{
			"enabled":               true,
			"host":                  config.DefaultWebSocketHost,
			"port":                  config.DefaultWebSocketPort,
			"plugin_overlay_styles": nil,
		},
		"remote": map[string]any{
			"enabled":           false,
			"offload_tts":       true,
			"tts_models":        nil,
			"offload_stt":       true,
			"offload_translate": true,
			"fallback_to_local": true,
		},
		"translation": map[string]any{
			"enabled":                 false,
			"play_chime_before_speak": true,
			"providers":               nil,
			"provider":                config.TranslationProviderMyMemory,
			"target_lang":             config.DefaultTranslationTargetLang,
			"min_confidence":          config.DefaultTranslationMinConfidence,
			"ignore_phrases":          nil,
		},
		"voice_detection": map[string]any{
			"enabled": nil,
		},
		"voice_subtitles": map[string]any{
			"enabled":            false,
			"spoken_languages":   nil,
			"target_languages":   nil,
			"vocabulary_terms":   nil,
			"vocabulary_aliases": nil,
		},
		"plugins": map[string]any{
			"enabled":               true,
			"extra_paths":           nil,
			"disabled_plugins":      nil,
			"trusted_native":        nil,
			"plugin_settings":       nil,
			"approved_export_paths": nil,
		},
		"bot": map[string]any{
			"enabled":              false,
			"deck_export_migrated": true,
			"commands":             nil,
			"actions":              nil,
			"triggers":             nil,
			"timers":               nil,
			"voice_commands":       nil,
			"queues":               nil,
			"variables":            nil,
			"csharp_scripts":       nil,
			"obs": map[string]any{
				"enabled":        false,
				"auto_reconnect": true,
				"host":           config.DefaultOBSHost,
				"port":           config.DefaultOBSPort,
			},
			"streamerbot": map[string]any{
				"server_enabled":        false,
				"bridge_enabled":        false,
				"bridge_auto_reconnect": true,
			},
		},
		"global_chat_rules": map[string]any{
			"speak_names":             true,
			"naturalize_names":        true,
			"speak_emotes":            false,
			"deduplicate_emotes":      true,
			"strip_emote_prefixes":    true,
			"max_duplicate_words":     2,
			"strip_zalgo":             true,
			"strip_ascii_art":         true,
			"speak_platform_name":     false,
			"disabled_chatter_voices": nil,
			"default_voice":           "supertonic:f1",
			"default_speed":           1.0,
		},
		"viewers":   nil,
		"platforms": nil,
	}

	pretty, err := json.MarshalIndent(doc, "", "  ")
	must(err)
	must(os.WriteFile(path, append(pretty, '\n'), 0o644))
}

func writeGoBotStateFixture(dbPath string) {
	removeSQLiteFiles(dbPath)
	store, err := bot.OpenStore(dbPath)
	must(err)
	defer func() { must(store.Close()) }()

	must(store.SetSessionID(42))
	must(store.AddStreamIdentity("twitch", "mrpoundsign"))

	// Global vars
	must(store.SetGlobalVar("greeting", "string", "Hello chat!", false))
	must(store.SetGlobalVar("counter", "int", "17", false))
	must(store.SetGlobalVar("ratio", "float", "3.14", false))
	must(store.SetGlobalVar("feature_flag", "bool", "true", false))
	must(store.SetGlobalVar("tags", "list", `["cozy","parity"]`, false))

	// Session vars
	must(store.SetGlobalVar("session_topic", "string", "Blood Parity", true))
	must(store.SetGlobalVar("session_raids", "int", "2", true))

	// User vars
	must(store.SetUserVar("twitch", "12345", "points", "int", "250"))
	must(store.SetUserVar("twitch", "12345", "title", "string", "Founder"))
	must(store.SetUserVar("youtube", "yt-user-9", "notes", "list", `["vip","helpful"]`))

	// Groups
	must(store.AddGroup("VIPs"))
	must(store.AddGroup("Regulars"))
	must(store.AddUserToGroup("VIPs", "twitch", "12345", "Alice"))
	must(store.AddUserToGroup("Regulars", "youtube", "yt-user-9", "Bob"))

	// Quotes
	_, err = store.AddQuote("twitch", "12345", "Alice", "Hades II", "First parity quote!")
	must(err)
	_, err = store.AddQuote("youtube", "yt-user-9", "Bob", "Balatro", "Ship it.")
	must(err)

	// Reward counters
	must(store.IncrementRewardUserCounter("reward-hydrate", "12345", "alice", "Alice"))
	must(store.IncrementRewardUserCounter("reward-hydrate", "12345", "alice", "Alice"))
	must(store.IncrementRewardUserCounter("reward-hydrate", "67890", "charlie", "Charlie"))
}

func writeGoPluginsKVFixture(dbPath string) {
	removeSQLiteFiles(dbPath)
	kv := pluginhost.NewKVStore(dbPath)
	defer func() { must(kv.Close()) }()

	entries := []struct {
		plugin string
		key    string
		val    []byte
	}{
		{"plugin-alpha", "config/theme", []byte("obsidian")},
		{"plugin-alpha", "state/last_user", []byte("Alice")},
		{"plugin-alpha", "bin/header", []byte{0x00, 0x01, 0x02, 0xfe, 0xff, 0x80, 0x7f}},
		{"plugin-beta", "greeting", []byte("hello from Go")},
		{"plugin-beta", "bin/empty", []byte{}},
	}
	for _, e := range entries {
		if apiErr := kv.Set(context.Background(), e.plugin, e.key, e.val); apiErr != nil {
			must(fmt.Errorf("kv.Set(%s, %s): %s (%s)", e.plugin, e.key, apiErr.Message, apiErr.Detail))
		}
	}
}

func writeGoEventsFixture(dbPath string) {
	removeSQLiteFiles(dbPath)
	backend, err := eventlog.NewSQLiteBackend(dbPath)
	must(err)

	ctx := context.Background()
	base := time.UnixMilli(1700000000000).UTC()

	s1, err := backend.StartSession(ctx, base, "twitch", "mrpoundsign")
	must(err)
	must(backend.AddSessionPlatform(ctx, s1.ID, "youtube", "yt-main"))

	must(backend.Append(ctx, &eventlog.Entry{
		ID:            "ev-go-1",
		SessionID:     s1.ID,
		CreatedAt:     base.Add(10 * time.Second),
		UpdatedAt:     base.Add(10 * time.Second),
		Platform:      "twitch",
		Channel:       "mrpoundsign",
		Kind:          "message",
		UserID:        "12345",
		UserName:      "alice",
		DisplayName:   "Alice",
		Roles:         []string{"subscriber"},
		RawText:       "hello from go eventlog parity",
		SpokenText:    "alice says hello from go eventlog parity",
		VoiceID:       "kokoro:af_heart",
		Speed:         1.0,
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}))
	must(backend.Append(ctx, &eventlog.Entry{
		ID:            "ev-go-2",
		SessionID:     s1.ID,
		CreatedAt:     base.Add(20 * time.Second),
		UpdatedAt:     base.Add(20 * time.Second),
		Platform:      "twitch",
		Channel:       "mrpoundsign",
		Kind:          "cheer",
		IsPaidOrEvent: true,
		UserID:        "67890",
		UserName:      "bob",
		DisplayName:   "Bob",
		RawText:       "poggers stream hype Cheer500",
		SpokenText:    "bob cheered 500 bits",
		VoiceID:       "kokoro:bm_george",
		Speed:         1.0,
		Amount:        500,
		UnitAmount:    1,
		Currency:      "BITS",
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}))
	must(backend.Append(ctx, &eventlog.Entry{
		ID:             "ev-go-3",
		SessionID:      s1.ID,
		CreatedAt:      base.Add(30 * time.Second),
		UpdatedAt:      base.Add(30 * time.Second),
		Platform:       "youtube",
		Channel:        "yt-main",
		Kind:           "super_chat",
		IsPaidOrEvent:  true,
		UserID:         "yt-user-9",
		UserName:       "charlie",
		DisplayName:    "Charlie",
		RawText:        "こんにちは世界 great audio",
		TranslatedText: "Hello world great audio",
		SourceLang:     "ja",
		SpokenText:     "charlie sent super chat",
		VoiceID:        "supertonic:f1",
		Speed:          1.0,
		Amount:         10.0,
		UnitAmount:     10.0,
		Currency:       "USD",
		PassedFilters:  true,
		Spoken:         true,
		Outcome:        eventlog.OutcomeSpoken,
	}))
	must(backend.EndSession(ctx, s1.ID, base.Add(60*time.Second)))

	s2, err := backend.StartSession(ctx, base.Add(120*time.Second), "twitch", "mrpoundsign")
	must(err)
	must(backend.AddSessionPlatform(ctx, s2.ID, "kick", "kick-main"))

	must(backend.Append(ctx, &eventlog.Entry{
		ID:             "ev-go-4",
		SessionID:      s2.ID,
		CreatedAt:      base.Add(130 * time.Second),
		UpdatedAt:      base.Add(130 * time.Second),
		Platform:       "stt",
		Channel:        "",
		Kind:           "stt",
		UserID:         "",
		UserName:       "",
		DisplayName:    "",
		RawText:        "testing whisper voice transcription",
		TranslatedText: "[JA] 音声テスト",
		SourceLang:     "en",
		SpokenText:     "",
		VoiceID:        "",
		Speed:          1.0,
		PassedFilters:  false,
		Spoken:         false,
		Outcome:        eventlog.OutcomeSTT,
		OutcomeDetail:  "en • 180ms",
	}))
	must(backend.Append(ctx, &eventlog.Entry{
		ID:            "ev-go-5",
		SessionID:     s2.ID,
		CreatedAt:     base.Add(140 * time.Second),
		UpdatedAt:     base.Add(140 * time.Second),
		Platform:      "kick",
		Channel:       "kick-main",
		Kind:          "message",
		UserID:        "kick-42",
		UserName:      "dana",
		DisplayName:   "Dana",
		RawText:       "hello from kick chat",
		SpokenText:    "dana says hello from kick chat",
		VoiceID:       "kokoro:af_heart",
		Speed:         1.0,
		PassedFilters: true,
		Spoken:        true,
		Outcome:       eventlog.OutcomeSpoken,
	}))

	must(backend.WriteSnapshot(io.Discard))
	must(backend.Close())
}

func decodeJSONUseNumber(path string) (any, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, nil, fmt.Errorf("decode %s: %w", path, err)
	}
	// Reject trailing garbage.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, nil, fmt.Errorf("decode %s: unexpected trailing JSON data", path)
	}
	return v, raw, nil
}

func isAllowedPath(path string, allow map[string]struct{}) bool {
	if _, ok := allow[path]; ok {
		return true
	}
	for pattern := range allow {
		if strings.HasPrefix(path, pattern+".") || strings.HasPrefix(path, pattern+"[") {
			return true
		}
	}
	return false
}

func joinObjectPath(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}

func jsonTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case json.Number:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func numbersEqual(a, b json.Number) bool {
	if a.String() == b.String() {
		return true
	}
	ra, okA := new(big.Rat).SetString(a.String())
	rb, okB := new(big.Rat).SetString(b.String())
	if okA && okB {
		return ra.Cmp(rb) == 0
	}
	return false
}

func formatCompact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	s := string(b)
	if len(s) > 120 {
		return s[:117] + "..."
	}
	return s
}

func diffJSON(path string, before, after any, allow map[string]struct{}, diffs *[]string) {
	if path != "" && isAllowedPath(path, allow) {
		return
	}
	bt := jsonTypeName(before)
	at := jsonTypeName(after)
	if bt != at {
		*diffs = append(*diffs, fmt.Sprintf("%s: type mismatch: before=%s (%s) after=%s (%s)", path, bt, formatCompact(before), at, formatCompact(after)))
		return
	}

	switch bv := before.(type) {
	case nil:
		return
	case bool:
		av := after.(bool)
		if bv != av {
			*diffs = append(*diffs, fmt.Sprintf("%s: value mismatch: before=%v after=%v", path, bv, av))
		}
	case json.Number:
		av := after.(json.Number)
		if !numbersEqual(bv, av) {
			*diffs = append(*diffs, fmt.Sprintf("%s: number mismatch: before=%s after=%s", path, bv, av))
		}
	case string:
		av := after.(string)
		if bv != av {
			*diffs = append(*diffs, fmt.Sprintf("%s: string mismatch: before=%q after=%q", path, bv, av))
		}
	case []any:
		av := after.([]any)
		if len(bv) != len(av) {
			*diffs = append(*diffs, fmt.Sprintf("%s: array length mismatch: before=%d after=%d", path, len(bv), len(av)))
		}
		n := min(len(bv), len(av))
		for i := 0; i < n; i++ {
			elemPath := fmt.Sprintf("%s[%d]", path, i)
			diffJSON(elemPath, bv[i], av[i], allow, diffs)
		}
	case map[string]any:
		av := after.(map[string]any)
		keySet := make(map[string]struct{}, len(bv)+len(av))
		for k := range bv {
			keySet[k] = struct{}{}
		}
		for k := range av {
			keySet[k] = struct{}{}
		}
		keys := make([]string, 0, len(keySet))
		for k := range keySet {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			childPath := joinObjectPath(path, k)
			if isAllowedPath(childPath, allow) {
				continue
			}
			bVal, inBefore := bv[k]
			aVal, inAfter := av[k]
			switch {
			case inBefore && !inAfter:
				*diffs = append(*diffs, fmt.Sprintf("%s: missing key in after (before=%s)", childPath, formatCompact(bVal)))
			case !inBefore && inAfter:
				*diffs = append(*diffs, fmt.Sprintf("%s: unexpected extra key in after (after=%s)", childPath, formatCompact(aVal)))
			default:
				diffJSON(childPath, bVal, aVal, allow, diffs)
			}
		}
	}
}

func runVerifyConfig(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: parity_go --verify-config <before.json> <after.json> [--allow-changed <dot.path>]...")
		return 2
	}
	beforePath := args[0]
	afterPath := args[1]
	allow := make(map[string]struct{})
	for i := 2; i < len(args); i++ {
		arg := args[i]
		if arg == "--allow-changed" {
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "parity_go --verify-config: --allow-changed requires a path argument")
				return 2
			}
			i++
			p := strings.TrimSpace(args[i])
			if p != "" {
				allow[p] = struct{}{}
			}
		} else if after, ok := strings.CutPrefix(arg, "--allow-changed="); ok {
			p := strings.TrimSpace(after)
			if p == "" {
				fmt.Fprintln(os.Stderr, "parity_go --verify-config: --allow-changed requires a non-empty path")
				return 2
			}
			allow[p] = struct{}{}
		} else {
			fmt.Fprintf(os.Stderr, "parity_go --verify-config: unknown argument %q\n", arg)
			return 2
		}
	}

	beforeDoc, _, err := decodeJSONUseNumber(beforePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify-config error: %v\n", err)
		return 1
	}
	afterDoc, afterRaw, err := decodeJSONUseNumber(afterPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify-config error: %v\n", err)
		return 1
	}

	// Validate after.json through real Go pkg/config.Load() on a temp copy so
	// schema migration never mutates the caller's file in place.
	tmpFile, err := os.CreateTemp("", "parity-verify-config-*.json")
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify-config error creating temp file: %v\n", err)
		return 1
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmpFile.Write(afterRaw); err != nil {
		_ = tmpFile.Close()
		fmt.Fprintf(os.Stderr, "verify-config error writing temp file: %v\n", err)
		return 1
	}
	if err := tmpFile.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "verify-config error closing temp file: %v\n", err)
		return 1
	}
	if _, err := config.Load(tmpPath); err != nil {
		fmt.Fprintf(os.Stderr, "verify-config error: pkg/config.Load(%s) failed: %v\n", afterPath, err)
		return 1
	}

	var diffs []string
	diffJSON("", beforeDoc, afterDoc, allow, &diffs)
	if len(diffs) > 0 {
		fmt.Fprintf(os.Stderr, "verify-config FAILED (%d difference(s)):\n", len(diffs))
		for _, d := range diffs {
			fmt.Fprintf(os.Stderr, "  - %s\n", d)
		}
		return 1
	}

	fmt.Printf("verify-config PASSED: %s matches %s (allow_changed=%d, config.Load=ok)\n", afterPath, beforePath, len(allow))
	return 0
}

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "--verify-config" {
		os.Exit(runVerifyConfig(os.Args[2:]))
	}

	outDir := "build/blood-parity"
	if len(os.Args) >= 2 {
		outDir = os.Args[1]
	}
	must(os.MkdirAll(outDir, 0o755))

	// 1. Audio chimes + constant-power pan
	chime, sr := audio.DefaultChimeSamples()
	writeF32(filepath.Join(outDir, "chime.f32"), chime)

	tchime, _ := audio.DefaultTranslationChimeSamples()
	writeF32(filepath.Join(outDir, "trans_chime.f32"), tchime)

	tone := make([]float32, 2400)
	for i := range tone {
		tone[i] = float32(0.5 * math.Sin(2.0*math.Pi*440.0*float64(i)/float64(sr)))
	}
	_, _, pan := audio.PanMonoToStereo(tone, 1.0, 0.35)
	writeF32(filepath.Join(outDir, "pan.f32"), pan)

	// 1b. All 8 built-in sound presets + 4 earcons
	presetIDs := []string{
		"soft_beep", "double_beep", "gentle_chime", "triple_chime",
		"soft_bell", "descending_alert", "sonar_ping", "woodblock_tap",
	}
	for _, pid := range presetIDs {
		samples, ok := audio.SynthesizeSoundPreset(pid, sr)
		if !ok {
			must(fmt.Errorf("missing preset %s", pid))
		}
		writeF32(filepath.Join(outDir, "preset_"+pid+".f32"), samples)
	}
	earcons := []audio.EarconKind{
		audio.EarconStreamOnline, audio.EarconStreamOffline,
		audio.EarconMention, audio.EarconWakeWord,
	}
	for _, ek := range earcons {
		writeF32(filepath.Join(outDir, "earcon_"+string(ek)+".f32"), audio.SynthesizeEarcon(ek, sr))
	}

	// 2. control.v1 Protobuf wire bytes
	env := &controlv1.ServerEnvelope{
		RequestId: "req-parity-1",
		Ok:        true,
		Payload: &controlv1.ServerEnvelope_State{
			State: &controlv1.StateSnapshot{
				TtsEnabled:         true,
				OutputMode:         controlv1.TTSOutputMode_TTS_OUTPUT_MODE_ALWAYS_ON,
				IdleSeconds:        12,
				IdleTimeoutSeconds: 300,
				SpeakingActive:     true,
				Paused:             false,
				Panicked:           false,
				QueueDepth:         3,
				Volume:             0.75,
				CurrentVoice:       "af_heart",
				CurrentlySpeaking:  "Hello chat!",
			},
		},
	}
	pbBytes, err := proto.Marshal(env)
	must(err)
	must(os.WriteFile(filepath.Join(outDir, "control_env.pb"), pbBytes, 0o644))

	// 3. Chat sanitizer reference vectors
	sanitizer := chat.NewSanitizer(300)
	chatInputs := []struct {
		text    string
		blocked string
	}{
		{"Heeeeeyyy!! Check out https://example.com awesomeeeee!!", ""},
		{"hello badword world", "badword"},
		{"日本語テスト https://youtu.be/abc 123", ""},
		{"", ""},
		{"   spaces   and\ttabs   ", ""},
		{"go go go go chat!!", ""},
	}
	var chatLines []string
	for _, ci := range chatInputs {
		var blocked []string
		if ci.blocked != "" {
			blocked = strings.Split(ci.blocked, ",")
		}
		clean := sanitizer.SanitizeWithOptions(ci.text, chat.SanitizeOptions{
			SpeakEmotes:       false,
			DeduplicateEmotes: true,
			MaxDuplicateWords: 2,
			BlockedWords:      blocked,
			StripZalgo:        true,
			StripASCIIArt:     true,
		})
		escIn := strings.ReplaceAll(ci.text, "\t", "\\t")
		chatLines = append(chatLines, fmt.Sprintf("%s\t%s\t%s", escIn, ci.blocked, clean))
	}
	must(os.WriteFile(filepath.Join(outDir, "chat_cases.tsv"), []byte(strings.Join(chatLines, "\n")+"\n"), 0o644))

	// 3b. Twitch emote prefix stripping reference vectors
	prefixCases := []struct {
		name    string
		ownerID string
	}{
		{"mrpouEnhance", "12345"},
		{"mrpouBigBrain_HF", "12345"},
		{"mrpouHype2025", "12345"},
		{"cmonBruh", ""},
		{"customEmote", "0"},
	}
	var prefLines []string
	for _, pc := range prefixCases {
		want := chat.StripTwitchEmotePrefix(pc.name, pc.ownerID)
		prefLines = append(prefLines, fmt.Sprintf("%s\t%s\t%s", pc.name, pc.ownerID, want))
	}
	must(os.WriteFile(filepath.Join(outDir, "emote_prefix_cases.tsv"), []byte(strings.Join(prefLines, "\n")+"\n"), 0o644))

	// 4. TTS sentence chunker reference vectors
	chunkInputs := []string{
		"Hello world! How are you today? Great.",
		"Dr. Smith arrived today. Welcome!",
		"First clause, second clause. Third sentence!",
		"Single line without punctuation",
	}
	var chunkLines []string
	for _, in := range chunkInputs {
		got := tts.SplitIntoSentences(in)
		chunkLines = append(chunkLines, fmt.Sprintf("%s\t%s", in, strings.Join(got, "|")))
	}
	must(os.WriteFile(filepath.Join(outDir, "chunk_cases.tsv"), []byte(strings.Join(chunkLines, "\n")+"\n"), 0o644))

	// 5. Config defaults snapshot
	cfg := config.DefaultConfig()
	cfgText := fmt.Sprintf(
		"version=%d\nmax_age_seconds=%d\ncatchup_threshold=%d\ncatchup_speed=%.2f\n",
		cfg.Version,
		cfg.Queue.MaxAgeSeconds,
		cfg.Queue.CatchupThreshold,
		cfg.Queue.CatchupSpeed,
	)
	must(os.WriteFile(filepath.Join(outDir, "config_defaults.txt"), []byte(cfgText), 0o644))

	// 6. Full Go config fixture (all sections + unknown keys) & null slices/maps fixture
	fullCfgPath := filepath.Join(outDir, "full_go_config.json")
	writeFullGoConfig(fullCfgPath)
	nullCfgPath := filepath.Join(outDir, "null_slices_go_config.json")
	writeNullSlicesGoConfig(nullCfgPath)

	// 7. Real Go SQLite fixtures (bot_state.db, plugins_kv.db, go_events.db)
	botDBPath := filepath.Join(outDir, "go_bot_state.db")
	writeGoBotStateFixture(botDBPath)
	kvDBPath := filepath.Join(outDir, "go_plugins_kv.db")
	writeGoPluginsKVFixture(kvDBPath)
	eventsDBPath := filepath.Join(outDir, "go_events.db")
	writeGoEventsFixture(eventsDBPath)

	fmt.Printf("wrote Go parity fixtures to %s (chime=%d, trans=%d, pan=%d, presets=8, earcons=4, pb=%d bytes, chat=%d, prefixes=%d, chunk=%d, full_config=ok, null_config=ok, bot_db=ok, kv_db=ok, events_db=ok)\n",
		outDir, len(chime), len(tchime), len(pan), len(pbBytes), len(chatInputs), len(prefixCases), len(chunkInputs))
}
