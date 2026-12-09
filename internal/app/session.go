package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/internal/ws/controlv1"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/bots"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/platform/kick"
	"github.com/mrpoundsign/TownCrier/pkg/platform/tiktok"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/queue"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

const (
	translationAPIKeySecretKey = "translation_api_key"
	remoteAuthTokenSecretKey   = "remote_auth_token"
)

var (
	ErrAlreadyStarted = errors.New("session already started")
	ErrNotRunning     = errors.New("session not running")
)

// Session coordinates application state, configuration, secrets, and subsystems.
type Session struct {
	mu      sync.RWMutex
	running bool
	closed  atomic.Bool

	cfg     *config.Config
	secrets secrets.Store

	player     audio.Player
	engine     tts.Engine
	queue      *queue.Queue
	router     *chat.Router
	sanitizer  *chat.Sanitizer
	copypasta  *chat.CopypastaFilter
	bots       *bots.Matcher
	translator *translate.Service
	eventLog   *eventlog.Manager
	eventSeq   atomic.Uint64

	twitchConnector   *twitch.Connector
	twitchOAuth       *twitch.OAuthManager
	twitchBotOAuth    *twitch.OAuthManager
	onTwitchStatus    func(status string, detail string)
	youtubeConnector  *youtube.Connector
	youtubeOAuth      *youtube.OAuthManager
	onYouTubeStatus   func(status string, detail string)
	tiktokConnector   *tiktok.Connector
	onTikTokStatus    func(status string, detail string)
	tiktokLikes       *tiktokLikeTracker
	kickConnector     *kick.Connector
	kickOAuth         *kick.OAuthManager
	onKickStatus      func(status string, detail string)
	onEventDispatched func(event *chat.Event, voiceID string)
	onTTSModeState    func(mode string, speakingActive bool, userIdle bool)
	onVolumeChanged   func(vol float32)
	wsServer          *ws.Server
	pluginMgr         *pluginhost.Manager
	botEngine         *bot.Engine
	sbServer          *streamerbot.WSServer
	sbBridge          *streamerbot.WSBridge
	sbInstanceID      string
	sbBridgeStatusMu  sync.Mutex
	onSBBridgeStatus  func(streamerbot.BridgeStatus)
	lastSBBridgeKey   string
	onOBSStatus       func(st obs.ClientStatus)
	extraOBSStatus    []func(st obs.ClientStatus)
	obsConnected      atomic.Bool

	idleProvider    func() time.Duration
	userIdle        bool
	lastOutputMode  string
	lastSpeakActive bool
	idleStopCh      chan struct{}
	idleWg          sync.WaitGroup
	alertCache      *audio.AlertSoundCache
	lastAlertAt     time.Time
	micMonitor      *audio.CaptureMonitor
	onMicLevel      func(levelDB float32, active bool)

	extraOutputsMu     sync.Mutex
	extraPlayers       map[string]*managedAudioOutput
	extraPlayerFactory func(deviceID string) (audio.Player, error)

	streamMu        sync.Mutex
	livePlatforms   map[string]string
	activeSessionID int64
	liveRunID       int64
	startedAt       time.Time
	configStore     config.Store
	configUpdateMu  sync.Mutex

	heldMu        sync.Mutex
	heldMessages  []twitch.AutoModHoldEvent
	heldListeners map[uint64]func()
	heldSubSeq    atomic.Uint64

	ephemeralOverlayMu   sync.Mutex
	ephemeralOverlaySubs map[uint64]func(*eventlog.Entry)
	ephemeralOverlaySeq  atomic.Uint64

	sttMu            sync.Mutex
	sttSyncMu        sync.Mutex
	sttModelDir      string
	sttEngine        stt.Engine
	sttEngineKey     string
	sttEngineFactory func(family, baseDir string, numThreads int, useGPU bool) (stt.Engine, error)
	sttSegmenter     stt.Segmenter
	sttSegKey        string
	sttSegFactory    func(cfg stt.SegmenterConfig) (stt.Segmenter, error)
	sttUttCh         chan []float32
	sttPartialCh     chan []float32
	sttStopCh        chan struct{}
	sttWg            sync.WaitGroup
	sttSpeaking            atomic.Bool
	sttOverlaySpeaking     atomic.Bool
	sttTranscribing        atomic.Bool
	sttLastDecodeMs        atomic.Int64
	sttSeq                 atomic.Uint64
	sttUttGen              atomic.Uint64
	obsMuteSyncGen         atomic.Uint64
	obsMuteSyncMu          sync.Mutex
	lastOBSMuteSyncKey     string
	micMuted               atomic.Bool
	obsMicMuted            atomic.Bool
	micManualOverride      atomic.Bool
	botSubtitlesPaused     atomic.Bool
	latestSubtitle         *ws.SubtitleEvent
	onVoiceSubtitle        func(ev ws.SubtitleEvent)
	onSTTStatus            func(speaking bool, transcribing bool, errText string)
	extraSTTStatus         []func(speaking bool, transcribing bool, errText string)
	onSubtitlesPauseState  []func()
	onMicMuteState         []func()
	recentVoiceTranscripts []bot.VoiceTranscriptEvent
	onVoiceTranscripts     []func(bot.VoiceTranscriptEvent)

	notifyMu      sync.RWMutex
	notifyHandler func(title, body string)
	promptMu      sync.RWMutex
	promptHandler func(ctx context.Context, title, prompt, defaultVal string) (string, bool)
	botDataDir    string

	remoteMu       sync.RWMutex
	remoteClient   *remote.Client
	remoteUnsub    func()
	onRemoteStatus map[uint64]func(connected bool, info remote.InfoResponse, lastErr string)
	remoteSubSeq   atomic.Uint64
}

// NewSession creates an application session initialized with configuration, secret store, and config store.
func NewSession(cfg *config.Config, store secrets.Store, configStore config.Store) *Session {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	if store == nil {
		store = secrets.NewMemoryStore()
	}
	if configStore == nil {
		configStore = config.NewMemoryStore(cfg)
	}

	matcher, _ := bots.NewMatcher()
	sanitizer := chat.NewSanitizer(chat.DefaultMaxRunes)
	router := chat.NewRouter()

	cfgClone := cfg.Clone()
	tts.SetCustomVoiceBlends(cfgClone.TTS.CustomBlends)
	tts.SetAutoVoiceBlends(tts.EffectiveAutoBlends(
		cfgClone.TTS.EffectiveEnabledModels(),
		cfgClone.GlobalChatRules.DisabledChatterVoices,
		cfgClone.GlobalChatRules.HashChatterVoices,
		cfgClone.GlobalChatRules.AutoBlendCount,
	))
	initMode := config.NormalizeTTSOutputMode(cfgClone.TTS.OutputMode)
	trSvc := translate.NewService()
	if loc := strings.TrimSpace(configStore.Location()); loc != "" {
		cacheDir := filepath.Join(filepath.Dir(loc), "cache")
		trSvc.SetDiskCachePath(filepath.Join(cacheDir, "translations.json"))
		router.PronounCache().SetDiskCachePath(filepath.Join(cacheDir, "pronouns.json"))
	}
	s := &Session{
		cfg:             cfgClone,
		secrets:         store,
		configStore:     configStore,
		router:          router,
		sanitizer:       sanitizer,
		copypasta:       chat.NewCopypastaFilter(),
		bots:            matcher,
		translator:      trSvc,
		twitchOAuth:     twitch.NewOAuthManager("", store),
		twitchBotOAuth:  twitch.NewBotOAuthManager("", store),
		youtubeOAuth:    youtube.NewOAuthManager("", "", store),
		kickOAuth:       kick.NewOAuthManager("", "", store),
		livePlatforms:   make(map[string]string),
		startedAt:       time.Now().UTC(),
		idleProvider:    SystemIdleDuration,
		lastOutputMode:  initMode,
		lastSpeakActive: cfgClone.TTS.Enabled && initMode == config.TTSModeAlwaysOn,
		alertCache:      audio.NewAlertSoundCache(),
	}
	initThresh := cfgClone.Audio.MicThresholdDB
	if initThresh == 0 {
		initThresh = config.DefaultMicThresholdDB
	}
	initRelMs := cfgClone.Audio.MicReleaseMs
	if initRelMs <= 0 {
		initRelMs = config.DefaultMicReleaseMs
	}
	s.micMonitor = audio.NewCaptureMonitor(initThresh, time.Duration(initRelMs)*time.Millisecond)
	s.micMonitor.SetOnActiveChange(s.handleMicGateActiveChange)
	s.micMonitor.SetOnLevelUpdate(s.handleMicGateLevelUpdate)
	s.micMonitor.SetOnSamples(s.handleCapturedMicSamples)
	router.SetVoicePoolProvider(func(c *config.Config) []string {
		var voices []string
		var models []string
		if eng := s.Engine(); eng != nil {
			voices = slices.Clone(eng.Voices())
			if me, ok := eng.(*tts.MultiEngine); ok {
				models = me.LoadedFamilies()
			}
		}
		if len(models) == 0 && c != nil {
			models = c.TTS.EffectiveEnabledModels()
		}
		if len(voices) == 0 && len(models) > 0 {
			voices = tts.VoiceIDsForModels(models)
		}
		if c != nil && c.GlobalChatRules.AutoBlendCount > 0 && len(models) > 0 {
			voices = append(voices, tts.AutoVoiceIDsForModels(models)...)
		}
		return voices
	})

	s.twitchConnector = twitch.NewConnector(
		func(event *chat.Event) {
			_ = s.DispatchEvent(event)
		},
		func(modEvent *chat.ModerationEvent) {
			s.DispatchModeration(modEvent)
		},
		func(status twitch.ConnectionStatus, detail string) {
			s.mu.RLock()
			fn := s.onTwitchStatus
			s.mu.RUnlock()
			if fn != nil {
				fn(string(status), detail)
			}
		},
	)
	s.twitchConnector.SetOAuthManager(s.twitchOAuth)
	s.twitchConnector.SetBotOAuthManager(s.twitchBotOAuth)
	s.twitchOAuth.AddOnAuthChange(func() {
		s.RefreshTwitchOAuth()
	})
	s.twitchConnector.SetOnAutoModHold(s.HandleAutoModHold)
	s.twitchConnector.SetOnStreamStateChange(func(live bool) {
		ch := ""
		if s.twitchConnector != nil {
			ch = s.twitchConnector.Channel()
		}
		s.UpdatePlatformStreamState("twitch", ch, live)
	})

	s.youtubeConnector = youtube.NewConnector(
		func(event *chat.Event) {
			_ = s.DispatchEvent(event)
		},
		func(modEvent *chat.ModerationEvent) {
			s.DispatchModeration(modEvent)
		},
		func(status youtube.ConnectionStatus, detail string) {
			target := detail
			if s.youtubeConnector != nil && s.youtubeConnector.Target() != "" {
				target = s.youtubeConnector.Target()
			}
			s.UpdatePlatformStreamState("youtube", target, status == youtube.StatusConnected)

			s.mu.RLock()
			fn := s.onYouTubeStatus
			s.mu.RUnlock()
			if fn != nil {
				fn(string(status), detail)
			}
		},
	)
	s.youtubeConnector.SetOAuthManager(s.youtubeOAuth)

	s.tiktokConnector = tiktok.NewConnector(
		func(event *chat.Event) {
			_ = s.DispatchEvent(event)
		},
		func(status tiktok.ConnectionStatus, detail string) {
			user := detail
			if s.tiktokConnector != nil && s.tiktokConnector.Username() != "" {
				user = s.tiktokConnector.Username()
			}
			log.Printf("[Session] TikTok status update: status=%s detail=%q user=%q", status, detail, user)
			s.UpdatePlatformStreamState("tiktok", user, status == tiktok.StatusConnected)
			if (status == tiktok.StatusDisconnected || status == tiktok.StatusWaitingForStream) && s.tiktokLikes != nil {
				s.tiktokLikes.Reset()
			}

			s.mu.RLock()
			fn := s.onTikTokStatus
			s.mu.RUnlock()
			if fn != nil {
				fn(string(status), detail)
			}
		},
	)

	s.kickConnector = kick.NewConnector(
		func(event *chat.Event) {
			_ = s.DispatchEvent(event)
		},
		func(modEvent *chat.ModerationEvent) {
			s.DispatchModeration(modEvent)
		},
		func(status kick.ConnectionStatus, detail string) {
			s.mu.RLock()
			fn := s.onKickStatus
			s.mu.RUnlock()
			if fn != nil {
				fn(string(status), detail)
			}
		},
	)
	s.kickConnector.SetOAuthManager(s.kickOAuth)
	s.kickConnector.SetOnStreamStateChange(func(live bool) {
		ch := ""
		if s.kickConnector != nil {
			ch = s.kickConnector.Channel()
		}
		s.UpdatePlatformStreamState("kick", ch, live)
	})

	s.queue = queue.NewQueue(nil, nil, s.Config)
	s.queue.SetPlayerResolver(s.resolveOutputPlayer)
	s.queue.SetMicGateFunc(s.IsMicGatePausing)
	s.queue.SetOnItemOutcome(func(item *queue.Item, spoken bool, outcome string, detail string) {
		if item == nil {
			return
		}
		if s.router != nil {
			if spoken && item.Event != nil {
				s.router.TouchSpeaker(item.Event)
			} else if !spoken {
				s.router.ResetSpeaker()
			}
		}
		if item.ID == "" {
			return
		}
		elog := s.EventLogger()
		if elog == nil {
			return
		}
		_ = elog.UpdateOutcome(context.Background(), item.ID, eventlog.OutcomeUpdate{
			Spoken:        spoken,
			Outcome:       eventlog.EventOutcome(outcome),
			OutcomeDetail: detail,
			Speed:         item.Speed,
		})
	})

	s.wsServer = ws.NewServer(s)
	initCtrlOn, initTTSOverlayOn, initChatOverlayOn, _ := cfgClone.EffectiveWebSocketFeatures()
	s.wsServer.SetFeatures(initCtrlOn, initTTSOverlayOn, initChatOverlayOn)
	s.wsServer.SetOverlayMode(cfgClone.WebSocket.OverlayMode)
	s.wsServer.SetSubtitlesOverlayEnabled(cfgClone.EffectiveSubtitlesOverlayEnabled())
	s.wsServer.SetOverlayDesignerEnabled(cfgClone.WebSocket.OverlayDesignerEnabled)
	s.initStreamerBotCompat()
	s.wsServer.SetStreamerBotHandler(s.sbServer.HTTPHandler())

	s.tiktokLikes = newTikTokLikeTracker(
		defaultTikTokLikeDebounce,
		defaultTikTokLikeMaxHold,
		func(channel string, total int) {
			if s.wsServer != nil {
				s.wsServer.BroadcastOverlayTikTokLikes(channel, total)
			}
		},
		func(entry *eventlog.Entry) {
			s.broadcastEphemeralOverlayEntry(entry)
		},
	)
	s.tiktokConnector.SetOnRoomLikes(func(channel string, totalLikes int) {
		if s.tiktokLikes != nil {
			s.tiktokLikes.SeedRoomLikes(channel, totalLikes)
		}
	})
	s.tiktokConnector.SetOutboundChatSender(s.sendTikTokChatViaTikFinity)

	pluginBaseDir := ""
	pluginKVPath := ":memory:"
	botDBPath := ":memory:"
	botDataDir := ""
	if loc := strings.TrimSpace(configStore.Location()); loc != "" && loc != "memory" {
		baseDir := filepath.Dir(loc)
		pluginBaseDir = filepath.Join(baseDir, "plugins")
		pluginKVPath = filepath.Join(pluginBaseDir, "plugins_kv.db")
		botDataDir = filepath.Join(baseDir, "bot-data")
		if !testing.Testing() {
			botDBPath = filepath.Join(baseDir, "bot_state.db")
		}
	}
	s.botDataDir = botDataDir

	if botStore, bErr := bot.OpenStore(botDBPath); bErr != nil {
		log.Printf("[Session] Warning: failed to open bot state store (%s): %v", botDBPath, bErr)
	} else {
		s.botEngine = bot.NewEngine(botStore, bot.HostBridge{
			GetConfig:    s.ConfigSnapshot,
			IsStreamLive: s.IsStreamLive,
			SpeakTTS: func(text, voiceID string, speed float32, priority int, username string) error {
				return s.SpeakCustom(ws.SpeakRequest{
					Text:     text,
					VoiceID:  voiceID,
					Speed:    speed,
					Priority: priority,
					Username: username,
				})
			},
			SpeakTTSOnOutput: func(text, voiceID string, speed float32, priority int, username, outputID string) error {
				return s.SpeakCustom(ws.SpeakRequest{
					Text:     text,
					VoiceID:  voiceID,
					Speed:    speed,
					Priority: priority,
					Username: username,
					OutputID: outputID,
				})
			},
			PlaySound: s.PlaySoundFile,
			PlaySoundWithOptions: func(ctx context.Context, outputID, presetID, path string, volume float32) error {
				_, err := s.PlaySoundWithOptions(ctx, outputID, presetID, path, volume, false)
				return err
			},
			SendChat:               s.SendPlatformChat,
			ConnectedChatPlatforms: s.ConnectedOutboundChatPlatforms,
			Moderate:               s.ModeratePlatformUser,
			UpdateRedemptionStatus: s.UpdatePlatformRedemptionStatus,
			PlatformAction:         s.ExecutePlatformAction,
			LookupChannelInfo:      s.LookupBotChannelInfo,
			LookupBroadcasterInfo:  s.LookupBotBroadcasterInfo,
			OverlayBroadcast: func(pluginUUID, eventName, jsonPayload string) {
				if s.wsServer != nil {
					s.wsServer.BroadcastPluginEvent(pluginUUID, eventName, jsonPayload)
				}
				s.broadcastStreamerBotCustomEvent(eventName, jsonPayload)
			},
			RunPluginAction: func(ctx context.Context, pluginUUID, actionID string, args *pluginv1.ActionArgs) (bool, *pluginv1.ActionArgs, error) {
				if s.pluginMgr == nil {
					return false, args, errors.New("plugin manager unavailable")
				}
				return s.pluginMgr.RunPluginAction(ctx, pluginUUID, actionID, args)
			},
			RunStreamerBotAction: func(ctx context.Context, actionIDOrName string, args map[string]string) error {
				if s.sbBridge == nil {
					return errors.New("streamer.bot bridge unavailable")
				}
				return s.sbBridge.DoAction(ctx, actionIDOrName, args)
			},
			GetOBSPassword: func() string {
				if s.secrets == nil {
					return ""
				}
				pw, _ := s.secrets.Get(config.SecretOBSPassword)
				return pw
			},
			OnOBSStatus: func(st obs.ClientStatus) {
				s.handleOBSStatusForVoiceSubtitles(st)
				connected := st.State == obs.StateConnected
				if prev := s.obsConnected.Swap(connected); prev != connected && s.sbServer != nil {
					s.sbServer.BroadcastOBSConnectionState(connected, st.Address)
				}
				s.mu.RLock()
				fn := s.onOBSStatus
				extras := slices.Clone(s.extraOBSStatus)
				s.mu.RUnlock()
				if fn != nil {
					fn(st)
				}
				for _, extra := range extras {
					if extra != nil {
						extra(st)
					}
				}
			},
			OnOBSEvent: func(ev obs.Event) {
				s.handleOBSEventForVoiceSubtitles(ev)
				if s.sbServer != nil {
					s.sbServer.BroadcastOBSEvent(ev.Type, ev.Data)
				}
			},
			ControlVoiceSubtitles:  s.ControlVoiceSubtitles,
			IsVoiceSubtitlesPaused: s.IsVoiceSubtitlesPaused,
			OnCommandTriggered: func(cmd config.BotCommandDef, ev *chat.Event, rawInput string) {
				if s.sbServer == nil || ev == nil {
					return
				}
				cmdName := strings.TrimSpace(cmd.Name)
				if cmdName == "" {
					cmdName = cmd.Trigger
				}
				s.sbServer.BroadcastCommandTriggered(cmd.ID, cmdName, cmd.Trigger, ev.Platform, ev.UserID, ev.UserName, ev.DisplayName, rawInput)
			},
			OnActionLifecycle: func(actionID, actionName string, completed bool) {
				if s.sbServer != nil {
					s.sbServer.BroadcastActionLifecycle(actionID, actionName, completed)
				}
			},
			BotControl:       s.handleBotControlSubAction,
			SendNotification: s.sendOSNotification,
			PromptInput:      s.promptInput,
			BotDataDir:       botDataDir,
			Logf:             log.Printf,
		})
		botStore.SetOnGlobalVarChange(func(ch bot.GlobalVarChange) {
			if s.sbServer == nil || !s.sbServer.IsActive() {
				return
			}
			var oldVal, newVal any
			if ch.HasOld {
				oldVal = parseTypedBotVarValue(ch.OldKind, ch.OldValue)
			}
			if !ch.Deleted {
				newVal = parseTypedBotVarValue(ch.NewKind, ch.NewValue)
			}
			s.sbServer.BroadcastGlobalVariableUpdated(ch.Key, oldVal, newVal, !ch.Ephemeral)
		})
	}

	var pluginWorkDirs map[string]string
	if botDataDir != "" {
		pluginWorkDirs = map[string]string{
			"com.mrpoundsign.towncrier.sbcompat": botDataDir,
		}
	}
	s.pluginMgr = pluginhost.NewManager(pluginhost.Options{
		BaseDir:        pluginBaseDir,
		KVDBPath:       pluginKVPath,
		PluginWorkDirs: pluginWorkDirs,
		Secrets:        store,
		Callbacks: pluginhost.HostCallbacks{
			AppVersion: "v0.5.0-beta2",
			OnSpeak: func(req pluginhost.SpeakRequest) error {
				return s.SpeakCustom(ws.SpeakRequest{
					Text:     req.Text,
					VoiceID:  req.VoiceID,
					Speed:    req.Speed,
					Priority: req.Priority,
					Username: req.Username,
				})
			},
			OnOverlayBroadcast: func(pluginUUID, eventName, jsonPayload string) {
				if s.wsServer != nil {
					s.wsServer.BroadcastPluginEvent(pluginUUID, eventName, jsonPayload)
				}
			},
			GetConfig:    s.Config,
			UpdateConfig: s.UpdateConfig,
			OnSendChat: func(ctx context.Context, _ string, req *pluginv1.SendChatRequest) error {
				return s.SendPlatformChat(ctx, req.GetPlatform(), req.GetChannel(), req.GetText(), req.GetReplyToMessageId(), req.GetAsAnnouncement(), req.GetSendAs())
			},
			OnModerate: func(ctx context.Context, _ string, req *pluginv1.ModerateRequest) error {
				return s.ModeratePlatformUser(ctx, req.GetPlatform(), req.GetAction(), req.GetUserId(), req.GetUserName(), req.GetMessageId(), int(req.GetDurationSeconds()), req.GetReason())
			},
			OnGetVar: func(_ context.Context, _ string, req *pluginv1.GetVarRequest) (*pluginv1.ActionValue, bool, error) {
				return s.getBotVarProto(req)
			},
			OnSetVar: func(_ context.Context, _ string, req *pluginv1.SetVarRequest) error {
				return s.setBotVarProto(req)
			},
			OnEmitTrigger: func(_ context.Context, _ string, req *pluginv1.EmitTriggerRequest) error {
				if s.botEngine == nil {
					return errors.New("bot engine unavailable")
				}
				args := make(map[string]string, len(req.GetArgs().GetArgs()))
				for k, v := range req.GetArgs().GetArgs() {
					args[k] = botActionValueToString(v)
				}
				s.botEngine.OnPluginTrigger(req.GetTriggerId(), args)
				return nil
			},
			OnRunBotAction: func(_ context.Context, _ string, req *pluginv1.RunBotActionRequest) error {
				if s.botEngine == nil {
					return errors.New("bot engine unavailable")
				}
				args := make(map[string]string, len(req.GetArgs().GetArgs()))
				for k, v := range req.GetArgs().GetArgs() {
					args[k] = botActionValueToString(v)
				}
				return s.botEngine.RunActionAsync(req.GetActionIdOrName(), args, req.GetRunImmediately())
			},
			OnOBS: func(ctx context.Context, _ string, req *pluginv1.OBSRequest) (*pluginv1.OBSResponse, error) {
				return s.handlePluginOBS(ctx, req)
			},
			OnPlaySound: func(ctx context.Context, _ string, req *pluginv1.PlaySoundRequest) (*pluginv1.PlaySoundResponse, error) {
				return s.handlePluginPlaySound(ctx, req)
			},
			OnGroup: func(_ context.Context, _ string, req *pluginv1.GroupRequest) (*pluginv1.GroupResponse, error) {
				return s.handlePluginGroup(req)
			},
			OnListVars: func(_ context.Context, _ string, req *pluginv1.ListVarsRequest) (*pluginv1.ListVarsResponse, error) {
				return s.handlePluginListVars(req)
			},
			OnPlatformAction: func(ctx context.Context, _ string, req *pluginv1.PlatformActionRequest) (*pluginv1.PlatformActionResponse, error) {
				return s.handlePluginPlatformAction(ctx, req)
			},
			OnBotControl: func(_ context.Context, _ string, req *pluginv1.BotControlRequest) (*pluginv1.BotControlResponse, error) {
				return s.handlePluginBotControl(req)
			},
			OnQueryEventLogs: func(ctx context.Context, _ string, req *pluginv1.QueryEventLogsRequest) (*pluginv1.QueryEventLogsResponse, error) {
				return s.handlePluginQueryEventLogs(ctx, req)
			},
			OnListSessions: func(ctx context.Context, _ string, req *pluginv1.ListSessionsRequest) (*pluginv1.ListSessionsResponse, error) {
				return s.handlePluginListSessions(ctx, req)
			},
			OnGetChatFilterConfig: func(_ context.Context, _ string) (*pluginv1.GetChatFilterConfigResponse, error) {
				return s.handlePluginGetChatFilterConfig()
			},
		},
	})

	s.queue.AddOnItemStarted(func(item *queue.Item) {
		if item == nil {
			return
		}
		var user, plat string
		if item.Event != nil {
			user = item.Event.UserName
			plat = item.Event.Platform
		}
		speechEv := &controlv1.SpeechEvent{
			Id:       item.ID,
			Text:     item.Text,
			VoiceId:  item.VoiceID,
			Username: user,
			Platform: plat,
			Finished: false,
		}
		s.wsServer.BroadcastSpeechEvent(speechEv)
		s.wsServer.BroadcastState()
		if s.pluginMgr != nil {
			s.pluginMgr.DispatchTTSLifecycle(&pluginv1.TTSSpeechLifecycleEvent{
				Id:       item.ID,
				Text:     item.Text,
				VoiceId:  item.VoiceID,
				Username: user,
				Platform: plat,
				Finished: false,
			})
		}
	})
	s.queue.AddOnItemFinished(func(item *queue.Item) {
		if item != nil {
			var user, plat string
			if item.Event != nil {
				user = item.Event.UserName
				plat = item.Event.Platform
			}
			s.wsServer.BroadcastSpeechEvent(&controlv1.SpeechEvent{
				Id:       item.ID,
				Text:     item.Text,
				VoiceId:  item.VoiceID,
				Username: user,
				Platform: plat,
				Finished: true,
			})
			if s.pluginMgr != nil {
				s.pluginMgr.DispatchTTSLifecycle(&pluginv1.TTSSpeechLifecycleEvent{
					Id:       item.ID,
					Text:     item.Text,
					VoiceId:  item.VoiceID,
					Username: user,
					Platform: plat,
					Finished: true,
				})
			}
		}
		s.wsServer.BroadcastState()
	})
	s.queue.AddOnQueueDepthChanged(func(_ int) {
		s.wsServer.BroadcastState()
	})
	s.queue.AddOnStateChanged(func(_, _ bool) {
		s.wsServer.BroadcastState()
	})
	if s.pluginMgr != nil {
		s.pluginMgr.SubscribeStatusChange(func() {
			s.syncMicMonitor(s.Config())
			s.syncWSServer(s.Config())
			if s.wsServer != nil && s.wsServer.IsRunning() {
				s.wsServer.BroadcastOverlayReload()
			}
		})
	}
	return s
}

// Start transitions the session to running state and initializes active subsystems.
func (s *Session) Start() error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return ErrAlreadyStarted
	}

	s.running = true
	q := s.queue
	cfg := s.cfg.Clone()
	tw := s.twitchConnector
	yt := s.youtubeConnector
	tt := s.tiktokConnector
	kk := s.kickConnector
	s.mu.Unlock()

	if q != nil {
		q.Resume()
	}
	s.startIdleMonitor()
	s.EvaluateIdleState()
	s.syncVoiceSubtitles(cfg)
	s.syncMicMonitor(cfg)
	s.migrateLegacyWebSocketAuthToken()
	s.syncWSServer(cfg)
	if s.pluginMgr != nil {
		_ = s.pluginMgr.Start()
	}
	if s.botEngine != nil {
		s.botEngine.Start()
	}
	s.syncStreamerBotCompat(cfg)
	s.syncOBSMuteSyncForce(cfg, true)
	s.startOAuthBackgroundRefresh()
	syncConnectors(cfg, tw, yt, tt, kk)
	return nil
}

func (s *Session) startOAuthBackgroundRefresh() {
	s.mu.RLock()
	tw := s.twitchOAuth
	twBot := s.twitchBotOAuth
	kk := s.kickOAuth
	yt := s.youtubeOAuth
	s.mu.RUnlock()

	if tw != nil {
		tw.StartBackgroundRefresh()
	}
	if twBot != nil {
		twBot.StartBackgroundRefresh()
	}
	if kk != nil {
		kk.StartBackgroundRefresh()
	}
	if yt != nil {
		yt.StartBackgroundRefresh()
	}
}

func (s *Session) stopOAuthBackgroundRefresh() {
	s.mu.RLock()
	tw := s.twitchOAuth
	twBot := s.twitchBotOAuth
	kk := s.kickOAuth
	yt := s.youtubeOAuth
	s.mu.RUnlock()

	if tw != nil {
		tw.StopBackgroundRefresh()
	}
	if twBot != nil {
		twBot.StopBackgroundRefresh()
	}
	if kk != nil {
		kk.StopBackgroundRefresh()
	}
	if yt != nil {
		yt.StopBackgroundRefresh()
	}
}

// Stop halts all active subsystems and transitions session to stopped state.
func (s *Session) Stop() error {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return ErrNotRunning
	}

	s.running = false
	q := s.queue
	micMon := s.micMonitor
	tw := s.twitchConnector
	yt := s.youtubeConnector
	tt := s.tiktokConnector
	kk := s.kickConnector
	s.mu.Unlock()

	s.stopIdleMonitor()
	s.stopOAuthBackgroundRefresh()
	if micMon != nil {
		micMon.Stop()
	}
	s.stopVoiceSubtitles()
	s.applyMicDucking()
	if s.wsServer != nil {
		_ = s.wsServer.Stop()
	}
	s.stopStreamerBotCompat()

	if q != nil {
		q.Pause()
	}
	if tw != nil {
		_ = tw.Stop()
	}
	if yt != nil {
		_ = yt.Stop()
	}
	if tt != nil {
		_ = tt.Stop()
	}
	if s.tiktokLikes != nil {
		s.tiktokLikes.Reset()
	}
	if kk != nil {
		_ = kk.Stop()
	}

	s.endActiveStreamSession()
	return nil
}

// Close permanently shuts down the session, queue dispatcher, and platform connectors.
func (s *Session) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.mu.Lock()
	s.running = false
	s.onTwitchStatus = nil
	s.onYouTubeStatus = nil
	s.onTikTokStatus = nil
	s.onKickStatus = nil
	s.onTTSModeState = nil
	s.onVolumeChanged = nil
	s.onMicLevel = nil
	s.onOBSStatus = nil
	micMon := s.micMonitor
	tw := s.twitchConnector
	yt := s.youtubeConnector
	tt := s.tiktokConnector
	kk := s.kickConnector
	q := s.queue
	wsSrv := s.wsServer
	s.mu.Unlock()

	s.sttMu.Lock()
	s.onVoiceSubtitle = nil
	s.onSTTStatus = nil
	s.extraSTTStatus = nil
	s.onSubtitlesPauseState = nil
	s.onMicMuteState = nil
	s.onVoiceTranscripts = nil
	s.sttMu.Unlock()

	s.stopIdleMonitor()
	s.stopOAuthBackgroundRefresh()
	if micMon != nil {
		micMon.Stop()
	}
	s.stopVoiceSubtitles()
	s.applyMicDucking()
	if wsSrv != nil {
		_ = wsSrv.Stop()
	}

	if tw != nil {
		_ = tw.Stop()
	}
	if yt != nil {
		_ = yt.Stop()
	}
	if tt != nil {
		_ = tt.Stop()
	}
	if s.tiktokLikes != nil {
		s.tiktokLikes.Close()
	}
	if kk != nil {
		_ = kk.Stop()
	}
	if q != nil {
		q.Close()
	}
	s.closeExtraAudioOutputs()

	s.endActiveStreamSession()

	s.mu.Lock()
	elog := s.eventLog
	s.eventLog = nil
	s.mu.Unlock()

	if elog != nil {
		_ = elog.Close()
	}
	if s.botEngine != nil {
		_ = s.botEngine.Close()
	}
	s.closeStreamerBotCompat()
	if s.pluginMgr != nil {
		_ = s.pluginMgr.Close()
	}
	s.SetRemoteClient(nil)
	return nil
}

// BotEngine returns the Streamer.bot-class automation engine attached to this session.
func (s *Session) BotEngine() *bot.Engine {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.botEngine
}

// TwitchBotOAuth returns the optional dedicated secondary Twitch bot OAuthManager.
func (s *Session) TwitchBotOAuth() *twitch.OAuthManager {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.twitchBotOAuth
}

// OBSClient returns the embedded OBS WebSocket v5 client (if initialized).
func (s *Session) OBSClient() *obs.Client {
	s.mu.RLock()
	eng := s.botEngine
	s.mu.RUnlock()
	if eng == nil {
		return nil
	}
	return eng.OBSClient()
}

// SetOnOBSStatus registers the primary listener invoked when OBS WebSocket v5 status changes.
func (s *Session) SetOnOBSStatus(fn func(obs.ClientStatus)) {
	s.mu.Lock()
	s.onOBSStatus = fn
	s.mu.Unlock()
}

// AddOnOBSStatus appends an additional listener invoked when OBS WebSocket v5 status changes.
func (s *Session) AddOnOBSStatus(fn func(obs.ClientStatus)) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.extraOBSStatus = append(s.extraOBSStatus, fn)
	s.mu.Unlock()
}

// PluginManager returns the dual WASM/Native plugin manager attached to this session.
func (s *Session) PluginManager() *pluginhost.Manager {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pluginMgr
}

// GetPluginOverlayAsset delegates OBS browser overlay asset requests to a running plugin.
func (s *Session) GetPluginOverlayAsset(ctx context.Context, pluginUUID, assetPath string) (string, []byte, bool, error) {
	mgr := s.PluginManager()
	if mgr == nil {
		return "", nil, false, errors.New("plugin manager unavailable")
	}
	return mgr.GetOverlayAsset(ctx, pluginUUID, assetPath)
}

// IsRunning reports whether the session is currently active.
func (s *Session) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// Config returns a thread-safe deep clone of the active configuration.
func (s *Session) Config() *config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Clone()
}

// ConfigSnapshot returns the current immutable configuration snapshot without cloning.
// Callers MUST NOT mutate the returned Config or any of its nested slices or maps.
func (s *Session) ConfigSnapshot() *config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// ChatScale returns the configured default chat panel scale percentage without cloning the full Config.
func (s *Session) ChatScale() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg == nil {
		return 100
	}
	return s.cfg.Logging.ChatScale
}

// RemoteConfig returns a shallow copy of the active RemoteConfig without cloning the full Config.
func (s *Session) RemoteConfig() config.RemoteConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg == nil {
		return config.DefaultConfig().Remote
	}
	rc := s.cfg.Remote
	rc.TTSModels = slices.Clone(rc.TTSModels)
	return rc
}

// Secrets returns the secret store.
func (s *Session) Secrets() secrets.Store {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.secrets
}

// ReloadConfig dynamically updates the active configuration.
func (s *Session) ReloadConfig(newCfg *config.Config) error {
	if newCfg == nil {
		return errors.New("new configuration cannot be nil")
	}

	s.mu.Lock()
	cfgSnap := newCfg.Clone()
	s.cfg = cfgSnap
	tts.SetCustomVoiceBlends(cfgSnap.TTS.CustomBlends)
	tts.SetAutoVoiceBlends(tts.EffectiveAutoBlends(
		cfgSnap.TTS.EffectiveEnabledModels(),
		cfgSnap.GlobalChatRules.DisabledChatterVoices,
		cfgSnap.GlobalChatRules.HashChatterVoices,
		cfgSnap.GlobalChatRules.AutoBlendCount,
	))
	elog := s.eventLog
	running := s.running
	tw := s.twitchConnector
	yt := s.youtubeConnector
	tt := s.tiktokConnector
	kk := s.kickConnector
	s.mu.Unlock()

	if running {
		s.syncWSServer(cfgSnap)
		s.syncStreamerBotCompat(cfgSnap)
		syncConnectors(cfgSnap, tw, yt, tt, kk)
	}

	if elog != nil {
		elog.SetEnabled(newCfg.Logging.Enabled)
		elog.SetRetentionPolicy(eventlog.RetentionPolicy{
			ChatRetentionDays:  newCfg.Logging.ChatRetentionDays,
			EventRetentionDays: newCfg.Logging.EventRetentionDays,
		})
	}
	if !newCfg.TTS.Enabled && s.router != nil {
		s.router.ResetSpeaker()
	}
	s.syncVoiceSubtitles(cfgSnap)
	s.syncMicMonitor(cfgSnap)
	s.SyncAudioOutputs(cfgSnap)
	s.EvaluateIdleState()
	if s.botEngine != nil {
		s.botEngine.SyncConfig()
	}
	s.syncOBSMuteSync(cfgSnap)
	s.SyncRemoteState(cfgSnap)
	return nil
}

// ConfigStore returns the configuration store attached to this session.
func (s *Session) ConfigStore() config.Store {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.configStore
}

// UpdateConfig safely mutates the session configuration, reloads subsystems, and persists via ConfigStore.
func (s *Session) UpdateConfig(fn func(c *config.Config)) error {
	if fn == nil {
		return errors.New("mutator function cannot be nil")
	}
	s.configUpdateMu.Lock()
	defer s.configUpdateMu.Unlock()

	cfg := s.Config()
	fn(cfg)
	if err := s.ReloadConfig(cfg); err != nil {
		return fmt.Errorf("reload config: %w", err)
	}
	s.mu.RLock()
	cStore := s.configStore
	s.mu.RUnlock()
	if cStore != nil {
		if err := cStore.Save(cfg); err != nil {
			return fmt.Errorf("save config: %w", err)
		}
	}
	return nil
}

// SaveWindowGeometry persists the main window dimensions and maximized state without triggering a full ReloadConfig.
func (s *Session) SaveWindowGeometry(width, height int, maximized bool) error {
	normW, normH := config.NormalizeWindowSize(width, height)
	s.mu.Lock()
	if s.cfg == nil {
		s.mu.Unlock()
		return nil
	}
	if s.cfg.WindowWidth == normW && s.cfg.WindowHeight == normH && s.cfg.WindowMaximized == maximized {
		s.mu.Unlock()
		return nil
	}
	cfgCopy := s.cfg.Clone()
	cfgCopy.WindowWidth = normW
	cfgCopy.WindowHeight = normH
	cfgCopy.WindowMaximized = maximized
	s.cfg = cfgCopy
	cStore := s.configStore
	s.mu.Unlock()
	if cStore != nil {
		if err := cStore.Save(cfgCopy); err != nil {
			return fmt.Errorf("save window geometry: %w", err)
		}
	}
	return nil
}

func syncConnectors(cfg *config.Config, tw *twitch.Connector, ytConn *youtube.Connector, ttConn *tiktok.Connector, kkConn *kick.Connector) {
	if cfg == nil {
		return
	}
	if tw != nil {
		p, ok := cfg.Platforms["twitch"]
		if ok && p.Enabled && p.AccountName != "" {
			_ = tw.Start(p.AccountName)
		} else {
			_ = tw.Stop()
		}
	}

	if ytConn != nil {
		yt, ok := cfg.Platforms["youtube"]
		if ok && yt.Enabled {
			if err := ytConn.Start(yt.AccountName); err != nil {
				_ = ytConn.Stop()
			}
		} else {
			_ = ytConn.Stop()
		}
	}

	if ttConn != nil {
		tt, ok := cfg.Platforms["tiktok"]
		if ok && tt.Enabled && tt.AccountName != "" {
			_ = ttConn.Start(tt.AccountName)
		} else {
			_ = ttConn.Stop()
		}
	}

	if kkConn != nil {
		kc, ok := cfg.Platforms["kick"]
		if ok && kc.Enabled && kc.AccountName != "" {
			_ = kkConn.Start(kc.AccountName)
		} else {
			_ = kkConn.Stop()
		}
	}
}

// TwitchConnector returns the underlying Twitch connector.
func (s *Session) TwitchConnector() *twitch.Connector {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.twitchConnector
}

// YouTubeConnector returns the underlying YouTube connector.
func (s *Session) YouTubeConnector() *youtube.Connector {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.youtubeConnector
}

// TikTokConnector returns the underlying TikTok connector.
func (s *Session) TikTokConnector() *tiktok.Connector {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tiktokConnector
}

// KickConnector returns the underlying Kick connector.
func (s *Session) KickConnector() *kick.Connector {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.kickConnector
}

// TwitchOAuth returns the Twitch OAuth manager.
func (s *Session) TwitchOAuth() *twitch.OAuthManager {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.twitchOAuth
}

// YouTubeOAuth returns the YouTube OAuth manager.
func (s *Session) YouTubeOAuth() *youtube.OAuthManager {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.youtubeOAuth
}

// KickOAuth returns the Kick OAuth manager.
func (s *Session) KickOAuth() *kick.OAuthManager {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.kickOAuth
}

// Translator returns the chat translation service.
func (s *Session) Translator() *translate.Service {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.translator
}

// SetTranslator attaches or overrides the chat translation service.
func (s *Session) SetTranslator(tr *translate.Service) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.translator = tr
}

func translationProviderSecretKey(provider string) string {
	return translationAPIKeySecretKey + "_" + config.NormalizeTranslationProvider(provider)
}

// TranslationProviderAPIKey returns the stored API key for a specific translation provider from OS Keyring,
// falling back to the provider entry in config or the legacy single-provider key if not present.
func (s *Session) TranslationProviderAPIKey(provider string) string {
	norm := config.NormalizeTranslationProvider(provider)
	s.mu.RLock()
	sec := s.secrets
	var fallback string
	var legacyProvider string
	var legacyKey string
	if s.cfg != nil {
		legacyProvider = config.NormalizeTranslationProvider(s.cfg.Translation.Provider)
		legacyKey = strings.TrimSpace(s.cfg.Translation.APIKey)
		for _, p := range s.cfg.Translation.Providers {
			if config.NormalizeTranslationProvider(p.Provider) == norm && strings.TrimSpace(p.APIKey) != "" {
				fallback = strings.TrimSpace(p.APIKey)
				break
			}
		}
	}
	s.mu.RUnlock()

	if sec != nil {
		if val, err := sec.Get(translationProviderSecretKey(norm)); err == nil && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
		if norm == legacyProvider {
			if val, err := sec.Get(translationAPIKeySecretKey); err == nil && strings.TrimSpace(val) != "" {
				return strings.TrimSpace(val)
			}
		}
	}
	if fallback != "" {
		return fallback
	}
	if norm == legacyProvider {
		return legacyKey
	}
	return ""
}

// SetTranslationProviderAPIKey persists the API key for a specific translation provider in the OS Keyring
// (or deletes it when empty) and resets any active backoff cooldown for that provider.
func (s *Session) SetTranslationProviderAPIKey(provider, key string) error {
	norm := config.NormalizeTranslationProvider(provider)
	trimmed := strings.TrimSpace(key)
	s.mu.RLock()
	sec := s.secrets
	tr := s.translator
	s.mu.RUnlock()

	if tr != nil {
		tr.ResetProviderBackoff(norm)
	}
	if sec != nil {
		secretKey := translationProviderSecretKey(norm)
		if trimmed == "" {
			_ = sec.Delete(secretKey)
		} else if err := sec.Set(secretKey, trimmed); err != nil {
			return err
		}
	}
	return nil
}

// TranslationAPIKey returns the stored translation provider API key from OS Keyring for the primary provider,
// falling back to the configuration file if not present in the keyring.
func (s *Session) TranslationAPIKey() string {
	cfg := s.Config()
	if cfg != nil {
		return s.TranslationProviderAPIKey(cfg.Translation.Provider)
	}
	return s.TranslationProviderAPIKey(config.TranslationProviderMyMemory)
}

// SetTranslationAPIKey persists the translation API key in the OS Keyring (or deletes it when empty).
func (s *Session) SetTranslationAPIKey(key string) error {
	trimmed := strings.TrimSpace(key)
	s.mu.RLock()
	sec := s.secrets
	prov := config.TranslationProviderMyMemory
	if s.cfg != nil {
		prov = config.NormalizeTranslationProvider(s.cfg.Translation.Provider)
	}
	s.mu.RUnlock()

	if sec != nil {
		if trimmed == "" {
			_ = sec.Delete(translationAPIKeySecretKey)
		} else if err := sec.Set(translationAPIKeySecretKey, trimmed); err != nil {
			return err
		}
	}
	return s.SetTranslationProviderAPIKey(prov, trimmed)
}

func (s *Session) buildTranslationChain(cfg *config.Config) []translate.Options {
	if cfg == nil {
		return nil
	}
	tCfg := cfg.Translation
	config.NormalizeTranslationProviders(&tCfg)

	var chain []translate.Options
	if cfg.EffectiveRemoteTranslateEnabled() {
		remoteOpt := translate.Options{
			Provider:      translate.ProviderRemote,
			TargetLang:    tCfg.TargetLang,
			EndpointURL:   cfg.Remote.EndpointURL,
			APIKey:        s.RemoteAuthToken(),
			IgnorePhrases: slices.Clone(tCfg.IgnorePhrases),
		}
		if !cfg.Remote.FallbackToLocal {
			return []translate.Options{remoteOpt}
		}
		chain = append(chain, remoteOpt)
	}

	for _, entry := range tCfg.Providers {
		if !entry.Enabled {
			continue
		}
		prov := config.NormalizeTranslationProvider(entry.Provider)
		chain = append(chain, translate.Options{
			Provider:      prov,
			TargetLang:    tCfg.TargetLang,
			ContactEmail:  entry.ContactEmail,
			EndpointURL:   entry.EndpointURL,
			Model:         entry.Model,
			APIKey:        s.TranslationProviderAPIKey(prov),
			IgnorePhrases: slices.Clone(tCfg.IgnorePhrases),
		})
	}
	return chain
}

// RemoteAuthToken returns the stored remote processing Bearer token from OS Keyring,
// falling back to Config.Remote.AuthToken if not stored in the keyring.
func (s *Session) RemoteAuthToken() string {
	s.mu.RLock()
	sec := s.secrets
	var fallback string
	if s.cfg != nil {
		fallback = strings.TrimSpace(s.cfg.Remote.AuthToken)
	}
	s.mu.RUnlock()

	if sec != nil {
		if val, err := sec.Get(remoteAuthTokenSecretKey); err == nil && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return fallback
}

// SetRemoteAuthToken persists the remote processing Bearer token in the OS Keyring (or deletes it when empty).
func (s *Session) SetRemoteAuthToken(token string) error {
	trimmed := strings.TrimSpace(token)
	s.mu.RLock()
	sec := s.secrets
	s.mu.RUnlock()

	if sec != nil {
		if trimmed == "" {
			_ = sec.Delete(remoteAuthTokenSecretKey)
		} else if err := sec.Set(remoteAuthTokenSecretKey, trimmed); err != nil {
			return err
		}
	}
	return nil
}

// SetRemoteClient attaches (or replaces/clears) the active *remote.Client for this session,
// closing the previous client if replaced.
func (s *Session) SetRemoteClient(cli *remote.Client) {
	s.remoteMu.Lock()
	prevCli := s.remoteClient
	prevUnsub := s.remoteUnsub
	s.remoteClient = cli
	s.remoteUnsub = nil
	if cli != nil {
		s.remoteUnsub = cli.SubscribeStatus(func(connected bool, info remote.InfoResponse, lastErr string) {
			if connected && s.translator != nil {
				s.translator.ResetProviderBackoff(translate.ProviderRemote)
			}
			s.notifyRemoteStatus(connected, info, lastErr)
		})
	}
	s.remoteMu.Unlock()

	if prevUnsub != nil {
		prevUnsub()
	}
	if prevCli != nil && prevCli != cli {
		_ = prevCli.Close()
	}
	if cli != nil {
		conn, info, lastErr := cli.Status()
		s.notifyRemoteStatus(conn, info, lastErr)
	}
}

// RemoteClient returns the active *remote.Client attached to this session, if any.
func (s *Session) RemoteClient() *remote.Client {
	s.remoteMu.RLock()
	defer s.remoteMu.RUnlock()
	return s.remoteClient
}

// AddOnRemoteStatus subscribes to remote server connectivity and model-state updates.
func (s *Session) AddOnRemoteStatus(fn func(connected bool, info remote.InfoResponse, lastErr string)) func() {
	if fn == nil {
		return func() {}
	}
	id := s.remoteSubSeq.Add(1)
	s.remoteMu.Lock()
	if s.onRemoteStatus == nil {
		s.onRemoteStatus = make(map[uint64]func(connected bool, info remote.InfoResponse, lastErr string))
	}
	s.onRemoteStatus[id] = fn
	s.remoteMu.Unlock()

	return func() {
		s.remoteMu.Lock()
		delete(s.onRemoteStatus, id)
		s.remoteMu.Unlock()
	}
}

func (s *Session) notifyRemoteStatus(connected bool, info remote.InfoResponse, lastErr string) {
	s.remoteMu.RLock()
	subs := make([]func(bool, remote.InfoResponse, string), 0, len(s.onRemoteStatus))
	for _, fn := range s.onRemoteStatus {
		subs = append(subs, fn)
	}
	s.remoteMu.RUnlock()
	for _, fn := range subs {
		fn(connected, info, lastErr)
	}
}

// BuildEnsureRemoteModelsRequest constructs the full list of TTS, STT, Translate models, and
// custom voice blends required by cfg so the remote server installs and keeps them ready.
func (s *Session) BuildEnsureRemoteModelsRequest(cfg *config.Config) remote.EnsureModelsRequest {
	if cfg == nil {
		return remote.EnsureModelsRequest{}
	}
	var req remote.EnsureModelsRequest
	if cfg.EffectiveRemoteTTSEnabled() {
		allRequired := tts.CollectRequiredTTSModels(cfg)
		remoteModels := cfg.EffectiveRemoteTTSModels(allRequired)
		req.TTSModels = remoteModels
		if len(remoteModels) > 0 {
			for _, b := range cfg.TTS.CustomBlends {
				fam := tts.CanonicalBlendFamily(b.Family)
				if slices.Contains(remoteModels, fam) {
					req.CustomBlends = append(req.CustomBlends, b)
				}
			}
		}
	}
	if cfg.EffectiveRemoteSTTEnabled() {
		fam := stt.NormalizeModelFamily(cfg.VoiceSubtitles.ModelFamily)
		if fam != "" {
			req.STTModels = []string{fam}
		}
	}
	if cfg.EffectiveRemoteTranslateEnabled() {
		req.EnsureTranslate = true
	}
	return req
}

// EnsureRemoteModels pushes the client's currently required models & custom blends to the remote worker.
func (s *Session) EnsureRemoteModels(ctx context.Context) (remote.InfoResponse, error) {
	cli := s.RemoteClient()
	if cli == nil {
		return remote.InfoResponse{}, errors.New("remote client is not configured")
	}
	req := s.BuildEnsureRemoteModelsRequest(s.Config())
	return cli.EnsureModels(ctx, req)
}

// SyncRemoteState propagates updated fallback flags and desired models to active remote engines.
func (s *Session) SyncRemoteState(cfg *config.Config) {
	if cfg == nil {
		return
	}
	if eng := s.Engine(); eng != nil {
		if fe, ok := eng.(*tts.FailoverEngine); ok {
			fe.SetFallbackToLocal(cfg.Remote.FallbackToLocal)
			remoteModels := cfg.EffectiveRemoteTTSModels(tts.CollectRequiredTTSModels(cfg))
			fe.SetRemoteFamilies(remoteModels)
			fe.RemoteEngine().SetDesiredModels(remoteModels)
		}
	}
	s.sttMu.Lock()
	sttEng := s.sttEngine
	s.sttMu.Unlock()
	if fe, ok := sttEng.(*stt.FailoverEngine); ok {
		fe.SetFallbackToLocal(cfg.Remote.FallbackToLocal)
	}
	if cli := s.RemoteClient(); cli != nil && cfg.EffectiveRemoteEnabled() && !testing.Testing() {
		go func(r remote.EnsureModelsRequest) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = cli.EnsureModels(ctx, r)
		}(s.BuildEnsureRemoteModelsRequest(cfg))
	}
}

func (s *Session) buildSingleProviderOptions(cfg *config.Config, provider string) translate.Options {
	norm := config.NormalizeTranslationProvider(provider)
	var entry config.TranslationProviderEntry
	if cfg != nil {
		tCfg := cfg.Translation
		config.NormalizeTranslationProviders(&tCfg)
		for _, p := range tCfg.Providers {
			if config.NormalizeTranslationProvider(p.Provider) == norm {
				entry = p
				break
			}
		}
	}
	target := "en"
	var ignorePhrases []string
	if cfg != nil {
		target = cfg.Translation.TargetLang
		ignorePhrases = slices.Clone(cfg.Translation.IgnorePhrases)
	}
	return translate.Options{
		Provider:      norm,
		TargetLang:    target,
		ContactEmail:  entry.ContactEmail,
		EndpointURL:   entry.EndpointURL,
		Model:         entry.Model,
		APIKey:        s.TranslationProviderAPIKey(norm),
		IgnorePhrases: ignorePhrases,
	}
}

// TestTranslation runs an interactive test translation using the active Translation routing chain and returns the result and elapsed duration.
func (s *Session) TestTranslation(ctx context.Context, sampleText string) (translate.Result, time.Duration, error) {
	return s.TestTranslationForProvider(ctx, "", sampleText)
}

// TestTranslationForProvider runs an interactive test translation.
// When provider is non-empty (e.g. while configuring a specific provider in Settings), it tests that specific
// provider directly even if disabled or lower in priority; when provider is empty, it tests the active routing chain.
func (s *Session) TestTranslationForProvider(ctx context.Context, provider string, sampleText string) (translate.Result, time.Duration, error) {
	tr := s.Translator()
	if tr == nil {
		return translate.Result{}, 0, errors.New("translation service is not initialized")
	}
	cfg := s.Config()
	if strings.TrimSpace(sampleText) == "" {
		sampleText = "Hola amigos, este directo está increíble hoy!"
	}
	detectedLang := translate.DetectSourceLangWithOptions(sampleText, translate.DetectOptions{
		TargetLang:    cfg.Translation.TargetLang,
		MinConfidence: cfg.Translation.MinConfidence,
		IgnorePhrases: cfg.Translation.IgnorePhrases,
	})
	start := time.Now()
	testTimeout := 5 * time.Second
	if (strings.TrimSpace(provider) == "" && cfg.EffectiveRemoteTranslateEnabled()) ||
		config.NormalizeTranslationProvider(provider) == config.TranslationProviderOllama ||
		config.NormalizeTranslationProvider(provider) == config.TranslationProviderRemote {
		testTimeout = 20 * time.Second
	}
	tCtx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()

	var chain []translate.Options
	routingMode := cfg.Translation.RoutingMode
	if strings.TrimSpace(provider) != "" {
		chain = []translate.Options{s.buildSingleProviderOptions(cfg, provider)}
		routingMode = config.TranslationRoutingPriority
	} else {
		chain = s.buildTranslationChain(cfg)
	}

	res, err := tr.TranslateChain(tCtx, sampleText, cfg.Translation.TargetLang, detectedLang, routingMode, chain)
	if err != nil {
		return res, time.Since(start), err
	}
	if res.SourceLang == "" {
		res.SourceLang = detectedLang
	}

	// If 100% of the sentences were already resolved from the cache, also verify the live API
	// so clicking "Test" always exercises the live API while reporting the cached value too.
	if res.Cached && len(chain) > 0 {
		bypassChain := slices.Clone(chain)
		for i := range bypassChain {
			bypassChain[i].BypassCache = true
		}
		liveRes, liveErr := tr.TranslateChain(tCtx, sampleText, cfg.Translation.TargetLang, detectedLang, routingMode, bypassChain)
		if liveErr != nil {
			return translate.Result{}, time.Since(start), liveErr
		}
		res.TranslatedText = liveRes.TranslatedText
		res.Provider = liveRes.Provider
		for i := range res.Sentences {
			if i < len(liveRes.Sentences) {
				res.Sentences[i].LiveTranslated = liveRes.Sentences[i].Translated
				res.Sentences[i].Provider = liveRes.Provider
				if liveRes.Sentences[i].CacheHits > res.Sentences[i].CacheHits {
					res.Sentences[i].CacheHits = liveRes.Sentences[i].CacheHits
				}
				if liveRes.Sentences[i].PromotedToDisk {
					res.Sentences[i].PromotedToDisk = true
				}
			}
		}
	}

	return res, time.Since(start), nil
}

// TranslationCacheStats returns the current L1 (RAM) and L2 (Disk) entry counts in the sentence cache.
func (s *Session) TranslationCacheStats() (memoryCount int, diskCount int) {
	tr := s.Translator()
	if tr == nil {
		return 0, 0
	}
	return tr.CacheStats()
}

// ClearTranslationCache wipes all entries from the L1 (RAM) and L2 (Disk) translation caches.
func (s *Session) ClearTranslationCache() error {
	tr := s.Translator()
	if tr == nil || tr.SentenceCache() == nil {
		return nil
	}
	err := tr.SentenceCache().Clear()
	tr.ClearCache()
	return err
}

// SetOnTwitchStatus registers a callback for Twitch connection status changes.
func (s *Session) SetOnTwitchStatus(fn func(status string, detail string)) {
	s.mu.Lock()
	s.onTwitchStatus = fn
	tw := s.twitchConnector
	s.mu.Unlock()
	if tw != nil && fn != nil {
		curStatus := tw.Status()
		curChannel := tw.Channel()
		fn(string(curStatus), curChannel)
	}
}

// SetOnYouTubeStatus registers a callback for YouTube connection status changes.
func (s *Session) SetOnYouTubeStatus(fn func(status string, detail string)) {
	s.mu.Lock()
	s.onYouTubeStatus = fn
	yt := s.youtubeConnector
	s.mu.Unlock()
	if yt != nil && fn != nil {
		curStatus := yt.Status()
		curTarget := yt.Target()
		fn(string(curStatus), curTarget)
	}
}

// SetOnTikTokStatus registers a callback for TikTok connection status changes.
func (s *Session) SetOnTikTokStatus(fn func(status string, detail string)) {
	s.mu.Lock()
	s.onTikTokStatus = fn
	tt := s.tiktokConnector
	s.mu.Unlock()
	if tt != nil && fn != nil {
		curStatus := tt.Status()
		curUser := tt.Username()
		fn(string(curStatus), curUser)
	}
}

// SetOnKickStatus registers a callback for Kick connection status changes.
func (s *Session) SetOnKickStatus(fn func(status string, detail string)) {
	s.mu.Lock()
	s.onKickStatus = fn
	kk := s.kickConnector
	s.mu.Unlock()
	if kk != nil && fn != nil {
		curStatus := kk.Status()
		curChan := kk.Channel()
		fn(string(curStatus), curChan)
	}
}

// SetOnEventDispatched registers a callback fired whenever a stream event is enqueued for speech.
func (s *Session) SetOnEventDispatched(fn func(event *chat.Event, voiceID string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onEventDispatched = fn
}

// SetPlayer attaches or updates the audio playback device.
func (s *Session) SetPlayer(p audio.Player) {
	s.mu.Lock()
	s.player = p
	if s.queue != nil {
		s.queue.SetPlayer(p)
	}
	s.mu.Unlock()
	s.applyMicDucking()
}

// MicMonitor returns the session's microphone VAD/RMS capture monitor.
func (s *Session) MicMonitor() *audio.CaptureMonitor {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.micMonitor
}

// SetOnMicLevel registers a callback invoked on capture buffers with the current dBFS level and gate state.
func (s *Session) SetOnMicLevel(fn func(levelDB float32, active bool)) {
	s.mu.Lock()
	s.onMicLevel = fn
	s.mu.Unlock()
}

// IsMicGatePausing reports whether the microphone VAD gate is configured for "pause" mode and currently active.
func (s *Session) IsMicGatePausing() bool {
	s.mu.RLock()
	mode := config.MicGateModeOff
	if s.cfg != nil {
		mode = config.NormalizeMicGateMode(s.cfg.Audio.MicGateMode)
	}
	mon := s.micMonitor
	s.mu.RUnlock()
	return mode == config.MicGateModePause && mon != nil && mon.IsActive()
}

func (s *Session) syncMicMonitor(cfg *config.Config) {
	if cfg == nil {
		return
	}
	s.mu.RLock()
	mon := s.micMonitor
	running := s.running
	s.mu.RUnlock()
	if mon == nil {
		return
	}
	thresh := cfg.Audio.MicThresholdDB
	if thresh == 0 {
		thresh = config.DefaultMicThresholdDB
	}
	relMs := cfg.Audio.MicReleaseMs
	if relMs <= 0 {
		relMs = config.DefaultMicReleaseMs
	}
	mon.SetParameters(thresh, time.Duration(relMs)*time.Millisecond)

	mode := config.NormalizeMicGateMode(cfg.Audio.MicGateMode)
	needMicGate := cfg.TTS.Enabled && (mode == config.MicGateModeDuck || mode == config.MicGateModePause)
	needVoiceDetection := cfg.EffectiveVoiceDetectionEnabled()
	needPluginMic := s.pluginMgr != nil && s.pluginMgr.HasRunningMicActivitySubscribers()
	if running && (needMicGate || needVoiceDetection || needPluginMic) {
		if err := mon.Start(cfg.Audio.MicDeviceID); err != nil {
			log.Printf("[Session] Failed to start microphone capture monitor: %v", err)
		}
	} else {
		mon.Stop()
	}

	s.applyMicDucking()
	if s.queue != nil {
		s.queue.NotifyMicGateChanged()
	}
}

func (s *Session) applyMicDucking() {
	s.mu.RLock()
	p := s.player
	mon := s.micMonitor
	mode := config.MicGateModeOff
	duckLevel := config.DefaultMicDuckLevel
	if s.cfg != nil {
		mode = config.NormalizeMicGateMode(s.cfg.Audio.MicGateMode)
		if s.cfg.Audio.MicDuckLevel > 0 && s.cfg.Audio.MicDuckLevel <= 1.0 {
			duckLevel = s.cfg.Audio.MicDuckLevel
		}
	}
	s.mu.RUnlock()

	dp, ok := p.(audio.DuckablePlayer)
	if !ok {
		return
	}
	if mode == config.MicGateModeDuck && mon != nil && mon.IsActive() {
		dp.SetDuckMultiplier(duckLevel)
	} else {
		dp.SetDuckMultiplier(1.0)
	}
}

func (s *Session) handleMicGateActiveChange(active bool) {
	s.applyMicDucking()
	s.mu.RLock()
	q := s.queue
	mon := s.micMonitor
	pm := s.pluginMgr
	s.mu.RUnlock()
	if q != nil {
		q.NotifyMicGateChanged()
	}
	if pm != nil {
		levelDB := audio.MinCaptureDBFS
		if mon != nil {
			levelDB = mon.CurrentLevelDB()
		}
		pm.DispatchMicActivity(&pluginv1.MicActivityEvent{
			Active:          active,
			LevelDb:         levelDB,
			TimestampUnixMs: time.Now().UnixMilli(),
		})
	}
}

func (s *Session) handleMicGateLevelUpdate(levelDB float32, active bool) {
	s.mu.RLock()
	fn := s.onMicLevel
	s.mu.RUnlock()
	if fn != nil {
		fn(levelDB, active)
	}
}

// SetEngine attaches or updates the speech synthesis engine.
func (s *Session) SetEngine(e tts.Engine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.engine = e
	if s.queue != nil {
		s.queue.SetEngine(e)
	}
}

// Player returns the current audio player.
func (s *Session) Player() audio.Player {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.player
}

// Engine returns the current speech synthesis engine.
func (s *Session) Engine() tts.Engine {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.engine
}

// Queue returns the priority speech queue.
func (s *Session) Queue() *queue.Queue {
	return s.queue
}

// Router returns the chat format and voice router.
func (s *Session) Router() *chat.Router {
	return s.router
}

// Sanitizer returns the text and emote cleaner.
func (s *Session) Sanitizer() *chat.Sanitizer {
	return s.sanitizer
}

// Bots returns the known bot and broadcaster matcher.
func (s *Session) Bots() *bots.Matcher {
	return s.bots
}

// SetEventLogger attaches or updates the structured event log manager.
func (s *Session) SetEventLogger(mgr *eventlog.Manager) {
	s.mu.Lock()
	s.eventLog = mgr
	cfg := s.cfg.Clone()
	s.mu.Unlock()

	if mgr != nil && cfg != nil {
		mgr.SetEnabled(cfg.Logging.Enabled)
		mgr.SetRetentionPolicy(eventlog.RetentionPolicy{
			ChatRetentionDays:  cfg.Logging.ChatRetentionDays,
			EventRetentionDays: cfg.Logging.EventRetentionDays,
		})
	}

	if mgr != nil {
		var startedSID int64
		s.streamMu.Lock()
		if len(s.livePlatforms) > 0 && s.activeSessionID == 0 {
			now := time.Now().UTC()
			for p, ch := range s.livePlatforms {
				if s.activeSessionID == 0 {
					if sess, err := mgr.StartSession(context.Background(), now, p, ch); err == nil && sess != nil && sess.ID > 0 {
						s.activeSessionID = sess.ID
						startedSID = sess.ID
					}
				} else {
					_ = mgr.AddSessionPlatform(context.Background(), s.activeSessionID, p, ch)
				}
			}
		}
		s.streamMu.Unlock()
		if startedSID > 0 {
			if s.router != nil {
				s.router.ResetChatterVoices()
			}
			if s.wsServer != nil && s.wsServer.IsRunning() {
				s.wsServer.BroadcastOverlayChatReload(startedSID)
			}
		}
	}
}

// EventLogger returns the active structured event log manager, if any.
func (s *Session) EventLogger() *eventlog.Manager {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.eventLog
}

// ActiveSessionID returns the currently active stream session ID, or 0 if no platform is currently live.
func (s *Session) ActiveSessionID() int64 {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	return s.activeSessionID
}

// EffectiveStreamSessionID returns the persisted eventlog stream session ID when available,
// or an ephemeral live-stream run ID whenever a platform is live without event logging.
func (s *Session) EffectiveStreamSessionID() int64 {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if s.activeSessionID > 0 {
		return s.activeSessionID
	}
	if len(s.livePlatforms) > 0 {
		return s.liveRunID
	}
	return 0
}

// IsStreamLive reports whether any configured streaming platform is currently broadcasting live.
func (s *Session) IsStreamLive() bool {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	return len(s.livePlatforms) > 0
}

// UpdatePlatformStreamState transitions a platform's live stream state and opens or closes the unified StreamSession accordingly.
func (s *Session) UpdatePlatformStreamState(platform, channel string, live bool) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	if platform == "" {
		return
	}
	channel = strings.TrimSpace(channel)
	if channel == "" {
		cfg := s.Config()
		if pCfg, ok := cfg.Platforms[platform]; ok {
			channel = pCfg.AccountName
		}
	}

	elog := s.EventLogger()

	var prevSessionID, newSessionID, endedSessionID int64
	startedNewStreamSession := func() bool {
		s.streamMu.Lock()
		defer s.streamMu.Unlock()
		prevSessionID = s.activeSessionID
		defer func() {
			newSessionID = s.activeSessionID
		}()

		if s.livePlatforms == nil {
			s.livePlatforms = make(map[string]string)
		}

		if live {
			wasOffline := len(s.livePlatforms) == 0
			prevChan, alreadyLive := s.livePlatforms[platform]
			s.livePlatforms[platform] = channel
			if s.liveRunID == 0 {
				s.liveRunID = time.Now().UTC().UnixNano()
			}
			if alreadyLive && prevChan == channel && s.activeSessionID > 0 {
				return false
			}
			if elog == nil {
				return wasOffline
			}
			now := time.Now().UTC()
			if s.activeSessionID == 0 {
				resumeMinutes := 60
				cfg := s.Config()
				if cfg != nil && cfg.Logging.SessionResumeWindowMinutes > 0 {
					resumeMinutes = cfg.Logging.SessionResumeWindowMinutes
				}
				resumeWindow := time.Duration(resumeMinutes) * time.Minute

				var resumedID int64
				latestSess, lastActive, err := elog.LatestSessionLastActive(context.Background())
				if err == nil && latestSess != nil && !lastActive.IsZero() && time.Since(lastActive) <= resumeWindow {
					if resErr := elog.ResumeSession(context.Background(), latestSess.ID, platform, channel); resErr == nil {
						resumedID = latestSess.ID
						s.activeSessionID = resumedID
						log.Printf("[Session] Resumed stream session #%d (%s:%s, last message was %v ago)", latestSess.ID, platform, channel, time.Since(lastActive).Round(time.Second))
					}
				} else if latestSess != nil && latestSess.EndedAt.IsZero() {
					// Cleanly close dangling unclosed session from a previous crash older than resumeWindow
					_ = elog.EndSession(context.Background(), latestSess.ID, lastActive)
					log.Printf("[Session] Closed unclosed stream session #%d from previous crash", latestSess.ID)
				}

				startedNew := false
				if resumedID == 0 {
					sess, err := elog.StartSession(context.Background(), now, platform, channel)
					if err == nil && sess != nil && sess.ID > 0 {
						s.activeSessionID = sess.ID
						startedNew = true
						log.Printf("[Session] Started stream session #%d (%s:%s)", sess.ID, platform, channel)
					}
				}

				for otherPlat, otherChan := range s.livePlatforms {
					if otherPlat != platform && s.activeSessionID > 0 {
						_ = elog.AddSessionPlatform(context.Background(), s.activeSessionID, otherPlat, otherChan)
					}
				}
				return startedNew
			}
			_ = elog.AddSessionPlatform(context.Background(), s.activeSessionID, platform, channel)
			return false
		}

		if _, exists := s.livePlatforms[platform]; !exists {
			return false
		}
		delete(s.livePlatforms, platform)
		if len(s.livePlatforms) == 0 {
			s.liveRunID = 0
			if s.activeSessionID > 0 {
				sid := s.activeSessionID
				s.activeSessionID = 0
				endedSessionID = sid
				if elog != nil {
					_ = elog.EndSession(context.Background(), sid, time.Now().UTC())
					log.Printf("[Session] Ended stream session #%d (all platforms offline)", sid)
				}
			}
		}
		return false
	}()

	if endedSessionID > 0 && s.pluginMgr != nil {
		s.pluginMgr.DispatchStreamEventWithState(&chat.Event{
			Kind:     "stream_offline",
			Platform: platform,
			Channel:  channel,
		}, endedSessionID, false)
	}

	if startedNewStreamSession {
		if s.router != nil {
			s.router.ResetChatterVoices()
		}
		if s.botEngine != nil {
			s.botEngine.OnStreamSessionStart()
		}
	}
	if (startedNewStreamSession || (newSessionID > 0 && newSessionID != prevSessionID)) && s.wsServer != nil && s.wsServer.IsRunning() {
		s.wsServer.BroadcastOverlayChatReload(newSessionID)
	}
}

func (s *Session) endActiveStreamSession() {
	if s.router != nil {
		s.router.ResetSpeaker()
	}
	elog := s.EventLogger()
	s.streamMu.Lock()
	sid := s.activeSessionID
	s.activeSessionID = 0
	s.liveRunID = 0
	clear(s.livePlatforms)
	s.streamMu.Unlock()

	if sid > 0 && elog != nil {
		_ = elog.EndSession(context.Background(), sid, time.Now().UTC())
		log.Printf("[Session] Ended stream session #%d on shutdown", sid)
	}
}

// DetectLiveStatus queries enabled streaming platforms concurrently to determine if any broadcast is currently live.
// If any platform is detected as live, its stream state is updated and the corresponding session is started or resumed.
func (s *Session) DetectLiveStatus(ctx context.Context) {
	cfg := s.Config()
	if cfg == nil || cfg.Platforms == nil {
		return
	}

	s.mu.RLock()
	tw := s.twitchConnector
	kk := s.kickConnector
	yt := s.youtubeConnector
	tt := s.tiktokConnector
	s.mu.RUnlock()

	var wg sync.WaitGroup

	if tw != nil {
		if p, ok := cfg.Platforms["twitch"]; ok && p.Enabled && strings.TrimSpace(p.AccountName) != "" {
			wg.Add(1)
			go func(ch string) {
				defer wg.Done()
				if live, err := tw.CheckLiveChannel(ctx, ch); err == nil && live {
					s.UpdatePlatformStreamState("twitch", ch, true)
				}
			}(p.AccountName)
		}
	}

	if kk != nil {
		if p, ok := cfg.Platforms["kick"]; ok && p.Enabled && strings.TrimSpace(p.AccountName) != "" {
			wg.Add(1)
			go func(ch string) {
				defer wg.Done()
				if live, err := kk.CheckLiveChannel(ctx, ch); err == nil && live {
					s.UpdatePlatformStreamState("kick", ch, true)
				}
			}(p.AccountName)
		}
	}

	if yt != nil {
		if p, ok := cfg.Platforms["youtube"]; ok && p.Enabled && (strings.TrimSpace(p.AccountName) != "" || (s.youtubeOAuth != nil && s.youtubeOAuth.HasToken())) {
			wg.Add(1)
			go func(ch string) {
				defer wg.Done()
				if live, err := yt.CheckLiveTarget(ctx, ch); err == nil && live {
					target := ch
					if target == "" && yt.Target() != "" {
						target = yt.Target()
					}
					s.UpdatePlatformStreamState("youtube", target, true)
				}
			}(p.AccountName)
		}
	}

	if tt != nil {
		if p, ok := cfg.Platforms["tiktok"]; ok && p.Enabled && strings.TrimSpace(p.AccountName) != "" {
			wg.Add(1)
			go func(ch string) {
				defer wg.Done()
				if live, err := tt.CheckLiveUser(ctx, ch); err == nil && live {
					s.UpdatePlatformStreamState("tiktok", tiktok.NormalizeUsername(ch), true)
				}
			}(p.AccountName)
		}
	}

	wg.Wait()
}

// Panic immediately halts audio playback (<50ms), purges the speech queue, clears voice subtitles, and latches Panic Mode (D28).
func (s *Session) Panic() {
	if s.router != nil {
		s.router.ResetSpeaker()
	}
	if s.queue != nil {
		s.queue.Panic()
	}
	s.panicExtraAudioOutputs()
	s.ClearVoiceSubtitles()
}

// ClearPanic unlatches Panic Mode and resumes speech processing.
func (s *Session) ClearPanic() {
	if s.router != nil {
		s.router.ResetSpeaker()
	}
	if s.queue != nil {
		s.queue.ClearPanic()
	}
	s.resetPanicExtraAudioOutputs()
}

// TogglePanic toggles Emergency Panic Mute mode on or off, returning the new panicked state.
func (s *Session) TogglePanic() bool {
	if s.router != nil {
		s.router.ResetSpeaker()
	}
	if s.queue != nil {
		panicked := s.queue.TogglePanic()
		if panicked {
			s.panicExtraAudioOutputs()
			s.ClearVoiceSubtitles()
			if s.botEngine != nil {
				s.botEngine.ClearQueues()
			}
		} else {
			s.resetPanicExtraAudioOutputs()
		}
		return panicked
	}
	return false
}

// IsPanicked returns true if Emergency Panic Mute mode is currently latched active.
func (s *Session) IsPanicked() bool {
	if s.queue != nil {
		return s.queue.IsPanicked()
	}
	return false
}

// SetIdleProvider overrides the keyboard/mouse inactivity duration provider (useful for unit tests).
func (s *Session) SetIdleProvider(fn func() time.Duration) {
	if fn == nil {
		fn = SystemIdleDuration
	}
	s.mu.Lock()
	s.idleProvider = fn
	s.mu.Unlock()
	s.EvaluateIdleState()
}

// CurrentIdleDuration returns the elapsed duration since the last keyboard or mouse activity.
func (s *Session) CurrentIdleDuration() time.Duration {
	s.mu.RLock()
	fn := s.idleProvider
	s.mu.RUnlock()
	if fn == nil {
		return 0
	}
	return fn()
}

// IsUserIdle reports whether keyboard/mouse inactivity has reached the configured IdleTimeoutSeconds.
func (s *Session) IsUserIdle() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.userIdle
}

// TTSOutputMode returns the normalized TTS operational output mode ("always_on", "auto_idle", or "always_off").
func (s *Session) TTSOutputMode() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg == nil {
		return config.TTSModeAlwaysOn
	}
	return config.NormalizeTTSOutputMode(s.cfg.TTS.OutputMode)
}

// SetTTSOutputMode updates and persists the TTS operational output mode.
func (s *Session) SetTTSOutputMode(mode string) error {
	norm := config.NormalizeTTSOutputMode(mode)
	return s.UpdateConfig(func(c *config.Config) {
		c.TTS.OutputMode = norm
	})
}

// CycleTTSOutputMode cycles the TTS output mode (Always On -> Auto-AFK -> Always Off) and returns the new mode.
func (s *Session) CycleTTSOutputMode() string {
	next := config.NextTTSOutputMode(s.TTSOutputMode())
	_ = s.SetTTSOutputMode(next)
	return next
}

// IsTTSSpeakingActive reports whether TTS speech synthesis/playback is currently active
// based on master TTS.Enabled, OutputMode, and (when in Auto-AFK mode) user inactivity.
func (s *Session) IsTTSSpeakingActive() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg == nil || !s.cfg.TTS.Enabled {
		return false
	}
	switch config.NormalizeTTSOutputMode(s.cfg.TTS.OutputMode) {
	case config.TTSModeAlwaysOff:
		return false
	case config.TTSModeAutoIdle:
		return s.userIdle
	default:
		return true
	}
}

// SetOnTTSModeStateChanged registers a callback invoked whenever TTS output mode, effective speaking state,
// or user idle status changes.
func (s *Session) SetOnTTSModeStateChanged(fn func(mode string, speakingActive bool, userIdle bool)) {
	s.mu.Lock()
	s.onTTSModeState = fn
	mode := s.lastOutputMode
	if s.cfg != nil {
		mode = config.NormalizeTTSOutputMode(s.cfg.TTS.OutputMode)
	}
	active := s.lastSpeakActive
	idle := s.userIdle
	s.mu.Unlock()

	if fn != nil {
		fn(mode, active, idle)
	}
}

// EvaluateIdleState checks the current keyboard/mouse idle duration, updates userIdle and speaking state,
// flushes pending queue items when transitioning from speaking to inactive, and notifies listeners.
func (s *Session) EvaluateIdleState() {
	s.mu.RLock()
	provider := s.idleProvider
	cfg := s.cfg
	q := s.queue
	s.mu.RUnlock()

	if cfg == nil {
		return
	}

	var idleDur time.Duration
	if provider != nil {
		idleDur = provider()
	}

	timeoutSec := cfg.TTS.IdleTimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = config.DefaultIdleTimeoutSeconds
	}
	nowIdle := idleDur >= time.Duration(timeoutSec)*time.Second
	mode := config.NormalizeTTSOutputMode(cfg.TTS.OutputMode)

	nowSpeakActive := false
	if cfg.TTS.Enabled {
		switch mode {
		case config.TTSModeAlwaysOn:
			nowSpeakActive = true
		case config.TTSModeAutoIdle:
			nowSpeakActive = nowIdle
		case config.TTSModeAlwaysOff:
			nowSpeakActive = false
		}
	}

	s.mu.Lock()
	changed := (mode != s.lastOutputMode) || (nowIdle != s.userIdle) || (nowSpeakActive != s.lastSpeakActive)
	deactivated := s.lastSpeakActive && !nowSpeakActive
	s.lastOutputMode = mode
	s.userIdle = nowIdle
	s.lastSpeakActive = nowSpeakActive
	cb := s.onTTSModeState
	s.mu.Unlock()

	if (deactivated || (changed && !nowSpeakActive)) && s.router != nil {
		s.router.ResetSpeaker()
	}
	if deactivated && q != nil {
		flushed := q.FlushPendingForActivity()
		if flushed > 0 {
			log.Printf("[Session] Flushed %d pending speech items on transition to TTS inactive (mode=%s, idle=%v)", flushed, mode, nowIdle)
			_ = s.PlayAlertSound(false)
		}
	}

	if changed && cb != nil {
		cb(mode, nowSpeakActive, nowIdle)
	}
	if changed && s.wsServer != nil {
		s.wsServer.BroadcastState()
	}
}

// WSServer returns the local WebSocket and HTTP REST control server.
func (s *Session) WSServer() *ws.Server {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.wsServer
}

// SetOnVolumeChanged registers a callback invoked when master volume is updated via WebSocket/HTTP control.
func (s *Session) SetOnVolumeChanged(fn func(vol float32)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onVolumeChanged = fn
}

// WebSocketAuthToken returns the shared WebSocket/HTTP auth token from OS Keyring,
// falling back to any legacy plaintext config.WebSocket.AuthToken value.
func (s *Session) WebSocketAuthToken() string {
	s.mu.RLock()
	sec := s.secrets
	var legacy string
	if s.cfg != nil {
		legacy = strings.TrimSpace(s.cfg.WebSocket.AuthToken)
	}
	s.mu.RUnlock()

	if sec != nil {
		if val, err := sec.Get(config.SecretWebSocketAuthToken); err == nil && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return legacy
}

// SetWebSocketAuthToken persists the WebSocket/HTTP auth token in OS Keyring (or deletes it when empty),
// clears any legacy plaintext config.WebSocket.AuthToken field, and updates the live server.
func (s *Session) SetWebSocketAuthToken(token string) error {
	trimmed := strings.TrimSpace(token)
	s.mu.RLock()
	sec := s.secrets
	srv := s.wsServer
	hasLegacy := s.cfg != nil && strings.TrimSpace(s.cfg.WebSocket.AuthToken) != ""
	s.mu.RUnlock()

	if sec != nil {
		if trimmed == "" {
			_ = sec.Delete(config.SecretWebSocketAuthToken)
		} else if err := sec.Set(config.SecretWebSocketAuthToken, trimmed); err != nil {
			return err
		}
	}
	if hasLegacy {
		_ = s.UpdateConfig(func(c *config.Config) {
			c.WebSocket.AuthToken = ""
		})
	}
	if srv != nil {
		srv.SetAuthToken(trimmed)
		if srv.IsRunning() {
			srv.BroadcastOverlayReload()
		}
	}
	return nil
}

func (s *Session) migrateLegacyWebSocketAuthToken() {
	s.mu.RLock()
	sec := s.secrets
	var legacy string
	if s.cfg != nil {
		legacy = strings.TrimSpace(s.cfg.WebSocket.AuthToken)
	}
	s.mu.RUnlock()

	if sec == nil || legacy == "" {
		return
	}
	existing, err := sec.Get(config.SecretWebSocketAuthToken)
	if err != nil || strings.TrimSpace(existing) == "" {
		if setErr := sec.Set(config.SecretWebSocketAuthToken, legacy); setErr != nil {
			log.Printf("[Session] Warning: failed to migrate WebSocket auth token to keyring: %v", setErr)
			return
		}
	}
	_ = s.UpdateConfig(func(c *config.Config) {
		c.WebSocket.AuthToken = ""
	})
}

func (s *Session) syncWSServer(cfg *config.Config) {
	if s.wsServer == nil || cfg == nil {
		return
	}
	controlOn, ttsOverlayOn, chatOverlayOn, anyOn := cfg.EffectiveWebSocketFeatures()
	if cfg.Bot.StreamerBot.ServerEnabled {
		anyOn = true
	}
	if s.pluginMgr != nil && s.pluginMgr.HasRunningOverlayWidgets() {
		anyOn = true
	}
	authToken := s.WebSocketAuthToken()
	s.wsServer.SetFeatures(controlOn, ttsOverlayOn, chatOverlayOn)
	s.wsServer.SetOverlayMode(cfg.WebSocket.OverlayMode)
	s.wsServer.SetSubtitlesOverlayEnabled(cfg.EffectiveSubtitlesOverlayEnabled())
	s.wsServer.SetOverlayDesignerEnabled(cfg.WebSocket.OverlayDesignerEnabled)
	s.wsServer.SetAuthToken(authToken)
	if !anyOn {
		if s.wsServer.IsRunning() {
			_ = s.wsServer.Stop()
		}
		return
	}

	host := ws.NormalizeHost(cfg.WebSocket.Host)
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	port := cfg.WebSocket.Port
	if port <= 0 || port > 65535 {
		port = config.DefaultWebSocketPort
	}
	if testing.Testing() && (cfg.WebSocket.Port == 0 || cfg.WebSocket.Port == config.DefaultWebSocketPort) {
		port = 0
	}
	if s.wsServer.IsRunning() {
		if s.wsServer.MatchesConfig(host, port) {
			s.wsServer.BroadcastOverlayReload()
			return
		}
		_ = s.wsServer.Stop()
	}
	if err := s.wsServer.Start(host, port, authToken); err != nil {
		log.Printf("[Session] Warning: failed to start WebSocket control server on %s: %v", ws.JoinHostPort(host, port), err)
	}
}

func (s *Session) wsBindState() (bindHost, prefOverlayHost string, port int, token string, loopbackBound bool) {
	cfg := s.Config()
	bindHost = config.DefaultWebSocketHost
	port = config.DefaultWebSocketPort
	if cfg != nil {
		if h := ws.NormalizeHost(cfg.WebSocket.Host); h != "" {
			bindHost = h
		}
		prefOverlayHost = ws.NormalizeHost(cfg.WebSocket.OverlayHost)
		if cfg.WebSocket.Port > 0 && cfg.WebSocket.Port <= 65535 {
			port = cfg.WebSocket.Port
		}
	}
	token = s.WebSocketAuthToken()
	loopbackBound = true
	if s.wsServer != nil && s.wsServer.IsRunning() {
		if bh := s.wsServer.BindHost(); bh != "" {
			bindHost = bh
		}
		if p := s.wsServer.Port(); p > 0 {
			port = p
		}
		loopbackBound = s.wsServer.IsLoopbackBound()
	}
	return bindHost, prefOverlayHost, port, token, loopbackBound
}

// ReachableOverlayHostsWith returns reachable OBS overlay hosts using the supplied LAN interface list.
func (s *Session) ReachableOverlayHostsWith(ifaces []ws.NetworkInterface) []ws.OverlayHostOption {
	bindHost, _, _, _, loopbackBound := s.wsBindState()
	return ws.ReachableOverlayHosts(bindHost, loopbackBound, ifaces)
}

// ReachableOverlayHosts returns the ordered list of reachable hosts for OBS overlay URLs.
func (s *Session) ReachableOverlayHosts() []ws.OverlayHostOption {
	return s.ReachableOverlayHostsWith(ws.ListLANInterfaces())
}

// ResolveOverlayHostWith resolves the active OBS overlay host using the supplied LAN interface list.
func (s *Session) ResolveOverlayHostWith(ifaces []ws.NetworkInterface) ws.OverlayHostOption {
	bindHost, prefOverlayHost, _, _, loopbackBound := s.wsBindState()
	return ws.ResolveOverlayHost(bindHost, prefOverlayHost, loopbackBound, ifaces)
}

// ResolveOverlayHost resolves the active host option used for generated OBS overlay URLs.
func (s *Session) ResolveOverlayHost() ws.OverlayHostOption {
	return s.ResolveOverlayHostWith(ws.ListLANInterfaces())
}

func buildOverlayURL(host string, port int, token, path string, query map[string]string) string {
	u := &url.URL{
		Scheme: "http",
		Host:   ws.JoinHostPort(host, port),
		Path:   path,
	}
	vals := url.Values{}
	for k, v := range query {
		if strings.TrimSpace(v) != "" {
			vals.Set(k, v)
		}
	}
	if token != "" {
		vals.Set("token", token)
	}
	u.RawQuery = vals.Encode()
	return u.String()
}

// OverlayURL constructs an HTTP URL pointing to the local WebSocket/Overlay server for OBS Browser Sources,
// automatically appending any configured AuthToken and optional query parameters.
func (s *Session) OverlayURL(path string, query map[string]string) string {
	_, _, port, token, _ := s.wsBindState()
	opt := s.ResolveOverlayHost()
	return buildOverlayURL(opt.Host, port, token, path, query)
}

// LocalOverlayURL constructs an HTTP URL preferring 127.0.0.1 for local browser tools (e.g. Style Designer),
// falling back to OverlayURL if loopback is not bound.
func (s *Session) LocalOverlayURL(path string, query map[string]string) string {
	_, _, port, token, loopbackBound := s.wsBindState()
	if loopbackBound {
		return buildOverlayURL("127.0.0.1", port, token, path, query)
	}
	return s.OverlayURL(path, query)
}

func (s *Session) resolveOverlayPresetAndFilter(_ context.Context, presetID string, limit int) (config.LiveLogPreset, bool, eventlog.QueryFilter) {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	explicitPreset := strings.TrimSpace(presetID)
	targetPresetID := explicitPreset
	if targetPresetID == "" {
		targetPresetID = strings.TrimSpace(cfg.WebSocket.ChatOverlayPresetID)
	}
	preset := cfg.ResolveLiveLogPreset(targetPresetID)
	showSummary := cfg.WebSocket.ChatOverlayShowSummary
	if explicitPreset != "" && !strings.EqualFold(explicitPreset, strings.TrimSpace(cfg.WebSocket.ChatOverlayPresetID)) {
		showSummary = preset.ShowSummary
	}

	var sessionID int64
	var fromTime *time.Time
	if !strings.EqualFold(strings.TrimSpace(preset.SessionMode), "all") {
		sessionID = s.ActiveSessionID()
		if sessionID <= 0 && !s.startedAt.IsZero() {
			t := s.startedAt
			fromTime = &t
		}
	}
	var excluded []string
	if preset.HideBots {
		excluded = bots.ExcludedUserNames(cfg)
	}
	filter := eventlog.FilterFromPreset(preset, sessionID, excluded, limit)
	if fromTime != nil {
		filter.From = fromTime
	}
	return preset, showSummary, filter
}

// QueryOverlayChat implements ws.OverlayProvider, returning the initial filtered entries and summary for an OBS Chat Overlay.
func (s *Session) QueryOverlayChat(ctx context.Context, presetID string, limit int) (*ws.ChatOverlaySnapshot, error) {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	preset, showSummary, filter := s.resolveOverlayPresetAndFilter(ctx, presetID, limit)
	preset.ShowSummary = showSummary
	overlayStyle := ws.ParseChatTTSOverlayStyle(cfg.WebSocket.OverlayStyleJSON)
	scale := int(math.Round(overlayStyle.FontScale))

	snap := &ws.ChatOverlaySnapshot{
		SessionID:              filter.SessionID,
		FadeSeconds:            config.NormalizeChatOverlayFadeSeconds(cfg.WebSocket.ChatOverlayFadeSeconds),
		Preset:                 preset,
		ShowSummary:            showSummary,
		SummaryPosition:        config.NormalizeChatOverlaySummaryPosition(cfg.WebSocket.ChatOverlaySummaryPosition),
		ScrollDirection:        config.NormalizeChatOverlayScrollDirection(cfg.WebSocket.ChatOverlayScrollDirection),
		GroupMessages:          cfg.WebSocket.ChatOverlayGroupMessages,
		ShowTikTokLikesCounter: cfg.WebSocket.ChatOverlayShowTikTokLikesCounter,
		ShowTikTokLikesFeed:    cfg.WebSocket.ChatOverlayShowTikTokLikesFeed,
		ShowUserAvatars:        overlayStyle.ShowUserAvatars,
		Scale:                  scale,
		CustomCSS:              cfg.WebSocket.OverlayCustomCSS,
		Entries:                []eventlog.Entry{},
	}
	if s.tiktokLikes != nil {
		snap.TikTokLikesChannel, snap.TikTokLikesTotal = s.tiktokLikes.Snapshot()
	}
	elog := s.EventLogger()
	if elog == nil {
		return snap, nil
	}
	res, err := elog.Query(ctx, filter)
	if err != nil {
		return nil, err
	}
	if res != nil {
		if res.Entries != nil {
			snap.Entries = res.Entries
		}
		snap.Summary = res.Summary
	}
	return snap, nil
}

// GetOverlayStyle implements ws.OverlayStyleProvider, returning the saved OBS overlay style & custom CSS.
func (s *Session) GetOverlayStyle() ws.OverlayStyleConfig {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		return ws.OverlayStyleConfig{
			TTSPosition:         "bottom",
			ChatSummaryPosition: config.SummaryPositionBottom,
			ChatScrollDirection: config.ScrollDirectionUp,
			UnifiedWidth:        1920,
			UnifiedHeight:       1080,
		}
	}
	pos := strings.ToLower(strings.TrimSpace(cfg.WebSocket.TTSOverlayPosition))
	if pos != "top" {
		pos = "bottom"
	}
	uw, uh := config.NormalizeUnifiedOverlaySize(cfg.WebSocket.UnifiedOverlayWidth, cfg.WebSocket.UnifiedOverlayHeight)
	return ws.OverlayStyleConfig{
		CustomCSS:           cfg.WebSocket.OverlayCustomCSS,
		StyleJSON:           cfg.WebSocket.OverlayStyleJSON,
		TTSPosition:         pos,
		ChatSummaryPosition: config.NormalizeChatOverlaySummaryPosition(cfg.WebSocket.ChatOverlaySummaryPosition),
		ChatScrollDirection: config.NormalizeChatOverlayScrollDirection(cfg.WebSocket.ChatOverlayScrollDirection),
		ChatGroupMessages:   cfg.WebSocket.ChatOverlayGroupMessages,
		UnifiedWidth:        uw,
		UnifiedHeight:       uh,
		UnifiedLayoutJSON:   cfg.WebSocket.UnifiedLayoutJSON,
	}
}

// SaveOverlayStyle implements ws.OverlayStyleProvider, persisting custom CSS and visual designer state to config.json.
func (s *Session) SaveOverlayStyle(customCSS, styleJSON string) error {
	return s.UpdateConfig(func(c *config.Config) {
		c.WebSocket.OverlayCustomCSS = customCSS
		c.WebSocket.OverlayStyleJSON = styleJSON
	})
}

// SaveUnifiedLayout implements ws.UnifiedLayoutProvider, persisting the Unified OBS Canvas resolution and widget layout.
func (s *Session) SaveUnifiedLayout(width, height int, layoutJSON string) error {
	uw, uh := config.NormalizeUnifiedOverlaySize(width, height)
	return s.UpdateConfig(func(c *config.Config) {
		c.WebSocket.UnifiedOverlayWidth = uw
		c.WebSocket.UnifiedOverlayHeight = uh
		c.WebSocket.UnifiedLayoutJSON = layoutJSON
	})
}

func protoFieldTypeToDesignerType(ft pluginv1.SettingFieldType) string {
	switch ft {
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_COLOR:
		return "color"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER:
		return "number"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL:
		return "bool"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT:
		return "select"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_MULTILINE:
		return "multiline"
	case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_INFO:
		return "info"
	default:
		return "text"
	}
}

func settingValueToAny(sv *pluginv1.SettingValue) any {
	if sv == nil {
		return nil
	}
	switch v := sv.Kind.(type) {
	case *pluginv1.SettingValue_StringVal:
		return v.StringVal
	case *pluginv1.SettingValue_NumberVal:
		return v.NumberVal
	case *pluginv1.SettingValue_BoolVal:
		return v.BoolVal
	case *pluginv1.SettingValue_InfoVal:
		if v.InfoVal != nil {
			return v.InfoVal.GetText()
		}
	case *pluginv1.SettingValue_LinkVal:
		if v.LinkVal != nil {
			return v.LinkVal.GetUrl()
		}
	}
	return nil
}

// ListPluginOverlayWidgets implements ws.PluginOverlayWidgetProvider, enumerating active plugin widgets for /overlay and /overlay/designer.
func (s *Session) ListPluginOverlayWidgets() []ws.PluginOverlayWidget {
	mgr := s.PluginManager()
	if mgr == nil {
		return nil
	}
	plugins := mgr.Plugins()
	var out []ws.PluginOverlayWidget
	for _, p := range plugins {
		if p.State != pluginhost.StatusRunning || len(p.OverlayWidgets) == 0 {
			continue
		}
		for _, wd := range p.OverlayWidgets {
			if wd == nil || strings.TrimSpace(wd.GetId()) == "" {
				continue
			}
			asset := strings.TrimSpace(strings.TrimPrefix(wd.GetEntryAsset(), "/"))
			if asset == "" {
				asset = "index.html"
			}
			defW := wd.GetDefaultW()
			if defW <= 0 {
				defW = 30
			}
			defH := wd.GetDefaultH()
			if defH <= 0 {
				defH = 20
			}
			minW := wd.GetMinW()
			if minW <= 0 {
				minW = 10
			}
			minH := wd.GetMinH()
			if minH <= 0 {
				minH = 8
			}
			schema := make([]ws.PluginOverlayWidgetField, 0, len(wd.GetStyleSchema()))
			for _, f := range wd.GetStyleSchema() {
				if f == nil || strings.TrimSpace(f.GetKey()) == "" {
					continue
				}
				opts := make([]ws.PluginOverlaySelectOption, 0, len(f.GetOptions()))
				for _, o := range f.GetOptions() {
					if o == nil {
						continue
					}
					opts = append(opts, ws.PluginOverlaySelectOption{
						Label: o.GetLabel(),
						Value: o.GetValue(),
					})
				}
				wf := ws.PluginOverlayWidgetField{
					Key:         f.GetKey(),
					Label:       f.GetLabel(),
					Type:        protoFieldTypeToDesignerType(f.GetType()),
					Section:     f.GetSection(),
					Default:     settingValueToAny(f.GetDefaultValue()),
					Placeholder: f.GetPlaceholder(),
					Help:        f.GetHelp(),
					Options:     opts,
				}
				if f.GetMinValue() != 0 || f.GetMaxValue() != 0 {
					minV := f.GetMinValue()
					maxV := f.GetMaxValue()
					wf.Min = &minV
					wf.Max = &maxV
				}
				if f.GetStep() > 0 {
					stepV := f.GetStep()
					wf.Step = &stepV
				}
				schema = append(schema, wf)
			}
			out = append(out, ws.PluginOverlayWidget{
				Key:               ws.PluginWidgetLayoutKey(p.UUID, wd.GetId()),
				PluginUUID:        p.UUID,
				PluginName:        p.Name,
				WidgetID:          wd.GetId(),
				Name:              wd.GetName(),
				Description:       wd.GetDescription(),
				IconName:          wd.GetIconName(),
				EntryAsset:        asset,
				DefaultX:          wd.GetDefaultX(),
				DefaultY:          wd.GetDefaultY(),
				DefaultW:          defW,
				DefaultH:          defH,
				MinW:              minW,
				MinH:              minH,
				DefaultVisible:    !wd.GetDefaultHidden(),
				SupportsHostTheme: wd.GetSupportsHostTheme(),
				AllowCustomCSS:    !wd.GetDisableCustomCss(),
				StyleSchema:       schema,
				Style:             s.GetPluginOverlayStyle(p.UUID, wd.GetId()),
			})
		}
	}
	return out
}

// GetPluginOverlayStyle implements ws.PluginOverlayWidgetProvider, reading saved OBS Designer style for one widget.
func (s *Session) GetPluginOverlayStyle(pluginUUID, widgetID string) config.PluginOverlayStyle {
	cfg := s.ConfigSnapshot()
	if cfg == nil || cfg.WebSocket.PluginOverlayStyles == nil {
		return config.PluginOverlayStyle{}
	}
	key := ws.PluginOverlayStyleStorageKey(pluginUUID, widgetID)
	st, ok := cfg.WebSocket.PluginOverlayStyles[key]
	if !ok {
		return config.PluginOverlayStyle{}
	}
	if st.Values != nil {
		st.Values = maps.Clone(st.Values)
	}
	return st
}

// SavePluginOverlayStyle implements ws.PluginOverlayWidgetProvider, persisting Designer style and notifying the plugin.
func (s *Session) SavePluginOverlayStyle(pluginUUID, widgetID string, style config.PluginOverlayStyle) error {
	cleanUUID := strings.TrimSpace(pluginUUID)
	cleanWidget := strings.TrimSpace(widgetID)
	if cleanUUID == "" || cleanWidget == "" {
		return errors.New("plugin UUID and widget ID are required")
	}
	stCopy := config.PluginOverlayStyle{
		CustomCSS:       style.CustomCSS,
		UseHostTheme:    style.UseHostTheme,
		HideCardBorders: style.HideCardBorders,
	}
	if style.Values != nil {
		stCopy.Values = maps.Clone(style.Values)
	}
	key := ws.PluginOverlayStyleStorageKey(cleanUUID, cleanWidget)
	if err := s.UpdateConfig(func(c *config.Config) {
		if c.WebSocket.PluginOverlayStyles == nil {
			c.WebSocket.PluginOverlayStyles = make(map[string]config.PluginOverlayStyle)
		}
		c.WebSocket.PluginOverlayStyles[key] = stCopy
	}); err != nil {
		return err
	}
	if s.pluginMgr != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.pluginMgr.NotifyOverlayStyleChanged(ctx, cleanUUID, cleanWidget, stCopy.Values, stCopy.CustomCSS, stCopy.UseHostTheme)
	}
	return nil
}

// SubscribeOverlayChat implements ws.OverlayProvider, streaming real-time filtered chat and outcome updates to an OBS Chat Overlay.
func (s *Session) SubscribeOverlayChat(presetID string, fn func(ws.OverlayStreamEvent)) func() {
	if fn == nil {
		return func() {}
	}
	unsubEphemeral := s.subscribeEphemeralOverlay(func(entry *eventlog.Entry) {
		if entry == nil {
			return
		}
		cfg := s.ConfigSnapshot()
		if cfg == nil || !cfg.WebSocket.ChatOverlayShowTikTokLikesFeed {
			return
		}
		_, _, filter := s.resolveOverlayPresetAndFilter(context.Background(), presetID, 100)
		if filter.Platform != "" && !strings.EqualFold(filter.Platform, "all") && !strings.EqualFold(filter.Platform, entry.Platform) {
			return
		}
		switch strings.ToLower(strings.TrimSpace(filter.KindFilter)) {
		case "", "all", "alerts":
		default:
			return
		}
		if filter.OutcomeMode != "" && filter.OutcomeMode != eventlog.FilterOutcomeAll {
			return
		}
		if !eventlog.EntryMatchesFilter(*entry, filter) {
			return
		}
		fn(ws.OverlayStreamEvent{
			Kind:  string(eventlog.LiveUpdateAppend),
			Entry: entry.Clone(),
		})
	})

	elog := s.EventLogger()
	if elog == nil {
		return unsubEphemeral
	}
	unsubLog := elog.Subscribe(func(ev eventlog.LiveUpdate) {
		_, _, filter := s.resolveOverlayPresetAndFilter(context.Background(), presetID, 100)
		switch ev.Kind {
		case eventlog.LiveUpdateAppend:
			if ev.Entry == nil {
				return
			}
			if filter.SessionID > 0 && ev.Entry.SessionID > filter.SessionID {
				filter.SessionID = ev.Entry.SessionID
			}
			if !eventlog.EntryMatchesFilter(*ev.Entry, filter) {
				return
			}
			cp := ev.Entry.Clone()
			fn(ws.OverlayStreamEvent{
				Kind:  string(eventlog.LiveUpdateAppend),
				Entry: cp,
			})
		case eventlog.LiveUpdateOutcome:
			upd := ev.Update
			fn(ws.OverlayStreamEvent{
				Kind:    string(eventlog.LiveUpdateOutcome),
				EventID: ev.EventID,
				Update:  &upd,
			})
		}
	})
	return func() {
		unsubEphemeral()
		unsubLog()
	}
}

func (s *Session) subscribeEphemeralOverlay(fn func(*eventlog.Entry)) func() {
	if fn == nil {
		return func() {}
	}
	id := s.ephemeralOverlaySeq.Add(1)
	s.ephemeralOverlayMu.Lock()
	if s.ephemeralOverlaySubs == nil {
		s.ephemeralOverlaySubs = make(map[uint64]func(*eventlog.Entry))
	}
	s.ephemeralOverlaySubs[id] = fn
	s.ephemeralOverlayMu.Unlock()
	return func() {
		s.ephemeralOverlayMu.Lock()
		delete(s.ephemeralOverlaySubs, id)
		s.ephemeralOverlayMu.Unlock()
	}
}

func (s *Session) broadcastEphemeralOverlayEntry(entry *eventlog.Entry) {
	if entry == nil {
		return
	}
	cp := entry.Clone()
	if cp.SessionID <= 0 {
		cp.SessionID = s.ActiveSessionID()
	}
	s.ephemeralOverlayMu.Lock()
	if len(s.ephemeralOverlaySubs) == 0 {
		s.ephemeralOverlayMu.Unlock()
		return
	}
	subs := make([]func(*eventlog.Entry), 0, len(s.ephemeralOverlaySubs))
	for _, fn := range s.ephemeralOverlaySubs {
		if fn != nil {
			subs = append(subs, fn)
		}
	}
	s.ephemeralOverlayMu.Unlock()
	for _, fn := range subs {
		fn(cp)
	}
}

// ResolveUserAvatarURL implements ws.AvatarProvider, lazily resolving and caching Twitch/Kick user avatars.
func (s *Session) ResolveUserAvatarURL(ctx context.Context, platform, channel, username string) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		if s.twitchConnector != nil {
			return s.twitchConnector.LookupAvatarURL(ctx, username)
		}
	case "kick":
		if s.kickConnector != nil {
			return s.kickConnector.LookupAvatarURL(ctx, channel, username)
		}
	}
	return ""
}

// SnapshotState implements ws.Controller, returning the current StateSnapshot for WebSocket/HTTP clients.
func (s *Session) SnapshotState() *controlv1.StateSnapshot {
	s.mu.RLock()
	var (
		ttsEnabled     bool
		outputMode     string
		idleTimeoutSec int
		cfgVol         float32
		defaultVoice   string
	)
	if s.cfg != nil {
		ttsEnabled = s.cfg.TTS.Enabled
		outputMode = s.cfg.TTS.OutputMode
		idleTimeoutSec = s.cfg.TTS.IdleTimeoutSeconds
		cfgVol = s.cfg.Audio.Volume
		defaultVoice = s.cfg.GlobalChatRules.DefaultVoice
	} else {
		def := config.DefaultConfig()
		ttsEnabled = def.TTS.Enabled
		outputMode = def.TTS.OutputMode
		idleTimeoutSec = def.TTS.IdleTimeoutSeconds
		cfgVol = def.Audio.Volume
		defaultVoice = def.GlobalChatRules.DefaultVoice
	}
	s.mu.RUnlock()

	idleDur := s.CurrentIdleDuration()
	q := s.Queue()
	var (
		paused     bool
		panicked   bool
		queueDepth int
		curText    string
	)
	if q != nil {
		paused = q.IsPaused()
		panicked = q.IsPanicked()
		queueDepth = q.Depth()
		if cur := q.CurrentItem(); cur != nil {
			curText = cur.Text
		}
	}
	vol := cfgVol
	if p := s.Player(); p != nil {
		vol = p.Volume()
	}
	timeoutSec := idleTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = config.DefaultIdleTimeoutSeconds
	}
	return &controlv1.StateSnapshot{
		TtsEnabled:         ttsEnabled,
		OutputMode:         ws.ModeToProto(outputMode),
		UserIdle:           s.IsUserIdle(),
		IdleSeconds:        int64(idleDur.Seconds()),
		IdleTimeoutSeconds: int32(timeoutSec),
		SpeakingActive:     s.IsTTSSpeakingActive(),
		Paused:             paused,
		Panicked:           panicked,
		QueueDepth:         int32(queueDepth),
		Volume:             vol,
		CurrentVoice:       defaultVoice,
		CurrentlySpeaking:  curText,
	}
}

// SetControlTTSMode implements ws.Controller, updating OutputMode and optionally IdleTimeoutSeconds.
func (s *Session) SetControlTTSMode(mode string, idleTimeoutSec *int32) error {
	norm := config.NormalizeTTSOutputMode(mode)
	return s.UpdateConfig(func(c *config.Config) {
		c.TTS.OutputMode = norm
		if idleTimeoutSec != nil && *idleTimeoutSec > 0 {
			c.TTS.IdleTimeoutSeconds = int(*idleTimeoutSec)
		}
	})
}

// CycleControlTTSMode implements ws.Controller, cycling OutputMode and returning the new mode.
func (s *Session) CycleControlTTSMode() string {
	return s.CycleTTSOutputMode()
}

// SpeakCustom implements ws.Controller, enqueuing a direct custom TTS command from WebSocket/HTTP.
func (s *Session) SpeakCustom(req ws.SpeakRequest) error {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return errors.New("speak text cannot be empty")
	}
	cfg := s.Config()
	if cfg == nil || !cfg.TTS.Enabled {
		return errors.New("TTS is disabled")
	}
	q := s.Queue()
	if q == nil {
		return errors.New("speech queue unavailable")
	}

	voiceID := strings.TrimSpace(req.VoiceID)
	if voiceID == "" {
		voiceID = cfg.GlobalChatRules.DefaultVoice
	}
	speed := req.Speed
	if speed <= 0 {
		speed = cfg.GlobalChatRules.DefaultSpeed
		if speed <= 0 {
			speed = 1.0
		}
	}
	user := strings.TrimSpace(req.Username)
	if user == "" {
		user = "RemoteControl"
	}

	ev := &chat.Event{
		ID:          fmt.Sprintf("ws-%d-%d", time.Now().UTC().UnixNano(), s.eventSeq.Add(1)),
		Platform:    "websocket",
		Kind:        chat.EventKindMessage,
		Timestamp:   time.Now().UTC(),
		UserName:    user,
		DisplayName: user,
		Text:        text,
	}

	if s.router != nil {
		s.router.ResetSpeaker()
	}
	return q.Enqueue(&queue.Item{
		ID:         ev.ID,
		Event:      ev,
		Text:       text,
		VoiceID:    voiceID,
		Speed:      speed,
		EnqueuedAt: time.Now(),
		Priority:   req.Priority,
		OutputID:   strings.TrimSpace(req.OutputID),
	})
}

// ExecutePanicAction implements ws.Controller, executing Toggle, Mute, or Clear panic actions.
func (s *Session) ExecutePanicAction(action controlv1.PanicAction) error {
	switch action {
	case controlv1.PanicAction_PANIC_ACTION_MUTE:
		s.Panic()
	case controlv1.PanicAction_PANIC_ACTION_CLEAR:
		s.ClearPanic()
	default:
		s.TogglePanic()
	}
	return nil
}

// ExecuteQueueAction implements ws.Controller, executing Pause, Resume, Skip, or Clear queue actions.
func (s *Session) ExecuteQueueAction(action controlv1.QueueAction) error {
	q := s.Queue()
	if q == nil {
		return errors.New("speech queue unavailable")
	}
	switch action {
	case controlv1.QueueAction_QUEUE_ACTION_PAUSE:
		q.Pause()
	case controlv1.QueueAction_QUEUE_ACTION_RESUME:
		q.Resume()
	case controlv1.QueueAction_QUEUE_ACTION_SKIP:
		if s.router != nil {
			s.router.ResetSpeaker()
		}
		q.Skip()
	case controlv1.QueueAction_QUEUE_ACTION_CLEAR:
		if s.router != nil {
			s.router.ResetSpeaker()
		}
		q.Clear()
	default:
		return errors.New("unsupported queue action")
	}
	return nil
}

// SetAudioVolume updates the in-memory configuration's master audio volume and applies it to the active player
// immediately without re-synchronizing platform connectors or writing to disk.
func (s *Session) SetAudioVolume(gain float32) {
	if gain < 0.0 {
		gain = 0.0
	} else if gain > 1.0 {
		gain = 1.0
	}
	s.mu.Lock()
	if s.cfg != nil && s.cfg.Audio.Volume != gain {
		cfgCopy := s.cfg.Clone()
		cfgCopy.Audio.Volume = gain
		s.cfg = cfgCopy
	}
	p := s.player
	s.mu.Unlock()

	if p != nil {
		p.SetVolume(gain)
	}
}

// PersistVolume updates the active configuration's audio volume and saves it to the ConfigStore
// without re-synchronizing platform connectors or restarting background services.
func (s *Session) PersistVolume(gain float32) error {
	s.SetAudioVolume(gain)

	s.mu.RLock()
	var cfgSnap *config.Config
	if s.cfg != nil {
		cfgSnap = s.cfg.Clone()
	}
	cStore := s.configStore
	s.mu.RUnlock()

	if cStore != nil && cfgSnap != nil {
		if err := cStore.Save(cfgSnap); err != nil {
			return fmt.Errorf("save config: %w", err)
		}
	}
	return nil
}

// AdjustVolume implements ws.Controller, setting an absolute volume or applying a relative delta.
func (s *Session) AdjustVolume(volume *float32, delta *float32) error {
	if volume == nil && delta == nil {
		return errors.New("either volume or delta must be specified")
	}
	cfg := s.ConfigSnapshot()
	curVol := float32(1.0)
	if cfg != nil && cfg.Audio.Volume > 0 {
		curVol = cfg.Audio.Volume
	}
	if p := s.Player(); p != nil {
		curVol = p.Volume()
	}

	target := curVol
	if volume != nil {
		target = *volume
	}
	if delta != nil {
		target += *delta
	}
	if target < 0.0 {
		target = 0.0
	} else if target > 1.0 {
		target = 1.0
	}

	err := s.PersistVolume(target)

	s.mu.RLock()
	volCb := s.onVolumeChanged
	s.mu.RUnlock()
	if volCb != nil {
		volCb(target)
	}
	return err
}

// PlayAlertSound plays the configured alert chime or custom .wav/.mp3 sound through the active audio player.
// When force is false, it enforces PlayAlertWhenDisabled, Panic Mute state, and AlertCooldownMs.
func (s *Session) PlayAlertSound(force bool) error {
	return s.playAlertSoundInternal(force, !force)
}

// PlayCooldownAlertSound plays the configured alert chime or custom .wav/.mp3 sound while enforcing
// Panic Mute state and AlertCooldownMs, regardless of whether PlayAlertWhenDisabled is enabled.
func (s *Session) PlayCooldownAlertSound() error {
	return s.playAlertSoundInternal(false, false)
}

func (s *Session) playAlertSoundInternal(force bool, requireDisabledToggle bool) error {
	if s.IsPanicked() {
		return nil
	}

	s.mu.Lock()
	cfg := s.cfg
	player := s.player
	cache := s.alertCache
	if cfg == nil {
		s.mu.Unlock()
		return nil
	}
	if !force {
		if requireDisabledToggle && !cfg.TTS.PlayAlertWhenDisabled {
			s.mu.Unlock()
			return nil
		}
		cooldownMs := cfg.TTS.AlertCooldownMs
		if cooldownMs <= 0 {
			cooldownMs = config.DefaultAlertCooldownMs
		}
		now := time.Now()
		if !s.lastAlertAt.IsZero() && now.Sub(s.lastAlertAt) < time.Duration(cooldownMs)*time.Millisecond {
			s.mu.Unlock()
			return nil
		}
		s.lastAlertAt = now
	}
	customPath := cfg.TTS.AlertSoundPath
	s.mu.Unlock()

	if cache == nil {
		cache = audio.NewAlertSoundCache()
	}

	samples, rate, err := cache.Resolve(customPath)
	if err != nil {
		if force {
			return err
		}
		log.Printf("[Session] Warning: failed to load custom alert sound %q (%v); falling back to built-in chime", customPath, err)
		samples, rate = audio.DefaultChimeSamples()
	}

	if player == nil {
		return nil
	}
	return player.Play(samples, rate)
}

// PlayTranslationChime plays the configured 3-note translation notification chime (or custom .wav/.mp3 sound)
// immediately through the active audio player for UI previewing.
func (s *Session) PlayTranslationChime() error {
	if s.IsPanicked() {
		return nil
	}
	s.mu.RLock()
	cfg := s.cfg
	player := s.player
	cache := s.alertCache
	s.mu.RUnlock()

	if cfg == nil {
		return nil
	}
	if cache == nil {
		cache = audio.NewAlertSoundCache()
	}
	samples, rate, err := cache.ResolveTranslationChime(cfg.Translation.ChimeSoundPath)
	if err != nil {
		return err
	}
	if player == nil {
		return nil
	}
	return player.Play(samples, rate)
}

func (s *Session) startIdleMonitor() {
	s.mu.Lock()
	if s.idleStopCh != nil {
		s.mu.Unlock()
		return
	}
	stopCh := make(chan struct{})
	s.idleStopCh = stopCh
	s.idleWg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.idleWg.Done()
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				s.EvaluateIdleState()
			}
		}
	}()
}

func (s *Session) stopIdleMonitor() {
	s.mu.Lock()
	stopCh := s.idleStopCh
	s.idleStopCh = nil
	s.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
		s.idleWg.Wait()
	}
}

func (s *Session) buildLogEntry(event *chat.Event, rawText string, rawEmotes []chat.EmoteSpan, spokenText, voiceID string, speed float32, passedFilters bool, outcome eventlog.EventOutcome, detail string) *eventlog.Entry {
	ts := event.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	displayName := event.DisplayName
	if displayName == "" {
		displayName = event.UserName
	}
	var emotesCopy []chat.EmoteSpan
	if len(rawEmotes) > 0 {
		emotesCopy = make([]chat.EmoteSpan, len(rawEmotes))
		copy(emotesCopy, rawEmotes)
	}
	itemName := strings.TrimSpace(event.ItemName)
	if itemName == "" && event.Kind == chat.EventKindGift {
		itemName = strings.TrimSpace(event.RewardTitle)
	}
	return &eventlog.Entry{
		ID:             event.ID,
		SessionID:      s.ActiveSessionID(),
		CreatedAt:      ts,
		UpdatedAt:      time.Now().UTC(),
		Platform:          event.Platform,
		Channel:           event.Channel,
		StreamID:          event.StreamID,
		StreamTitle:       event.StreamTitle,
		StreamOrientation: event.StreamOrientation,
		Kind:              string(event.Kind),
		IsPaidOrEvent:  event.IsPaidOrEvent(),
		UserID:         event.UserID,
		UserName:       event.UserName,
		DisplayName:    displayName,
		AvatarURL:      strings.TrimSpace(event.AvatarURL),
		UserColor:      chat.NormalizeHexColor(event.UserColor),
		Roles:          event.Roles,
		RawText:        rawText,
		Emotes:         emotesCopy,
		TranslatedText: event.TranslatedText,
		SourceLang:     event.SourceLang,
		SpokenText:     spokenText,
		VoiceID:        voiceID,
		Speed:          speed,
		Amount:         event.Amount,
		UnitAmount:     event.UnitAmount,
		Currency:       event.Currency,
		ItemName:       itemName,
		SubTier:        event.SubTier,
		Recipient:      event.Recipient,
		RewardID:       event.RewardID,
		RewardTitle:    event.RewardTitle,
		Months:         event.Months,
		Count:          event.Count,
		PassedFilters:  passedFilters,
		Spoken:         false,
		Outcome:        outcome,
		OutcomeDetail:  detail,
	}
}

func (s *Session) recordEventLog(entry *eventlog.Entry) {
	elog := s.EventLogger()
	if elog == nil || entry == nil {
		return
	}
	_ = elog.Append(context.Background(), entry)
}

// RefreshTwitchOAuth notifies the Twitch connector to start or stop EventSub based on OAuth token status.
func (s *Session) RefreshTwitchOAuth() {
	if s.twitchConnector != nil {
		s.twitchConnector.RefreshOAuth()
	}
}

func (s *Session) syncAndEnrichFollowerRole(event *chat.Event) {
	if event == nil {
		return
	}
	plat := strings.ToLower(strings.TrimSpace(event.Platform))
	ch := strings.TrimSpace(event.Channel)
	if plat == "" || ch == "" || (event.UserID == "" && event.UserName == "") {
		return
	}

	// 1. Live follow event -> immediately mark user as following in the 30-min TTL cache and tag as follower
	if event.Kind == chat.EventKindFollow {
		switch plat {
		case "twitch":
			if s.twitchConnector != nil {
				s.twitchConnector.MarkUserFollowing(event.UserID, event.UserName)
			}
		case "kick":
			if s.kickConnector != nil {
				s.kickConnector.MarkUserFollowing(ch, event.UserName)
			}
		}
		if !slices.ContainsFunc(event.Roles, func(r string) bool { return strings.EqualFold(r, "follower") }) {
			event.Roles = append(event.Roles, "follower")
		}
		return
	}

	if plat != "twitch" && plat != "kick" {
		return
	}
	if slices.ContainsFunc(event.Roles, func(r string) bool { return strings.EqualFold(r, "follower") }) {
		return
	}
	if s.shouldIgnoreForBotsOrViewers(event, s.ConfigSnapshot()) {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	isFol := false
	switch plat {
	case "twitch":
		if s.twitchConnector != nil && s.twitchConnector.CanCheckFollowers() {
			if ok, err := s.twitchConnector.CheckUserFollowing(ctx, event.UserID, event.UserName); err == nil && ok {
				isFol = true
			}
		}
	case "kick":
		if s.kickConnector != nil && s.kickConnector.CanCheckFollowers() {
			if ok, _, err := s.kickConnector.CheckUserFollowing(ctx, ch, event.UserName); err == nil && ok {
				isFol = true
			}
		}
	}

	if isFol {
		event.Roles = append(event.Roles, "follower")
	}
}

func shiftEmoteSpans(spans []chat.EmoteSpan, deltaRunes int) []chat.EmoteSpan {
	if len(spans) == 0 {
		return nil
	}
	out := make([]chat.EmoteSpan, len(spans))
	for i, sp := range spans {
		sp.Start += deltaRunes
		sp.End += deltaRunes
		out[i] = sp
	}
	return out
}

func formatLogCurrencyAmount(amount float64, currency string) string {
	cur := strings.TrimSpace(currency)
	var amtStr string
	if amount == float64(int64(amount)) {
		amtStr = fmt.Sprintf("%.0f", amount)
	} else {
		amtStr = fmt.Sprintf("%.2f", amount)
	}
	if cur != "" {
		return amtStr + " " + cur
	}
	return amtStr
}

func formatEventLogRawTextAndEmotes(event *chat.Event) (string, []chat.EmoteSpan) {
	if event == nil {
		return "", nil
	}
	var rawEmotes []chat.EmoteSpan
	if len(event.EmoteSpans) > 0 {
		rawEmotes = make([]chat.EmoteSpan, len(event.EmoteSpans))
		copy(rawEmotes, event.EmoteSpans)
	}

	msg := strings.TrimSpace(event.Text)
	switch event.Kind {
	case chat.EventKindFollow:
		if msg != "" {
			return msg, rawEmotes
		}
		return "Followed the channel", nil
	case chat.EventKindSub:
		if msg != "" {
			prefix := "Subscribed: "
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		return "Subscribed", nil
	case chat.EventKindResub:
		months := event.Months
		if months <= 0 {
			months = 1
		}
		if msg != "" {
			prefix := fmt.Sprintf("Resubscribed (%d months): ", months)
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		return fmt.Sprintf("Resubscribed (%d months)", months), nil
	case chat.EventKindGiftSub:
		if msg != "" {
			return msg, rawEmotes
		}
		count := event.Count
		if count <= 0 {
			count = 1
		}
		if recipient := strings.TrimSpace(event.Recipient); recipient != "" {
			if count == 1 {
				return "Gifted a subscription to " + recipient, nil
			}
			return fmt.Sprintf("Gifted %d subscriptions to %s", count, recipient), nil
		}
		return fmt.Sprintf("Gifted %d subscriptions", count), nil
	case chat.EventKindGiftRedemption:
		if msg != "" {
			return msg, rawEmotes
		}
		if gifter := strings.TrimSpace(event.Recipient); gifter != "" {
			return "Received a gift membership from " + gifter, nil
		}
		return "Received a gift membership", nil
	case chat.EventKindSubUpgrade:
		base := strings.TrimSpace(event.ItemName)
		if base == "" {
			if recipient := strings.TrimSpace(event.Recipient); recipient != "" {
				base = "Paid forward a gift subscription to " + recipient
			} else if tier := strings.TrimSpace(event.SubTier); tier != "" {
				base = fmt.Sprintf("Upgraded to a %s subscription", tier)
			} else {
				base = "Upgraded subscription"
			}
		}
		if msg != "" && !strings.EqualFold(msg, base) {
			prefix := base + ": "
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		return base, nil
	case chat.EventKindWatchStreak:
		streak := event.Count
		if streak <= 0 {
			streak = 1
		}
		base := fmt.Sprintf("Shared a %d-stream watch streak", streak)
		if event.Amount > 0 {
			base = fmt.Sprintf("Shared a %d-stream watch streak (+%.0f pts)", streak, event.Amount)
		}
		if msg != "" {
			prefix := base + ": "
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		return base, nil
	case chat.EventKindCheer:
		if msg != "" {
			return msg, rawEmotes
		}
		return fmt.Sprintf("Cheered %.0f bits", event.Amount), nil
	case chat.EventKindBitsBadgeTier:
		bits := event.Amount
		if bits <= 0 && event.Count > 0 {
			bits = float64(event.Count)
		}
		base := fmt.Sprintf("Unlocked the %.0f bits badge", bits)
		if msg != "" {
			prefix := base + ": "
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		return base, nil
	case chat.EventKindRaid, chat.EventKindOutgoingRaid:
		if msg != "" {
			return msg, rawEmotes
		}
		count := event.Count
		if count <= 0 {
			count = 1
		}
		if event.Kind == chat.EventKindOutgoingRaid {
			target := strings.TrimSpace(event.DisplayName)
			if target == "" {
				target = strings.TrimSpace(event.UserName)
			}
			if target != "" {
				return fmt.Sprintf("Raided %s with %d viewers", target, count), nil
			}
			return fmt.Sprintf("Outgoing raid with %d viewers", count), nil
		}
		return fmt.Sprintf("Raided with %d viewers", count), nil
	case chat.EventKindRedemption:
		reward := strings.TrimSpace(event.RewardTitle)
		if reward == "" {
			reward = strings.TrimSpace(event.RewardID)
		}
		if reward == "" {
			reward = "Channel Point Reward"
		}
		if msg != "" {
			prefix := fmt.Sprintf("[%s] ", reward)
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		return "Redeemed " + reward, nil
	case chat.EventKindSuperChat:
		amtStr := formatLogCurrencyAmount(event.Amount, event.Currency)
		if msg != "" {
			prefix := fmt.Sprintf("Super Chat (%s): ", amtStr)
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		return fmt.Sprintf("Super Chat (%s)", amtStr), nil
	case chat.EventKindSuperSticker:
		amtStr := formatLogCurrencyAmount(event.Amount, event.Currency)
		base := fmt.Sprintf("Super Sticker (%s)", amtStr)
		if len(rawEmotes) > 0 && strings.TrimSpace(rawEmotes[0].URL) != "" {
			stickerName := strings.TrimSpace(event.ItemName)
			if stickerName == "" {
				stickerName = strings.TrimSpace(rawEmotes[0].Name)
			}
			if stickerName == "" {
				stickerName = "Super Sticker"
			}
			token := ":" + stickerName + ":"
			start := utf8.RuneCountInString(base) + 1
			sp := rawEmotes[0]
			sp.Start = start
			sp.End = start + utf8.RuneCountInString(token)
			sp.Name = stickerName
			return base + " " + token, []chat.EmoteSpan{sp}
		}
		return base, nil
	case chat.EventKindGift:
		giftName := strings.TrimSpace(event.ItemName)
		if giftName == "" {
			giftName = strings.TrimSpace(event.RewardTitle)
		}
		if giftName == "" {
			giftName = msg
		}
		if giftName == "" {
			giftName = "Gift"
		}
		if strings.EqualFold(msg, giftName) {
			msg = ""
		}
		if strings.EqualFold(event.Platform, "youtube") || strings.EqualFold(event.Currency, "Jewels") || strings.EqualFold(event.Currency, "Jewel") {
			base := "Sent " + giftName
			if event.Amount > 0 {
				base = fmt.Sprintf("Sent %s (%.0f Jewels)", giftName, event.Amount)
			}
			if len(rawEmotes) > 0 && strings.TrimSpace(rawEmotes[0].URL) != "" {
				token := ":" + giftName + ":"
				start := utf8.RuneCountInString(base) + 1
				sp := rawEmotes[0]
				sp.Start = start
				sp.End = start + utf8.RuneCountInString(token)
				sp.Name = giftName
				return base + " " + token, []chat.EmoteSpan{sp}
			}
			return base, nil
		}
		count := event.Count
		if count <= 0 {
			count = int(event.Amount)
		}
		if count <= 0 {
			count = 1
		}
		if msg != "" {
			prefix := fmt.Sprintf("Sent %d %s: ", count, giftName)
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		base := fmt.Sprintf("Sent %d %s", count, giftName)
		if len(rawEmotes) > 0 && strings.TrimSpace(rawEmotes[0].URL) != "" {
			token := ":" + giftName + ":"
			start := utf8.RuneCountInString(base) + 1
			sp := rawEmotes[0]
			sp.Start = start
			sp.End = start + utf8.RuneCountInString(token)
			sp.Name = giftName
			return base + " " + token, []chat.EmoteSpan{sp}
		}
		return base, nil
	case chat.EventKindCharityDonation:
		amtStr := formatLogCurrencyAmount(event.Amount, event.Currency)
		charity := strings.TrimSpace(event.RewardTitle)
		if charity == "" {
			charity = strings.TrimSpace(event.ItemName)
		}
		base := "Donated " + amtStr
		if charity != "" {
			base = "Donated " + amtStr + " to " + charity
		}
		if msg != "" {
			prefix := base + ": "
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		return base, nil
	case chat.EventKindAnnouncement:
		if msg != "" {
			prefix := "[Announcement] "
			return prefix + msg, shiftEmoteSpans(rawEmotes, utf8.RuneCountInString(prefix))
		}
		return "Announcement", nil
	case chat.EventKindShare:
		if msg != "" {
			return msg, rawEmotes
		}
		return "Shared the stream", nil
	case chat.EventKindLike:
		if msg != "" {
			return msg, rawEmotes
		}
		return formatTikTokLikeText(event.Count), nil
	default:
		return event.Text, rawEmotes
	}
}

func (s *Session) isSecondaryTwitchBot(event *chat.Event) bool {
	if event == nil || !strings.EqualFold(event.Platform, "twitch") {
		return false
	}
	s.mu.RLock()
	botOAuth := s.twitchBotOAuth
	s.mu.RUnlock()
	if botOAuth == nil || !botOAuth.HasToken() {
		return false
	}
	botUserID, botLogin, _ := botOAuth.StoredUser()
	if uid := strings.TrimSpace(botUserID); uid != "" && strings.TrimSpace(event.UserID) == uid {
		return true
	}
	if login := strings.TrimPrefix(strings.TrimSpace(botLogin), "@"); login != "" {
		evLogin := strings.TrimPrefix(strings.TrimSpace(event.UserName), "@")
		if strings.EqualFold(evLogin, login) {
			return true
		}
	}
	return false
}

func (s *Session) shouldIgnoreForBotsOrViewers(event *chat.Event, cfg *config.Config) bool {
	if event == nil {
		return false
	}
	if cfg != nil && len(cfg.Viewers) > 0 {
		if v, ok := config.LookupViewer(cfg.Viewers, event.Platform, event.UserID, event.UserName); ok {
			if v.Allowed {
				return false
			}
			if v.Ignored {
				return true
			}
		}
	}
	if s.bots != nil && s.bots.ShouldIgnore(event, cfg) {
		return true
	}
	if s.isSecondaryTwitchBot(event) {
		return true
	}
	if s.bots == nil {
		return event.IsBotSignal
	}
	return false
}

// DispatchEvent routes an inbound stream event through bot matching, routing, sanitization, and queueing.
func (s *Session) DispatchEvent(event *chat.Event) error {
	if event == nil {
		return errors.New("cannot dispatch nil event")
	}

	cfg := s.Config()
	if event.ID == "" {
		event.ID = fmt.Sprintf("ev-%d-%d", time.Now().UTC().UnixNano(), s.eventSeq.Add(1))
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	if event.Kind == "" {
		event.Kind = chat.EventKindMessage
	}
	if event.Channel == "" {
		if pCfg, ok := cfg.Platforms[event.Platform]; ok && pCfg.AccountName != "" {
			event.Channel = pCfg.AccountName
		}
	}
	if event.Channel == "" && strings.EqualFold(event.Platform, "twitch") && s.twitchOAuth != nil {
		if _, login, _ := s.twitchOAuth.StoredUser(); login != "" {
			event.Channel = login
		}
	}
	s.syncAndEnrichFollowerRole(event)
	if !testing.Testing() && strings.TrimSpace(event.AvatarURL) == "" && strings.EqualFold(event.Platform, "kick") && s.kickConnector != nil {
		avCtx, avCancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		if av := s.kickConnector.LookupAvatarByUserID(avCtx, event.UserID, event.Channel, event.UserName); av != "" {
			event.AvatarURL = av
		}
		avCancel()
	}
	ignoredOrBot := s.shouldIgnoreForBotsOrViewers(event, cfg)
	rawText, rawEmotes := formatEventLogRawTextAndEmotes(event)
	consumedByBot := false
	if s.botEngine != nil {
		evCopy := *event
		evCopy.IsBotSignal = ignoredOrBot
		consumedByBot = s.botEngine.OnEvent(&evCopy)
	}
	if s.sbServer != nil && s.sbServer.IsActive() {
		evCopy := *event
		evCopy.IsBotSignal = ignoredOrBot
		s.sbServer.BroadcastChatEvent(&evCopy)
	}
	if s.pluginMgr != nil {
		evCopy := *event
		evCopy.IsBotSignal = ignoredOrBot
		s.pluginMgr.DispatchStreamEventWithState(&evCopy, s.EffectiveStreamSessionID(), s.IsStreamLive())
	}
	if event.Kind == chat.EventKindLike {
		likeEnabled := false
		if pCfg, ok := cfg.Platforms[event.Platform]; ok && pCfg.Notifications != nil {
			if notif, hasNotif := pCfg.Notifications[string(chat.EventKindLike)]; hasNotif && notif.Enabled {
				likeEnabled = true
			}
		}
		if s.tiktokLikes != nil && strings.EqualFold(event.Platform, "tiktok") {
			emitFeed := !ignoredOrBot && !likeEnabled && cfg.WebSocket.ChatOverlayShowTikTokLikesFeed
			s.tiktokLikes.RecordLike(event, emitFeed)
		}
		if !likeEnabled {
			return nil
		}
	}
	if consumedByBot {
		log.Printf("[Session] Event consumed by bot command or trigger: user=%q text=%q", event.UserName, event.Text)
		s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedBotCommand, "Handled and consumed by bot command or trigger"))
		return nil
	}

	log.Printf("[Session] DispatchEvent: user=%q platform=%s channel=%q kind=%s text=%q roles=%v", event.UserName, event.Platform, event.Channel, event.Kind, event.Text, event.Roles)

	// 1. Bot Matcher (known bots, platform bot signals, secondary bot account, viewer blocklist/allowlist)
	if ignoredOrBot {
		log.Printf("[Session] Event dropped by bot matcher: user=%q", event.UserName)
		s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedBot, "Ignored by bot matcher or viewer blocklist"))
		return nil
	}

	// 1b. Broadcaster / Streamer Self-Chat Filter (TTS only; commands/plugins still run above)
	if bots.ShouldIgnoreBroadcaster(event, cfg) {
		log.Printf("[Session] Broadcaster self-chat dropped for TTS: user=%q", event.UserName)
		s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedBot, "Ignored broadcaster self-chat"))
		return nil
	}

	// 2. Platform Notifications & Read Rules (PRD D18)
	if pCfg, ok := cfg.Platforms[event.Platform]; ok {
		if event.Kind != chat.EventKindMessage && pCfg.Notifications != nil {
			if notif, hasNotif := pCfg.Notifications[string(event.Kind)]; hasNotif {
				if !notif.Enabled {
					log.Printf("[Session] Notification event dropped (disabled): kind=%s user=%q", event.Kind, event.UserName)
					s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedDisabled, fmt.Sprintf("Notification kind %q disabled", event.Kind)))
					return nil
				}
				if event.Kind == chat.EventKindRedemption {
					if targetReward := strings.TrimSpace(pCfg.CustomRewardID); targetReward != "" {
						if !strings.EqualFold(strings.TrimSpace(event.RewardID), targetReward) &&
							!strings.EqualFold(strings.TrimSpace(event.RewardTitle), targetReward) {
							log.Printf("[Session] Redemption filtered by CustomRewardID (%q != %q / %q): user=%q", targetReward, event.RewardID, event.RewardTitle, event.UserName)
							s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedDisabled, fmt.Sprintf("Reward %q does not match designated reward filter %q", event.RewardTitle, targetReward)))
							return nil
						}
					}
				}
				if notif.Threshold > 0 {
					val := event.Amount
					if event.Kind == chat.EventKindRaid || event.Kind == chat.EventKindOutgoingRaid || event.Kind == chat.EventKindGiftSub || event.Kind == chat.EventKindWatchStreak || (event.Kind == chat.EventKindGift && val == 0) || (event.Kind == chat.EventKindBitsBadgeTier && val == 0) {
						val = float64(event.Count)
					}
					if val < notif.Threshold {
						log.Printf("[Session] Notification event below threshold (%.2f < %.2f): kind=%s user=%q", val, notif.Threshold, event.Kind, event.UserName)
						s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedThreshold, fmt.Sprintf("Below threshold (%.2f < %.2f)", val, notif.Threshold)))
						return nil
					}
				}
				if notif.Voice != "" && event.VoiceOverride == "" {
					event.VoiceOverride = notif.Voice
				}
			}
		}

		if event.Kind == chat.EventKindMessage {
			shouldSpeak, strippedText := chat.EvaluateReadRules(event, pCfg.ReadRules)
			if !shouldSpeak {
				log.Printf("[Session] Event dropped by ReadRules: user=%q roles=%v rules=%+v", event.UserName, event.Roles, pCfg.ReadRules)
				s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedReadRules, "Rejected by platform read rules"))
				return nil
			}
			if strippedText != "" {
				event.Text = strippedText
			}
		}
	}

	// 2b. @Mention & Reply Filtering (Global Chat Rules + Platform Overrides)
	if event.Kind == chat.EventKindMessage {
		mentionMode, allowBroadcaster, playAlertOnIgnored := cfg.EffectiveMentionRules(event.Platform)
		broadcaster := event.Channel
		if broadcaster == "" {
			if pCfg, ok := cfg.Platforms[event.Platform]; ok {
				broadcaster = pCfg.AccountName
			}
		}
		if broadcaster == "" && strings.EqualFold(event.Platform, "twitch") && s.twitchOAuth != nil {
			_, login, _ := s.twitchOAuth.StoredUser()
			broadcaster = login
		}
		if chat.ShouldIgnoreMentionOrReply(event, mentionMode, allowBroadcaster, broadcaster) {
			log.Printf("[Session] Event dropped by @mention/reply filter: user=%q mode=%s isReply=%v replyTo=%q mentions=%v", event.UserName, mentionMode, event.IsReply, event.ReplyToUser, event.Mentions)
			s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedReadRules, "Ignored @mention or reply"))
			if playAlertOnIgnored {
				_ = s.PlayCooldownAlertSound()
			}
			return nil
		}
	}

	// 2c. Automatic Foreign Chat Detection & Translation (Issue #119)
	if cfg.EffectiveTranslationEnabled(event.Platform) && strings.TrimSpace(event.Text) != "" {
		tr := s.Translator()
		if tr != nil {
			shouldTrans, detectedLang, probeText := translate.ShouldTranslateWithOptions(
				event.Text,
				event.EmoteSpans,
				translate.DetectOptions{
					TargetLang:    cfg.Translation.TargetLang,
					MinConfidence: cfg.Translation.MinConfidence,
					IgnorePhrases: cfg.Translation.IgnorePhrases,
				},
			)
			if shouldTrans {
				chain := s.buildTranslationChain(cfg)
				chatTimeout := translate.DefaultTimeout
				for _, opt := range chain {
					switch config.NormalizeTranslationProvider(opt.Provider) {
					case config.TranslationProviderRemote, config.TranslationProviderOllama, config.TranslationProviderLibreTranslate:
						chatTimeout = 15 * time.Second
					}
					if chatTimeout > translate.DefaultTimeout {
						break
					}
				}
				tCtx, tCancel := context.WithTimeout(context.Background(), chatTimeout)
				res, tErr := tr.TranslateChain(tCtx, probeText, cfg.Translation.TargetLang, detectedLang, cfg.Translation.RoutingMode, chain)
				tCancel()
				if tErr != nil {
					log.Printf("[Session] Translation failed (falling back to original): user=%q lang=%s err=%v", event.UserName, detectedLang, tErr)
				} else if translated := strings.TrimSpace(res.TranslatedText); translated != "" && !strings.EqualFold(translated, strings.TrimSpace(probeText)) {
					srcLang := res.SourceLang
					if srcLang == "" || srcLang == "auto" {
						srcLang = detectedLang
					}
					event.SourceLang = srcLang
					event.Text = translated
					event.EmoteSpans = nil
					transLogText, _ := formatEventLogRawTextAndEmotes(event)
					event.TranslatedText = transLogText
					log.Printf("[Session] Translated chat message via %s (%s -> %s): %q -> %q", res.Provider, srcLang, cfg.Translation.TargetLang, rawText, event.TranslatedText)
				}
			}
		}
	}

	// 3. Text & Emote Sanitizer on raw message text
	// Emote offsets are relative to event.Text before chatter name prefixing.
	_, speakEmotes, deduplicateEmotes, maxDuplicateWords, _, _, _ := cfg.EffectiveChatRules(event.Platform)
	stripZalgo, stripASCIIArt, copypastaWindowSec := cfg.EffectiveAntiSpamRules(event.Platform)
	blockedWords := chat.EffectiveBlockedWords(cfg.Safety.BlockDefaultBadWords, cfg.Safety.BlockedWords)
	if event.Text != "" {
		spansForSanitize := event.EmoteSpans
		if event.Kind == chat.EventKindGift && (strings.EqualFold(strings.TrimSpace(event.Text), strings.TrimSpace(event.ItemName)) || strings.EqualFold(strings.TrimSpace(event.Text), strings.TrimSpace(event.RewardTitle))) {
			// Gift icon EmoteSpans are for inline visual rendering in logs; never strip the gift name when SpeakEmotes is false.
			spansForSanitize = nil
		}
		event.Text = s.sanitizer.SanitizeWithOptions(event.Text, chat.SanitizeOptions{
			EmoteSpans:        spansForSanitize,
			SpeakEmotes:       speakEmotes,
			DeduplicateEmotes: deduplicateEmotes,
			MaxDuplicateWords: maxDuplicateWords,
			BlockedWords:      blockedWords,
			StripZalgo:        stripZalgo,
			StripASCIIArt:     stripASCIIArt,
		})
		event.EmoteSpans = nil // already applied to event.Text
		if event.Text == "" && event.Kind == chat.EventKindMessage {
			log.Printf("[Session] Chat message sanitized to empty text: user=%q", event.UserName)
			s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Sanitized to empty text (emotes or blocked words)"))
			return nil
		}
		if event.Kind == chat.EventKindMessage && !event.IsPaidOrEvent() && copypastaWindowSec > 0 && s.copypasta != nil {
			if s.copypasta.IsDuplicate(event.Platform, event.Text, time.Duration(copypastaWindowSec)*time.Second, event.Timestamp) {
				log.Printf("[Session] Duplicate copypasta suppressed: user=%q text=%q", event.UserName, event.Text)
				s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Duplicate copypasta suppressed"))
				return nil
			}
		}
	}

	// 4. Resolve Voice, Speed, and Template (defer speaker continuation state commit until enqueued)
	resolved := s.router.ResolveWithOptions(event, cfg, false)
	if resolved.Text == "" {
		log.Printf("[Session] Event resolved to empty text: user=%q", event.UserName)
		s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Resolved template text is empty"))
		return nil
	}

	// 5. Final sanitation pass on formatted text (length clamping, blocked words in templates/names)
	sanitizedText := s.sanitizer.SanitizeWithOptions(resolved.Text, chat.SanitizeOptions{
		SpeakEmotes:       true,
		DeduplicateEmotes: false,
		MaxDuplicateWords: 0,
		BlockedWords:      blockedWords,
	})
	if sanitizedText == "" {
		log.Printf("[Session] Event sanitized to empty text: user=%q original=%q", event.UserName, resolved.Text)
		s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Formatted speech text sanitized to empty"))
		return nil
	}

	// 5b. Synchronous BeforeTTS plugin middleware (<= 500ms bounded budget)
	if s.pluginMgr != nil {
		consume, finalText, finalVoice, finalSpeed := s.pluginMgr.InvokeBeforeTTS(
			context.Background(),
			event,
			sanitizedText,
			resolved.VoiceID,
			resolved.Speed,
			s.EffectiveStreamSessionID(),
			s.IsStreamLive(),
		)
		if consume {
			log.Printf("[Session] Event consumed by BeforeTTS middleware: user=%q", event.UserName)
			s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, finalText, finalVoice, finalSpeed, false, eventlog.OutcomeDroppedBotCommand, "Consumed by BeforeTTS plugin middleware"))
			return nil
		}
		sanitizedText = finalText
		resolved.VoiceID = finalVoice
		resolved.Speed = finalSpeed
	}

	// 6. Check if TTS is disabled or paused by TTS Output Mode / Auto-AFK
	if !cfg.TTS.Enabled {
		log.Printf("[Session] Event passed filters but TTS is disabled: user=%q", event.UserName)
		s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, sanitizedText, resolved.VoiceID, resolved.Speed, true, eventlog.OutcomeTTSDisabled, "TTS disabled in settings"))

		s.mu.RLock()
		onDispatched := s.onEventDispatched
		s.mu.RUnlock()
		if onDispatched != nil {
			evCopy := *event
			if rawText != "" {
				evCopy.Text = rawText
			}
			evCopy.EmoteSpans = rawEmotes
			go onDispatched(&evCopy, resolved.VoiceID)
		}
		return nil
	}

	s.EvaluateIdleState()
	if !s.IsTTSSpeakingActive() {
		mode := config.NormalizeTTSOutputMode(cfg.TTS.OutputMode)
		reason := "TTS output mode set to Always Off"
		if mode == config.TTSModeAutoIdle {
			reason = "TTS paused while user is active at computer (Auto-AFK mode)"
		}
		log.Printf("[Session] Event passed filters but TTS output is inactive (%s): user=%q", mode, event.UserName)
		s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, sanitizedText, resolved.VoiceID, resolved.Speed, true, eventlog.OutcomeTTSDisabled, reason))
		_ = s.PlayAlertSound(false)

		s.mu.RLock()
		onDispatched := s.onEventDispatched
		s.mu.RUnlock()
		if onDispatched != nil {
			evCopy := *event
			if rawText != "" {
				evCopy.Text = rawText
			}
			evCopy.EmoteSpans = rawEmotes
			go onDispatched(&evCopy, resolved.VoiceID)
		}
		return nil
	}

	// 7. Priority tier assignment
	priority := 1
	if event.IsPaidOrEvent() {
		priority = 0
	}

	// 8. Record initial PassedFilters=true / Queued log entry before enqueueing so fast queue callbacks find the row
	s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, sanitizedText, resolved.VoiceID, resolved.Speed, true, eventlog.OutcomeQueued, ""))

	// 9. Enqueue for speech synthesis
	item := &queue.Item{
		ID:       event.ID,
		Event:    event,
		Text:     sanitizedText,
		VoiceID:  resolved.VoiceID,
		Speed:    resolved.Speed,
		Priority: priority,
	}

	log.Printf("[Session] Enqueued speech item: %q (voice=%s, speed=%.2f, priority=%d)", sanitizedText, item.VoiceID, item.Speed, priority)
	if err := s.queue.Enqueue(item); err != nil {
		return err
	}
	if !s.IsPanicked() && s.router != nil {
		s.router.RecordSpoken(event, cfg)
		s.router.RecordChatterVoice(event, resolved.VoiceID)
	}

	s.mu.RLock()
	onDispatched := s.onEventDispatched
	s.mu.RUnlock()
	if onDispatched != nil {
		evCopy := *event
		if rawText != "" {
			evCopy.Text = rawText
		}
		evCopy.EmoteSpans = rawEmotes
		go onDispatched(&evCopy, resolved.VoiceID)
	}

	return nil
}

// DispatchModeration processes Twitch, YouTube, or Kick moderation sync events (D29).
func (s *Session) DispatchModeration(modEvent *chat.ModerationEvent) {
	if modEvent == nil || s.queue == nil {
		return
	}
	if s.sbServer != nil && s.sbServer.IsActive() {
		modCopy := *modEvent
		s.sbServer.BroadcastModerationEvent(&modCopy)
	}
	if s.pluginMgr != nil {
		modCopy := *modEvent
		s.pluginMgr.DispatchModerationEvent(&modCopy)
	}

	cfg := s.Config()
	ch := modEvent.Channel
	if ch == "" {
		if pCfg, ok := cfg.Platforms[modEvent.Platform]; ok && pCfg.AccountName != "" {
			ch = pCfg.AccountName
		}
	}
	ts := modEvent.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	detail := string(modEvent.Action)
	if modEvent.TargetMessageID != "" {
		detail += " (msg=" + modEvent.TargetMessageID + ")"
	}
	if modEvent.TargetUserID != "" {
		detail += " (user=" + modEvent.TargetUserID + ")"
	}

	s.recordEventLog(&eventlog.Entry{
		ID:            fmt.Sprintf("mod-%d-%d", ts.UTC().UnixNano(), s.eventSeq.Add(1)),
		CreatedAt:     ts,
		UpdatedAt:     ts,
		Platform:      modEvent.Platform,
		Channel:       ch,
		Kind:          "moderation",
		IsPaidOrEvent: false,
		UserID:        modEvent.TargetUserID,
		UserName:      modEvent.TargetUserID,
		DisplayName:   modEvent.TargetUserID,
		RawText:       fmt.Sprintf("Moderation action: %s", modEvent.Action),
		PassedFilters: false,
		Spoken:        false,
		Outcome:       eventlog.OutcomeModerationEvent,
		OutcomeDetail: detail,
	})

	if s.router != nil {
		s.router.ResetSpeaker()
	}

	switch modEvent.Action {
	case chat.ModActionDeleteMessage:
		s.queue.CancelMessage(modEvent.TargetMessageID)
	case chat.ModActionBanUser:
		s.queue.CancelUser(modEvent.Platform, modEvent.TargetUserID)
	case chat.ModActionClearChat:
		s.queue.CancelAllForPlatform(modEvent.Platform)
	}
}

// PlaySoundFile decodes and plays an audio file (.wav or .mp3) through the active Session audio player.
func (s *Session) PlaySoundFile(path string) error {
	_, err := s.PlaySoundFileWithOptions(context.Background(), path, 1.0, false)
	return err
}

// PlaySoundFileWithOptions decodes and plays a .wav or .mp3 file with gain scaling and optional blocking until completion.
func (s *Session) PlaySoundFileWithOptions(ctx context.Context, path string, volume float32, finishBeforeContinuing bool) (float64, error) {
	return s.PlaySoundWithOptions(ctx, "", "", path, volume, finishBeforeContinuing)
}

// ConnectedOutboundChatPlatforms returns currently connected outbound chat platform IDs in canonical order.
func (s *Session) ConnectedOutboundChatPlatforms() []string {
	s.mu.RLock()
	tw := s.twitchConnector
	yt := s.youtubeConnector
	kk := s.kickConnector
	s.mu.RUnlock()

	var out []string
	if tw != nil && (tw.Status() == twitch.StatusConnected || tw.Status() == twitch.StatusWaitingForStream) {
		out = append(out, "twitch")
	}
	if yt != nil && yt.Status() == youtube.StatusConnected {
		out = append(out, "youtube")
	}
	if kk != nil && (kk.Status() == kick.StatusConnected || kk.Status() == kick.StatusWaitingForStream) {
		out = append(out, "kick")
	}
	if s.isTikTokOutboundChatReady() {
		out = append(out, "tiktok")
	}
	return out
}

// SendPlatformChat dispatches an outbound chat message, reply, or announcement to the specified platform connector.
func (s *Session) SendPlatformChat(ctx context.Context, platform, _ string, text, replyToMsgID string, asAnnouncement bool, sendAs string) error {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		if s.twitchConnector == nil {
			return errors.New("twitch connector unavailable")
		}
		if asAnnouncement {
			return s.twitchConnector.SendAnnouncementAs(ctx, text, "", sendAs)
		}
		return s.twitchConnector.SendChatMessageAs(ctx, text, replyToMsgID, sendAs)
	case "youtube":
		if s.youtubeConnector == nil {
			return errors.New("youtube connector unavailable")
		}
		return s.youtubeConnector.SendChatMessage(ctx, text)
	case "kick":
		if s.kickConnector == nil {
			return errors.New("kick connector unavailable")
		}
		return s.kickConnector.SendChatMessage(ctx, text, replyToMsgID)
	case "tiktok":
		if s.tiktokConnector == nil {
			return errors.New("tiktok connector unavailable")
		}
		return s.tiktokConnector.SendChatMessage(ctx, text)
	default:
		return fmt.Errorf("unsupported outbound chat platform %q", platform)
	}
}

// ListExternalActions implements ws.ActionProvider, enumerating enabled/configured Bot Actions and loaded Plugin Actions.
func (s *Session) ListExternalActions() ws.ExternalActionCatalog {
	s.mu.RLock()
	var botActions []ws.ExternalBotAction
	if s.cfg != nil && len(s.cfg.Bot.Actions) > 0 {
		botActions = make([]ws.ExternalBotAction, 0, len(s.cfg.Bot.Actions))
		for _, a := range s.cfg.Bot.Actions {
			defVis := bot.DefaultBotActionVisual(a)
			botActions = append(botActions, ws.ExternalBotAction{
				ID:           a.ID,
				Name:         a.Name,
				Enabled:      a.Enabled,
				QueueID:      a.QueueID,
				DefaultTitle: defVis.Title,
				DefaultColor: defVis.Color,
				DefaultImage: defVis.Image,
				HideTitle:    true,
			})
		}
	} else {
		botActions = make([]ws.ExternalBotAction, 0)
	}
	botEng := s.botEngine
	plugMgr := s.pluginMgr
	s.mu.RUnlock()

	cat := ws.ExternalActionCatalog{
		BotActions:    botActions,
		PluginActions: make([]ws.ExternalPluginAction, 0),
	}
	if botEng != nil {
		for i := range cat.BotActions {
			if live, ok := botEng.ActionVisual(cat.BotActions[i].ID); ok {
				cat.BotActions[i].Visual = &ws.ExternalActionVisual{
					Title:           live.Title,
					Subtitle:        live.Subtitle,
					Color:           live.Color,
					BackgroundColor: live.BackgroundColor,
					Image:           live.Image,
					State:           live.State,
					HasProgress:     live.HasProgress,
					ProgressPercent: live.ProgressPercent,
					FeedbackValue:   live.FeedbackValue,
				}
			}
		}
	}
	if plugMgr != nil {
		for _, p := range plugMgr.Plugins() {
			if p.State != pluginhost.StatusRunning {
				continue
			}
			for _, ad := range p.Actions {
				if ad == nil {
					continue
				}
				ext := ws.ExternalPluginAction{
					PluginUUID:     p.UUID,
					PluginName:     p.Name,
					ActionID:       ad.GetId(),
					ActionName:     ad.GetName(),
					Description:    ad.GetDescription(),
					Controllers:    slices.Clone(ad.GetControllers()),
					DefaultTitle:   ad.GetDefaultTitle(),
					DefaultColor:   ad.GetDefaultColor(),
					DefaultImage:   ad.GetDefaultImage(),
					HideTitle:      ad.GetHideTitle(),
					SettingsSchema: convertPluginParamsSchema(ad.GetParamsSchema()),
				}
				if av := p.ActionVisuals[ad.GetId()]; av != nil {
					ext.Visual = &ws.ExternalActionVisual{
						Title:           av.GetTitle(),
						Subtitle:        av.GetSubtitle(),
						Color:           av.GetColor(),
						BackgroundColor: av.GetBackgroundColor(),
						Image:           av.GetImageDataUri(),
						State:           int(av.GetState()),
						HasProgress:     av.GetHasProgress(),
						ProgressPercent: int(av.GetProgressPercent()),
						FeedbackValue:   av.GetFeedbackValue(),
					}
				}
				cat.PluginActions = append(cat.PluginActions, ext)
			}
		}
	}
	return cat
}

func convertPluginParamsSchema(fields []*pluginv1.SettingField) []ws.ExternalActionSettingField {
	if len(fields) == 0 {
		return nil
	}
	out := make([]ws.ExternalActionSettingField, 0, len(fields))
	for _, sf := range fields {
		if sf == nil || strings.TrimSpace(sf.GetKey()) == "" {
			continue
		}
		var fieldType string
		switch sf.GetType() {
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT:
			fieldType = "select"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER:
			fieldType = "number"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL:
			fieldType = "bool"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_MULTILINE:
			fieldType = "multiline"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_COLOR:
			fieldType = "color"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_FILE:
			fieldType = "file"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_PASSWORD:
			fieldType = "password"
		case pluginv1.SettingFieldType_SETTING_FIELD_TYPE_INFO,
			pluginv1.SettingFieldType_SETTING_FIELD_TYPE_LINK,
			pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BUTTON:
			continue
		default:
			fieldType = "text"
		}
		var defVal any
		if dv := sf.GetDefaultValue(); dv != nil {
			switch k := dv.Kind.(type) {
			case *pluginv1.SettingValue_StringVal:
				defVal = k.StringVal
			case *pluginv1.SettingValue_NumberVal:
				defVal = k.NumberVal
			case *pluginv1.SettingValue_BoolVal:
				defVal = k.BoolVal
			}
		}
		var opts []ws.ExternalActionSettingOption
		if rawOpts := sf.GetOptions(); len(rawOpts) > 0 {
			opts = make([]ws.ExternalActionSettingOption, 0, len(rawOpts))
			for _, o := range rawOpts {
				if o == nil {
					continue
				}
				opts = append(opts, ws.ExternalActionSettingOption{
					Label: o.GetLabel(),
					Value: o.GetValue(),
				})
			}
		}
		out = append(out, ws.ExternalActionSettingField{
			Key:            sf.GetKey(),
			Label:          sf.GetLabel(),
			Type:           fieldType,
			Section:        sf.GetSection(),
			Default:        defVal,
			Placeholder:    sf.GetPlaceholder(),
			Help:           sf.GetHelp(),
			Options:        opts,
			FileExtensions: slices.Clone(sf.GetFileExtensions()),
			Required:       sf.GetRequired(),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RunExternalBotAction implements ws.ActionProvider, dispatching a configured Bot Automation action.
func (s *Session) RunExternalBotAction(actionIDOrName string, args map[string]string, runImmediately bool) error {
	if s.botEngine == nil {
		return errors.New("bot engine unavailable")
	}
	return s.botEngine.RunActionAsync(actionIDOrName, args, runImmediately)
}

// RunExternalPluginAction implements ws.ActionProvider, invoking an exported plugin action by UUID and action ID.
func (s *Session) RunExternalPluginAction(ctx context.Context, pluginUUID, actionID string, args map[string]string) error {
	if s.pluginMgr == nil {
		return errors.New("plugin manager unavailable")
	}
	var pbArgs *pluginv1.ActionArgs
	if len(args) > 0 {
		m := make(map[string]*pluginv1.ActionValue, len(args))
		for k, v := range args {
			m[k] = &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_StringVal{StringVal: v}}
		}
		pbArgs = &pluginv1.ActionArgs{Args: m}
	}
	_, _, err := s.pluginMgr.RunPluginAction(ctx, pluginUUID, actionID, pbArgs)
	return err
}

// ModeratePlatformUser executes an outbound moderation action (delete, timeout, ban, unban) on the target platform.
func (s *Session) ModeratePlatformUser(ctx context.Context, platform, action, userID, userName, messageID string, durationSec int, reason string) error {
	act := strings.ToLower(strings.TrimSpace(action))
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		if s.twitchConnector == nil {
			return errors.New("twitch connector unavailable")
		}
		switch act {
		case "delete", "delete_message":
			return s.twitchConnector.DeleteChatMessage(ctx, messageID)
		case "timeout":
			if durationSec <= 0 {
				durationSec = 600
			}
			return s.twitchConnector.BanOrTimeoutUser(ctx, userID, userName, durationSec, reason)
		case "ban":
			return s.twitchConnector.BanOrTimeoutUser(ctx, userID, userName, 0, reason)
		case "unban", "untimeout":
			return s.twitchConnector.UnbanUser(ctx, userID, userName)
		default:
			return fmt.Errorf("unsupported twitch moderation action %q", action)
		}
	case "youtube":
		if s.youtubeConnector == nil {
			return errors.New("youtube connector unavailable")
		}
		switch act {
		case "delete", "delete_message":
			return s.youtubeConnector.DeleteChatMessage(ctx, messageID)
		case "timeout":
			if durationSec <= 0 {
				durationSec = 300
			}
			return s.youtubeConnector.BanOrTimeoutUser(ctx, userID, durationSec)
		case "ban":
			return s.youtubeConnector.BanOrTimeoutUser(ctx, userID, 0)
		default:
			return fmt.Errorf("unsupported youtube moderation action %q", action)
		}
	case "kick":
		if s.kickConnector == nil {
			return errors.New("kick connector unavailable")
		}
		targetID := strings.TrimSpace(userID)
		if targetID == "" && strings.TrimSpace(userName) != "" && (act == "timeout" || act == "ban" || act == "unban" || act == "untimeout") {
			if chInfo, exists, lErr := s.kickConnector.LookupChannel(ctx, userName); lErr == nil && exists && chInfo.BroadcasterUserID > 0 {
				targetID = strconv.FormatInt(chInfo.BroadcasterUserID, 10)
			}
		}
		switch act {
		case "delete", "delete_message":
			return s.kickConnector.DeleteChatMessage(ctx, messageID)
		case "timeout":
			if durationSec <= 0 {
				durationSec = 600
			}
			return s.kickConnector.BanOrTimeoutUser(ctx, targetID, durationSec, reason)
		case "ban":
			return s.kickConnector.BanOrTimeoutUser(ctx, targetID, 0, reason)
		case "unban", "untimeout":
			return s.kickConnector.UnbanUser(ctx, targetID)
		default:
			return fmt.Errorf("unsupported kick moderation action %q", action)
		}
	default:
		return fmt.Errorf("unsupported moderation platform %q", platform)
	}
}

// UpdatePlatformRedemptionStatus fulfills or cancels a Channel Points redemption on the target platform.
func (s *Session) UpdatePlatformRedemptionStatus(ctx context.Context, platform, rewardID, redemptionID, status string) error {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "twitch"
	}
	switch plat {
	case "twitch":
		if s.twitchConnector == nil {
			return errors.New("twitch connector unavailable")
		}
		return s.twitchConnector.UpdateRedemptionStatus(ctx, rewardID, redemptionID, status)
	default:
		return fmt.Errorf("redemption status update is not supported on platform %q", platform)
	}
}

// PlatformPermissionNotice describes a connected platform account whose stored OAuth token lacks newly added Bot Action scopes.
type PlatformPermissionNotice struct {
	Platform      string
	DisplayName   string
	MissingScopes []string
	Summary       string
}

// MissingPlatformActionScopes returns any missing OAuth scopes on a connected broadcaster account for the specified platform action.
func (s *Session) MissingPlatformActionScopes(platform, operation string) []string {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "twitch"
	}
	switch plat {
	case "twitch":
		if s.twitchOAuth == nil || !s.twitchOAuth.HasToken() {
			return nil
		}
		return s.twitchOAuth.MissingScopes(twitch.RequiredScopesForAction(operation))
	case "kick":
		if s.kickOAuth == nil || !s.kickOAuth.HasToken() {
			return nil
		}
		return s.kickOAuth.MissingScopes(kick.RequiredScopesForAction(operation))
	default:
		return nil
	}
}

// PendingPlatformPermissionUpdates returns connected platform accounts that are missing newly required Bot Action scopes.
func (s *Session) PendingPlatformPermissionUpdates() []PlatformPermissionNotice {
	var out []PlatformPermissionNotice
	if s.twitchOAuth != nil && s.twitchOAuth.HasToken() {
		if missing := s.twitchOAuth.MissingScopes(twitch.BotWriteTwitchScopes); len(missing) > 0 {
			out = append(out, PlatformPermissionNotice{
				Platform:      "twitch",
				DisplayName:   "Twitch",
				MissingScopes: missing,
				Summary:       "New Twitch bot permissions available (Chat Modes, Shield Mode, Commercials, Raids, Announcements, Rewards).",
			})
		}
	}
	if s.twitchBotOAuth != nil && s.twitchBotOAuth.HasToken() {
		if missing := s.twitchBotOAuth.MissingScopes(twitch.BotAccountTwitchScopes); len(missing) > 0 {
			out = append(out, PlatformPermissionNotice{
				Platform:      "twitch",
				DisplayName:   "Twitch Bot",
				MissingScopes: missing,
				Summary:       "Secondary Twitch bot account is missing chat/moderation permissions (Chat Modes, Shield Mode, Clear Chat, Announcements, Shoutouts).",
			})
		}
	}
	if s.kickOAuth != nil && s.kickOAuth.HasToken() {
		if missing := s.kickOAuth.MissingScopes(kick.BotWriteKickScopes); len(missing) > 0 {
			out = append(out, PlatformPermissionNotice{
				Platform:      "kick",
				DisplayName:   "Kick",
				MissingScopes: missing,
				Summary:       "New Kick bot permissions available (Update Stream Title/Category, Toggle Channel Rewards, Run Ad Break).",
			})
		}
	}
	return out
}

// ExecutePlatformAction executes a validated platform-native bot sub-action across Twitch, YouTube, and Kick.
func (s *Session) ExecutePlatformAction(ctx context.Context, req bot.PlatformActionRequest) (bot.PlatformActionResult, error) {
	plat := strings.ToLower(strings.TrimSpace(req.Platform))
	if plat == "" {
		plat = "twitch"
	}
	op := strings.ToLower(strings.TrimSpace(req.Operation))

	if missing := s.MissingPlatformActionScopes(plat, op); len(missing) > 0 {
		disp := "Twitch"
		switch plat {
		case "kick":
			disp = "Kick"
		case "youtube":
			disp = "YouTube"
		}
		return bot.PlatformActionResult{}, fmt.Errorf(
			"missing %s OAuth permission (%s) — reconnect in Settings → Platforms → %s",
			disp, strings.Join(missing, ", "), disp,
		)
	}

	switch plat {
	case "twitch":
		return s.executeTwitchPlatformAction(ctx, op, req)
	case "youtube":
		return s.executeYouTubePlatformAction(ctx, op, req)
	case "kick":
		return s.executeKickPlatformAction(ctx, op, req)
	default:
		return bot.PlatformActionResult{}, fmt.Errorf("platform actions are not supported on %q", plat)
	}
}

func (s *Session) executeTwitchPlatformAction(ctx context.Context, op string, req bot.PlatformActionRequest) (bot.PlatformActionResult, error) {
	if s.twitchConnector == nil {
		return bot.PlatformActionResult{}, errors.New("twitch connector unavailable")
	}

	switch op {
	case "lookup_user", "lookup_user_by_id":
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Target), "@"))
		var (
			info   twitch.UserInfo
			exists bool
			err    error
		)
		if op == "lookup_user_by_id" || strings.EqualFold(strings.TrimSpace(req.Mode), "by_id") {
			info, exists, err = s.twitchConnector.LookupUserByID(ctx, target)
		} else {
			info, exists, err = s.twitchConnector.LookupUser(ctx, target)
		}
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		res := bot.PlatformActionResult{
			ResolvedUser:    info.Login,
			ResolvedDisplay: info.DisplayName,
			ResolvedID:      info.ID,
			ProfileImageURL: info.ProfileImageURL,
			Description:     info.Description,
			BroadcasterType: info.BroadcasterType,
			CreatedAt:       info.CreatedAt,
			UserExists:      &exists,
		}
		if exists && info.ID != "" {
			if chInfo, found, chErr := s.twitchConnector.GetChannelInfo(ctx, info.ID, info.Login); chErr == nil && found {
				res.StreamTitle = chInfo.Title
				res.Category = chInfo.Category
				res.CategoryID = chInfo.CategoryID
				res.Tags = chInfo.Tags
			}
		}
		return res, nil

	case "broadcaster_info":
		info, err := s.twitchConnector.GetBroadcasterInfo(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{
			ResolvedUser:    info.Login,
			ResolvedDisplay: info.DisplayName,
			ResolvedID:      info.ID,
			StreamTitle:     info.Title,
			Category:        info.Game,
		}, nil

	case "follow_age":
		info, err := s.twitchConnector.GetFollowAge(ctx, req.Target)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		following := info.Following
		return bot.PlatformActionResult{
			ResolvedUser:    info.UserLogin,
			ResolvedDisplay: info.UserName,
			ResolvedID:      info.UserID,
			IsFollowing:     &following,
			FollowedAt:      info.FollowedAt,
		}, nil

	case "shoutout":
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Target), "@"))
		if target == "" {
			return bot.PlatformActionResult{}, errors.New("shoutout target username or id is required")
		}
		targetID, targetLogin := "", target
		if strings.EqualFold(strings.TrimSpace(req.Mode), "by_id") {
			targetID, targetLogin = target, ""
		}
		resolvedUser, resolvedID, err := s.twitchConnector.SendShoutoutAs(ctx, targetID, targetLogin, req.SendAs)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{
			ResolvedUser: resolvedUser,
			ResolvedID:   resolvedID,
		}, nil

	case "announcement":
		msg := strings.TrimSpace(req.Text)
		if msg == "" {
			return bot.PlatformActionResult{}, errors.New("announcement message text is required")
		}
		if err := s.twitchConnector.SendAnnouncementAs(ctx, msg, req.Color, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "toggle_reward":
		rewardKey := strings.TrimSpace(req.RewardID)
		if rewardKey == "" {
			rewardKey = strings.TrimSpace(req.Target)
		}
		resolvedTitle, err := s.twitchConnector.UpdateCustomRewardState(ctx, rewardKey, req.Mode)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ResolvedTitle: resolvedTitle}, nil

	case "clear_chat":
		if err := s.twitchConnector.ClearChatAs(ctx, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "chat_mode":
		if err := s.twitchConnector.UpdateChatSettingsAs(ctx, req.Mode, req.Duration, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "shield_mode":
		active := !strings.EqualFold(strings.TrimSpace(req.Mode), "off")
		if err := s.twitchConnector.SetShieldModeAs(ctx, active, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "commercial":
		if err := s.twitchConnector.StartCommercial(ctx, req.Duration); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "raid":
		if strings.EqualFold(strings.TrimSpace(req.Mode), "cancel") {
			if err := s.twitchConnector.CancelRaid(ctx); err != nil {
				return bot.PlatformActionResult{}, err
			}
			return bot.PlatformActionResult{}, nil
		}
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Target), "@"))
		targetID, targetLogin := "", target
		if strings.EqualFold(strings.TrimSpace(req.Mode), "by_id") {
			targetID, targetLogin = target, ""
		}
		resolvedUser, resolvedID, err := s.twitchConnector.StartRaid(ctx, targetID, targetLogin)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{
			ResolvedUser: resolvedUser,
			ResolvedID:   resolvedID,
		}, nil

	case "create_clip":
		clipURL, err := s.twitchConnector.CreateClip(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ClipURL: clipURL}, nil

	case "stream_marker":
		desc := strings.TrimSpace(req.Text)
		if utf8.RuneCountInString(desc) > 140 {
			return bot.PlatformActionResult{}, fmt.Errorf("twitch stream marker description exceeds 140 characters (%d)", utf8.RuneCountInString(desc))
		}
		if err := s.twitchConnector.CreateStreamMarker(ctx, desc); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "update_channel_info":
		title := strings.TrimSpace(req.Text)
		catInput := strings.TrimSpace(req.Category)
		var tags []string
		for _, t := range req.Tags {
			if clean := strings.TrimSpace(t); clean != "" {
				tags = append(tags, clean)
			}
		}
		if title == "" && catInput == "" && len(tags) == 0 {
			return bot.PlatformActionResult{}, errors.New("update channel info requires a title, category, or tag")
		}
		catID := ""
		if catInput != "" {
			if strings.EqualFold(strings.TrimSpace(req.Mode), "game_id") {
				catID = catInput
			} else {
				var err error
				catID, err = s.twitchConnector.ResolveGameID(ctx, catInput)
				if err != nil {
					return bot.PlatformActionResult{}, err
				}
			}
		}
		if err := s.twitchConnector.ModifyChannelInfo(ctx, title, catID, tags); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "create_poll":
		pollID, err := s.twitchConnector.CreatePoll(ctx, req.Text, req.Choices, req.Duration, req.Cost)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ResolvedID: pollID}, nil

	case "end_poll":
		pollID := strings.TrimSpace(req.ExtraID)
		if pollID == "" {
			pollID = strings.TrimSpace(req.Target)
		}
		if err := s.twitchConnector.EndPoll(ctx, pollID, req.Mode); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "create_prediction":
		predID, err := s.twitchConnector.CreatePrediction(ctx, req.Text, req.Choices, req.Duration)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ResolvedID: predID}, nil

	case "end_prediction":
		predID := strings.TrimSpace(req.ExtraID)
		if predID == "" {
			predID = strings.TrimSpace(req.Target)
		}
		if err := s.twitchConnector.EndPrediction(ctx, predID, req.Mode, req.Prompt); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "whisper":
		if err := s.twitchConnector.SendWhisperAs(ctx, "", req.Target, req.Text, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "warn_user":
		reason := strings.TrimSpace(req.Description)
		if reason == "" {
			reason = strings.TrimSpace(req.Text)
		}
		if err := s.twitchConnector.WarnUserAs(ctx, "", req.Target, reason, req.SendAs); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "add_moderator":
		if err := s.twitchConnector.AddModerator(ctx, "", req.Target); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "remove_moderator":
		if err := s.twitchConnector.RemoveModerator(ctx, "", req.Target); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "add_vip":
		if err := s.twitchConnector.AddVIP(ctx, "", req.Target); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "remove_vip":
		if err := s.twitchConnector.RemoveVIP(ctx, "", req.Target); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "list_vips":
		vips, err := s.twitchConnector.ListVIPs(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		raw, err := json.Marshal(vips)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "get_clips":
		clipOpts := twitch.ClipQueryOptions{
			StartedAt: strings.TrimSpace(req.Description),
			EndedAt:   strings.TrimSpace(req.Color),
			First:     req.Cost,
		}
		if clipOpts.First <= 0 {
			clipOpts.First = req.Duration
		}
		switch strings.ToLower(strings.TrimSpace(req.Mode)) {
		case "game":
			gID := strings.TrimSpace(req.ExtraID)
			if gID == "" {
				gID = strings.TrimSpace(req.Target)
			}
			clipOpts.GameID = gID
		case "user":
			clipOpts.BroadcasterLogin = strings.TrimSpace(req.Target)
		case "user_id":
			clipOpts.BroadcasterID = strings.TrimSpace(req.Target)
		}
		switch strings.ToLower(strings.TrimSpace(req.ExtraID)) {
		case "featured_true":
			v := true
			clipOpts.IsFeatured = &v
		case "featured_false":
			v := false
			clipOpts.IsFeatured = &v
		}
		clips, err := s.twitchConnector.GetClips(ctx, clipOpts)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		raw, err := json.Marshal(clips)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "update_reward":
		rewardKey := strings.TrimSpace(req.RewardID)
		if rewardKey == "" {
			rewardKey = strings.TrimSpace(req.Target)
		}
		valInt := req.Cost
		if valInt == 0 {
			valInt = req.Duration
		}
		promptVal := req.Prompt
		if promptVal == "" {
			promptVal = req.Description
		}
		var upd twitch.CustomRewardUpdate
		switch strings.ToLower(strings.TrimSpace(req.Mode)) {
		case "title":
			t := req.Text
			upd.Title = &t
		case "prompt":
			p := promptVal
			upd.Prompt = &p
		case "color":
			clr := strings.TrimSpace(req.Color)
			upd.BackgroundColor = &clr
		case "cost":
			cVal := valInt
			upd.Cost = &cVal
			upd.CostAdditive = req.Additive
		case "cooldown":
			cdVal := valInt
			upd.GlobalCooldownSec = &cdVal
			upd.CooldownAdditive = req.Additive
		case "max_per_stream":
			mps := valInt
			upd.MaxPerStream = &mps
			upd.MaxPerStreamAdditive = req.Additive
		case "max_per_user_per_stream":
			mpups := valInt
			upd.MaxPerUserPerStream = &mpups
			upd.MaxPerUserAdditive = req.Additive
		default: // "all"
			if req.Text != "" {
				t := req.Text
				upd.Title = &t
			}
			if promptVal != "" {
				p := promptVal
				upd.Prompt = &p
			}
			if strings.TrimSpace(req.Color) != "" {
				clr := strings.TrimSpace(req.Color)
				upd.BackgroundColor = &clr
			}
			if valInt > 0 {
				cVal := valInt
				upd.Cost = &cVal
			}
		}
		if err := s.twitchConnector.UpdateCustomReward(ctx, rewardKey, upd); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "automod_resolve":
		msgID := strings.TrimSpace(req.Target)
		if msgID == "" {
			return bot.PlatformActionResult{}, errors.New("held message id is required")
		}
		action := strings.ToUpper(strings.TrimSpace(req.Mode))
		if action == "" {
			action = "ALLOW"
		}
		if err := s.twitchConnector.ResolveAutoModMessage(ctx, msgID, action); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "viewer_count":
		cnt, live, err := s.twitchConnector.GetStreamViewerCount(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{IntResult: cnt, BoolResult: &live}, nil

	case "follower_count":
		cnt, err := s.twitchConnector.GetFollowerCount(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{IntResult: cnt}, nil

	case "team_info":
		teams, err := s.twitchConnector.GetChannelTeams(ctx, req.Target)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		raw, err := json.Marshal(teams)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "random_users":
		chatters, err := s.twitchConnector.GetChatters(ctx, 100)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		want := max(1, req.Count)
		picked := make([]twitch.UserInfo, 0, min(want, len(chatters)))
		if len(chatters) > 0 {
			perm := rand.Perm(len(chatters))
			for i := range min(want, len(chatters)) {
				picked = append(picked, chatters[perm[i]])
			}
		}
		raw, err := json.Marshal(picked)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "present_user":
		chatters, err := s.twitchConnector.GetChatters(ctx, 100)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		payload := struct {
			Total int              `json:"total"`
			User  *twitch.UserInfo `json:"user,omitempty"`
		}{Total: len(chatters)}
		if len(chatters) > 0 {
			idx := req.Count
			if idx < 0 || idx >= len(chatters) {
				idx = 0
			}
			u := chatters[idx]
			payload.User = &u
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{JSONResult: string(raw)}, nil

	case "toggle_reward_group":
		groupName := strings.TrimSpace(req.Target)
		if groupName == "" {
			return bot.PlatformActionResult{}, errors.New("reward group name is required")
		}
		rewards, err := s.twitchConnector.ListCustomRewards(ctx)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		var matched []twitch.CustomReward
		prefix := "[" + strings.ToLower(groupName) + "]"
		for _, r := range rewards {
			t := strings.TrimSpace(r.Title)
			if strings.EqualFold(t, groupName) || strings.HasPrefix(strings.ToLower(t), prefix) {
				matched = append(matched, r)
			}
		}
		if len(matched) == 0 {
			lowGroup := strings.ToLower(groupName)
			for _, r := range rewards {
				if strings.Contains(strings.ToLower(r.Title), lowGroup) {
					matched = append(matched, r)
				}
			}
		}
		for _, r := range matched {
			if _, updErr := s.twitchConnector.UpdateCustomRewardState(ctx, r.ID, req.Mode); updErr != nil {
				return bot.PlatformActionResult{}, updErr
			}
		}
		return bot.PlatformActionResult{IntResult: len(matched)}, nil

	case "add_channel_tag":
		if err := s.twitchConnector.AddChannelTag(ctx, req.Text); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "remove_channel_tag":
		if err := s.twitchConnector.RemoveChannelTag(ctx, req.Text); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	case "add_blocked_term":
		if err := s.twitchConnector.AddBlockedTerm(ctx, req.Text); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil

	default:
		return bot.PlatformActionResult{}, fmt.Errorf("unsupported twitch platform action %q", req.Operation)
	}
}

func (s *Session) executeYouTubePlatformAction(ctx context.Context, op string, req bot.PlatformActionRequest) (bot.PlatformActionResult, error) {
	if s.youtubeConnector == nil {
		return bot.PlatformActionResult{}, errors.New("youtube connector unavailable")
	}
	switch op {
	case "update_broadcast":
		if err := s.youtubeConnector.UpdateBroadcastMetadata(ctx, req.Text, req.Description); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil
	case "ad_break":
		if err := s.youtubeConnector.InsertCuepoint(ctx, req.Duration); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil
	default:
		return bot.PlatformActionResult{}, fmt.Errorf("unsupported youtube platform action %q", req.Operation)
	}
}

func (s *Session) executeKickPlatformAction(ctx context.Context, op string, req bot.PlatformActionRequest) (bot.PlatformActionResult, error) {
	if s.kickConnector == nil {
		return bot.PlatformActionResult{}, errors.New("kick connector unavailable")
	}
	switch op {
	case "lookup_user":
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Target), "@"))
		info, exists, err := s.kickConnector.LookupChannel(ctx, target)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		var idStr string
		if info.BroadcasterUserID > 0 {
			idStr = strconv.FormatInt(info.BroadcasterUserID, 10)
		}
		return bot.PlatformActionResult{
			ResolvedUser:    info.Slug,
			ResolvedDisplay: info.Username,
			ResolvedID:      idStr,
			StreamTitle:     info.StreamTitle,
			Category:        info.Category,
			UserExists:      &exists,
		}, nil
	case "update_channel_info":
		if err := s.kickConnector.UpdateChannelInfo(ctx, req.Text, req.Category, req.Tags); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil
	case "toggle_reward":
		rewardKey := strings.TrimSpace(req.RewardID)
		if rewardKey == "" {
			rewardKey = strings.TrimSpace(req.Target)
		}
		resolvedTitle, err := s.kickConnector.UpdateCustomRewardState(ctx, rewardKey, req.Mode)
		if err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{ResolvedTitle: resolvedTitle}, nil
	case "ad_break":
		if err := s.kickConnector.StartAdBreak(ctx, req.Duration); err != nil {
			return bot.PlatformActionResult{}, err
		}
		return bot.PlatformActionResult{}, nil
	default:
		return bot.PlatformActionResult{}, fmt.Errorf("unsupported kick platform action %q", req.Operation)
	}
}

// LookupBotBroadcasterInfo returns cached broadcaster identity (without blocking network I/O)
// so Bot Automation events and commands expose broadcastUser, broadcastUserName, and broadcastUserId.
func (s *Session) LookupBotBroadcasterInfo(platform string) (id, login, displayName string) {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "twitch"
	}
	switch plat {
	case "twitch":
		if s.twitchOAuth != nil && s.twitchOAuth.HasToken() {
			uid, ulogin, udisp := s.twitchOAuth.StoredUser()
			if uid != "" || ulogin != "" || udisp != "" {
				return uid, ulogin, udisp
			}
		}
		if s.twitchConnector != nil {
			if ch := strings.TrimSpace(s.twitchConnector.Channel()); ch != "" {
				return "", strings.ToLower(ch), ch
			}
		}
	case "kick":
		if s.kickOAuth != nil && s.kickOAuth.HasToken() {
			if tok, err := s.kickOAuth.LoadToken(); err == nil && tok != nil {
				var idStr string
				if tok.BroadcasterUserID > 0 {
					idStr = strconv.FormatInt(tok.BroadcasterUserID, 10)
				}
				disp := strings.TrimSpace(tok.Username)
				slug := strings.TrimSpace(tok.Slug)
				if disp == "" {
					disp = slug
				}
				if idStr != "" || slug != "" || disp != "" {
					return idStr, slug, disp
				}
			}
		}
		if s.kickConnector != nil {
			if ch := strings.TrimSpace(s.kickConnector.Channel()); ch != "" {
				return "", strings.ToLower(ch), ch
			}
		}
	case "youtube":
		if cfg := s.Config(); cfg != nil {
			if platCfg, ok := cfg.Platforms["youtube"]; ok {
				if ch := strings.TrimSpace(platCfg.AccountName); ch != "" {
					return "", ch, ch
				}
			}
		}
	}
	return "", "", ""
}

// LookupBotChannelInfo lazily fetches a broadcaster's current or most recent stream title and category
// for Bot Automation template tokens (%user.streamTitle%, %user.category%, %targetUser.streamTitle%, %targetUser.category%).
func (s *Session) LookupBotChannelInfo(ctx context.Context, platform, userID, userLogin string) (bot.ChannelInfo, error) {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		plat = "twitch"
	}
	if plat != "twitch" || s.twitchConnector == nil {
		return bot.ChannelInfo{}, nil
	}
	info, found, err := s.twitchConnector.GetChannelInfo(ctx, userID, userLogin)
	if err != nil {
		return bot.ChannelInfo{}, err
	}
	if !found {
		return bot.ChannelInfo{}, nil
	}
	return bot.ChannelInfo{
		Title:    info.Title,
		Category: info.Category,
	}, nil
}

// ListTwitchCustomRewards fetches the broadcaster's Twitch Channel Points custom rewards when connected via OAuth.
func (s *Session) ListTwitchCustomRewards(ctx context.Context) ([]twitch.CustomReward, error) {
	if s.twitchConnector == nil {
		return nil, errors.New("twitch connector unavailable")
	}
	return s.twitchConnector.ListCustomRewards(ctx)
}

// ListKickCustomRewards fetches Kick channel rewards when connected via OAuth.
func (s *Session) ListKickCustomRewards(ctx context.Context) ([]kick.CustomReward, error) {
	if s.kickConnector == nil {
		return nil, errors.New("kick connector unavailable")
	}
	return s.kickConnector.ListCustomRewards(ctx)
}

// ListTikTokGifts returns a sorted snapshot of known and live room TikTok gifts.
func (s *Session) ListTikTokGifts() []tiktok.GiftCatalogEntry {
	if s.tiktokConnector == nil || s.tiktokConnector.Catalog() == nil {
		return nil
	}
	return s.tiktokConnector.Catalog().List()
}

func (s *Session) getBotVarProto(req *pluginv1.GetVarRequest) (*pluginv1.ActionValue, bool, error) {
	if s.botEngine == nil || s.botEngine.Store() == nil || req == nil {
		return nil, false, errors.New("bot store unavailable")
	}
	st := s.botEngine.Store()
	switch req.GetScope() {
	case pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT:
		v, ok := st.GetUserVar(req.GetPlatform(), req.GetUserId(), req.GetKey())
		if !ok {
			return nil, false, nil
		}
		return botVarToActionValue(v.Kind, v.Value), true, nil
	case pluginv1.VarScope_VAR_SCOPE_GLOBAL_EPHEMERAL:
		v, ok := st.GetGlobalVar(req.GetKey(), true)
		if !ok {
			return nil, false, nil
		}
		return botVarToActionValue(v.Kind, v.Value), true, nil
	default:
		v, ok := st.GetGlobalVar(req.GetKey(), false)
		if !ok {
			return nil, false, nil
		}
		return botVarToActionValue(v.Kind, v.Value), true, nil
	}
}

func (s *Session) setBotVarProto(req *pluginv1.SetVarRequest) error {
	if s.botEngine == nil || s.botEngine.Store() == nil || req == nil {
		return errors.New("bot store unavailable")
	}
	st := s.botEngine.Store()
	if req.GetDelete() {
		switch req.GetScope() {
		case pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT:
			return st.DeleteUserVar(req.GetPlatform(), req.GetUserId(), req.GetKey())
		case pluginv1.VarScope_VAR_SCOPE_GLOBAL_EPHEMERAL:
			return st.DeleteGlobalVar(req.GetKey(), true)
		default:
			return st.DeleteGlobalVar(req.GetKey(), false)
		}
	}

	kind, val := botActionValueToKindAndString(req.GetValue())
	switch req.GetScope() {
	case pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT:
		return st.SetUserVar(req.GetPlatform(), req.GetUserId(), req.GetKey(), kind, val)
	case pluginv1.VarScope_VAR_SCOPE_GLOBAL_EPHEMERAL:
		return st.SetGlobalVar(req.GetKey(), kind, val, true)
	default:
		return st.SetGlobalVar(req.GetKey(), kind, val, false)
	}
}

func botActionValueToString(v *pluginv1.ActionValue) string {
	_, s := botActionValueToKindAndString(v)
	return s
}

func botActionValueToKindAndString(v *pluginv1.ActionValue) (string, string) {
	if v == nil || v.Kind == nil {
		return "string", ""
	}
	switch k := v.Kind.(type) {
	case *pluginv1.ActionValue_IntVal:
		return "int", strconv.FormatInt(k.IntVal, 10)
	case *pluginv1.ActionValue_DoubleVal:
		return "float", strconv.FormatFloat(k.DoubleVal, 'f', -1, 64)
	case *pluginv1.ActionValue_BoolVal:
		return "bool", strconv.FormatBool(k.BoolVal)
	case *pluginv1.ActionValue_StringVal:
		return "string", k.StringVal
	default:
		return "string", ""
	}
}

func botVarToActionValue(kind, val string) *pluginv1.ActionValue {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "int", "integer":
		if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
			return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_IntVal{IntVal: n}}
		}
	case "float", "double", "number":
		if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_DoubleVal{DoubleVal: f}}
		}
	case "bool", "boolean":
		if b, err := strconv.ParseBool(strings.TrimSpace(val)); err == nil {
			return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_BoolVal{BoolVal: b}}
		}
	}
	return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_StringVal{StringVal: val}}
}

func (s *Session) handlePluginOBS(ctx context.Context, req *pluginv1.OBSRequest) (*pluginv1.OBSResponse, error) {
	if s.botEngine == nil || s.botEngine.OBSClient() == nil {
		return nil, errors.New("obs client unavailable")
	}
	client := s.botEngine.OBSClient()
	op := strings.ToLower(strings.TrimSpace(req.GetOperation()))
	if op == "" {
		op = "raw"
	}
	switch op {
	case "status":
		return &pluginv1.OBSResponse{
			Connected:        client.IsConnected(),
			CurrentScene:     client.CurrentProgramScene(),
			ResponseDataJson: "{}",
		}, nil
	case "connect":
		if err := s.botEngine.ConnectOBS(ctx); err != nil {
			return nil, err
		}
		return &pluginv1.OBSResponse{
			Connected:        client.IsConnected(),
			CurrentScene:     client.CurrentProgramScene(),
			ResponseDataJson: "{}",
		}, nil
	case "disconnect":
		s.botEngine.DisconnectOBS()
		return &pluginv1.OBSResponse{
			Connected:        client.IsConnected(),
			CurrentScene:     client.CurrentProgramScene(),
			ResponseDataJson: "{}",
		}, nil
	case "raw":
		respData, err := client.CustomRequest(ctx, req.GetRequestType(), req.GetRequestDataJson())
		if err != nil {
			return nil, err
		}
		jsonStr := "{}"
		if len(respData) > 0 {
			if raw, mErr := json.Marshal(respData); mErr == nil {
				jsonStr = string(raw)
			}
		}
		return &pluginv1.OBSResponse{
			Connected:        client.IsConnected(),
			CurrentScene:     client.CurrentProgramScene(),
			ResponseDataJson: jsonStr,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported obs operation %q", req.GetOperation())
	}
}

func (s *Session) handlePluginPlaySound(ctx context.Context, req *pluginv1.PlaySoundRequest) (*pluginv1.PlaySoundResponse, error) {
	dur, err := s.PlaySoundFileWithOptions(ctx, req.GetFilePath(), req.GetVolume(), req.GetFinishBeforeContinuing())
	if err != nil {
		return nil, err
	}
	return &pluginv1.PlaySoundResponse{DurationSeconds: dur}, nil
}

func (s *Session) handlePluginGroup(req *pluginv1.GroupRequest) (*pluginv1.GroupResponse, error) {
	if s.botEngine == nil || s.botEngine.Store() == nil {
		return nil, errors.New("bot store unavailable")
	}
	st := s.botEngine.Store()
	op := strings.ToLower(strings.TrimSpace(req.GetOperation()))
	grp := strings.TrimSpace(req.GetGroupName())
	plat := strings.ToLower(strings.TrimSpace(req.GetPlatform()))
	if plat == "" {
		plat = "twitch"
	}
	uid := strings.TrimSpace(req.GetUserId())
	uname := strings.TrimSpace(req.GetUserName())

	switch op {
	case "exists":
		return &pluginv1.GroupResponse{Result: st.GroupExists(grp)}, nil
	case "add_group":
		if err := st.AddGroup(grp); err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "delete_group":
		if err := st.DeleteGroup(grp); err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "clear_group":
		if err := st.ClearGroup(grp); err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "list_groups":
		return &pluginv1.GroupResponse{Result: true, Groups: st.ListGroups()}, nil
	case "add_user":
		if uid == "" {
			uid = strings.ToLower(strings.TrimPrefix(uname, "@"))
		}
		if err := st.AddUserToGroup(grp, plat, uid, uname); err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "remove_user":
		var err error
		if uid != "" {
			err = st.RemoveUserFromGroup(grp, plat, uid)
		} else {
			err = st.RemoveUserFromGroupByName(grp, plat, uname)
		}
		if err != nil {
			return nil, err
		}
		return &pluginv1.GroupResponse{Result: true}, nil
	case "in_group":
		var ok bool
		if uid != "" {
			ok = st.IsUserInGroup(grp, plat, uid)
			if !ok && uname != "" {
				ok = st.IsUserInGroupByName(grp, plat, uname)
			}
		} else {
			ok = st.IsUserInGroupByName(grp, plat, uname)
		}
		return &pluginv1.GroupResponse{Result: ok}, nil
	case "list_members":
		members := st.ListGroupMembers(grp)
		out := make([]*pluginv1.GroupMemberInfo, 0, len(members))
		for _, m := range members {
			out = append(out, &pluginv1.GroupMemberInfo{
				GroupName: m.GroupName,
				Platform:  m.Platform,
				UserId:    m.UserID,
				UserName:  m.UserName,
			})
		}
		return &pluginv1.GroupResponse{Result: true, Members: out}, nil
	default:
		return nil, fmt.Errorf("unsupported group operation %q", req.GetOperation())
	}
}

func (s *Session) handlePluginListVars(req *pluginv1.ListVarsRequest) (*pluginv1.ListVarsResponse, error) {
	if s.botEngine == nil || s.botEngine.Store() == nil {
		return nil, errors.New("bot store unavailable")
	}
	st := s.botEngine.Store()
	if req.GetDeleteAll() && req.GetScope() == pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT {
		if err := st.DeleteAllUserVarsByKey(req.GetPlatform(), req.GetKey()); err != nil {
			return nil, err
		}
		return &pluginv1.ListVarsResponse{}, nil
	}

	var items []*pluginv1.VarItem
	switch req.GetScope() {
	case pluginv1.VarScope_VAR_SCOPE_USER_PERSISTENT:
		entries := st.ListUserVarsByKey(req.GetPlatform(), req.GetKey())
		items = make([]*pluginv1.VarItem, 0, len(entries))
		for _, e := range entries {
			items = append(items, &pluginv1.VarItem{
				Platform:      e.Platform,
				UserId:        e.UserID,
				Key:           e.Key,
				Value:         botVarToActionValue(e.Kind, e.Value),
				UpdatedAtUnix: e.UpdatedAt,
			})
		}
	case pluginv1.VarScope_VAR_SCOPE_GLOBAL_EPHEMERAL:
		entries := st.ListGlobalVars(true)
		items = make([]*pluginv1.VarItem, 0, len(entries))
		for _, e := range entries {
			items = append(items, &pluginv1.VarItem{
				Key:           e.Key,
				Value:         botVarToActionValue(e.Kind, e.Value),
				UpdatedAtUnix: e.UpdatedAt,
			})
		}
	default:
		entries := st.ListGlobalVars(false)
		items = make([]*pluginv1.VarItem, 0, len(entries))
		for _, e := range entries {
			items = append(items, &pluginv1.VarItem{
				Key:           e.Key,
				Value:         botVarToActionValue(e.Kind, e.Value),
				UpdatedAtUnix: e.UpdatedAt,
			})
		}
	}
	return &pluginv1.ListVarsResponse{Items: items}, nil
}

func (s *Session) handlePluginPlatformAction(ctx context.Context, req *pluginv1.PlatformActionRequest) (*pluginv1.PlatformActionResponse, error) {
	plat := strings.ToLower(strings.TrimSpace(req.GetPlatform()))
	if plat == "" {
		plat = "twitch"
	}
	op := strings.ToLower(strings.TrimSpace(req.GetOperation()))
	switch op {
	case "broadcaster_cached":
		id, login, disp := s.LookupBotBroadcasterInfo(plat)
		return &pluginv1.PlatformActionResponse{
			ResolvedId:      id,
			ResolvedUser:    login,
			ResolvedDisplay: disp,
			UserExists:      id != "" || login != "" || disp != "",
		}, nil
	case "bot_info":
		if plat == "twitch" && s.twitchBotOAuth != nil && s.twitchBotOAuth.HasToken() {
			id, login, disp := s.twitchBotOAuth.StoredUser()
			if id != "" || login != "" || disp != "" {
				return &pluginv1.PlatformActionResponse{
					ResolvedId:      id,
					ResolvedUser:    login,
					ResolvedDisplay: disp,
					UserExists:      true,
				}, nil
			}
		}
		id, login, disp := s.LookupBotBroadcasterInfo(plat)
		return &pluginv1.PlatformActionResponse{
			ResolvedId:      id,
			ResolvedUser:    login,
			ResolvedDisplay: disp,
			UserExists:      id != "" || login != "" || disp != "",
		}, nil
	case "list_rewards":
		var out []*pluginv1.PlatformRewardInfo
		switch plat {
		case "twitch":
			rewards, err := s.ListTwitchCustomRewards(ctx)
			if err != nil {
				return nil, err
			}
			out = make([]*pluginv1.PlatformRewardInfo, 0, len(rewards))
			for _, r := range rewards {
				out = append(out, &pluginv1.PlatformRewardInfo{
					Id:            r.ID,
					Title:         r.Title,
					Prompt:        r.Prompt,
					Cost:          int32(r.Cost),
					InputRequired: r.IsUserInputRequired,
					Paused:        r.IsPaused,
					Enabled:       r.IsEnabled,
				})
			}
		case "kick":
			rewards, err := s.ListKickCustomRewards(ctx)
			if err != nil {
				return nil, err
			}
			out = make([]*pluginv1.PlatformRewardInfo, 0, len(rewards))
			for _, r := range rewards {
				out = append(out, &pluginv1.PlatformRewardInfo{
					Id:            r.ID,
					Title:         r.Title,
					Prompt:        r.Prompt,
					Cost:          int32(r.Cost),
					InputRequired: r.IsUserInputRequired,
					Paused:        r.IsPaused,
					Enabled:       r.IsEnabled,
				})
			}
		default:
			return nil, fmt.Errorf("list_rewards not supported on platform %q", plat)
		}
		return &pluginv1.PlatformActionResponse{Rewards: out}, nil
	case "redemption_status":
		if err := s.UpdatePlatformRedemptionStatus(ctx, plat, req.GetRewardId(), req.GetRedemptionId(), req.GetMode()); err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	case "oauth_credentials":
		if plat != "twitch" {
			return nil, fmt.Errorf("oauth_credentials not supported on platform %q", plat)
		}
		clientID := twitch.DefaultTwitchClientID
		var token string
		if s.twitchOAuth != nil {
			if cid := strings.TrimSpace(s.twitchOAuth.ClientID()); cid != "" {
				clientID = cid
			}
			if s.twitchOAuth.HasToken() {
				if tok, tokErr := s.twitchOAuth.GetValidAccessToken(ctx); tokErr == nil {
					token = tok
				}
			}
		}
		raw, mErr := json.Marshal(map[string]string{
			"token":    token,
			"clientId": clientID,
		})
		if mErr != nil {
			return nil, mErr
		}
		return &pluginv1.PlatformActionResponse{
			JsonResult: string(raw),
			UserExists: token != "",
		}, nil
	case "monitored_broadcasts":
		if plat != "youtube" {
			return nil, fmt.Errorf("monitored_broadcasts not supported on platform %q", plat)
		}
		var streams []youtube.StreamInfo
		if s.youtubeConnector != nil {
			streams = s.youtubeConnector.ActiveStreams()
		}
		channelID, _, _ := s.LookupBotBroadcasterInfo("youtube")
		if s.youtubeOAuth != nil && s.youtubeOAuth.HasToken() {
			if tok, tokErr := s.youtubeOAuth.LoadToken(); tokErr == nil && tok != nil && strings.TrimSpace(tok.ChannelID) != "" {
				channelID = strings.TrimSpace(tok.ChannelID)
			}
		}
		raw, mErr := marshalYouTubeMonitoredBroadcasts(streams, channelID)
		if mErr != nil {
			return nil, mErr
		}
		return &pluginv1.PlatformActionResponse{
			JsonResult: raw,
			UserExists: len(streams) > 0,
		}, nil
	case "send_notification":
		s.sendOSNotification(req.GetText(), req.GetDescription())
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	case "discord_webhook":
		webhookURL := strings.TrimSpace(req.GetTarget())
		lowURL := strings.ToLower(webhookURL)
		if !strings.HasPrefix(lowURL, "https://") && !strings.HasPrefix(lowURL, "http://") {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		payload := map[string]string{"content": req.GetText()}
		if uname := strings.TrimSpace(req.GetDescription()); uname != "" {
			payload["username"] = uname
		}
		if avatar := strings.TrimSpace(req.GetPrompt()); avatar != "" {
			payload["avatar_url"] = avatar
		}
		rawBody, mErr := json.Marshal(payload)
		if mErr != nil {
			return nil, mErr
		}
		httpReq, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(rawBody))
		if reqErr != nil {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		httpReq.Header.Set("Content-Type", "application/json")
		client := &http.Client{Timeout: 10 * time.Second}
		resp, doErr := client.Do(httpReq)
		if doErr != nil {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		_ = resp.Body.Close()
		return &pluginv1.PlatformActionResponse{
			UserExists: resp.StatusCode >= 200 && resp.StatusCode < 300,
		}, nil
	case "reward_user_counters":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return &pluginv1.PlatformActionResponse{JsonResult: "[]"}, nil
		}
		counters := s.botEngine.Store().GetRewardUserCounters(req.GetRewardId())
		raw, mErr := json.Marshal(counters)
		if mErr != nil {
			return nil, mErr
		}
		return &pluginv1.PlatformActionResponse{JsonResult: string(raw)}, nil
	case "increment_users_var":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return nil, errors.New("bot store unavailable")
		}
		delta, err := strconv.ParseFloat(strings.TrimSpace(req.GetText()), 64)
		if err != nil {
			return nil, fmt.Errorf("invalid increment delta %q: %w", req.GetText(), err)
		}
		if err := s.botEngine.Store().IncrementUsersVar(plat, req.GetChoices(), req.GetTarget(), delta); err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	case "increment_all_users_var":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return nil, errors.New("bot store unavailable")
		}
		delta, err := strconv.ParseFloat(strings.TrimSpace(req.GetText()), 64)
		if err != nil {
			return nil, fmt.Errorf("invalid increment delta %q: %w", req.GetText(), err)
		}
		if err := s.botEngine.Store().IncrementAllUsersVar(plat, req.GetTarget(), delta); err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	case "quote_add":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return nil, errors.New("bot store unavailable")
		}
		var userID, userName string
		if strings.EqualFold(strings.TrimSpace(req.GetMode()), "by_id") {
			userID = strings.TrimSpace(req.GetTarget())
		} else {
			userName = strings.TrimSpace(req.GetTarget())
		}
		id, err := s.botEngine.Store().AddQuote(plat, userID, userName, req.GetCategory(), req.GetText())
		if err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{
			ResolvedId: strconv.Itoa(id),
			UserExists: true,
		}, nil
	case "quote_get":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		entry, ok := s.botEngine.Store().GetQuote(int(req.GetCost()))
		if !ok {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		raw, mErr := json.Marshal(entry)
		if mErr != nil {
			return nil, mErr
		}
		return &pluginv1.PlatformActionResponse{
			JsonResult: string(raw),
			UserExists: true,
		}, nil
	case "quote_count":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return &pluginv1.PlatformActionResponse{ResolvedId: "0", UserExists: true}, nil
		}
		return &pluginv1.PlatformActionResponse{
			ResolvedId: strconv.Itoa(s.botEngine.Store().QuoteCount()),
			UserExists: true,
		}, nil
	case "quote_delete":
		if s.botEngine == nil || s.botEngine.Store() == nil {
			return &pluginv1.PlatformActionResponse{UserExists: false}, nil
		}
		deleted, err := s.botEngine.Store().DeleteQuote(int(req.GetCost()))
		if err != nil {
			return nil, err
		}
		return &pluginv1.PlatformActionResponse{UserExists: deleted}, nil
	case "deck_visual_set":
		if s.botEngine == nil {
			return nil, errors.New("bot engine unavailable")
		}
		buttonID := strings.TrimSpace(req.GetTarget())
		if buttonID == "" {
			return nil, errors.New("buttonId is required")
		}
		var vis bot.ActionVisual
		if existing, ok := s.botEngine.ActionVisual(buttonID); ok {
			vis = existing
		} else {
			var foundAct *config.BotActionDef
			if cfg := s.Config(); cfg != nil {
				for i := range cfg.Bot.Actions {
					if cfg.Bot.Actions[i].ID == buttonID || strings.EqualFold(cfg.Bot.Actions[i].Name, buttonID) {
						cp := cfg.Bot.Actions[i]
						foundAct = &cp
						buttonID = cp.ID
						break
					}
				}
			}
			if foundAct != nil {
				vis = bot.DefaultBotActionVisual(*foundAct)
			} else {
				vis = bot.ActionVisual{
					Title:           buttonID,
					Color:           bot.DefaultBotDeckColor,
					BackgroundColor: bot.DefaultBotDeckBg,
					Icon:            bot.DefaultBotDeckIcon,
				}
			}
		}
		switch strings.ToLower(strings.TrimSpace(req.GetMode())) {
		case "title":
			vis.Title = req.GetText()
		case "background_color":
			if clr := strings.TrimSpace(req.GetColor()); clr != "" {
				vis.BackgroundColor = clr
			}
		case "value":
			vis.Subtitle = req.GetText()
		}
		fb := vis.Subtitle
		if fb == "" {
			fb = vis.Title
		}
		vis.FeedbackValue = fb
		vis.Image = bot.RenderBotDeckTileSVG(vis.Icon, vis.Color, vis.BackgroundColor, vis.Title, vis.Subtitle, vis.State)
		s.botEngine.SetActionVisual(buttonID, vis)
		return &pluginv1.PlatformActionResponse{UserExists: true}, nil
	}

	res, err := s.ExecutePlatformAction(ctx, bot.PlatformActionRequest{
		Platform:    plat,
		Operation:   op,
		Mode:        req.GetMode(),
		Target:      req.GetTarget(),
		RewardID:    req.GetRewardId(),
		Text:        req.GetText(),
		Description: req.GetDescription(),
		Color:       req.GetColor(),
		SendAs:      req.GetSendAs(),
		Category:    req.GetCategory(),
		Tags:        req.GetTags(),
		Duration:    int(req.GetDuration()),
		Choices:     req.GetChoices(),
		Cost:        int(req.GetCost()),
		Prompt:      req.GetPrompt(),
		Additive:    req.GetAdditive(),
		ExtraID:     req.GetExtraId(),
	})
	if err != nil {
		return nil, err
	}
	out := &pluginv1.PlatformActionResponse{
		ClipUrl:         res.ClipURL,
		ResolvedUser:    res.ResolvedUser,
		ResolvedDisplay: res.ResolvedDisplay,
		ResolvedId:      res.ResolvedID,
		ResolvedTitle:   res.ResolvedTitle,
		StreamTitle:     res.StreamTitle,
		Category:        res.Category,
		CategoryId:      res.CategoryID,
		Tags:            res.Tags,
		ProfileImageUrl: res.ProfileImageURL,
		Description:     res.Description,
		BroadcasterType: res.BroadcasterType,
		CreatedAt:       res.CreatedAt,
		JsonResult:      res.JSONResult,
	}
	if res.UserExists != nil {
		out.UserExists = *res.UserExists
	}
	if res.IsFollowing != nil {
		out.IsFollowing = *res.IsFollowing
	}
	if !res.FollowedAt.IsZero() {
		out.FollowedAtUnix = res.FollowedAt.Unix()
	}
	return out, nil
}

type sbYouTubeBroadcast struct {
	ID         string `json:"id"`
	ChannelID  string `json:"channelId"`
	LiveChatID string `json:"liveChatId"`
	Title      string `json:"title"`
	Status     string `json:"status"`
}

func marshalYouTubeMonitoredBroadcasts(streams []youtube.StreamInfo, channelID string) (string, error) {
	items := make([]sbYouTubeBroadcast, 0, len(streams))
	for _, st := range streams {
		items = append(items, sbYouTubeBroadcast{
			ID:         st.VideoID,
			ChannelID:  channelID,
			LiveChatID: st.LiveChatID,
			Title:      st.Title,
			Status:     "live",
		})
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func resolveBotControlEnabled(mode string, current bool) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "enable", "enabled", "true", "on", "1":
		return true
	case "disable", "disabled", "false", "off", "0":
		return false
	case "toggle":
		return !current
	default:
		return current
	}
}

func (s *Session) handleBotControlSubAction(req bot.BotControlRequest) (bool, error) {
	if s.botEngine == nil {
		return false, errors.New("bot engine unavailable")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	return s.setBotTargetEnabled(req.Operation, req.Target, func(cur bool) bool {
		return resolveBotControlEnabled(mode, cur)
	})
}

func (s *Session) setBotTargetEnabled(op, target string, nextFn func(bool) bool) (bool, error) {
	if s.botEngine == nil {
		return false, errors.New("bot engine unavailable")
	}
	normOp := strings.ToLower(strings.TrimSpace(op))
	needle := strings.TrimSpace(target)
	if needle == "" {
		return false, nil
	}
	matched := false
	err := s.UpdateConfig(func(c *config.Config) {
		switch normOp {
		case "set_action_enabled":
			for i := range c.Bot.Actions {
				if c.Bot.Actions[i].ID == needle || strings.EqualFold(c.Bot.Actions[i].Name, needle) {
					c.Bot.Actions[i].Enabled = nextFn(c.Bot.Actions[i].Enabled)
					matched = true
				}
			}
		case "set_action_group_enabled":
			for i := range c.Bot.Actions {
				if strings.EqualFold(strings.TrimSpace(c.Bot.Actions[i].Group), needle) {
					c.Bot.Actions[i].Enabled = nextFn(c.Bot.Actions[i].Enabled)
					matched = true
				}
			}
		case "set_command_enabled":
			for i := range c.Bot.Commands {
				cmd := &c.Bot.Commands[i]
				if cmd.ID == needle || strings.EqualFold(cmd.Name, needle) || strings.EqualFold(cmd.Trigger, needle) {
					cmd.Enabled = nextFn(cmd.Enabled)
					matched = true
				}
			}
		case "set_timer_enabled":
			for i := range c.Bot.Timers {
				if c.Bot.Timers[i].ID == needle || strings.EqualFold(c.Bot.Timers[i].Name, needle) {
					c.Bot.Timers[i].Enabled = nextFn(c.Bot.Timers[i].Enabled)
					matched = true
				}
			}
		}
	})
	if err != nil {
		return false, err
	}
	if matched {
		s.botEngine.SyncConfig()
	}
	return matched, nil
}

func (s *Session) handlePluginBotControl(req *pluginv1.BotControlRequest) (*pluginv1.BotControlResponse, error) {
	if s.botEngine == nil {
		return nil, errors.New("bot engine unavailable")
	}
	op := strings.ToLower(strings.TrimSpace(req.GetOperation()))
	target := strings.TrimSpace(req.GetTarget())

	matchAction := func(a config.BotActionDef, needle string) bool {
		return a.ID == needle || strings.EqualFold(a.Name, needle)
	}
	matchCommand := func(c config.BotCommandDef, needle string) bool {
		return c.ID == needle || strings.EqualFold(c.Name, needle) || strings.EqualFold(c.Trigger, needle)
	}
	matchTimer := func(tm config.BotTimerDef, needle string) bool {
		return tm.ID == needle || strings.EqualFold(tm.Name, needle)
	}

	switch op {
	case "action_exists":
		cfg := s.Config()
		if cfg == nil {
			return &pluginv1.BotControlResponse{}, nil
		}
		for _, a := range cfg.Bot.Actions {
			if matchAction(a, target) {
				return &pluginv1.BotControlResponse{Result: true}, nil
			}
		}
		return &pluginv1.BotControlResponse{Result: false}, nil

	case "list_actions":
		cfg := s.Config()
		if cfg == nil {
			return &pluginv1.BotControlResponse{}, nil
		}
		out := make([]*pluginv1.BotActionInfo, 0, len(cfg.Bot.Actions))
		for _, a := range cfg.Bot.Actions {
			out = append(out, &pluginv1.BotActionInfo{
				Id:      a.ID,
				Name:    a.Name,
				Enabled: a.Enabled,
				Group:   a.Group,
				QueueId: a.QueueID,
			})
		}
		return &pluginv1.BotControlResponse{Result: true, Actions: out}, nil

	case "set_action_enabled", "set_action_group_enabled", "set_command_enabled", "set_timer_enabled":
		matched, err := s.setBotTargetEnabled(op, target, func(bool) bool { return req.GetEnabled() })
		if err != nil {
			return nil, err
		}
		return &pluginv1.BotControlResponse{Result: matched}, nil

	case "list_commands":
		cfg := s.Config()
		if cfg == nil {
			return &pluginv1.BotControlResponse{}, nil
		}
		out := make([]*pluginv1.BotCommandInfo, 0, len(cfg.Bot.Commands))
		for _, cmd := range cfg.Bot.Commands {
			triggers := make([]string, 0, 1+len(cmd.Aliases))
			if strings.TrimSpace(cmd.Trigger) != "" {
				triggers = append(triggers, cmd.Trigger)
			}
			for _, al := range cmd.Aliases {
				if strings.TrimSpace(al) != "" {
					triggers = append(triggers, al)
				}
			}
			name := cmd.Name
			if strings.TrimSpace(name) == "" {
				name = cmd.Trigger
			}
			out = append(out, &pluginv1.BotCommandInfo{
				Id:            cmd.ID,
				Name:          name,
				Enabled:       cmd.Enabled,
				Group:         cmd.Group,
				MatchMode:     cmd.MatchMode,
				Triggers:      triggers,
				CaseSensitive: cmd.CaseSensitive,
			})
		}
		return &pluginv1.BotControlResponse{Result: true, Commands: out}, nil

	case "command_reset_global_cooldown":
		return &pluginv1.BotControlResponse{Result: s.botEngine.ResetCommandGlobalCooldown(target)}, nil

	case "command_add_global_cooldown":
		return &pluginv1.BotControlResponse{Result: s.botEngine.AddCommandGlobalCooldown(target, int(req.GetValue()))}, nil

	case "command_reset_user_cooldown":
		return &pluginv1.BotControlResponse{Result: s.botEngine.ResetCommandUserCooldown(target, req.GetPlatform(), req.GetUserId())}, nil

	case "command_add_user_cooldown":
		return &pluginv1.BotControlResponse{Result: s.botEngine.AddCommandUserCooldown(target, req.GetPlatform(), req.GetUserId(), int(req.GetValue()))}, nil

	case "command_reset_all_user_cooldowns":
		return &pluginv1.BotControlResponse{Result: s.botEngine.ResetCommandAllUserCooldowns(target)}, nil

	case "command_set_global_cooldown_duration":
		matched := false
		val := max(0, int(req.GetValue()))
		if err := s.UpdateConfig(func(c *config.Config) {
			for i := range c.Bot.Commands {
				if matchCommand(c.Bot.Commands[i], target) {
					c.Bot.Commands[i].GlobalCooldownSec = val
					matched = true
				}
			}
		}); err != nil {
			return nil, err
		}
		if matched {
			s.botEngine.SyncConfig()
		}
		return &pluginv1.BotControlResponse{Result: matched}, nil

	case "command_set_user_cooldown_duration":
		matched := false
		val := max(0, int(req.GetValue()))
		if err := s.UpdateConfig(func(c *config.Config) {
			for i := range c.Bot.Commands {
				if matchCommand(c.Bot.Commands[i], target) {
					c.Bot.Commands[i].UserCooldownSec = val
					matched = true
				}
			}
		}); err != nil {
			return nil, err
		}
		if matched {
			s.botEngine.SyncConfig()
		}
		return &pluginv1.BotControlResponse{Result: matched}, nil

	case "get_timer_state":
		cfg := s.Config()
		if cfg == nil {
			return &pluginv1.BotControlResponse{}, nil
		}
		for _, tm := range cfg.Bot.Timers {
			if matchTimer(tm, target) {
				return &pluginv1.BotControlResponse{Result: tm.Enabled}, nil
			}
		}
		return &pluginv1.BotControlResponse{Result: false}, nil

	case "set_timer_interval":
		matched := false
		val := max(1, int(req.GetValue()))
		if err := s.UpdateConfig(func(c *config.Config) {
			for i := range c.Bot.Timers {
				if matchTimer(c.Bot.Timers[i], target) {
					c.Bot.Timers[i].IntervalSeconds = val
					matched = true
				}
			}
		}); err != nil {
			return nil, err
		}
		if matched {
			s.botEngine.SyncConfig()
		}
		return &pluginv1.BotControlResponse{Result: matched}, nil

	case "pause_queue":
		return &pluginv1.BotControlResponse{Result: s.botEngine.PauseQueue(target)}, nil

	case "resume_queue":
		return &pluginv1.BotControlResponse{Result: s.botEngine.ResumeQueue(target, req.GetClear())}, nil

	case "pause_all_queues":
		s.botEngine.PauseAllQueues()
		return &pluginv1.BotControlResponse{Result: true}, nil

	case "resume_all_queues":
		s.botEngine.ResumeAllQueues(req.GetClear())
		return &pluginv1.BotControlResponse{Result: true}, nil

	default:
		return nil, fmt.Errorf("unsupported bot_control operation %q", req.GetOperation())
	}
}

// SetNotificationHandler registers the desktop UI handler used by bot OS notification sub-actions.
func (s *Session) SetNotificationHandler(fn func(title, body string)) {
	s.notifyMu.Lock()
	s.notifyHandler = fn
	s.notifyMu.Unlock()
}

func (s *Session) sendOSNotification(title, body string) {
	s.notifyMu.RLock()
	fn := s.notifyHandler
	s.notifyMu.RUnlock()
	if fn != nil {
		fn(title, body)
	}
}

// SetPromptInputHandler registers the desktop UI handler used by interactive bot Input Dialog sub-actions.
func (s *Session) SetPromptInputHandler(fn func(ctx context.Context, title, prompt, defaultVal string) (string, bool)) {
	s.promptMu.Lock()
	s.promptHandler = fn
	s.promptMu.Unlock()
}

func (s *Session) promptInput(ctx context.Context, title, prompt, defaultVal string) (string, bool) {
	s.promptMu.RLock()
	fn := s.promptHandler
	s.promptMu.RUnlock()
	if fn == nil {
		return defaultVal, true
	}
	return fn(ctx, title, prompt, defaultVal)
}

// BotDataDir returns the persistent directory used for relative bot File I/O and C# sidecar script configs.
func (s *Session) BotDataDir() string {
	return s.botDataDir
}

func (s *Session) handlePluginQueryEventLogs(ctx context.Context, req *pluginv1.QueryEventLogsRequest) (*pluginv1.QueryEventLogsResponse, error) {
	elog := s.EventLogger()
	if elog == nil {
		return nil, errors.New("event log unavailable")
	}
	filter := eventlog.QueryFilter{
		SessionID:   req.GetSessionId(),
		Platform:    strings.TrimSpace(req.GetPlatform()),
		Channel:     strings.TrimSpace(req.GetChannel()),
		KindFilter:  strings.TrimSpace(req.GetKindFilter()),
		UserQuery:   strings.TrimSpace(req.GetUserQuery()),
		TextQuery:   strings.TrimSpace(req.GetTextQuery()),
		HideBots:    req.GetHideBots(),
		Limit:       int(req.GetLimit()),
		Offset:      int(req.GetOffset()),
		SkipSummary: true,
	}
	if req.GetFromUnixMs() > 0 {
		t := time.UnixMilli(req.GetFromUnixMs()).UTC()
		filter.From = &t
	}
	if req.GetToUnixMs() > 0 {
		t := time.UnixMilli(req.GetToUnixMs()).UTC()
		filter.To = &t
	}
	res, err := elog.Query(ctx, filter)
	if err != nil {
		return nil, err
	}
	nextOffset := uint32(filter.Offset + len(res.Entries))
	hasMore := len(res.Entries) > 0 && int(nextOffset) < res.TotalCount
	out := &pluginv1.QueryEventLogsResponse{
		TotalCount: int32(res.TotalCount),
		HasMore:    hasMore,
		NextOffset: nextOffset,
		Entries:    make([]*pluginv1.EventLogEntry, 0, len(res.Entries)),
	}
	for _, e := range res.Entries {
		var spans []*pluginv1.EmoteSpan
		if len(e.Emotes) > 0 {
			spans = make([]*pluginv1.EmoteSpan, 0, len(e.Emotes))
			for _, sp := range e.Emotes {
				spans = append(spans, &pluginv1.EmoteSpan{
					Start: int32(sp.Start),
					End:   int32(sp.End),
					Id:    sp.ID,
					Name:  sp.Name,
					Url:   sp.URL,
				})
			}
		}
		out.Entries = append(out.Entries, &pluginv1.EventLogEntry{
			Id:              e.ID,
			SessionId:       e.SessionID,
			CreatedAtUnixMs: e.CreatedAt.UnixMilli(),
			Platform:        e.Platform,
			Channel:         e.Channel,
			Kind:            e.Kind,
			UserId:          e.UserID,
			UserName:        e.UserName,
			DisplayName:     e.DisplayName,
			RawText:         e.RawText,
			SpokenText:      e.SpokenText,
			Outcome:         string(e.Outcome),
			Spoken:          e.Spoken,
			IsPaidOrEvent:   e.IsPaidOrEvent,
			EmoteSpans:      spans,
		})
	}
	return out, nil
}

func (s *Session) handlePluginGetChatFilterConfig() (*pluginv1.GetChatFilterConfigResponse, error) {
	cfg := s.Config()
	if cfg == nil {
		return &pluginv1.GetChatFilterConfigResponse{}, nil
	}
	addUnique := func(seen map[string]struct{}, dst *[]string, raw string) {
		val := strings.TrimSpace(raw)
		if val == "" {
			return
		}
		key := strings.ToLower(val)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		*dst = append(*dst, val)
	}

	var prefixes, triggers, bots, broadcasters []string
	seenPrefixes := make(map[string]struct{})
	seenTriggers := make(map[string]struct{})
	seenBots := make(map[string]struct{})
	seenBroadcasters := make(map[string]struct{})

	for _, p := range cfg.Platforms {
		if p.ReadRules.IgnorePrefixes {
			for _, pref := range p.ReadRules.IgnoredPrefixes {
				addUnique(seenPrefixes, &prefixes, pref)
			}
		}
		addUnique(seenPrefixes, &prefixes, p.ReadRules.Prefix)
		addUnique(seenBroadcasters, &broadcasters, p.AccountName)
	}
	for _, cmd := range cfg.Bot.Commands {
		addUnique(seenTriggers, &triggers, cmd.Trigger)
		for _, al := range cmd.Aliases {
			addUnique(seenTriggers, &triggers, al)
		}
	}
	for _, b := range cfg.Bots.CustomBots {
		addUnique(seenBots, &bots, b)
	}

	return &pluginv1.GetChatFilterConfigResponse{
		IgnoredPrefixes:     prefixes,
		BotCommandTriggers:  triggers,
		CustomBots:          bots,
		BroadcasterAccounts: broadcasters,
	}, nil
}

func (s *Session) handlePluginListSessions(ctx context.Context, req *pluginv1.ListSessionsRequest) (*pluginv1.ListSessionsResponse, error) {
	elog := s.EventLogger()
	if elog == nil {
		return nil, errors.New("event log unavailable")
	}
	sessions, err := elog.ListSessions(ctx, int(req.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ListSessionsResponse{
		Sessions: make([]*pluginv1.StreamSessionInfo, 0, len(sessions)),
	}
	for _, sess := range sessions {
		var endedMs int64
		if !sess.EndedAt.IsZero() {
			endedMs = sess.EndedAt.UnixMilli()
		}
		out.Sessions = append(out.Sessions, &pluginv1.StreamSessionInfo{
			Id:               sess.ID,
			StartedAtUnixMs:  sess.StartedAt.UnixMilli(),
			EndedAtUnixMs:    endedMs,
			Platforms:        sess.Platforms,
			Channels:         sess.Channels,
		})
	}
	return out, nil
}
