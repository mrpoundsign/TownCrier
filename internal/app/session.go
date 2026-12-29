package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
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
	"github.com/mrpoundsign/TownCrier/pkg/syncx"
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

type sttRecentChatter struct {
	name   string
	seenAt time.Time
}

const (
	sttRecentChatterTTL   = 15 * time.Minute
	sttRecentChatterLimit = 32
	sttRollingSpeechTTL   = 15 * time.Second
)

// Session coordinates application state, configuration, secrets, and subsystems.
type Session struct {
	mu       sync.RWMutex
	running  bool
	closed   atomic.Bool
	panicGen atomic.Uint64

	cfg     *config.Config
	secrets secrets.Store

	player     audio.Player
	engine     tts.Engine
	queue      *queue.Queue
	router     *chat.Router
	sanitizer  *chat.Sanitizer
	copypasta  *chat.CopypastaFilter
	bots         *bots.Matcher
	botCachePath string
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
	tiktokShareSeen   map[string]struct{}
	kickConnector     *kick.Connector
	kickOAuth         *kick.OAuthManager
	onKickStatus      func(status string, detail string)
	onEventDispatched func(event *chat.Event, voiceID string)
	onTTSModeState    func(mode string, speakingActive bool, userIdle bool)
	onVolumeChanged      func(vol float32)
	onOverlayLayoutChanged func()
	wsServer             *ws.Server
	pluginMgr         *pluginhost.Manager
	pluginLLMSemOnce  sync.Once
	pluginLLMSem      chan struct{}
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

	extraOutputsMu       sync.Mutex
	extraPlayers         map[string]*managedAudioOutput
	extraOutputsPanicked bool
	extraPlayerFactory   func(deviceID string) (audio.Player, error)

	streamMu                 sync.Mutex
	livePlatforms            map[string]string
	activeSessionID          int64
	lastEndedSessionID       int64
	lastSessionEndedAt       time.Time
	liveRunID                int64
	botTransitionMu          sync.Mutex
	lastBotStreamTouchUnix   atomic.Int64
	lastBotStreamAttemptUnix atomic.Int64
	liveBotBound             atomic.Bool
	pendingBotReset          atomic.Bool
	pendingBotOp             pendingBotTransitionKind
	pendingBotResetSID       int64
	pendingBotResetStartedAt time.Time
	pendingBotResetIdent     string
	pendingIdentDirty        atomic.Bool
	pendingIdentTokens       string
	pendingIdentSID          int64
	pendingIdentBaseIdent    string
	lastBotRetryAttemptUnix  atomic.Int64
	startedAt                time.Time
	configStore     config.Store
	configUpdateMu  sync.Mutex
	avatarStore     *AvatarStore

	heldMu          sync.Mutex
	heldMessages    []twitch.AutoModHoldEvent
	heldResolving   map[string]struct{}
	heldListeners   map[uint64]func()
	heldSubSeq      atomic.Uint64
	deletedMsgIDs          map[string]struct{}
	deletedMsgRing         []string
	deletedMsgPos          int
	bannedUserCutoffs      map[string]userModerationCutoff
	bannedUserRing         []string
	bannedUserPos          int
	clearedPlatformCutoffs map[string]time.Time

	ephemeralOverlayMu   sync.Mutex
	ephemeralOverlaySubs map[uint64]func(*eventlog.Entry, bool)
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
	sttUttCh         chan sttUtterance
	sttRefineCh      chan sttRefineJob
	sttPartialCh     chan []float32
	sttStopCh        chan struct{}
	sttWg            sync.WaitGroup
	sttLogCoalescer  *sttLogCoalescer
	sttNowFunc       func() time.Time
	sttSpeaking      atomic.Bool
	sttOverlaySpeaking     atomic.Bool
	sttTranscribing        atomic.Bool
	sttLastDecodeMs        atomic.Int64
	sttSeq                 atomic.Uint64
	sttUttGen              atomic.Uint64
	obsMuteSyncGen         atomic.Uint64
	obsMuteSyncMu          sync.Mutex
	obsMuteSyncCancel      context.CancelFunc
	lastOBSMuteSyncKey     string
	eventDispatchFIFO      syncx.FIFO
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
	sttRecentSpeechText    string
	sttRecentSpeechAt      time.Time
	sttChattersMu          sync.Mutex
	sttRecentChatters      []sttRecentChatter

	notifyMu      sync.RWMutex
	notifyHandler func(title, body string)
	promptMu      sync.RWMutex
	promptHandler func(ctx context.Context, title, prompt, defaultVal string) (string, bool)
	botDataDir     string
	pluginMediaDir string
	pluginMediaMu  sync.RWMutex
	pluginMediaMem map[string]pluginMediaEntry

	remoteMu       sync.RWMutex
	remoteClient   *remote.Client
	remoteUnsub    func()
	onRemoteStatus map[uint64]func(connected bool, info remote.InfoResponse, lastErr string)
	remoteSubSeq   atomic.Uint64

	disableAutoNetworkProbes  bool
	ephemeralDefaultPorts     bool
	syncVoiceSubtitlesInPlace bool
}

// SessionOption configures optional overrides on a newly constructed Session.
type SessionOption func(*Session)

// WithAutoNetworkProbes controls whether Session performs automatic background outbound
// probes (bot list auto-update, Kick avatar fallback lookup, remote EnsureModels sync,
// Streamer.bot bridge auto-connect, and Silero VAD auto-download).
func WithAutoNetworkProbes(enabled bool) SessionOption {
	return func(s *Session) {
		s.disableAutoNetworkProbes = !enabled
	}
}

// WithEphemeralDefaultPorts controls whether default WS/Streamer.bot listener ports bind
// to port 0 (or skip the dedicated default Streamer.bot listener) to avoid port collisions.
func WithEphemeralDefaultPorts(enabled bool) SessionOption {
	return func(s *Session) {
		s.ephemeralDefaultPorts = enabled
	}
}

// WithSyncVoiceSubtitles controls whether syncVoiceSubtitles executes inline on the caller
// goroutine instead of spawning a background goroutine.
func WithSyncVoiceSubtitles(enabled bool) SessionOption {
	return func(s *Session) {
		s.syncVoiceSubtitlesInPlace = enabled
	}
}

var (
	defaultSessionOptsMu sync.RWMutex
	defaultSessionOpts   []SessionOption
)

// SetDefaultSessionOptions sets package-level default SessionOptions applied to every
// subsequent NewSession call before any caller-supplied options.
func SetDefaultSessionOptions(opts ...SessionOption) {
	defaultSessionOptsMu.Lock()
	defaultSessionOpts = slices.Clone(opts)
	defaultSessionOptsMu.Unlock()
}

// NewSession creates an application session initialized with configuration, secret store, and config store.
func NewSession(cfg *config.Config, store secrets.Store, configStore config.Store, opts ...SessionOption) *Session {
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
	var botCachePath string
	if loc := strings.TrimSpace(configStore.Location()); loc != "" {
		cacheDir := filepath.Join(filepath.Dir(loc), "cache")
		trSvc.SetDiskCachePath(filepath.Join(cacheDir, "translations.json"))
		router.PronounCache().SetDiskCachePath(filepath.Join(cacheDir, "pronouns.json"))
		botCachePath = filepath.Join(cacheDir, "known_bots.json")
		if matcher != nil {
			if err := matcher.LoadCache(botCachePath); err != nil {
				log.Printf("bots: failed to load cached known bots: %v", err)
			}
		}
	}
	s := &Session{
		cfg:             cfgClone,
		secrets:         store,
		configStore:     configStore,
		router:          router,
		sanitizer:       sanitizer,
		copypasta:       chat.NewCopypastaFilter(),
		bots:            matcher,
		botCachePath:    botCachePath,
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
	s.queue.SetOnPanic(s.panicExtraAudioOutputs)
	s.queue.SetOnPanicCleared(s.resetPanicExtraAudioOutputs)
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
		func(entry *eventlog.Entry) {
			s.broadcastEphemeralOverlayTicker(entry)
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
	pluginWasmCacheDir := ""
	botDBPath := ":memory:"
	botDataDir := ""
	if loc := strings.TrimSpace(configStore.Location()); loc != "" && loc != "memory" {
		baseDir := filepath.Dir(loc)
		pluginBaseDir = filepath.Join(baseDir, "plugins")
		pluginKVPath = filepath.Join(pluginBaseDir, "plugins_kv.db")
		botDataDir = filepath.Join(baseDir, "bot-data")
		botDBPath = filepath.Join(baseDir, "bot_state.db")
	}
	avatarCacheDir := ""
	if cacheDir := config.StoreCacheDir(configStore); cacheDir != "" {
		pluginWasmCacheDir = filepath.Join(cacheDir, "wasm")
		avatarCacheDir = filepath.Join(cacheDir, "avatars")
	}
	s.avatarStore = NewAvatarStore(avatarCacheDir, nil)
	s.botDataDir = botDataDir
	if pluginBaseDir != "" {
		s.pluginMediaDir = filepath.Join(pluginBaseDir, "overlay-media")
	}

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
			SpeakTTSWithOptions: func(req bot.SpeakTTSRequest) error {
				return s.SpeakCustom(ws.SpeakRequest{
					Text:     req.Text,
					VoiceID:  req.VoiceID,
					Speed:    req.Speed,
					Pitch:    req.Pitch,
					HasPitch: req.HasPitch,
					Priority: req.Priority,
					Username: req.Username,
					OutputID: req.OutputID,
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
			SetOverlayObjectVisible: s.SetOverlayObjectVisible,
			IsOverlayObjectVisible:  s.IsOverlayObjectVisible,
			RunPluginAction: func(ctx context.Context, pluginUUID, actionID string, args *pluginv1.ActionArgs) (bool, *pluginv1.ActionArgs, error) {
				if s.pluginMgr == nil {
					return false, args, errors.New("plugin manager unavailable")
				}
				return s.pluginMgr.RunPluginAction(ctx, pluginUUID, actionID, args)
			},
			LookupPluginTriggerSamples: func(triggerID string) map[string]string {
				clean := strings.TrimSpace(triggerID)
				if clean == "" || s.pluginMgr == nil {
					return nil
				}
				for _, p := range s.pluginMgr.Plugins() {
					for _, td := range p.Triggers {
						if !strings.EqualFold(strings.TrimSpace(td.GetId()), clean) {
							continue
						}
						samples := make(map[string]string, len(td.GetArgs()))
						for _, arg := range td.GetArgs() {
							if k := strings.TrimSpace(arg.GetKey()); k != "" {
								samples[k] = arg.GetSample()
							}
						}
						return samples
					}
				}
				return nil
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
		WasmCacheDir:   pluginWasmCacheDir,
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
			OnPluginStopped: func(pluginUUID string) {
				if s.wsServer != nil {
					s.wsServer.ClearPluginEvents(pluginUUID)
				}
			},
			OnPluginStarted: func(pluginUUID string, instanceID uint64) {
				if s.wsServer != nil && s.wsServer.IsRunning() {
					s.wsServer.BroadcastPluginReloaded(pluginUUID, instanceID)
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
			OnPlatformAction: func(ctx context.Context, pluginUUID string, req *pluginv1.PlatformActionRequest) (*pluginv1.PlatformActionResponse, error) {
				return s.handlePluginPlatformAction(ctx, pluginUUID, req)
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
			OnLLMChat: func(ctx context.Context, _ string, req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
				return s.handlePluginLLMChat(ctx, req)
			},
			OnGetOverlayTheme: func(_ context.Context, _ string) (*pluginv1.GetOverlayThemeResponse, error) {
				var styleJSON string
				if cfg := s.ConfigSnapshot(); cfg != nil {
					styleJSON = cfg.WebSocket.OverlayStyleJSON
				}
				return &pluginv1.GetOverlayThemeResponse{
					CssVars: ws.ResolveHostThemeVars(styleJSON),
				}, nil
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
		s.pluginMgr.SetAvatarURLResolver(s.localOverlayAvatarURL)
		s.pluginMgr.SubscribeStatusChange(func() {
			s.syncMicMonitor(s.ConfigSnapshot())
			s.syncWSServer(s.ConfigSnapshot())
			if s.wsServer != nil && s.wsServer.IsRunning() {
				s.wsServer.BroadcastOverlayReload()
			}
		})
	}
	defaultSessionOptsMu.RLock()
	defOpts := slices.Clone(defaultSessionOpts)
	defaultSessionOptsMu.RUnlock()
	for _, opt := range defOpts {
		if opt != nil {
			opt(s)
		}
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if cfgClone.Bots.AutoUpdate && !s.disableAutoNetworkProbes {
		go func() {
			_, _, _ = s.CheckKnownBotsUpdate(context.Background())
		}()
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
	clear(s.tiktokShareSeen)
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
	if s.avatarStore != nil {
		s.avatarStore.StartMaintenance()
	}
	s.syncVoiceSubtitles(cfg)
	s.syncMicMonitor(cfg)
	s.migrateLegacyWebSocketAuthToken()
	s.syncWSServer(cfg)
	if s.pluginMgr != nil {
		_ = s.pluginMgr.Start()
	}
	if s.botEngine != nil {
		s.reconcileBotSessionVars()
		s.botEngine.Start()
	}
	s.syncStreamerBotCompat(cfg)
	s.syncOBSMuteSyncForce(cfg, true)
	s.startOAuthBackgroundRefresh()
	syncConnectors(
		cfg,
		starterIfNonNil(tw),
		starterIfNonNil(yt),
		starterIfNonNil(tt),
		starterIfNonNil(kk),
	)
	return nil
}

type backgroundRefresher interface {
	StartBackgroundRefresh()
	StopBackgroundRefresh()
}

func (s *Session) oauthRefreshers() []backgroundRefresher {
	s.mu.RLock()
	tw := s.twitchOAuth
	twBot := s.twitchBotOAuth
	kk := s.kickOAuth
	yt := s.youtubeOAuth
	s.mu.RUnlock()

	var out []backgroundRefresher
	if tw != nil {
		out = append(out, tw)
	}
	if twBot != nil {
		out = append(out, twBot)
	}
	if kk != nil {
		out = append(out, kk)
	}
	if yt != nil {
		out = append(out, yt)
	}
	return out
}

func (s *Session) startOAuthBackgroundRefresh() {
	for _, r := range s.oauthRefreshers() {
		r.StartBackgroundRefresh()
	}
}

func (s *Session) stopOAuthBackgroundRefresh() {
	for _, r := range s.oauthRefreshers() {
		r.StopBackgroundRefresh()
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
	clear(s.tiktokShareSeen)
	q := s.queue
	micMon := s.micMonitor
	tw := s.twitchConnector
	yt := s.youtubeConnector
	tt := s.tiktokConnector
	kk := s.kickConnector
	s.mu.Unlock()

	s.stopIdleMonitor()
	s.stopOAuthBackgroundRefresh()
	s.cancelOBSMuteSync()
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
	clear(s.tiktokShareSeen)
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
	s.cancelOBSMuteSync()
	if micMon != nil {
		micMon.Stop()
	}
	s.stopVoiceSubtitles()
	s.applyMicDucking()
	if wsSrv != nil {
		_ = wsSrv.Stop()
	}
	if s.avatarStore != nil {
		s.avatarStore.Close()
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
		syncConnectors(
			cfgSnap,
			starterIfNonNil(tw),
			starterIfNonNil(yt),
			starterIfNonNil(tt),
			starterIfNonNil(kk),
		)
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
	if !newCfg.Logging.Enabled || !newCfg.Logging.EffectiveLogSTT() {
		s.sealSTTLogCoalescer(false)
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
// SetAllowCSharpOAuthCredentials atomically persists and applies the high-risk opt-in
// allowing the Streamer.bot C# sidecar to read the live Twitch OAuth token.
// Persisting before reloading guarantees a save failure leaves both disk and memory unchanged.
func (s *Session) SetAllowCSharpOAuthCredentials(allow bool) error {
	return s.setAllowCSharpOAuthCredentials(allow, s.ReloadConfig)
}

func (s *Session) setAllowCSharpOAuthCredentials(allow bool, reloadFn func(*config.Config) error) error {
	s.configUpdateMu.Lock()
	defer s.configUpdateMu.Unlock()

	prev := s.Config()
	next := prev.Clone()
	next.Bot.StreamerBot.AllowCSharpOAuthCredentials = allow
	config.NormalizeBotAutomationConfig(&next.Bot)

	s.mu.RLock()
	cStore := s.configStore
	s.mu.RUnlock()
	if cStore != nil {
		if err := cStore.Save(next); err != nil {
			return fmt.Errorf("save config: %w", err)
		}
	}
	if err := reloadFn(next); err != nil {
		errs := []error{fmt.Errorf("reload config: %w", err)}
		if cStore != nil {
			if rbSaveErr := cStore.Save(prev); rbSaveErr != nil {
				errs = append(errs, fmt.Errorf("rollback saved config: %w", rbSaveErr))
			}
		}
		if rbErr := reloadFn(prev); rbErr != nil {
			errs = append(errs, fmt.Errorf("rollback in-memory config: %w", rbErr))
		}
		return errors.Join(errs...)
	}
	return nil
}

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
	s.configUpdateMu.Lock()
	defer s.configUpdateMu.Unlock()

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

// SaveTrayConfig persists desktop system tray preferences without triggering a full ReloadConfig.
func (s *Session) SaveTrayConfig(keepInTray, startMinimized bool) error {
	s.configUpdateMu.Lock()
	defer s.configUpdateMu.Unlock()

	s.mu.RLock()
	if s.cfg == nil {
		s.mu.RUnlock()
		return nil
	}
	if s.cfg.Tray.EffectiveKeepInTrayOnClose() == keepInTray && s.cfg.Tray.StartMinimizedToTray == startMinimized {
		s.mu.RUnlock()
		return nil
	}
	cfgCopy := s.cfg.Clone()
	cStore := s.configStore
	s.mu.RUnlock()

	cfgCopy.Tray.SetKeepInTrayOnClose(keepInTray)
	cfgCopy.Tray.StartMinimizedToTray = startMinimized
	if cStore != nil {
		if err := cStore.Save(cfgCopy); err != nil {
			return fmt.Errorf("save tray config: %w", err)
		}
	}

	s.mu.Lock()
	if s.cfg != nil {
		updated := s.cfg.Clone()
		updated.Tray.SetKeepInTrayOnClose(keepInTray)
		updated.Tray.StartMinimizedToTray = startMinimized
		s.cfg = updated
	}
	s.mu.Unlock()
	return nil
}

type platformStarter interface {
	Start(target string) error
	Stop() error
}

func starterIfNonNil[T interface {
	~*twitch.Connector | ~*youtube.Connector | ~*tiktok.Connector | ~*kick.Connector
	platformStarter
}](v T) platformStarter {
	if v == nil {
		return nil
	}
	return v
}

func syncPlatformConnector(conn platformStarter, enabled bool, target string, allowEmpty, stopOnStartErr bool) {
	if conn == nil {
		return
	}
	if enabled && (allowEmpty || target != "") {
		if err := conn.Start(target); err != nil && stopOnStartErr {
			_ = conn.Stop()
		}
		return
	}
	_ = conn.Stop()
}

func syncConnectors(cfg *config.Config, tw, ytConn, ttConn, kkConn platformStarter) {
	if cfg == nil {
		return
	}
	twCfg, twOK := cfg.Platforms["twitch"]
	syncPlatformConnector(tw, twOK && twCfg.Enabled, twCfg.AccountName, false, false)

	ytCfg, ytOK := cfg.Platforms["youtube"]
	syncPlatformConnector(ytConn, ytOK && ytCfg.Enabled, ytCfg.AccountName, true, true)

	ttCfg, ttOK := cfg.Platforms["tiktok"]
	syncPlatformConnector(ttConn, ttOK && ttCfg.Enabled, ttCfg.AccountName, false, false)

	kkCfg, kkOK := cfg.Platforms["kick"]
	syncPlatformConnector(kkConn, kkOK && kkCfg.Enabled, kkCfg.AccountName, false, false)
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
	cfg := s.ConfigSnapshot()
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
	cfg := s.ConfigSnapshot()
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

func (s *Session) emitEventDispatched(event *chat.Event, rawText string, rawEmotes []chat.EmoteSpan, voiceID string) {
	s.mu.RLock()
	onDispatched := s.onEventDispatched
	if onDispatched != nil {
		evCopy := *event
		if rawText != "" {
			evCopy.Text = rawText
		}
		evCopy.EmoteSpans = rawEmotes
		s.eventDispatchFIFO.Enqueue(func() {
			onDispatched(&evCopy, voiceID)
		})
	}
	s.mu.RUnlock()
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

// CheckKnownBotsUpdate fetches the latest known-bots list from GitHub and updates the matcher in-place.
func (s *Session) CheckKnownBotsUpdate(ctx context.Context) (bool, int, error) {
	if s.bots == nil {
		return false, 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	updated, ver, err := s.bots.CheckAndUpdate(ctx, bots.DefaultKnownBotsURL, s.botCachePath, nil)
	if err != nil {
		log.Printf("bots: known bots auto-update failed: %v", err)
		return updated, ver, err
	}
	if updated {
		log.Printf("bots: updated known bots list to v%d", ver)
	}
	return updated, ver, nil
}

// SetEventLogger attaches or updates the structured event log manager.
func (s *Session) SetEventLogger(mgr *eventlog.Manager) {
	s.mu.Lock()
	prev := s.eventLog
	s.eventLog = mgr
	cfg := s.cfg.Clone()
	coalescer := s.sttLogCoalescer
	s.mu.Unlock()

	if prev != nil && prev != mgr {
		prev.SetReplaceGuard(nil)
	}
	if coalescer != nil && prev != mgr {
		coalescer.Seal(false)
		coalescer.dbEpoch.Add(1)
	}

	if mgr != nil {
		mgr.SetReplaceGuard(s.ensureSTTLogCoalescer().SealAndRunErr)
	}
	if mgr != nil && cfg != nil {
		mgr.SetEnabled(cfg.Logging.Enabled)
		mgr.SetRetentionPolicy(eventlog.RetentionPolicy{
			ChatRetentionDays:  cfg.Logging.ChatRetentionDays,
			EventRetentionDays: cfg.Logging.EventRetentionDays,
		})
	}

	s.botTransitionMu.Lock()
	defer s.botTransitionMu.Unlock()

	needsFreshReset := s.pendingBotReset.Load() && s.pendingBotOp == pendingBotStartReset
	var startedNew bool
	var activeSID int64
	var activeStartedAt time.Time
	var liveIdent string
	if mgr != nil && mgr.IsEnabled() {
		s.streamMu.Lock()
		if len(s.livePlatforms) > 0 && s.activeSessionID == 0 {
			now := time.Now().UTC()
			for p, ch := range s.livePlatforms {
				if s.activeSessionID == 0 {
					var (
						sid       int64
						startedAt time.Time
						isNew     bool
					)
					if needsFreshReset {
						if sess, err := mgr.StartSession(context.Background(), now, p, ch); err == nil && sess != nil && sess.ID > 0 {
							sid = sess.ID
							startedAt = sess.StartedAt
							if startedAt.IsZero() {
								startedAt = now
							}
							isNew = true
						}
					} else {
						sid, startedAt, isNew = s.resumeOrStartEventLogSessionLocked(mgr, now, p, ch)
					}
					if sid > 0 {
						s.activeSessionID = sid
						s.lastEndedSessionID = 0
						activeSID = sid
						activeStartedAt = startedAt
						startedNew = isNew
					}
				} else {
					_ = mgr.AddSessionPlatform(context.Background(), s.activeSessionID, p, ch)
				}
			}
		}
		liveIdent = s.currentStreamIdentityLocked()
		s.streamMu.Unlock()
	}
	switch {
	case activeSID > 0 && needsFreshReset:
		if s.router != nil {
			s.router.ResetChatterVoices()
		}
		if s.applyStreamStartResetLocked(activeSID, activeStartedAt, liveIdent) && s.wsServer != nil && s.wsServer.IsRunning() {
			s.wsServer.BroadcastOverlayChatReload(activeSID)
		}
	case activeSID > 0 && (s.liveBotBound.Load() || s.pendingBotOp == pendingBotBind):
		// Stream was already live without an event-log ID: bind the attached session row (new or reopened) to the active run without wiping live session vars.
		if startedNew && s.router != nil {
			s.router.ResetChatterVoices()
		}
		if s.applyBindStreamSessionLocked(activeSID, activeStartedAt, liveIdent) && s.wsServer != nil && s.wsServer.IsRunning() {
			s.wsServer.BroadcastOverlayChatReload(activeSID)
		}
	case startedNew && activeSID > 0:
		if s.router != nil {
			s.router.ResetChatterVoices()
			s.router.ResetChatterPositions()
		}
		if s.applyStreamStartResetLocked(activeSID, activeStartedAt, liveIdent) && s.wsServer != nil && s.wsServer.IsRunning() {
			s.wsServer.BroadcastOverlayChatReload(activeSID)
		}
	case activeSID > 0:
		if s.applyStreamResumeLocked(activeSID, activeStartedAt, liveIdent) && s.wsServer != nil && s.wsServer.IsRunning() {
			s.wsServer.BroadcastOverlayChatReload(activeSID)
		}
	default:
		s.reconcileBotSessionVarsLocked()
	}
}

func (s *Session) sessionResumeWindow() time.Duration {
	resumeMinutes := 60
	if cfg := s.ConfigSnapshot(); cfg != nil && cfg.Logging.SessionResumeWindowMinutes > 0 {
		resumeMinutes = cfg.Logging.SessionResumeWindowMinutes
	}
	return time.Duration(resumeMinutes) * time.Minute
}

func (s *Session) currentStreamIdentityLocked() string {
	var parts []string
	for p, ch := range s.livePlatforms {
		if tok := bot.NormalizeStreamIdentity(p, ch); tok != "" {
			parts = append(parts, tok)
		}
	}
	return bot.MergeStreamIdentities("", parts...)
}

type pendingBotTransitionKind uint8

const (
	pendingBotNone pendingBotTransitionKind = iota
	pendingBotStartReset
	pendingBotBind
	pendingBotResume
)

func (s *Session) clearPendingBotResetLocked() {
	s.pendingBotReset.Store(false)
	s.pendingBotOp = pendingBotNone
	s.pendingBotResetSID = 0
	s.pendingBotResetStartedAt = time.Time{}
	s.pendingBotResetIdent = ""
	if !s.pendingIdentDirty.Load() {
		s.lastBotRetryAttemptUnix.Store(0)
	}
}

func (s *Session) clearPendingIdentLocked() {
	s.pendingIdentDirty.Store(false)
	s.pendingIdentTokens = ""
	s.pendingIdentSID = 0
	s.pendingIdentBaseIdent = ""
	if !s.pendingBotReset.Load() {
		s.lastBotRetryAttemptUnix.Store(0)
	}
}

func (s *Session) bufferPendingIdentityLocked(tokens string) {
	if !s.pendingIdentDirty.Load() {
		s.pendingIdentSID = s.ActiveSessionID()
		if s.botEngine != nil && s.botEngine.Store() != nil {
			s.pendingIdentBaseIdent = s.botEngine.Store().StreamIdentity()
		} else {
			s.pendingIdentBaseIdent = ""
		}
	}
	s.pendingIdentTokens = bot.MergeStreamIdentities(s.pendingIdentTokens, tokens)
	s.pendingIdentDirty.Store(true)
}

func (s *Session) recordPendingBotResetLocked(op pendingBotTransitionKind, sid int64, startedAt time.Time, ident string) {
	if merged := bot.MergeStreamIdentities(s.pendingBotResetIdent, ident, s.pendingIdentTokens); merged != "" {
		ident = merged
	}
	s.clearPendingIdentLocked()
	s.pendingBotOp = op
	s.pendingBotResetSID = sid
	s.pendingBotResetStartedAt = startedAt
	s.pendingBotResetIdent = ident
	s.lastBotRetryAttemptUnix.Store(time.Now().UTC().Unix())
	s.pendingBotReset.Store(true)
}

func (s *Session) flushPendingIdentityLocked(now time.Time, force bool) bool {
	if !s.pendingIdentDirty.Load() {
		return true
	}
	if s.botEngine == nil || s.botEngine.Store() == nil || (!force && !s.IsStreamLive()) {
		s.clearPendingIdentLocked()
		return true
	}
	nowUnix := now.Unix()
	if !force && nowUnix-s.lastBotRetryAttemptUnix.Load() < 5 {
		return false
	}
	st := s.botEngine.Store()
	merged := bot.MergeStreamIdentities(st.StreamIdentity(), s.pendingIdentTokens)
	if merged == "" {
		s.clearPendingIdentLocked()
		return true
	}
	if err := st.SetStreamIdentity(merged); err != nil {
		s.lastBotRetryAttemptUnix.Store(nowUnix)
		return false
	}
	s.clearPendingIdentLocked()
	return true
}

func (s *Session) applyStreamStartResetLocked(sid int64, startedAt time.Time, ident string) bool {
	s.clearPendingIdentLocked()
	s.liveBotBound.Store(false)
	if s.botEngine == nil {
		s.clearPendingBotResetLocked()
		return true
	}
	if err := s.botEngine.OnStreamSessionStarted(sid, startedAt, ident); err != nil {
		s.pendingBotResetIdent = ""
		s.recordPendingBotResetLocked(pendingBotStartReset, sid, startedAt, ident)
		return false
	}
	s.clearPendingBotResetLocked()
	s.liveBotBound.Store(true)
	nowUnix := time.Now().UTC().Unix()
	s.lastBotStreamTouchUnix.Store(nowUnix)
	s.lastBotStreamAttemptUnix.Store(nowUnix)
	return true
}

func (s *Session) applyBindStreamSessionLocked(sid int64, startedAt time.Time, ident string) bool {
	if s.botEngine == nil {
		s.clearPendingBotResetLocked()
		s.clearPendingIdentLocked()
		return true
	}
	if err := s.botEngine.BindStreamSession(sid, startedAt, ident); err != nil {
		s.recordPendingBotResetLocked(pendingBotBind, sid, startedAt, ident)
		return false
	}
	s.clearPendingBotResetLocked()
	s.liveBotBound.Store(true)
	if s.pendingIdentDirty.Load() && s.pendingIdentBaseIdent != "" && !bot.StreamIdentityMatchesAny(s.pendingIdentBaseIdent, ident) {
		s.clearPendingIdentLocked()
	}
	now := time.Now().UTC()
	s.flushPendingIdentityLocked(now, true)
	nowUnix := now.Unix()
	s.lastBotStreamTouchUnix.Store(nowUnix)
	s.lastBotStreamAttemptUnix.Store(nowUnix)
	return true
}

func (s *Session) applyStreamResumeLocked(sid int64, startedAt time.Time, ident string) bool {
	s.liveBotBound.Store(false)
	if s.botEngine == nil {
		s.clearPendingBotResetLocked()
		s.clearPendingIdentLocked()
		return true
	}
	if err := s.botEngine.OnStreamSessionResumed(sid, startedAt, ident); err != nil {
		log.Printf("[Session] Warning: failed to bind resumed bot session #%d: %v", sid, err)
		s.recordPendingBotResetLocked(pendingBotResume, sid, startedAt, ident)
		return false
	}
	s.clearPendingBotResetLocked()
	s.liveBotBound.Store(true)
	if s.pendingIdentDirty.Load() && (s.pendingIdentSID != sid || (s.pendingIdentBaseIdent != "" && !bot.StreamIdentityMatchesAny(s.pendingIdentBaseIdent, ident))) {
		s.clearPendingIdentLocked()
	}
	now := time.Now().UTC()
	s.flushPendingIdentityLocked(now, true)
	nowUnix := now.Unix()
	s.lastBotStreamTouchUnix.Store(nowUnix)
	s.lastBotStreamAttemptUnix.Store(nowUnix)
	return true
}

func (s *Session) retryPendingBotTransitionLocked(now time.Time) bool {
	if !s.pendingBotReset.Load() {
		return true
	}
	if !s.IsStreamLive() || s.botEngine == nil {
		s.clearPendingBotResetLocked()
		return true
	}
	nowUnix := now.Unix()
	if nowUnix-s.lastBotRetryAttemptUnix.Load() < 5 {
		return false
	}
	s.lastBotRetryAttemptUnix.Store(nowUnix)
	s.streamMu.Lock()
	liveIdent := s.currentStreamIdentityLocked()
	s.streamMu.Unlock()
	ident := bot.MergeStreamIdentities(s.pendingBotResetIdent, liveIdent)
	op := s.pendingBotOp
	sid := s.pendingBotResetSID
	startedAt := s.pendingBotResetStartedAt

	var err error
	switch op {
	case pendingBotStartReset:
		err = s.botEngine.OnStreamSessionStarted(sid, startedAt, ident)
	case pendingBotBind:
		err = s.botEngine.BindStreamSession(sid, startedAt, ident)
	case pendingBotResume:
		err = s.botEngine.OnStreamSessionResumed(sid, startedAt, ident)
	default:
		s.clearPendingBotResetLocked()
		return true
	}
	if err != nil {
		s.pendingBotResetIdent = ident
		return false
	}
	s.clearPendingBotResetLocked()
	s.liveBotBound.Store(true)
	if s.pendingIdentDirty.Load() && (s.pendingIdentSID != sid || (s.pendingIdentBaseIdent != "" && !bot.StreamIdentityMatchesAny(s.pendingIdentBaseIdent, ident))) {
		s.clearPendingIdentLocked()
	}
	s.flushPendingIdentityLocked(now, true)
	s.lastBotStreamTouchUnix.Store(nowUnix)
	s.lastBotStreamAttemptUnix.Store(nowUnix)
	if (op == pendingBotStartReset || op == pendingBotResume || sid > 0) && s.wsServer != nil && s.wsServer.IsRunning() {
		s.wsServer.BroadcastOverlayChatReload(sid)
	}
	return true
}

func (s *Session) touchBotStreamActivityThrottledLocked(now time.Time) {
	if s.pendingBotReset.Load() && !s.retryPendingBotTransitionLocked(now) {
		return
	}
	if s.pendingIdentDirty.Load() {
		s.flushPendingIdentityLocked(now, false)
	}
	if s.botEngine == nil || !s.IsStreamLive() || !s.liveBotBound.Load() {
		return
	}
	nowUnix := now.Unix()
	lastSuccess := s.lastBotStreamTouchUnix.Load()
	if nowUnix-lastSuccess < 60 {
		return
	}
	lastAttempt := s.lastBotStreamAttemptUnix.Load()
	if nowUnix-lastAttempt < 5 {
		return
	}
	if !s.lastBotStreamAttemptUnix.CompareAndSwap(lastAttempt, nowUnix) {
		return
	}
	if err := s.botEngine.TouchStreamActivity(now); err == nil {
		s.lastBotStreamTouchUnix.Store(nowUnix)
	}
}

func (s *Session) touchBotStreamActivityThrottled() {
	if s.botEngine == nil || !s.IsStreamLive() {
		return
	}
	now := time.Now().UTC()
	nowUnix := now.Unix()
	pendingReset := s.pendingBotReset.Load()
	pendingIdent := s.pendingIdentDirty.Load()
	retryDue := (pendingReset || pendingIdent) && nowUnix-s.lastBotRetryAttemptUnix.Load() >= 5
	touchDue := !pendingReset && s.liveBotBound.Load() && nowUnix-s.lastBotStreamTouchUnix.Load() >= 60 && nowUnix-s.lastBotStreamAttemptUnix.Load() >= 5
	if !retryDue && !touchDue {
		return
	}
	s.botTransitionMu.Lock()
	defer s.botTransitionMu.Unlock()
	s.touchBotStreamActivityThrottledLocked(now)
}

func (s *Session) reconcileBotSessionVars() {
	s.botTransitionMu.Lock()
	defer s.botTransitionMu.Unlock()
	s.reconcileBotSessionVarsLocked()
}

func (s *Session) reconcileBotSessionVarsLocked() {
	if s.botEngine == nil || s.IsStreamLive() {
		return
	}
	elog := s.EventLogger()
	resumeWindow := s.sessionResumeWindow()
	if elog != nil && elog.IsEnabled() {
		latestSess, lastActive, err := elog.LatestSessionLastActive(context.Background())
		if err != nil {
			s.botEngine.ReconcileSessionVars(false, 0, time.Time{}, time.Time{}, resumeWindow)
			return
		}
		var latestID int64
		var latestStartedAt time.Time
		if latestSess != nil {
			latestID = latestSess.ID
			latestStartedAt = latestSess.StartedAt
		}
		s.botEngine.ReconcileSessionVars(true, latestID, latestStartedAt, lastActive, resumeWindow)
		return
	}
	s.botEngine.ReconcileSessionVars(false, 0, time.Time{}, time.Time{}, resumeWindow)
}

func sessionMatchesPlatformChannel(sess *eventlog.StreamSession, storedIdent, platform, channel string) bool {
	if storedIdent != "" {
		return bot.StreamIdentityMatches(storedIdent, platform, channel)
	}
	if sess == nil || len(sess.Platforms) != 1 || len(sess.Channels) > 1 {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(sess.Platforms[0]), strings.TrimSpace(platform)) {
		return false
	}
	if len(sess.Channels) == 0 {
		return strings.TrimSpace(channel) == ""
	}
	sessChan := strings.TrimSpace(sess.Channels[0])
	if sessChan == "" {
		return strings.TrimSpace(channel) == ""
	}
	cand := bot.NormalizeStreamIdentity(platform, channel)
	return bot.NormalizeStreamIdentity(platform, sessChan) == cand
}

func (s *Session) effectiveEventLogLastActive(latestSess *eventlog.StreamSession, lastActive time.Time, platform, channel string) time.Time {
	if latestSess == nil || s.botEngine == nil || s.botEngine.Store() == nil {
		return lastActive
	}
	if s.pendingBotReset.Load() && s.pendingBotOp == pendingBotStartReset {
		return lastActive
	}
	st := s.botEngine.Store()
	if st.SessionID() == latestSess.ID &&
		!bot.SessionBindingMismatched(st.SessionID(), st.SessionStartedAt(), latestSess.ID, latestSess.StartedAt) &&
		sessionMatchesPlatformChannel(latestSess, st.StreamIdentity(), platform, channel) {
		if hb := st.StreamLastLive(); !hb.IsZero() && hb.After(lastActive) {
			return hb
		}
	}
	return lastActive
}

func (s *Session) resumeOrStartEventLogSessionLocked(elog *eventlog.Manager, now time.Time, platform, channel string) (sessionID int64, startedAt time.Time, startedNew bool) {
	if elog == nil {
		return 0, time.Time{}, false
	}
	resumeWindow := s.sessionResumeWindow()
	latestSess, lastActive, err := elog.LatestSessionLastActive(context.Background())
	effectiveLastActive := s.effectiveEventLogLastActive(latestSess, lastActive, platform, channel)
	if err == nil && latestSess != nil && !effectiveLastActive.IsZero() && now.Sub(effectiveLastActive) <= resumeWindow {
		if resErr := elog.ResumeSession(context.Background(), latestSess.ID, platform, channel); resErr == nil {
			log.Printf("[Session] Resumed stream session #%d (%s:%s, last active was %v ago)", latestSess.ID, platform, channel, now.Sub(effectiveLastActive).Round(time.Second))
			return latestSess.ID, latestSess.StartedAt, false
		}
	} else if latestSess != nil && latestSess.EndedAt.IsZero() {
		// Cleanly close dangling unclosed session from a previous crash older than resumeWindow
		_ = elog.EndSession(context.Background(), latestSess.ID, effectiveLastActive)
		log.Printf("[Session] Closed unclosed stream session #%d from previous crash", latestSess.ID)
	}

	sess, err := elog.StartSession(context.Background(), now, platform, channel)
	if err == nil && sess != nil && sess.ID > 0 {
		log.Printf("[Session] Started stream session #%d (%s:%s)", sess.ID, platform, channel)
		started := sess.StartedAt
		if started.IsZero() {
			started = now
		}
		return sess.ID, started, true
	}
	return 0, time.Time{}, false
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
		cfg := s.ConfigSnapshot()
		if pCfg, ok := cfg.Platforms[platform]; ok {
			channel = pCfg.AccountName
		}
	}

	elog := s.EventLogger()
	elogActive := elog != nil && elog.IsEnabled()

	s.botTransitionMu.Lock()
	defer s.botTransitionMu.Unlock()

	var prevSessionID, newSessionID, effectiveOnlineID, endedSessionID int64
	var sessionStartedAt time.Time
	var allLiveIdent, mergeIdent string
	var resumedStreamSession, bindExistingRun, wentOffline, touchQuietLive bool
	startedNewStreamSession := func() bool {
		s.streamMu.Lock()
		defer s.streamMu.Unlock()
		prevSessionID = s.activeSessionID
		defer func() {
			newSessionID = s.activeSessionID
			effectiveOnlineID = s.activeSessionID
			if effectiveOnlineID == 0 {
				effectiveOnlineID = s.liveRunID
			}
			allLiveIdent = s.currentStreamIdentityLocked()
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
			if alreadyLive && prevChan == channel && (s.activeSessionID > 0 || !elogActive) {
				touchQuietLive = true
				return false
			}
			now := time.Now().UTC()
			ident := bot.NormalizeStreamIdentity(platform, channel)
			if !elogActive {
				if !wasOffline {
					mergeIdent = ident
					return false
				}
				if s.botEngine != nil && s.botEngine.Store() != nil {
					st := s.botEngine.Store()
					lastLive := st.StreamLastLive()
					storedIdent := st.StreamIdentity()
					if !lastLive.IsZero() && now.Sub(lastLive) <= s.sessionResumeWindow() && (storedIdent == "" || bot.StreamIdentityMatches(storedIdent, platform, channel)) {
						resumedStreamSession = true
						return false
					}
				}
				return true
			}
			if s.activeSessionID == 0 {
				needsFreshReset := s.pendingBotReset.Load() && s.pendingBotOp == pendingBotStartReset
				var (
					sid        int64
					startedAt  time.Time
					startedNew bool
				)
				if needsFreshReset {
					if sess, err := elog.StartSession(context.Background(), now, platform, channel); err == nil && sess != nil && sess.ID > 0 {
						sid = sess.ID
						startedAt = sess.StartedAt
						if startedAt.IsZero() {
							startedAt = now
						}
						startedNew = true
					}
				} else {
					sid, startedAt, startedNew = s.resumeOrStartEventLogSessionLocked(elog, now, platform, channel)
				}
				s.activeSessionID = sid
				if sid > 0 {
					s.lastEndedSessionID = 0
				}
				sessionStartedAt = startedAt

				for otherPlat, otherChan := range s.livePlatforms {
					if otherPlat != platform && s.activeSessionID > 0 {
						_ = elog.AddSessionPlatform(context.Background(), s.activeSessionID, otherPlat, otherChan)
					}
				}
				if sid > 0 {
					if !wasOffline && !needsFreshReset && (s.liveBotBound.Load() || s.pendingBotOp == pendingBotBind) {
						bindExistingRun = true
						return false
					}
					if !startedNew {
						resumedStreamSession = true
					}
				}
				return startedNew
			}
			_ = elog.AddSessionPlatform(context.Background(), s.activeSessionID, platform, channel)
			mergeIdent = ident
			return false
		}

		if _, exists := s.livePlatforms[platform]; !exists {
			return false
		}
		delete(s.livePlatforms, platform)
		if len(s.livePlatforms) == 0 {
			s.liveRunID = 0
			wentOffline = true
			if s.activeSessionID > 0 {
				sid := s.activeSessionID
				s.activeSessionID = 0
				s.lastEndedSessionID = sid
				s.lastSessionEndedAt = time.Now().UTC()
				endedSessionID = sid
				if elog != nil {
					_ = elog.EndSession(context.Background(), sid, time.Now().UTC())
					log.Printf("[Session] Ended stream session #%d (all platforms offline)", sid)
				}
			}
		}
		return false
	}()

	if touchQuietLive {
		s.touchBotStreamActivityThrottledLocked(time.Now().UTC())
	}

	if mergeIdent != "" {
		if s.pendingBotReset.Load() {
			s.pendingBotResetIdent = bot.MergeStreamIdentities(s.pendingBotResetIdent, mergeIdent)
		} else if s.botEngine != nil && s.botEngine.Store() != nil {
			s.bufferPendingIdentityLocked(mergeIdent)
			s.flushPendingIdentityLocked(time.Now().UTC(), true)
		}
	}

	if wentOffline {
		wasBotBound := s.liveBotBound.Swap(false)
		hadPendingBinding := s.pendingBotReset.Load() && s.pendingBotOp != pendingBotBind
		if s.pendingBotReset.Load() && s.pendingBotOp == pendingBotBind && s.pendingBotResetIdent != "" {
			s.bufferPendingIdentityLocked(s.pendingBotResetIdent)
		}
		s.clearPendingBotResetLocked()
		if wasBotBound && !hadPendingBinding {
			now := time.Now().UTC()
			if s.flushPendingIdentityLocked(now, true) && s.botEngine != nil {
				if err := s.botEngine.TouchStreamActivity(now); err == nil {
					nowUnix := now.Unix()
					s.lastBotStreamTouchUnix.Store(nowUnix)
					s.lastBotStreamAttemptUnix.Store(nowUnix)
				}
			}
		} else {
			s.clearPendingIdentLocked()
		}
	}

	if endedSessionID > 0 && s.pluginMgr != nil {
		s.pluginMgr.DispatchStreamEventWithState(&chat.Event{
			Kind:     "stream_offline",
			Platform: platform,
			Channel:  channel,
		}, endedSessionID, false)
	}

	resetCommitted := true
	switch {
	case startedNewStreamSession:
		if s.router != nil {
			s.router.ResetChatterVoices()
			s.router.ResetChatterPositions()
		}
		s.resetTikTokShareSeen()
		resetCommitted = s.applyStreamStartResetLocked(newSessionID, sessionStartedAt, allLiveIdent)
	case bindExistingRun:
		resetCommitted = s.applyBindStreamSessionLocked(newSessionID, sessionStartedAt, allLiveIdent)
	case resumedStreamSession:
		resetCommitted = s.applyStreamResumeLocked(newSessionID, sessionStartedAt, allLiveIdent)
	}
	if (startedNewStreamSession || resumedStreamSession) && effectiveOnlineID > 0 && s.pluginMgr != nil {
		s.pluginMgr.DispatchStreamEventWithState(&chat.Event{
			Kind:      "stream_online",
			Platform:  platform,
			Channel:   channel,
			Timestamp: time.Now().UTC(),
		}, effectiveOnlineID, true)
	}
	if resetCommitted && (startedNewStreamSession || bindExistingRun || (newSessionID > 0 && newSessionID != prevSessionID)) && s.wsServer != nil && s.wsServer.IsRunning() {
		s.wsServer.BroadcastOverlayChatReload(newSessionID)
	}
}

func (s *Session) endActiveStreamSession() {
	if s.router != nil {
		s.router.ResetSpeaker()
	}
	elog := s.EventLogger()
	s.botTransitionMu.Lock()
	defer s.botTransitionMu.Unlock()

	s.streamMu.Lock()
	sid := s.activeSessionID
	wasLive := len(s.livePlatforms) > 0 || sid > 0
	if sid > 0 {
		s.lastEndedSessionID = sid
		s.lastSessionEndedAt = time.Now().UTC()
	}
	s.activeSessionID = 0
	s.liveRunID = 0
	clear(s.livePlatforms)
	s.streamMu.Unlock()

	wasBotBound := s.liveBotBound.Swap(false)
	hadPendingBinding := s.pendingBotReset.Load() && s.pendingBotOp != pendingBotBind
	if s.pendingBotReset.Load() && s.pendingBotOp == pendingBotBind && s.pendingBotResetIdent != "" {
		s.bufferPendingIdentityLocked(s.pendingBotResetIdent)
	}
	s.clearPendingBotResetLocked()
	if wasLive && wasBotBound && !hadPendingBinding {
		now := time.Now().UTC()
		flushed := s.flushPendingIdentityLocked(now, true)
		s.clearPendingIdentLocked()
		if flushed && s.botEngine != nil {
			if err := s.botEngine.TouchStreamActivity(now); err == nil {
				nowUnix := now.Unix()
				s.lastBotStreamTouchUnix.Store(nowUnix)
				s.lastBotStreamAttemptUnix.Store(nowUnix)
			}
		}
	} else {
		s.clearPendingIdentLocked()
	}

	if sid > 0 && elog != nil {
		_ = elog.EndSession(context.Background(), sid, time.Now().UTC())
		log.Printf("[Session] Ended stream session #%d on shutdown", sid)
	}
}

// DetectLiveStatus queries enabled streaming platforms concurrently to determine if any broadcast is currently live.
// If any platform is detected as live, its stream state is updated and the corresponding session is started or resumed.
func (s *Session) DetectLiveStatus(ctx context.Context) {
	cfg := s.ConfigSnapshot()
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
	} else {
		s.panicGen.Add(1)
		if p := s.Player(); p != nil {
			p.PanicStop()
		}
		s.panicExtraAudioOutputs()
	}
	s.ClearVoiceSubtitles()
}

// ClearPanic unlatches Panic Mode and resumes speech processing.
func (s *Session) ClearPanic() {
	if s.router != nil {
		s.router.ResetSpeaker()
	}
	if s.queue != nil {
		s.queue.ClearPanic()
	} else {
		if p := s.Player(); p != nil {
			p.ResetPanic()
		}
		s.resetPanicExtraAudioOutputs()
	}
}

// TogglePanic toggles Emergency Panic Mute mode on or off, returning the new panicked state.
func (s *Session) TogglePanic() bool {
	if s.router != nil {
		s.router.ResetSpeaker()
	}
	if s.queue == nil {
		return false
	}
	panicked := s.queue.TogglePanic()
	if panicked {
		s.ClearVoiceSubtitles()
		if s.botEngine != nil {
			s.botEngine.ClearQueues()
		}
	}
	return panicked
}

func (s *Session) panicEpoch() uint64 {
	if s.queue != nil {
		return s.queue.PanicEpoch()
	}
	return s.panicGen.Load()
}

// IsPanicked returns true if Emergency Panic Mute mode is currently latched active.
func (s *Session) IsPanicked() bool {
	if s.queue != nil {
		return s.queue.IsPanicked()
	}
	s.extraOutputsMu.Lock()
	defer s.extraOutputsMu.Unlock()
	return s.extraOutputsPanicked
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
	s.configUpdateMu.Lock()
	defer s.configUpdateMu.Unlock()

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
				s.touchBotStreamActivityThrottled()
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
		IsAction:       event.IsAction,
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

// AvatarStore returns the session's shared local viewer avatar store.
func (s *Session) AvatarStore() *AvatarStore {
	if s == nil {
		return nil
	}
	return s.avatarStore
}

func (s *Session) localOverlayAvatarURL(platform, channel, username, liveURL string) string {
	plat := strings.ToLower(strings.TrimSpace(platform))
	user := strings.TrimPrefix(strings.TrimSpace(username), "@")
	if user == "" {
		return ""
	}
	hasSource := strings.TrimSpace(liveURL) != "" ||
		(s != nil && s.avatarStore != nil && s.avatarStore.Has(plat, user)) ||
		(s != nil && plat == "twitch" && s.twitchConnector != nil) ||
		(s != nil && plat == "kick" && s.kickConnector != nil)
	if !hasSource {
		return ""
	}
	return BuildLocalAvatarURL(plat, channel, user)
}

func (s *Session) recordEventLog(entry *eventlog.Entry) {
	elog := s.EventLogger()
	if elog == nil || entry == nil {
		return
	}
	_ = elog.Append(context.Background(), entry)
}

// recordEventLogChecked checks moderation state before appending (preventing any live overlay flash)
// and re-checks immediately after Append so a concurrent moderation cannot leave a row visible.
func (s *Session) recordEventLogChecked(event *chat.Event, entry *eventlog.Entry) bool {
	if s.isEventModerated(event) {
		if entry != nil {
			entry.PassedFilters = false
			entry.Spoken = false
			entry.Outcome = eventlog.OutcomeDroppedModeration
			entry.OutcomeDetail = "Moderated while processing"
		}
		log.Printf("[Moderation] Dropping %s:%q before log append because it was moderated during processing", event.Platform, event.ID)
		s.recordEventLog(entry)
		return false
	}
	s.recordEventLog(entry)
	if s.isEventModerated(event) {
		log.Printf("[Moderation] Dropping %s:%q after log append because it was moderated concurrently", event.Platform, event.ID)
		_ = s.persistAndBroadcastDeleteMessage(context.Background(), event.Platform, event.ID, "Moderated while processing")
		return false
	}
	return true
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

func tiktokShareDedupeKey(event *chat.Event) string {
	if event == nil {
		return ""
	}
	platform := strings.ToLower(strings.TrimSpace(event.Platform))
	if userID := strings.TrimSpace(event.UserID); userID != "" {
		return platform + ":id:" + userID
	}
	if userName := strings.ToLower(strings.TrimSpace(event.UserName)); userName != "" {
		return platform + ":user:" + userName
	}
	if displayName := strings.ToLower(strings.TrimSpace(event.DisplayName)); displayName != "" {
		return platform + ":name:" + displayName
	}
	return ""
}

// markTikTokShareSeen records a TikTok share viewer for the current session and returns true
// if this viewer has already had a TikTok share announced in the current session.
func (s *Session) markTikTokShareSeen(event *chat.Event) bool {
	key := tiktokShareDedupeKey(event)
	if key == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tiktokShareSeen == nil {
		s.tiktokShareSeen = make(map[string]struct{})
	}
	if _, seen := s.tiktokShareSeen[key]; seen {
		return true
	}
	s.tiktokShareSeen[key] = struct{}{}
	return false
}

func (s *Session) resetTikTokShareSeen() {
	s.mu.Lock()
	clear(s.tiktokShareSeen)
	s.mu.Unlock()
}

// DispatchEvent routes an inbound stream event through bot matching, routing, sanitization, and queueing.
func (s *Session) DispatchEvent(event *chat.Event) error {
	if event == nil {
		return errors.New("cannot dispatch nil event")
	}

	cfg := s.ConfigSnapshot()
	now := time.Now().UTC()
	if event.Timestamp.IsZero() || event.Timestamp.After(now) {
		event.Timestamp = now
	}
	if event.ID == "" {
		event.ID = fmt.Sprintf("ev-%d-%d", now.UnixNano(), s.eventSeq.Add(1))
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
	if s.isEventModerated(event) {
		log.Printf("[Moderation] Dropping late event %s:%q because it was already moderated", event.Platform, event.ID)
		rawText, rawEmotes := formatEventLogRawTextAndEmotes(event)
		s.recordEventLog(s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedModeration, "Moderated before processing"))
		return nil
	}
	s.syncAndEnrichFollowerRole(event)
	if !s.disableAutoNetworkProbes && strings.TrimSpace(event.AvatarURL) == "" && strings.EqualFold(event.Platform, "kick") && s.kickConnector != nil {
		avCtx, avCancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		if av := s.kickConnector.LookupAvatarByUserID(avCtx, event.UserID, event.Channel, event.UserName); av != "" {
			event.AvatarURL = av
		}
		avCancel()
	}
	if av := strings.TrimSpace(event.AvatarURL); av != "" && s.avatarStore != nil {
		s.avatarStore.Remember(event.Platform, event.UserName, av)
	}
	ignoredOrBot := s.shouldIgnoreForBotsOrViewers(event, cfg)
	if !ignoredOrBot && (event.Kind == chat.EventKindMessage || event.IsPaidOrEvent()) {
		chatterName := strings.TrimSpace(event.DisplayName)
		if chatterName == "" {
			chatterName = strings.TrimSpace(event.UserName)
		}
		if chatterName != "" {
			s.recordRecentSTTChatter(chatterName)
		}
	}
	rawText, rawEmotes := formatEventLogRawTextAndEmotes(event)
	consumedByBot := false
	s.touchBotStreamActivityThrottled()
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
			likeMode := config.TikTokLikesModeOff
			if !ignoredOrBot && !likeEnabled {
				likeMode = cfg.WebSocket.EffectiveChatOverlayTikTokLikesMode()
			}
			s.tiktokLikes.RecordLike(event, likeMode)
		}
		if !likeEnabled {
			return nil
		}
	}
	if consumedByBot {
		log.Printf("[Session] Event consumed by bot command or trigger: user=%q text=%q", event.UserName, event.Text)
		_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedBotCommand, "Handled and consumed by bot command or trigger"))
		return nil
	}

	log.Printf("[Session] DispatchEvent: user=%q platform=%s channel=%q kind=%s text=%q roles=%v", event.UserName, event.Platform, event.Channel, event.Kind, event.Text, event.Roles)

	// 1. Bot Matcher (known bots, platform bot signals, secondary bot account, viewer blocklist/allowlist)
	if ignoredOrBot {
		log.Printf("[Session] Event dropped by bot matcher: user=%q", event.UserName)
		_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedBot, "Ignored by bot matcher or viewer blocklist"))
		return nil
	}

	// 1b. Broadcaster / Streamer Self-Chat Filter (TTS only; commands/plugins still run above)
	if bots.ShouldIgnoreBroadcaster(event, cfg) {
		log.Printf("[Session] Broadcaster self-chat dropped for TTS: user=%q", event.UserName)
		_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedBot, "Ignored broadcaster self-chat"))
		return nil
	}

	// 2. Platform Notifications & Read Rules (PRD D18)
	if pCfg, ok := cfg.Platforms[event.Platform]; ok {
		if event.Kind != chat.EventKindMessage && pCfg.Notifications != nil {
			if notif, hasNotif := pCfg.Notifications[string(event.Kind)]; hasNotif {
				if !notif.Enabled {
					log.Printf("[Session] Notification event dropped (disabled): kind=%s user=%q", event.Kind, event.UserName)
					_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedDisabled, fmt.Sprintf("Notification kind %q disabled", event.Kind)))
					return nil
				}
				if event.Kind == chat.EventKindRedemption {
					if targetReward := strings.TrimSpace(pCfg.CustomRewardID); targetReward != "" {
						if !strings.EqualFold(strings.TrimSpace(event.RewardID), targetReward) &&
							!strings.EqualFold(strings.TrimSpace(event.RewardTitle), targetReward) {
							log.Printf("[Session] Redemption filtered by CustomRewardID (%q != %q / %q): user=%q", targetReward, event.RewardID, event.RewardTitle, event.UserName)
							_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedDisabled, fmt.Sprintf("Reward %q does not match designated reward filter %q", event.RewardTitle, targetReward)))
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
						_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedThreshold, fmt.Sprintf("Below threshold (%.2f < %.2f)", val, notif.Threshold)))
						return nil
					}
				}
				if notif.Voice != "" && event.VoiceOverride == "" {
					event.VoiceOverride = notif.Voice
				}
				if notif.Pitch != 0 && event.PitchOverride == 0 {
					event.PitchOverride = notif.Pitch
				}
			}
		}

		if event.Kind == chat.EventKindMessage {
			shouldSpeak, strippedText := chat.EvaluateReadRules(event, pCfg.ReadRules)
			if !shouldSpeak {
				log.Printf("[Session] Event dropped by ReadRules: user=%q roles=%v rules=%+v", event.UserName, event.Roles, pCfg.ReadRules)
				_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedReadRules, "Rejected by platform read rules"))
				return nil
			}
			if strippedText != "" {
				origTrimRight := strings.TrimRightFunc(event.Text, unicode.IsSpace)
				prefixRunes := utf8.RuneCountInString(origTrimRight) - utf8.RuneCountInString(strippedText)
				event.Text = strippedText
				if prefixRunes > 0 && len(event.EmoteSpans) > 0 {
					event.EmoteSpans = chat.ShiftEmoteSpans(event.EmoteSpans, -prefixRunes, utf8.RuneCountInString(strippedText))
				}
			}
		}
	}

	// 2a. Per-session TikTok share TTS deduplication (Issue #297)
	// Runs after the notification Enabled check so shares received while Share
	// notifications are disabled do not consume a viewer's first announcement.
	if strings.EqualFold(event.Platform, "tiktok") && event.Kind == chat.EventKindShare {
		if s.markTikTokShareSeen(event) {
			log.Printf("[Session] Duplicate TikTok share suppressed for TTS: user=%q userID=%q", event.UserName, event.UserID)
			_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Duplicate TikTok share suppressed for this session"))
			return nil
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
			if s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedReadRules, "Ignored @mention or reply")) && playAlertOnIgnored {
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
	stripEmotePrefixes := cfg.EffectiveStripEmotePrefixes(event.Platform)
	stripZalgo, stripASCIIArt, copypastaWindowSec := cfg.EffectiveAntiSpamRules(event.Platform)
	blockedWords := chat.EffectiveBlockedWords(cfg.Safety.BlockDefaultBadWords, cfg.Safety.BlockedWords)
	if event.Text != "" {
		spansForSanitize := event.EmoteSpans
		if event.Kind == chat.EventKindGift && (strings.EqualFold(strings.TrimSpace(event.Text), strings.TrimSpace(event.ItemName)) || strings.EqualFold(strings.TrimSpace(event.Text), strings.TrimSpace(event.RewardTitle))) {
			// Gift icon EmoteSpans are for inline visual rendering in logs; never strip the gift name when SpeakEmotes is false.
			spansForSanitize = nil
		}
		event.Text = s.sanitizer.SanitizeWithOptions(event.Text, chat.SanitizeOptions{
			Platform:           event.Platform,
			EmoteSpans:         spansForSanitize,
			SpeakEmotes:        speakEmotes,
			DeduplicateEmotes:  deduplicateEmotes,
			StripEmotePrefixes: stripEmotePrefixes,
			MaxDuplicateWords:  maxDuplicateWords,
			BlockedWords:       blockedWords,
			StripZalgo:         stripZalgo,
			StripASCIIArt:      stripASCIIArt,
		})
		event.EmoteSpans = nil // already applied to event.Text
		if event.Text == "" && event.Kind == chat.EventKindMessage {
			log.Printf("[Session] Chat message sanitized to empty text: user=%q", event.UserName)
			_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Sanitized to empty text (emotes or blocked words)"))
			return nil
		}
		if event.Kind == chat.EventKindMessage && !event.IsPaidOrEvent() && copypastaWindowSec > 0 && s.copypasta != nil {
			if s.copypasta.IsDuplicate(event.Platform, event.Text, time.Duration(copypastaWindowSec)*time.Second, event.Timestamp) {
				log.Printf("[Session] Duplicate copypasta suppressed: user=%q text=%q", event.UserName, event.Text)
				_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Duplicate copypasta suppressed"))
				return nil
			}
		}
	}

	// 4. Resolve Voice, Speed, and Template (defer speaker continuation state commit until enqueued)
	resolved := s.router.ResolveWithOptions(event, cfg, false)
	if resolved.Text == "" {
		log.Printf("[Session] Event resolved to empty text: user=%q", event.UserName)
		_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Resolved template text is empty"))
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
		_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, "", "", 0, false, eventlog.OutcomeDroppedSanitized, "Formatted speech text sanitized to empty"))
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
			_ = s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, finalText, finalVoice, finalSpeed, false, eventlog.OutcomeDroppedBotCommand, "Consumed by BeforeTTS plugin middleware"))
			return nil
		}
		sanitizedText = finalText
		resolved.VoiceID = finalVoice
		resolved.Speed = finalSpeed
	}

	// 6. Check if TTS is disabled or paused by TTS Output Mode / Auto-AFK
	if !cfg.TTS.Enabled {
		log.Printf("[Session] Event passed filters but TTS is disabled: user=%q", event.UserName)
		if !s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, sanitizedText, resolved.VoiceID, resolved.Speed, true, eventlog.OutcomeTTSDisabled, "TTS disabled in settings")) {
			return nil
		}
		s.emitEventDispatched(event, rawText, rawEmotes, resolved.VoiceID)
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
		if !s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, sanitizedText, resolved.VoiceID, resolved.Speed, true, eventlog.OutcomeTTSDisabled, reason)) {
			return nil
		}
		_ = s.PlayAlertSound(false)
		s.emitEventDispatched(event, rawText, rawEmotes, resolved.VoiceID)
		return nil
	}

	// 7. Priority tier assignment
	priority := 1
	if event.IsPaidOrEvent() {
		priority = 0
	}

	// 8. Record initial PassedFilters=true / Queued log entry before enqueueing so fast queue callbacks find the row
	if !s.recordEventLogChecked(event, s.buildLogEntry(event, rawText, rawEmotes, sanitizedText, resolved.VoiceID, resolved.Speed, true, eventlog.OutcomeQueued, "")) {
		return nil
	}

	var spatialPos *audio.SpatialPosition
	if cfg.Audio.SpatialAudio.Enabled && !s.IsPanicked() && s.router != nil {
		if seat := s.router.AssignChatterPosition(event, cfg); seat != nil {
			az, el, dist := seat.PositionAtDistance(cfg.Audio.SpatialAudio.StageWidthDeg, cfg.Audio.SpatialAudio.DistanceM)
			spatialPos = &audio.SpatialPosition{
				AzimuthDeg:   az,
				ElevationDeg: el,
				DistanceM:    dist,
			}
		}
	}

	// 9. Enqueue for speech synthesis
	item := &queue.Item{
		ID:       event.ID,
		Event:    event,
		Text:     sanitizedText,
		VoiceID:  resolved.VoiceID,
		Speed:    resolved.Speed,
		Pitch:    resolved.Pitch,
		Priority: priority,
		Spatial:  spatialPos,
	}

	log.Printf("[Session] Enqueued speech item: %q (voice=%s, speed=%.2f, pitch=%+.1fst, priority=%d)", sanitizedText, item.VoiceID, item.Speed, item.Pitch, priority)
	if err := s.queue.Enqueue(item); err != nil {
		return err
	}
	if s.isEventModerated(event) {
		s.queue.CancelMessage(event.ID)
		_ = s.persistAndBroadcastDeleteMessage(context.Background(), event.Platform, event.ID, "Moderated while processing")
		return nil
	}
	if !s.IsPanicked() && s.router != nil {
		s.router.RecordSpoken(event, cfg)
		s.router.RecordChatterVoice(event, resolved.VoiceID)
	}

	s.emitEventDispatched(event, rawText, rawEmotes, resolved.VoiceID)
	return nil
}

// DispatchModeration processes Twitch, YouTube, or Kick moderation sync events (D29).
func (s *Session) DispatchModeration(modEvent *chat.ModerationEvent) {
	if modEvent == nil {
		return
	}
	if (s.sbServer != nil && s.sbServer.IsActive()) || s.pluginMgr != nil {
		extMod := *modEvent
		if strings.EqualFold(extMod.Platform, "twitch") && extMod.TargetUserName != "" {
			extMod.TargetUserID = extMod.TargetUserName
		} else if extMod.TargetUserID == "" {
			extMod.TargetUserID = extMod.TargetUserName
		}
		if s.sbServer != nil && s.sbServer.IsActive() {
			s.sbServer.BroadcastModerationEvent(&extMod)
		}
		if s.pluginMgr != nil {
			s.pluginMgr.DispatchModerationEvent(&extMod)
		}
	}

	cfg := s.ConfigSnapshot()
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

	auditUser := strings.TrimSpace(modEvent.TargetUserName)
	if auditUser == "" {
		auditUser = strings.TrimSpace(modEvent.TargetUserID)
	}
	detail := string(modEvent.Action)
	if modEvent.TargetMessageID != "" {
		detail += " (msg=" + modEvent.TargetMessageID + ")"
	}
	if auditUser != "" {
		detail += " (user=" + auditUser + ")"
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
		UserName:      auditUser,
		DisplayName:   auditUser,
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
		if targetMsgID := strings.TrimSpace(modEvent.TargetMessageID); targetMsgID != "" {
			if err := s.persistAndBroadcastDeleteMessage(context.Background(), modEvent.Platform, targetMsgID, "Deleted by moderator"); err != nil {
				log.Printf("[Moderation] Delete persistence returned error (platform=%s, msg=%s): %v", modEvent.Platform, targetMsgID, err)
			}
		}
	case chat.ModActionBanUser:
		if err := s.persistAndBroadcastUserModeration(context.Background(), 0, true, ts, modEvent.Platform, modEvent.TargetUserID, modEvent.TargetUserName, "User timed out / banned"); err != nil {
			log.Printf("[Moderation] Ban persistence returned error (platform=%s, user_id=%s, user=%s): %v", modEvent.Platform, modEvent.TargetUserID, modEvent.TargetUserName, err)
		}
	case chat.ModActionClearChat:
		plat := strings.TrimSpace(modEvent.Platform)
		if plat == "" {
			log.Printf("[Moderation] Ignoring clear_chat with empty platform")
			break
		}
		if err := s.persistAndBroadcastClearChat(context.Background(), ts, plat, "Chat cleared by moderator"); err != nil {
			log.Printf("[Moderation] ClearChat persistence returned error (platform=%s): %v", plat, err)
		}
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


