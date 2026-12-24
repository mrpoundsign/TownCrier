package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/streamdeck"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/bots"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// ChatOverlayFadeOptions lists selectable OBS Live Chat auto-fade durations.
var ChatOverlayFadeOptions = []string{
	"Never Fade (Default)",
	"15 seconds",
	"30 seconds",
	"1 minute",
	"2 minutes",
	"5 minutes",
}

func formatChatOverlayFadeOption(sec int) string {
	switch {
	case sec <= 0:
		return "Never Fade (Default)"
	case sec <= 15:
		return "15 seconds"
	case sec <= 30:
		return "30 seconds"
	case sec <= 60:
		return "1 minute"
	case sec <= 120:
		return "2 minutes"
	default:
		return "5 minutes"
	}
}

func parseChatOverlayFadeOption(label string) int {
	switch strings.TrimSpace(label) {
	case "15 seconds":
		return 15
	case "30 seconds":
		return 30
	case "1 minute":
		return 60
	case "2 minutes":
		return 120
	case "5 minutes":
		return 300
	default:
		return 0
	}
}

// SettingsView provides the UI controls for audio, TTS, and global rules configuration.
type SettingsView struct {
	window      fyne.Window
	cfg         *config.Config
	player      audio.Player
	engine      tts.Engine
	session     *app.Session
	modelDir    string
	sttModelDir string

	mu                        sync.Mutex
	reloadSeq                 uint64
	deviceEnum                func() ([]audio.DeviceInfo, error)
	captureDeviceEnum         func() ([]audio.DeviceInfo, error)
	statusLabel               *widget.Label
	onStatus                  func(msg string)
	onHotkeyChanged           func(hotkey string) error
	onModeToggleHotkeyChanged func(hotkey string) error
	onTTSOutputModeChanged    func(mode string)
	onServicesChanged         func()
	onModelsChanged           func()
	onAssignVoice             func(platform, username string)
	subTabs                   *settingsTabModel
	settingsSidebarBox        *fyne.Container
	settingsSidebarRows       []*settingsSidebarRow
	settingsContentHost       *fyne.Container
	settingsHeaderBar         *fyne.Container
	settingsBreadcrumbPrefix  *canvas.Text
	settingsBreadcrumbCurrent *canvas.Text
	settingsSearchTopBox      *fyne.Container
	settingsSearchEntry       *settingsSearchEntryWidget
	settingsSearchOverlay     *fyne.Container
	settingsSearchScrim       fyne.CanvasObject
	settingsSearchDropCard    *fyne.Container
	settingsSearchResultsBox  *fyne.Container
	settingsSearchScroll      *container.Scroll
	settingsSearchHeaderLbl   *canvas.Text
	settingsSearchFooterLbl   *canvas.Text
	settingsSearchMatches     []settingsSearchEntry
	settingsSearchSelectedIdx int
	settingsSearchRows        []*settingsSearchResultRow
	settingsSearchIndex       []settingsSearchEntry
	settingsSearchDirty       bool
	searchHighlightedCard     *SectionCard
	searchHighlightGen        atomic.Uint64
	searchHighlightTimer      *time.Timer
	searchHighlightDur        time.Duration
	searchScheduleTimer       func(time.Duration, func()) *time.Timer
	generalTabItem            *container.TabItem
	obsTabItem                *container.TabItem
	pluginsTabItem            *container.TabItem
	audioDevicesTabItem       *container.TabItem
	ttsTabItem                *container.TabItem
	speechRecTabItem          *container.TabItem
	translationTabItem        *container.TabItem
	voiceSubtitlesTabItem     *container.TabItem
	rulesTabItem              *container.TabItem
	logsTabItem               *container.TabItem
	generalPanel              *sectionedPanel
	obsPanel                  *sectionedPanel
	audioDevicesPanel         *sectionedPanel
	ttsPanel                  *sectionedPanel
	speechRecPanel            *sectionedPanel
	voiceSubtitlesPanel       *sectionedPanel
	translationPanel          *sectionedPanel
	rulesPanel                *sectionedPanel
	logsPanel                 *sectionedPanel
	logsEventPage             *fyne.Container
	logsBackupsPage           *fyne.Container
	vsDisplayPage             *fyne.Container
	vsOBSMuteCard             *SectionCard
	pluginsTab                *PluginsTabView
	pluginSubTabs             map[string]*mountedPluginSettingsTab
	pluginSubOrder            []string
	pluginSubImageCache       *PluginImageCache
	pluginSubUnsub            func()
	twitchTab                 *TwitchTabView
	youtubeTab                *YouTubeTabView
	tiktokTab                 *TikTokTabView
	kickTab                   *KickTabView
	twitchSettingsItem        *container.TabItem
	youtubeSettingsItem       *container.TabItem
	tiktokSettingsItem        *container.TabItem
	kickSettingsItem          *container.TabItem
	logsView                  *LogsView
	twitchCheck               *widget.Check
	youtubeCheck              *widget.Check
	tiktokCheck               *widget.Check
	kickCheck                 *widget.Check
	keepInTrayCheck           *widget.Check
	startMinimizedCheck       *widget.Check
	modelStatus               *widget.Label
	deviceSelect              *widget.Select
	deviceOptions             []string
	deviceMap                 map[string]string // device name -> hex ID
	extraOutputsBox           *fyne.Container
	micGateModeSelect         *widget.Select
	micDeviceSelect           *widget.Select
	micDeviceRefreshBtn       *widget.Button
	micDeviceMap              map[string]string // capture device name -> hex ID
	micThresholdSlider        *widget.Slider
	micThresholdLabel         *widget.Label
	micDuckSlider             *widget.Slider
	micDuckLabel              *widget.Label
	micReleaseSlider          *widget.Slider
	micReleaseLabel           *widget.Label
	micLevelBar               *LevelMeter
	micGateStatusLabel        *widget.Label
	uiScaleSelect             *widget.Select
	globalVoiceField          *VoiceSpeedField
	voiceBlender              *VoiceBlenderView
	syncTTSControls           func()
	refreshPackLabels         func()
	prevModels                []string
	prevPreset                string
	prevUseGPU                bool
	prevComputeMode           string
	initializing              bool

	onTTSChanged                         func(enabled bool)
	onLoggingChanged                     func(enabled bool)
	onBotChanged                         func(enabled bool)
	onVoiceDetectionChanged              func(enabled bool)
	onPluginOpenTab                      func(viewKey string)
	onChatScaleChanged                   func(pct int)
	onLogLayoutChanged                   func()
	onLogStyleChanged                    func()
	onAnimateEmotesChanged               func(enabled bool)
	featuresCard                         *SectionCard
	voiceDetectionCard                   *SectionCard
	vdConsumersLabel                     *widget.Label
	ttsOutputModeCard                    *SectionCard
	ttsOutputModeSelect                  *widget.Select
	idleTimeoutSelect                    *widget.Select
	ttsModeStatusDot                     *canvas.Image
	ttsModeStatusLabel                   *widget.Label
	ttsModeBadgeSlot                     *fyne.Container
	playAlertCheck                       *widget.Check
	alertSoundEntry                      *ScrollPassEntry
	alertBrowseBtn                       *widget.Button
	alertClearBtn                        *widget.Button
	alertTestBtn                         *widget.Button
	wsControlCard                        *SectionCard
	wsPluginOverlaysCard                 *SectionCard
	wsAPICard                            *SectionCard
	wsOpenPreviewBtn                     *widget.Button
	wsOpenDesignerBtn                    *widget.Button
	wsOverlayDesignerCheck               *widget.Check
	wsOverlayDesignerSection             *fyne.Container
	wsOverlayDesignerLink                *widget.Hyperlink
	overlayCanvasEd                      *overlayCanvasEditor
	overlayChatTTSEd                     *chatTTSStyleEditor
	overlaySubtitlesEd                   *subtitlesStyleEditor
	overlayPluginEd                      *pluginOverlayStyleEditor
	wsUnifiedSection                     *fyne.Container
	wsOverlayModeRadio                   *widget.RadioGroup
	wsModeContentBox                     *fyne.Container
	lastOverlayModeUISig                 string
	wsUnifiedLink                        *widget.Hyperlink
	wsCopyUnifiedBtn                     *widget.Button
	wsIndividualOverlaysHeader           fyne.CanvasObject
	wsTTSOverlayGroup                    *fyne.Container
	wsTTSOverlayCheck                    *widget.Check
	wsTTSOverlaySection                  *fyne.Container
	wsTTSPreviewBtn                      *widget.Button
	wsTTSOverlayLink                     *widget.Hyperlink
	wsCopyTTSOverlayBtn                  *widget.Button
	wsChatOverlayGroup                   *fyne.Container
	wsChatOverlayCheck                   *widget.Check
	wsChatOverlaySection                 *fyne.Container
	wsChatPreviewBtn                     *widget.Button
	wsChatOverlayPresetSelect            *widget.Select
	wsChatOverlayFadeSelect              *widget.Select
	wsChatOverlaySummaryPosSelect        *widget.Select
	wsChatOverlayScrollDirSelect         *widget.Select
	wsChatOverlaySummaryCheck            *widget.Check
	wsChatOverlayTikTokLikesCounterCheck *widget.Check
	wsChatOverlayTikTokLikesModeSelect   *widget.Select
	wsChatOverlayGroupCheck              *widget.Check
	wsChatOverlayPresetMap               map[string]string
	wsChatOverlayLink                    *widget.Hyperlink
	wsCopyChatOverlayBtn                 *widget.Button
	wsSubtitlesOverlayGroup              *fyne.Container
	wsSubtitlesOverlayCheck              *widget.Check
	wsSubtitlesOverlaySection            *fyne.Container
	wsSubtitlesPreviewBtn                *widget.Button
	wsSubtitlesOverlayLink               *widget.Hyperlink
	wsCopySubtitlesOverlayBtn            *widget.Button
	wsPluginOverlaysSection              *fyne.Container
	wsEnabledCheck                       *widget.Check
	wsControlSection                     *fyne.Container
	wsNetSection                         *fyne.Container
	wsHostEntry                          *ScrollPassEntry
	wsPortEntry                          *ScrollPassEntry
	wsTokenEntry                         *ScrollPassEntry
	wsGenerateTokenBtn                   *widget.Button
	wsCopyTokenBtn                       *widget.Button
	wsStatusDot                          *canvas.Image
	wsStatusLabel                        *widget.Label
	wsRevealLANIPs                       bool
	wsLANIfaces                          []ws.NetworkInterface
	wsIfaceEnumerator                    func() []ws.NetworkInterface
	wsOverlayHostBar                     *fyne.Container
	wsOverlayHostSelect                  *widget.Select
	wsOverlayHostMap                     map[string]ws.OverlayHostOption
	wsOverlayCustomEntry                 *ScrollPassEntry
	wsOverlayCustomRow                   *fyne.Container
	wsRevealOverlayBtn                   *widget.Button
	wsListenSelect                       *widget.Select
	wsListenMap                          map[string]string
	wsCustomHostRow                      *fyne.Container
	wsRevealNetBtn                       *widget.Button
	wsApplyNetBtn                        *widget.Button
	wsLANAuthWarnRow                     *fyne.Container
	streamDeckInstallBtn                 *widget.Button
	streamDeckStatusLabel                *widget.Label
	streamDeckPluginsDir                 string
	poundControlStatusLabel              *widget.Label
	onOverlayChanged                     func()
	onRemoteChanged                      func()
	generalBox                           *fyne.Container
	obsBox                               *fyne.Container
	ttsBox                               *fyne.Container
	enableTTSCheck                       *widget.Check
	enableLogCheck                       *widget.Check
	enableBotCheck                       *widget.Check
	enableTranslationCheck               *widget.Check
	enableVoiceDetectionCheck            *widget.Check
	enableVoiceSubtitlesCheck            *widget.Check
	checkUpdatesCheck                    *widget.Check
	generalSummarySubVal                 *canvas.Text
	generalSummaryPlatVal                *canvas.Text
	chatTranslationLangCard              *SectionCard
	chatTranslationChimeCard             *SectionCard
	translationScrollBody                *fyne.Container
	translationTargetSelect              *widget.Select
	translationConfSelect                *widget.Select
	translationIgnoreListBox             *fyne.Container
	translationIgnoreEntry               *ScrollPassEntry
	translationIgnoreAddBtn              *widget.Button
	translationIgnorePreviewLbl          *widget.Label
	translationIgnoreRefresh             func()
	translationRoutingSelect             *widget.Select
	translationRoutingHeader             *fyne.Container
	translationChainDesc                 *widget.Label
	translationNodesBox                  *fyne.Container
	translationRemoteBadgeBg             *canvas.Rectangle
	translationRemoteBadgeLbl            *canvas.Text
	translationNodeHoverLbl              *widget.Label
	translationRefreshNodes              func()
	translationSelectedNode              string
	translationConfigDrawer              *fyne.Container
	translationDoneConfigBtn             *widget.Button
	translationProviderSelect            *widget.Select
	translationLimitLabel                *widget.Label
	translationGuideLink                 *widget.Hyperlink
	translationKeyLink                   *widget.Hyperlink
	translationTOSLink                   *widget.Hyperlink
	translationQuotaLink                 *widget.Hyperlink
	translationQuotaSep                  *widget.Label
	translationEmailEntry                *ScrollPassEntry
	translationEndpointEntry             *ScrollPassEntry
	translationModelEntry                *ScrollPassEntry
	translationAPIKeyEntry               *ScrollPassEntry
	translationTestEntry                 *ScrollPassEntry
	translationTestBtn                   *widget.Button
	translationTestResultLbl             *widget.Label
	translationCacheStatsLbl             *widget.Label
	translationClearCacheBtn             *widget.Button
	translationRefreshCacheStats         func()
	translationTooltipLayer              *fyne.Container
	translationTooltipBubble             *fyne.Container
	translationTooltipText               *canvas.Text
	translationEmailBox                  *fyne.Container
	translationEndpointBox               *fyne.Container
	translationModelBox                  *fyne.Container
	translationAPIKeyBox                 *fyne.Container
	translationChimeCheck                *widget.Check
	translationChimeEntry                *ScrollPassEntry
	translationChimeBrowseBtn            *widget.Button
	translationChimeClearBtn             *widget.Button
	translationChimeTestBtn              *widget.Button
	globalVoiceCard                      *SectionCard
	audioInputCard                       *SectionCard
	audioCard                            *SectionCard
	spatialAudioCard                     *SectionCard
	spatialEnabledCheck                  *widget.Check
	spatialWidthSlider                   *widget.Slider
	spatialWidthLabel                    *widget.Label
	spatialDistanceSlider                *widget.Slider
	spatialDistanceLabel                 *widget.Label
	spatialAmbienceSlider                *widget.Slider
	spatialAmbienceLabel                 *widget.Label
	spatialAlertsCheck                   *widget.Check
	spatialTestBtn                       *widget.Button
	spatialTesting                       atomic.Bool
	soundsAlertsCard                     *SectionCard
	micGateCard                          *SectionCard
	audioInputMicBar                     *LevelMeter
	audioInputMicStatus                  *widget.Label
	audioInputConsumersBox               *fyne.Container
	micMuteBtn                           *widget.Button
	micMuteStateLbl                      *widget.Label
	ttsOutputDeviceLbl                   *widget.Label
	ttsMicGateSummaryLbl                 *widget.Label
	ttsOfflineChimeLbl                   *widget.Label
	micGateSourceLbl                     *widget.Label
	sttMicSourceLbl                      *widget.Label
	wakeBeepSummaryLbl                   *widget.Label
	translationChimeSummaryLbl           *widget.Label
	rulesMentionSoundSummaryLbl          *widget.Label
	presetSelect                         *widget.Select
	kokoroModeSelect                     *widget.Select
	kokoroLocalRuntimeBox                *fyne.Container
	kokoroRemoteHintLbl                  *widget.Label
	ttsLocalPresetBox                    *fyne.Container
	ttsRemotePresetBox                   *fyne.Container
	ttsRemotePresetDescLbl               *widget.Label
	ttsLocalPacksBox                     *fyne.Container
	ttsRemotePacksBox                    *fyne.Container
	ttsRemotePacksListBox                *fyne.Container
	ttsLocalTuningBox                    *fyne.Container
	ttsLocalUpdatesBox                   *fyne.Container
	threadsSlider                        *widget.Slider
	idleSelect                           *widget.Select
	modelChecks                          map[string]*widget.Check
	modelOriginSlots                     map[string]*fyne.Container
	modelUpdateStatuses                  map[string]tts.ModelUpdateStatus
	modelUpdatesStatusLbl                *widget.Label
	checkModelUpdatesBtn                 *widget.Button
	updateModelsBtn                      *widget.Button
	activeReplacementWizard              *VoiceReplacementWizard
	deviceRefreshBtn                     *widget.Button
	rulesNamesCheck                      *widget.Check
	rulesNaturalizeCheck                 *widget.Check
	rulesCoalesceSelect                  *widget.Select
	rulesEmotesCheck                     *widget.Check
	rulesDedupeCheck                     *widget.Check
	rulesStripEmotePrefixesCheck         *widget.Check
	rulesDupWordsSelect                  *widget.Select
	rulesStripZalgoCheck                 *widget.Check
	rulesStripASCIIArtCheck              *widget.Check
	rulesCopypastaSelect                 *widget.Select
	rulesPlatformCheck                   *widget.Check
	rulesMentionsModeSelect              *widget.Select
	rulesAllowBroadcasterCheck           *widget.Check
	rulesPlayAlertIgnoredMentionCheck    *widget.Check
	rulesMentionSubBox                   fyne.CanvasObject
	rulesMentionHintWrap                 fyne.CanvasObject
	rulesHashVoicesCheck                 *widget.Check
	rulesSmartGenderCheck                *widget.Check
	rulesUnknownGenderSelect             *widget.Select
	rulesPermittedVoicesLabel            *widget.Label
	rulesPermittedVoicesBtn              *widget.Button
	rulesAvoidReservedCheck              *widget.Check
	rulesAutoBlendSlider                 *widget.Slider
	rulesAutoBlendValueLabel             *widget.Label
	rulesViewAutoBlendsBtn               *widget.Button
	hotkeyCtrlCheck                      *widget.Check
	hotkeyShiftCheck                     *widget.Check
	hotkeyAltCheck                       *widget.Check
	hotkeyKeySelect                      *widget.Select
	hotkeyRecordBtn                      *widget.Button
	hotkeyResetBtn                       *widget.Button
	modeHotkeyCtrlCheck                  *widget.Check
	modeHotkeyShiftCheck                 *widget.Check
	modeHotkeyAltCheck                   *widget.Check
	modeHotkeyKeySelect                  *widget.Select
	modeHotkeyRecordBtn                  *widget.Button
	modeHotkeyResetBtn                   *widget.Button
	defaultBadWordsCheck                 *widget.Check
	newWordEntry                         *ScrollPassEntry
	addWordBtn                           *widget.Button
	wordDeleteBtns                       []*widget.Button
	knownBotsCheck                       *widget.Check
	ignoreBroadcasterCheck               *widget.Check
	autoUpdateBotsCheck                  *widget.Check
	refreshWords                         func()
	refreshBots                          func()
	exportBackupBtn                      *widget.Button
	importBackupBtn                      *widget.Button
	schemaSnapshotsBtn                   *widget.Button
	onBackupApplied                      func(newCfg *config.Config, dbRestored bool)
	ttsEnabled                           bool
	loggingEnabled                       bool
	botEnabled                           bool
	translationEnabled                   bool
	voiceDetectionEnabled                bool
	voiceSubtitlesEnabled                bool

	remoteTabItem                        *container.TabItem
	remotePanel                          *sectionedPanel
	remoteEnableCheck                    *widget.Check
	remoteEndpointEntry                  *widget.Entry
	remoteTokenEntry                     *widget.Entry
	remoteOffloadTTSCheck                *widget.Check
	remoteTTSModelsLbl                   *widget.Label
	remoteOffloadSTTCheck                *widget.Check
	remoteSTTModelLbl                    *widget.Label
	remoteOffloadTranslateCheck          *widget.Check
	remoteTranslateModelLbl              *widget.Label
	remoteFallbackCheck                  *widget.Check
	remoteServerStatusDot                *canvas.Image
	remoteServerStatusLbl                *widget.Label
	remoteIdleInfoLbl                    *widget.Label
	remoteModelsListBox                  *fyne.Container
	remoteCheckUpdatesBtn                *widget.Button
	remoteApplyUpdatesBtn                *widget.Button
	remoteSyncModelsBtn                  *widget.Button
	remoteStatusUnsub                    func()
	remoteLastToken                      string
	remoteModelsSig                      string
	remoteModeBanners                    map[string]*remoteModeBanner
	remoteUIMu                           sync.Mutex
	remoteClosed                         atomic.Bool
	remoteReloadWG                       sync.WaitGroup

	// Voice Detection & Subtitles controls (internal/ui/voice_subtitles_tab.go)
	vsMicDeviceSelect       *widget.Select
	vsMicRefreshBtn         *widget.Button
	vsMicLevelBar           *LevelMeter
	vsSTTStatusDot          *canvas.Image
	vsSTTStatusLabel        *widget.Label
	vsModelSelect           *widget.Select
	vsModelOriginSlot       *fyne.Container
	vsLocalOriginSlot       *fyne.Container
	vsModelStatusLabel      *widget.Label
	vsRemoteStatusLabel     *widget.Label
	vsRemoteSummaryLbl      *widget.Label
	vsRemoteStatusBox       *fyne.Container
	vsLocalWhisperBox       *fyne.Container
	vsDownloadModelBtn      *widget.Button
	vsComputeDeviceSelect   *widget.Select
	vsComputeRefreshBtn     *widget.Button
	vsComputeDeviceMap      map[string]string
	vsThreadsSelect         *widget.Select
	sttGPUEnum              func() ([]stt.GPUDevice, error)
	vsSilenceSelect         *widget.Select
	vdWakeWordEntry         *ScrollPassEntry
	vdWakeInfoIcon          *hoverIconWidget
	showTooltip             func(obj fyne.CanvasObject, tip string, hovered bool)
	vdWakeWindowSelect      *widget.Select
	vdWakeSoundCheck        *widget.Check
	vdWakeTestBtn           *widget.Button
	vdResponseVoiceLabel    *widget.Label
	vdResponseOutputSelect  *widget.Select
	vdRespOutLabelToID      map[string]string
	vdRespOutIDToLabel      map[string]string
	vdLastHeardLabel        *widget.Label
	speechWakeCard           *SectionCard
	speechLangCard           *SectionCard
	speechVocabCard          *SectionCard
	vsVocabTermsEntry        *widget.Entry
	vsAutoSeedChattersCheck  *widget.Check
	vsAutoSeedVoiceCmdsCheck *widget.Check
	vsRollingContextCheck    *widget.Check
	vsAliasSpokenEntry       *ScrollPassEntry
	vsAliasCanonicalEntry    *ScrollPassEntry
	vsAliasListBox           *fyne.Container
	vsRefreshAliasList       func()
	vsPromptPreviewLabel     *widget.Label
	vsRefreshPromptPreview   func()
	vsSpokenAddSelect        *widget.Select
	vsAddSpokenBtn          *widget.Button
	vsSpokenListBox         *fyne.Container
	vsRefreshSpokenList     func()
	vsTargetAddSelect       *widget.Select
	vsAddTargetBtn          *widget.Button
	vsTargetListBox         *fyne.Container
	vsRefreshTargetList     func()
	vsOpenTranslationTabBtn *widget.Button
	vsOpenVoiceDetectionBtn *widget.Button
	vsOverlayPosSelect      *widget.Select
	vsOverlayAlignSelect    *widget.Select
	vsOverlayFadeSelect     *widget.Select
	vsOverlayScaleSelect    *widget.Select
	vsOverlayMaxLinesSelect *widget.Select
	vsPartialModeSelect     *widget.Select
	vsClearSubtitleBtn      *widget.Button
	vsTestPhraseEntry       *ScrollPassEntry
	vsTestSubtitleBtn       *widget.Button
	vsLivePreviewLabel      *widget.Label
	vsLivePreviewRows       *fyne.Container
	vsOBSMuteSyncCheck      *widget.Check
	vsOBSMuteSourceEntry    *widget.SelectEntry
	vsOBSMuteSourceOpts     []string
	vsOBSMuteApplyBtn       *widget.Button
	vsOBSMuteRefreshBtn     *widget.Button
	vsOBSMuteStatusLabel    *widget.Label
	vsOBSConfigBtn          *widget.Button

	micUIPending  atomic.Bool
	micLevelBits  atomic.Uint32
	micGateActive atomic.Bool
	lastMicUINano atomic.Int64
}

// NewSettingsView constructs a SettingsView for configuring audio, TTS hardware, and global rules.
func NewSettingsView(w fyne.Window, cfg *config.Config, player audio.Player, engine tts.Engine) *SettingsView {
	ttsOn := true
	loggingOn := true
	translationOn := false
	voiceDetectionOn := false
	voiceSubOn := false
	if cfg != nil {
		ttsOn = cfg.TTS.Enabled
		loggingOn = cfg.Logging.Enabled
		translationOn = cfg.Translation.Enabled
		voiceDetectionOn = cfg.EffectiveVoiceDetectionEnabled()
		voiceSubOn = cfg.EffectiveVoiceSubtitlesEnabled()
	}
	defaultModelDir := tts.DefaultModelDir()
	defaultSTTModelDir := stt.DefaultSTTModelDir()
	if testing.Testing() {
		defaultModelDir = ""
		defaultSTTModelDir = ""
	}
	return &SettingsView{
		window:                w,
		cfg:                   cfg,
		player:                player,
		engine:                engine,
		modelDir:              defaultModelDir,
		sttModelDir:           defaultSTTModelDir,
		deviceMap:             make(map[string]string),
		deviceEnum:            audio.EnumeratePlaybackDevices,
		micDeviceMap:          make(map[string]string),
		captureDeviceEnum:     audio.EnumerateCaptureDevices,
		vsComputeDeviceMap:    make(map[string]string),
		sttGPUEnum:            stt.EnumerateGPUDevices,
		prevModels:            slices.Clone(cfg.TTS.EffectiveEnabledModels()),
		prevPreset:            cfg.TTS.Preset,
		prevUseGPU:            cfg.TTS.UseGPU,
		prevComputeMode:       cfg.TTS.EffectiveKokoroComputeMode(),
		ttsEnabled:            ttsOn,
		loggingEnabled:        loggingOn,
		translationEnabled:    translationOn,
		voiceDetectionEnabled: voiceDetectionOn,
		voiceSubtitlesEnabled: voiceSubOn,
		modelChecks:           make(map[string]*widget.Check),
		modelOriginSlots:      make(map[string]*fyne.Container),
	}
}

// SetTTSChangedHandler registers a callback invoked when TTS is enabled or disabled from Settings.
func (v *SettingsView) SetTTSChangedHandler(fn func(enabled bool)) {
	v.onTTSChanged = fn
}

// SetLoggingChangedHandler registers a callback invoked when Event Logging is enabled or disabled from Settings.
func (v *SettingsView) SetLoggingChangedHandler(fn func(enabled bool)) {
	v.onLoggingChanged = fn
}

// SetBotChangedHandler registers a callback invoked when the Bot Automation Engine is enabled or disabled.
func (v *SettingsView) SetBotChangedHandler(fn func(enabled bool)) {
	v.onBotChanged = fn
}

// SetVoiceDetectionChangedHandler registers a callback invoked when Voice Detection is enabled or disabled.
func (v *SettingsView) SetVoiceDetectionChangedHandler(fn func(enabled bool)) {
	v.onVoiceDetectionChanged = fn
}

// SetPluginOpenTabHandler registers a callback invoked when the user clicks "Open <View>" on a running plugin card.
func (v *SettingsView) SetPluginOpenTabHandler(fn func(viewKey string)) {
	v.onPluginOpenTab = fn
	if v.pluginsTab != nil {
		v.pluginsTab.SetOnOpenTab(fn)
	}
}

// SetChatScaleChangedHandler registers a callback invoked when the default chat panel scale is updated in Settings.
func (v *SettingsView) SetChatScaleChangedHandler(fn func(pct int)) {
	v.onChatScaleChanged = fn
	if v.logsView != nil {
		v.logsView.SetOnChatScaleChanged(fn)
	}
}

// SetLogLayoutChangedHandler registers a callback invoked when the default log scroll direction or summary position is updated.
func (v *SettingsView) SetLogLayoutChangedHandler(fn func()) {
	v.onLogLayoutChanged = fn
	if v.logsView != nil {
		v.logsView.SetOnLogLayoutChanged(fn)
	}
}

// SetLogStyleChangedHandler registers a callback invoked when desktop log or chat overlay colorization/badge/avatar settings change.
func (v *SettingsView) SetLogStyleChangedHandler(fn func()) {
	v.onLogStyleChanged = fn
	if v.logsView != nil {
		v.logsView.SetOnLogStyleChanged(fn)
	}
}

func (v *SettingsView) notifyLogStyleChanged() {
	if v == nil {
		return
	}
	if v.logsView != nil && v.logsView.logStyleEd != nil {
		v.logsView.logStyleEd.RefreshFromConfig()
	}
	if v.onLogStyleChanged != nil {
		v.onLogStyleChanged()
	}
}

// SetAnimateEmotesChangedHandler registers a callback invoked when the Animate Emotes setting is toggled.
func (v *SettingsView) SetAnimateEmotesChangedHandler(fn func(enabled bool)) {
	v.onAnimateEmotesChanged = fn
	if v.logsView != nil {
		v.logsView.SetOnAnimateEmotesChanged(fn)
	}
}

// SetOverlayChangedHandler registers a callback invoked when OBS overlay settings or network endpoints change.
func (v *SettingsView) SetOverlayChangedHandler(fn func()) {
	v.onOverlayChanged = fn
}

// SetDeviceEnumerator overrides the audio device enumeration function (useful for tests or mocking).
func (v *SettingsView) SetDeviceEnumerator(fn func() ([]audio.DeviceInfo, error)) {
	v.deviceEnum = fn
}

// SetCaptureDeviceEnumerator overrides the microphone capture device enumeration function (useful for tests or mocking).
func (v *SettingsView) SetCaptureDeviceEnumerator(fn func() ([]audio.DeviceInfo, error)) {
	v.captureDeviceEnum = fn
}

// SetNetworkInterfaceEnumerator overrides LAN interface discovery (useful for deterministic UI tests).
func (v *SettingsView) SetNetworkInterfaceEnumerator(fn func() []ws.NetworkInterface) {
	v.mu.Lock()
	v.wsIfaceEnumerator = fn
	v.wsLANIfaces = nil
	v.mu.Unlock()
}

// SetModelDir overrides the base TTS model directory (useful for tests or custom model paths).
func (v *SettingsView) SetModelDir(dir string) {
	v.mu.Lock()
	v.modelDir = dir
	v.mu.Unlock()
}

// SetSTTModelDir overrides the base STT model directory (useful for tests or custom model paths).
func (v *SettingsView) SetSTTModelDir(dir string) {
	v.mu.Lock()
	v.sttModelDir = dir
	v.mu.Unlock()
}

// SetSession attaches the application session to coordinate engine reloads.
func (v *SettingsView) SetSession(s *app.Session) {
	v.session = s
	if s != nil {
		s.SetOnMicLevel(v.SyncMicLevel)
		s.SetOnVoiceSubtitle(v.SyncVoiceSubtitlePreview)
		s.SetOnSTTStatus(v.SyncSTTStatus)
		s.AddOnVoiceTranscript(v.SyncVoiceTranscript)
		s.AddOnOBSStatus(func(st obs.ClientStatus) {
			fyne.Do(func() {
				v.refreshOBSMuteSyncStatus()
				if st.State == obs.StateConnected {
					v.refreshOBSMuteSourceOptions(false)
				}
			})
		})
		s.AddOnSubtitlesPauseState(func() {
			fyne.Do(func() {
				v.refreshOBSMuteSyncStatus()
			})
		})
		s.AddOnMicMuteState(func() {
			fyne.Do(func() {
				v.refreshMicMuteControls()
				v.refreshOBSMuteSyncStatus()
				v.updateMicGateStatusText(audio.MinCaptureDBFS, false)
				if s.IsMicMuted() {
					if v.audioInputMicBar != nil {
						v.audioInputMicBar.SetValue(0)
					}
					if v.micLevelBar != nil {
						v.micLevelBar.SetValue(0)
					}
					if v.vsMicLevelBar != nil {
						v.vsMicLevelBar.SetValue(0)
					}
				}
				v.SyncSTTStatus(false, false, "")
			})
		})
	}
}

// SetStatusHandler registers a callback invoked when configuration or audio status updates.
func (v *SettingsView) SetStatusHandler(fn func(msg string)) {
	v.onStatus = fn
}

// SetTooltipShower registers the hover-tooltip presenter (MainWindow reuses its window-level tooltip layer).
func (v *SettingsView) SetTooltipShower(fn func(obj fyne.CanvasObject, tip string, hovered bool)) {
	v.showTooltip = fn
}

// SetHotkeyChangedHandler registers a callback invoked when the user changes the global Panic Mute hotkey.
func (v *SettingsView) SetHotkeyChangedHandler(fn func(hotkey string) error) {
	v.onHotkeyChanged = fn
}

// SetModeToggleHotkeyChangedHandler registers a callback invoked when the user changes the global TTS Mode Toggle hotkey.
func (v *SettingsView) SetModeToggleHotkeyChangedHandler(fn func(hotkey string) error) {
	v.onModeToggleHotkeyChanged = fn
}

// SetTTSOutputModeChangedHandler registers a callback invoked when the TTS Output Mode is updated in Settings.
func (v *SettingsView) SetTTSOutputModeChangedHandler(fn func(mode string)) {
	v.onTTSOutputModeChanged = fn
}

// SetServicesChangedHandler registers a callback invoked when streaming services are enabled or disabled.
func (v *SettingsView) SetServicesChangedHandler(fn func()) {
	v.onServicesChanged = fn
}

// SetModelsChangedHandler registers a callback invoked when enabled TTS voice model packs change.
func (v *SettingsView) SetModelsChangedHandler(fn func()) {
	v.onModelsChanged = fn
}

// SetRemoteChangedHandler registers a callback invoked when remote worker configuration changes.
func (v *SettingsView) SetRemoteChangedHandler(fn func()) {
	v.onRemoteChanged = fn
}

// OpenRemoteProcessingTab switches Settings to the Remote Processing sub-tab (Server & Model State section).
func (v *SettingsView) OpenRemoteProcessingTab() {
	if v.subTabs != nil && v.remoteTabItem != nil {
		v.SyncPlatformTabVisibility()
		v.subTabs.Select(v.remoteTabItem)
	}
	if v.remotePanel != nil {
		v.remotePanel.ScrollTo(2)
	}
}

// SetBackupAppliedHandler registers a callback invoked when a backup or schema snapshot is applied.
func (v *SettingsView) SetBackupAppliedHandler(fn func(newCfg *config.Config, dbRestored bool)) {
	v.onBackupApplied = fn
}

// SetOnAssignVoice registers a callback invoked when a viewer voice is assigned from the Event Logs sub-tab.
func (v *SettingsView) SetOnAssignVoice(fn func(platform, username string)) {
	v.onAssignVoice = fn
	if v.logsView != nil {
		v.logsView.SetOnAssignVoice(fn)
	}
}

// SetPlatformTabs provides the platform configuration views to be hosted inside Settings sub-tabs.
func (v *SettingsView) SetPlatformTabs(twitch *TwitchTabView, yt *YouTubeTabView, tt *TikTokTabView, kick *KickTabView) {
	v.twitchTab = twitch
	v.youtubeTab = yt
	v.tiktokTab = tt
	v.kickTab = kick
}

// SelectPlatformTab switches the active Settings sub-tab to the specified platform.
func (v *SettingsView) SelectPlatformTab(platform string) {
	uiRenderMu.Lock()
	defer uiRenderMu.Unlock()

	if v.subTabs == nil {
		return
	}
	v.SyncPlatformTabVisibility()
	var target *container.TabItem
	switch strings.ToLower(platform) {
	case "twitch":
		target = v.twitchSettingsItem
	case "youtube":
		target = v.youtubeSettingsItem
	case "tiktok":
		target = v.tiktokSettingsItem
	case "kick":
		target = v.kickSettingsItem
	}
	if target != nil {
		found := slices.Contains(v.subTabs.Items, target)
		if !found {
			v.subTabs.Append(target)
		}
		v.subTabs.Select(target)
		v.applySelectedSettingsTab(v.subTabs.Selected())
	}
}

// SelectPluginsTab switches the active Settings sub-tab to Plugins and refreshes plugin cards.
func (v *SettingsView) SelectPluginsTab() {
	if v.subTabs == nil || v.pluginsTabItem == nil {
		return
	}
	v.SyncPlatformTabVisibility()
	if !slices.Contains(v.subTabs.Items, v.pluginsTabItem) {
		v.subTabs.Append(v.pluginsTabItem)
	}
	v.subTabs.Select(v.pluginsTabItem)
	v.applySelectedSettingsTab(v.subTabs.Selected())
	if v.pluginsTab != nil {
		v.pluginsTab.Refresh()
	}
}

// SyncPlatformTabVisibility shows or hides platform sub-tabs in Settings based on enabled status.
func (v *SettingsView) SyncPlatformTabVisibility() {
	if v.subTabs == nil {
		return
	}
	cfg := v.currentConfig()
	items := []*container.TabItem{
		v.generalTabItem,
	}
	if v.audioDevicesTabItem != nil {
		items = append(items, v.audioDevicesTabItem)
	}
	if v.ttsEnabled && v.ttsTabItem != nil {
		items = append(items, v.ttsTabItem)
	}
	if v.voiceDetectionEnabled && v.speechRecTabItem != nil {
		items = append(items, v.speechRecTabItem)
	}
	if v.voiceSubtitlesEnabled && v.voiceSubtitlesTabItem != nil {
		items = append(items, v.voiceSubtitlesTabItem)
	}
	if v.ttsEnabled && v.rulesTabItem != nil {
		items = append(items, v.rulesTabItem)
	}
	if (v.translationEnabled || v.voiceSubtitlesEnabled) && v.translationTabItem != nil {
		items = append(items, v.translationTabItem)
	}
	if v.obsTabItem != nil {
		items = append(items, v.obsTabItem)
	}
	if v.logsTabItem != nil {
		items = append(items, v.logsTabItem)
	}
	if v.remoteTabItem != nil {
		items = append(items, v.remoteTabItem)
	}
	if v.pluginsTabItem != nil {
		items = append(items, v.pluginsTabItem)
	}
	v.syncChatTranslationCardsVisibility()
	v.syncVoiceSubtitlesPageVisibility()
	v.syncLogsPageVisibility()
	if v.overlayChatTTSEd != nil {
		v.overlayChatTTSEd.syncEventColorMode(cfg)
	}
	if v.logsView != nil && v.logsView.logStyleEd != nil {
		v.logsView.logStyleEd.syncEventColorMode(cfg)
	}
	v.refreshWSStatusLabel()
	v.refreshAudioSourceStrips()

	addIfVisible := func(platform string, item *container.TabItem) {
		if item == nil {
			return
		}
		p, ok := cfg.Platforms[platform]
		if !ok || p.EverEnabled || p.Enabled {
			items = append(items, item)
		}
	}

	addIfVisible("twitch", v.twitchSettingsItem)
	addIfVisible("youtube", v.youtubeSettingsItem)
	addIfVisible("tiktok", v.tiktokSettingsItem)
	addIfVisible("kick", v.kickSettingsItem)
	items = append(items, v.syncPluginSettingsSubTabs()...)
	v.subTabs.SetItems(items)
	v.rebuildSettingsSidebar()
	v.applySelectedSettingsTab(v.subTabs.Selected())
	v.RefreshGeneralSummary()
}

func (v *SettingsView) openAudioDevicesTab(subIdx int) {
	if v.subTabs == nil || v.audioDevicesTabItem == nil {
		return
	}
	v.subTabs.Select(v.audioDevicesTabItem)
	if v.audioDevicesPanel != nil && subIdx >= 0 {
		v.audioDevicesPanel.ScrollTo(subIdx)
	}
}

func (v *SettingsView) openSpeechRecognitionTab(subIdx int) {
	if v.subTabs == nil || v.speechRecTabItem == nil {
		return
	}
	v.SyncPlatformTabVisibility()
	v.subTabs.Select(v.speechRecTabItem)
	if v.speechRecPanel != nil && subIdx >= 0 {
		v.speechRecPanel.ScrollTo(subIdx)
	}
}

func (v *SettingsView) hasRunningMicActivityPlugin() bool {
	return v.session != nil && v.session.PluginManager() != nil && v.session.PluginManager().HasRunningMicActivitySubscribers()
}

func (v *SettingsView) refreshAudioSourceStrips() {
	if v == nil {
		return
	}
	cfg := v.currentConfig()
	if cfg == nil {
		return
	}
	micName := strings.TrimSpace(cfg.Audio.MicDeviceName)
	if micName == "" {
		micName = "Default Microphone"
	}
	outName := strings.TrimSpace(cfg.Audio.DeviceName)
	if outName == "" {
		outName = "Default Audio Device"
	}

	if v.ttsOutputDeviceLbl != nil {
		v.ttsOutputDeviceLbl.SetText(outName)
	}
	if v.micGateSourceLbl != nil {
		v.micGateSourceLbl.SetText(micName + " (Shared Microphone Input)")
	}
	if v.sttMicSourceLbl != nil {
		v.sttMicSourceLbl.SetText(micName + " (Shared Microphone Input)")
	}

	initThresh := cfg.Audio.MicThresholdDB
	if initThresh == 0 {
		initThresh = config.DefaultMicThresholdDB
	}
	duckPct := int(math.Round(float64(cfg.Audio.MicDuckLevel) * 100))
	if duckPct <= 0 || duckPct > 100 {
		duckPct = 20
	}
	micGateSummary := "Off (Disabled)"
	switch config.NormalizeMicGateMode(cfg.Audio.MicGateMode) {
	case config.MicGateModeDuck:
		micGateSummary = fmt.Sprintf("Duck TTS to %d%% below %.0f dB", duckPct, initThresh)
	case config.MicGateModePause:
		micGateSummary = fmt.Sprintf("Pause speech above %.0f dB", initThresh)
	}
	if v.ttsMicGateSummaryLbl != nil {
		v.ttsMicGateSummaryLbl.SetText(micGateSummary)
	}

	describeSound := func(enabled bool, customPath, builtinName string) string {
		if !enabled {
			return "Off"
		}
		clean := strings.TrimSpace(customPath)
		if clean == "" {
			return "On — " + builtinName
		}
		return "On — " + filepath.Base(clean)
	}
	if v.ttsOfflineChimeLbl != nil {
		v.ttsOfflineChimeLbl.SetText(describeSound(cfg.TTS.PlayAlertWhenDisabled, cfg.TTS.AlertSoundPath, "Built-in harmonic chime"))
	}
	if v.wakeBeepSummaryLbl != nil {
		v.wakeBeepSummaryLbl.SetText(describeSound(cfg.VoiceDetection.EffectiveWakeSoundEnabled(), "", "Built-in activation beep"))
	}
	if v.translationChimeSummaryLbl != nil {
		v.translationChimeSummaryLbl.SetText(describeSound(cfg.Translation.PlayChimeBeforeSpeak, cfg.Translation.ChimeSoundPath, "Built-in 3-note chime"))
	}
	if v.rulesMentionSoundSummaryLbl != nil {
		if config.NormalizeIgnoreMentionsMode(cfg.GlobalChatRules.IgnoreMentionsMode) == config.IgnoreMentionsOff {
			v.rulesMentionSoundSummaryLbl.SetText("Inactive (select an ignore mode above)")
		} else {
			v.rulesMentionSoundSummaryLbl.SetText(describeSound(cfg.GlobalChatRules.PlayAlertOnIgnoredMention, "", "Built-in alert chime"))
		}
	}

	if v.audioInputConsumersBox != nil {
		gateActive := config.NormalizeMicGateMode(cfg.Audio.MicGateMode) != config.MicGateModeOff
		gateTone := badgeSlate
		if gateActive {
			gateTone = badgeEmerald
		}
		sttTone := badgeSlate
		if cfg.EffectiveVoiceDetectionEnabled() {
			sttTone = badgeEmerald
		}
		subTone := badgeSlate
		if cfg.EffectiveVoiceSubtitlesEnabled() {
			subTone = badgeEmerald
		}
		pluginMicTone := badgeSlate
		if v.hasRunningMicActivityPlugin() {
			pluginMicTone = badgeEmerald
		}
		v.audioInputConsumersBox.Objects = []fyne.CanvasObject{
			NewBadgePill("Mic Ducking Gate", gateTone),
			NewBadgePill("Plugins (Mic Ducking)", pluginMicTone),
			NewBadgePill("Speech Recognition (Whisper)", sttTone),
			NewBadgePill("Live Subtitles", subTone),
			NewBadgePill("Bot Voice Commands", sttTone),
		}
		v.audioInputConsumersBox.Refresh()
	}
}

type mountedPluginSettingsTab struct {
	key  string
	host *PluginTabHost
	item *container.TabItem
}

func (v *SettingsView) syncPluginSettingsSubTabs() []*container.TabItem {
	if v.session == nil || v.session.PluginManager() == nil {
		return nil
	}
	mgr := v.session.PluginManager()
	if v.pluginSubTabs == nil {
		v.pluginSubTabs = make(map[string]*mountedPluginSettingsTab)
	}
	if v.pluginSubImageCache == nil {
		v.pluginSubImageCache = NewPluginImageCache(nil)
	}

	type wantSub struct {
		key        string
		pluginUUID string
		pluginName string
		desc       *pluginv1.ViewDescriptor
	}
	var desired []wantSub
	desiredSet := make(map[string]bool)
	for _, st := range mgr.Plugins() {
		if st.State == pluginhost.StatusDisabled || st.State == pluginhost.StatusAwaitingTrust {
			continue
		}
		for _, vd := range st.Views {
			if vd == nil || vd.GetPlacement() != pluginv1.ViewPlacement_VIEW_PLACEMENT_SETTINGS_SUBTAB {
				continue
			}
			k := st.UUID + ":" + vd.GetId()
			desired = append(desired, wantSub{
				key:        k,
				pluginUUID: st.UUID,
				pluginName: st.Name,
				desc:       vd,
			})
			desiredSet[k] = true
		}
	}

	for key, ps := range v.pluginSubTabs {
		if !desiredSet[key] {
			if ps.host != nil {
				ps.host.Close()
			}
			delete(v.pluginSubTabs, key)
		}
	}

	out := make([]*container.TabItem, 0, len(desired))
	var order []string
	for _, wv := range desired {
		ps := v.pluginSubTabs[wv.key]
		if ps == nil {
			title := strings.TrimSpace(wv.desc.GetTitle())
			if title == "" {
				title = wv.pluginName
			}
			host := NewPluginTabHost(mgr, v.window, v.pluginSubImageCache, wv.pluginUUID, wv.pluginName, wv.desc.GetId(), v.setStatus)
			iconRes := resolvePluginIcon(wv.desc.GetIconName())
			var item *container.TabItem
			if iconRes != nil {
				item = container.NewTabItemWithIcon(title, iconRes, host.Root())
			} else {
				item = container.NewTabItem(title, host.Root())
			}
			ps = &mountedPluginSettingsTab{key: wv.key, host: host, item: item}
			v.pluginSubTabs[wv.key] = ps
		}
		order = append(order, wv.key)
		out = append(out, ps.item)
	}
	v.pluginSubOrder = order
	return out
}

// closePluginSubTabs releases all mounted plugin Settings sub-tabs and status subscriptions.
// Close stops active overlay editor timers, plugin sub-tabs, and subscriptions owned by SettingsView.
func (v *SettingsView) Close() {
	if v == nil {
		return
	}
	if v.overlayChatTTSEd != nil {
		v.overlayChatTTSEd.Close()
	}
	if v.overlaySubtitlesEd != nil {
		v.overlaySubtitlesEd.Close()
	}
	if v.overlayPluginEd != nil {
		v.overlayPluginEd.Close()
	}
	if v.overlayCanvasEd != nil {
		v.overlayCanvasEd.Close()
	}
	if v.logsView != nil {
		v.logsView.Close()
	}
	v.closePluginSubTabs()
	if v.pluginsTab != nil {
		v.pluginsTab.Close()
	}
}

func (v *SettingsView) closePluginSubTabs() {
	if v.searchHighlightTimer != nil {
		v.searchHighlightTimer.Stop()
		v.searchHighlightTimer = nil
	}
	v.searchHighlightGen.Add(1)
	if v.pluginSubUnsub != nil {
		v.pluginSubUnsub()
		v.pluginSubUnsub = nil
	}
	v.remoteClosed.Store(true)
	if v.remoteStatusUnsub != nil {
		v.remoteStatusUnsub()
		v.remoteStatusUnsub = nil
	}
	v.remoteReloadWG.Wait()
	for _, ps := range v.pluginSubTabs {
		if ps.host != nil {
			ps.host.Close()
		}
	}
	clear(v.pluginSubTabs)
	v.pluginSubOrder = nil
}

func (v *SettingsView) currentConfig() *config.Config {
	if v.session != nil {
		return v.session.Config()
	}
	return v.cfg
}

// readConfig returns a shared immutable config snapshot for read-only UI inspections.
// Callers must not mutate the returned Config or its nested slices/maps.
func (v *SettingsView) readConfig() *config.Config {
	if v.session != nil {
		return v.session.ConfigSnapshot()
	}
	return v.cfg
}

// RefreshVoices updates the global voice field when enabled model packs change.
func (v *SettingsView) RefreshVoices() {
	fyne.Do(func() {
		cfg := v.currentConfig()
		v.initializing = true
		defer func() { v.initializing = false }()

		if v.globalVoiceField != nil {
			defVoice := cfg.GlobalChatRules.DefaultVoice
			if strings.TrimSpace(defVoice) == "" {
				if labels := tts.VoiceDisplayLabelsForModels(cfg.TTS.EffectiveEnabledModels()); len(labels) > 0 {
					defVoice = tts.VoiceIDFromLabel(labels[0])
				}
			}
			defSpeed := cfg.GlobalChatRules.DefaultSpeed
			if defSpeed <= 0 {
				defSpeed = 1.0
			}
			v.globalVoiceField.SetVoiceSpeedPitch(defVoice, defSpeed, cfg.GlobalChatRules.DefaultPitch)
		}
		if v.rulesPermittedVoicesLabel != nil {
			v.rulesPermittedVoicesLabel.SetText(FormatPermittedVoicesSummary(cfg.TTS.EffectiveEnabledModels(), cfg.GlobalChatRules.DisabledChatterVoices))
		}
		v.syncAutoBlendUIState(cfg)
		v.refreshPlatformOverrides()
	})
}

func (v *SettingsView) refreshPlatformOverrides() {
	if v.twitchTab != nil && v.twitchTab.overrides != nil {
		v.twitchTab.overrides.Refresh()
	}
	if v.youtubeTab != nil && v.youtubeTab.overrides != nil {
		v.youtubeTab.overrides.Refresh()
	}
	if v.tiktokTab != nil && v.tiktokTab.overrides != nil {
		v.tiktokTab.overrides.Refresh()
	}
	if v.kickTab != nil && v.kickTab.overrides != nil {
		v.kickTab.overrides.Refresh()
	}
}

// SyncTTSState updates all Settings controls to reflect whether TTS is enabled or disabled.
func (v *SettingsView) SyncTTSState(enabled bool) {
	v.ttsEnabled = enabled
	fyne.Do(func() {
		if v.enableTTSCheck != nil && v.enableTTSCheck.Checked != enabled {
			v.initializing = true
			v.enableTTSCheck.SetChecked(enabled)
			v.initializing = false
		}
		if v.globalVoiceCard != nil {
			if enabled {
				v.globalVoiceCard.Show()
			} else {
				v.globalVoiceCard.Hide()
			}
		}
		if v.ttsOutputModeCard != nil {
			if enabled {
				v.ttsOutputModeCard.Show()
			} else {
				v.ttsOutputModeCard.Hide()
			}
		}
		if v.micGateCard != nil {
			if enabled {
				v.micGateCard.Show()
			} else {
				v.micGateCard.Hide()
			}
		}
		if v.generalBox != nil {
			v.generalBox.Refresh()
		}
		if v.ttsBox != nil {
			v.ttsBox.Refresh()
		}
		if v.ttsPanel != nil {
			v.ttsPanel.SyncVisibility()
		}
		v.SyncPlatformTabVisibility()
		v.RefreshGeneralSummary()
	})
}

func (v *SettingsView) setTTSModeBadge(mode string, speakingActive, userIdle bool, timeoutSec int) {
	summary := FormatTTSModeStatusSummary(mode, speakingActive, userIdle, timeoutSec)
	if v.ttsModeStatusLabel != nil {
		setStatusIndicator(
			v.ttsModeStatusDot,
			v.ttsModeStatusLabel,
			TTSModeStatusDotResource(mode, speakingActive, userIdle),
			summary,
		)
	}
	if v.ttsModeBadgeSlot != nil {
		tone := badgeSlate
		if speakingActive {
			tone = badgeEmerald
		} else if config.NormalizeTTSOutputMode(mode) == config.TTSModeAutoIdle {
			tone = badgeAmber
		}
		v.ttsModeBadgeSlot.Objects = []fyne.CanvasObject{NewBadgePill(summary, tone)}
		v.ttsModeBadgeSlot.Refresh()
	}
}

// SyncTTSModeState synchronizes the Settings TTS Output Mode controls and live status indicator.
func (v *SettingsView) SyncTTSModeState(mode string, speakingActive bool, userIdle bool) {
	fyne.Do(func() {
		cfg := v.currentConfig()
		v.initializing = true
		defer func() { v.initializing = false }()

		if v.ttsOutputModeSelect != nil {
			target := FormatTTSOutputModeLabel(mode)
			if v.ttsOutputModeSelect.Selected != target {
				v.ttsOutputModeSelect.SetSelected(target)
			}
		}
		timeoutSec := config.DefaultIdleTimeoutSeconds
		if cfg != nil && cfg.TTS.IdleTimeoutSeconds > 0 {
			timeoutSec = cfg.TTS.IdleTimeoutSeconds
		}
		if v.idleTimeoutSelect != nil {
			targetIdle := FormatIdleTimeoutLabel(timeoutSec)
			if v.idleTimeoutSelect.Selected != targetIdle {
				v.idleTimeoutSelect.SetSelected(targetIdle)
			}
			if config.NormalizeTTSOutputMode(mode) == config.TTSModeAutoIdle {
				v.idleTimeoutSelect.Enable()
			} else {
				v.idleTimeoutSelect.Disable()
			}
		}
		v.setTTSModeBadge(mode, speakingActive, userIdle, timeoutSec)
	})
}

// SyncLoggingState synchronizes settings log retention controls with logging enabled state.
func (v *SettingsView) SyncLoggingState(enabled bool) {
	v.loggingEnabled = enabled
	fyne.Do(func() {
		if v.enableLogCheck != nil && v.enableLogCheck.Checked != enabled {
			v.initializing = true
			v.enableLogCheck.SetChecked(enabled)
			v.initializing = false
		}
		if v.logsView != nil {
			v.logsView.SyncLoggingState(enabled)
		}
		v.syncLogsPageVisibility()
		v.SyncPlatformTabVisibility()
		v.RefreshGeneralSummary()
	})
}

func (v *SettingsView) syncLogsPageVisibility() {
	if v.logsEventPage != nil {
		if v.loggingEnabled {
			v.logsEventPage.Show()
		} else {
			v.logsEventPage.Hide()
		}
	}
	if v.logsPanel != nil {
		v.logsPanel.SyncVisibility()
	}
}

func (v *SettingsView) wirePanelBreadcrumbCallbacks() {
	panels := []*sectionedPanel{
		v.generalPanel,
		v.logsPanel,
		v.audioDevicesPanel,
		v.ttsPanel,
		v.speechRecPanel,
		v.voiceSubtitlesPanel,
		v.rulesPanel,
		v.translationPanel,
		v.obsPanel,
	}
	if v.twitchTab != nil {
		panels = append(panels, v.twitchTab.panel)
	}
	if v.youtubeTab != nil {
		panels = append(panels, v.youtubeTab.panel)
	}
	if v.tiktokTab != nil {
		panels = append(panels, v.tiktokTab.panel)
	}
	if v.kickTab != nil {
		panels = append(panels, v.kickTab.panel)
	}
	for _, p := range panels {
		if p == nil {
			continue
		}
		p.OnChanged = func(_ int) {
			if v.subTabs != nil {
				v.updateSettingsBreadcrumb(v.subTabs.Selected())
			}
		}
	}
}

// SyncFromConfig updates the service checkboxes in Settings when modified from a platform tab.
func (v *SettingsView) SyncFromConfig() {
	uiRenderMu.Lock()
	locked := true
	defer func() {
		if locked {
			uiRenderMu.Unlock()
		}
	}()

	v.cfg = v.currentConfig()
	v.initializing = true
	defer func() { v.initializing = false }()

	if v.twitchCheck != nil {
		p, ok := v.cfg.Platforms["twitch"]
		v.twitchCheck.SetChecked(!ok || p.EverEnabled || p.Enabled)
	}
	if v.youtubeCheck != nil {
		p, ok := v.cfg.Platforms["youtube"]
		v.youtubeCheck.SetChecked(!ok || p.EverEnabled || p.Enabled)
	}
	if v.tiktokCheck != nil {
		p, ok := v.cfg.Platforms["tiktok"]
		v.tiktokCheck.SetChecked(!ok || p.EverEnabled || p.Enabled)
	}
	if v.kickCheck != nil {
		p, ok := v.cfg.Platforms["kick"]
		v.kickCheck.SetChecked(!ok || p.EverEnabled || p.Enabled)
	}
	if v.uiScaleSelect != nil {
		v.uiScaleSelect.SetSelected(FormatUIScaleLabel(v.cfg.UIScale))
	}
	if v.keepInTrayCheck != nil {
		v.keepInTrayCheck.SetChecked(v.cfg.Tray.EffectiveKeepInTrayOnClose())
	}
	if v.startMinimizedCheck != nil {
		v.startMinimizedCheck.SetChecked(v.cfg.Tray.StartMinimizedToTray)
	}
	v.syncMicGateControlsFromConfig()
	v.syncSpatialAudioControlsFromConfig()
	v.refreshExtraOutputs()
	if v.globalVoiceField != nil {
		v.globalVoiceField.SetVoiceSpeedPitch(v.cfg.GlobalChatRules.DefaultVoice, v.cfg.GlobalChatRules.DefaultSpeed, v.cfg.GlobalChatRules.DefaultPitch)
	}
	if v.rulesNamesCheck != nil {
		v.rulesNamesCheck.SetChecked(v.cfg.GlobalChatRules.SpeakNames)
	}
	if v.rulesNaturalizeCheck != nil {
		v.rulesNaturalizeCheck.SetChecked(v.cfg.GlobalChatRules.NaturalizeNames)
	}
	if v.rulesCoalesceSelect != nil {
		v.rulesCoalesceSelect.SetSelected(CoalesceSecondsToOption(v.cfg.GlobalChatRules.CoalesceConsecutiveSeconds))
		if v.cfg.GlobalChatRules.SpeakNames {
			v.rulesCoalesceSelect.Enable()
		} else {
			v.rulesCoalesceSelect.Disable()
		}
	}
	if v.rulesEmotesCheck != nil {
		v.rulesEmotesCheck.SetChecked(v.cfg.GlobalChatRules.SpeakEmotes)
	}
	if v.rulesDedupeCheck != nil {
		v.rulesDedupeCheck.SetChecked(v.cfg.GlobalChatRules.DeduplicateEmotes)
		if v.cfg.GlobalChatRules.SpeakEmotes {
			v.rulesDedupeCheck.SetText("Deduplicate Emotes per Sentence")
			v.rulesDedupeCheck.Enable()
		} else {
			v.rulesDedupeCheck.SetText("Deduplicate Emotes per Sentence (requires Speak Emotes)")
			v.rulesDedupeCheck.Disable()
		}
	}
	if v.rulesStripEmotePrefixesCheck != nil {
		v.rulesStripEmotePrefixesCheck.SetChecked(v.cfg.GlobalChatRules.StripEmotePrefixes)
		if v.cfg.GlobalChatRules.SpeakEmotes {
			v.rulesStripEmotePrefixesCheck.SetText("Strip Twitch Emote Prefixes")
			v.rulesStripEmotePrefixesCheck.Enable()
		} else {
			v.rulesStripEmotePrefixesCheck.SetText("Strip Twitch Emote Prefixes (requires Speak Emotes)")
			v.rulesStripEmotePrefixesCheck.Disable()
		}
	}
	if v.rulesDupWordsSelect != nil {
		v.rulesDupWordsSelect.SetSelected(DuplicateWordsToOption(v.cfg.GlobalChatRules.MaxDuplicateWords))
	}
	if v.rulesStripZalgoCheck != nil {
		v.rulesStripZalgoCheck.SetChecked(v.cfg.GlobalChatRules.StripZalgo)
	}
	if v.rulesStripASCIIArtCheck != nil {
		v.rulesStripASCIIArtCheck.SetChecked(v.cfg.GlobalChatRules.StripASCIIArt)
	}
	if v.rulesCopypastaSelect != nil {
		v.rulesCopypastaSelect.SetSelected(CopypastaSecondsToOption(v.cfg.GlobalChatRules.DeduplicateCopypastaWindowSeconds))
	}
	if v.rulesPlatformCheck != nil {
		v.rulesPlatformCheck.SetChecked(v.cfg.GlobalChatRules.SpeakPlatformName)
	}
	if v.rulesMentionsModeSelect != nil {
		v.rulesMentionsModeSelect.SetSelected(IgnoreMentionsModeToOption(v.cfg.GlobalChatRules.IgnoreMentionsMode))
	}
	if v.rulesAllowBroadcasterCheck != nil {
		v.rulesAllowBroadcasterCheck.SetChecked(v.cfg.GlobalChatRules.AllowBroadcasterMentions)
		if config.NormalizeIgnoreMentionsMode(v.cfg.GlobalChatRules.IgnoreMentionsMode) != config.IgnoreMentionsOff {
			v.rulesAllowBroadcasterCheck.Enable()
		} else {
			v.rulesAllowBroadcasterCheck.Disable()
		}
	}
	if v.rulesPlayAlertIgnoredMentionCheck != nil {
		v.rulesPlayAlertIgnoredMentionCheck.SetChecked(v.cfg.GlobalChatRules.PlayAlertOnIgnoredMention)
		if config.NormalizeIgnoreMentionsMode(v.cfg.GlobalChatRules.IgnoreMentionsMode) != config.IgnoreMentionsOff {
			v.rulesPlayAlertIgnoredMentionCheck.Enable()
		} else {
			v.rulesPlayAlertIgnoredMentionCheck.Disable()
		}
	}
	ignoreActive := config.NormalizeIgnoreMentionsMode(v.cfg.GlobalChatRules.IgnoreMentionsMode) != config.IgnoreMentionsOff
	if v.rulesMentionSubBox != nil {
		if ignoreActive {
			v.rulesMentionSubBox.Show()
		} else {
			v.rulesMentionSubBox.Hide()
		}
	}
	if v.rulesMentionHintWrap != nil {
		if ignoreActive {
			v.rulesMentionHintWrap.Hide()
		} else {
			v.rulesMentionHintWrap.Show()
		}
	}
	if v.rulesHashVoicesCheck != nil {
		v.rulesHashVoicesCheck.SetChecked(v.cfg.GlobalChatRules.HashChatterVoices)
	}
	if v.rulesSmartGenderCheck != nil {
		v.rulesSmartGenderCheck.SetChecked(v.cfg.GlobalChatRules.SmartGenderVoices)
		if v.cfg.GlobalChatRules.HashChatterVoices {
			v.rulesSmartGenderCheck.Enable()
		} else {
			v.rulesSmartGenderCheck.Disable()
		}
	}
	if v.rulesUnknownGenderSelect != nil {
		v.rulesUnknownGenderSelect.SetSelected(UnknownGenderPolicyToOption(v.cfg.GlobalChatRules.UnknownGenderPolicy))
		if v.cfg.GlobalChatRules.HashChatterVoices && v.cfg.GlobalChatRules.SmartGenderVoices {
			v.rulesUnknownGenderSelect.Enable()
		} else {
			v.rulesUnknownGenderSelect.Disable()
		}
	}
	if v.rulesPermittedVoicesLabel != nil {
		v.rulesPermittedVoicesLabel.SetText(FormatPermittedVoicesSummary(v.cfg.TTS.EffectiveEnabledModels(), v.cfg.GlobalChatRules.DisabledChatterVoices))
	}
	if v.rulesPermittedVoicesBtn != nil {
		if v.cfg.GlobalChatRules.HashChatterVoices {
			v.rulesPermittedVoicesBtn.Enable()
		} else {
			v.rulesPermittedVoicesBtn.Disable()
		}
	}
	if v.rulesAvoidReservedCheck != nil {
		v.rulesAvoidReservedCheck.SetChecked(v.cfg.GlobalChatRules.AvoidReservedChatterVoices)
		if v.cfg.GlobalChatRules.HashChatterVoices {
			v.rulesAvoidReservedCheck.Enable()
		} else {
			v.rulesAvoidReservedCheck.Disable()
		}
	}
	if v.rulesAutoBlendSlider != nil {
		v.rulesAutoBlendSlider.SetValue(float64(config.NormalizeAutoBlendCount(v.cfg.GlobalChatRules.AutoBlendCount)))
	}
	v.syncAutoBlendUIState(v.cfg)
	if v.defaultBadWordsCheck != nil {
		v.defaultBadWordsCheck.SetChecked(v.cfg.Safety.BlockDefaultBadWords)
	}
	if v.knownBotsCheck != nil {
		v.knownBotsCheck.SetChecked(v.cfg.Bots.IgnoreKnownBots)
	}
	if v.ignoreBroadcasterCheck != nil {
		v.ignoreBroadcasterCheck.SetChecked(v.cfg.Bots.IgnoreBroadcaster)
	}
	if v.autoUpdateBotsCheck != nil {
		v.autoUpdateBotsCheck.SetChecked(v.cfg.Bots.AutoUpdate)
	}
	if v.refreshWords != nil {
		v.refreshWords()
	}
	if v.refreshBots != nil {
		v.refreshBots()
	}
	if v.syncTTSControls != nil {
		v.syncTTSControls()
	}
	v.refreshPlatformOverrides()
	if v.ttsOutputModeSelect != nil {
		v.ttsOutputModeSelect.SetSelected(FormatTTSOutputModeLabel(v.cfg.TTS.OutputMode))
	}
	if v.idleTimeoutSelect != nil {
		v.idleTimeoutSelect.SetSelected(FormatIdleTimeoutLabel(v.cfg.TTS.IdleTimeoutSeconds))
	}
	if v.playAlertCheck != nil {
		v.playAlertCheck.SetChecked(v.cfg.TTS.PlayAlertWhenDisabled)
	}
	if v.alertSoundEntry != nil {
		v.alertSoundEntry.SetText(v.cfg.TTS.AlertSoundPath)
	}
	if v.wsTTSOverlayCheck != nil {
		v.wsTTSOverlayCheck.SetChecked(v.cfg.WebSocket.TTSOverlayEnabled)
	}
	if v.wsOverlayModeRadio != nil {
		if config.NormalizeOverlayMode(v.cfg.WebSocket.OverlayMode) == "individual" {
			v.wsOverlayModeRadio.SetSelected("Individual Browser Sources (Separate OBS Sources)")
		} else {
			v.wsOverlayModeRadio.SetSelected("Unified Canvas (Single OBS Browser Source)")
		}
		v.lastOverlayModeUISig = ""
	}
	if v.wsChatOverlayCheck != nil {
		v.wsChatOverlayCheck.SetChecked(v.cfg.WebSocket.ChatOverlayEnabled)
	}
	if v.wsChatOverlaySummaryCheck != nil {
		v.wsChatOverlaySummaryCheck.SetChecked(v.cfg.WebSocket.ChatOverlayShowSummary)
	}
	if v.wsChatOverlayTikTokLikesCounterCheck != nil {
		v.wsChatOverlayTikTokLikesCounterCheck.SetChecked(v.cfg.WebSocket.ChatOverlayShowTikTokLikesCounter)
	}
	if v.wsChatOverlayTikTokLikesModeSelect != nil {
		v.wsChatOverlayTikTokLikesModeSelect.SetSelected(formatChatOverlayTikTokLikesModeOption(v.cfg.WebSocket.EffectiveChatOverlayTikTokLikesMode()))
	}
	if v.wsChatOverlayGroupCheck != nil {
		v.wsChatOverlayGroupCheck.SetChecked(v.cfg.WebSocket.ChatOverlayGroupMessages)
	}
	if v.wsChatOverlayFadeSelect != nil {
		v.wsChatOverlayFadeSelect.SetSelected(formatChatOverlayFadeOption(v.cfg.WebSocket.ChatOverlayFadeSeconds))
	}
	if v.wsChatOverlaySummaryPosSelect != nil {
		if config.NormalizeChatOverlaySummaryPosition(v.cfg.WebSocket.ChatOverlaySummaryPosition) == config.SummaryPositionTop {
			v.wsChatOverlaySummaryPosSelect.SetSelected("Top")
		} else {
			v.wsChatOverlaySummaryPosSelect.SetSelected("Bottom (Default)")
		}
	}
	if v.wsChatOverlayScrollDirSelect != nil {
		if config.NormalizeChatOverlayScrollDirection(v.cfg.WebSocket.ChatOverlayScrollDirection) == config.ScrollDirectionDown {
			v.wsChatOverlayScrollDirSelect.SetSelected("Scroll Down (Newest at Top)")
		} else {
			v.wsChatOverlayScrollDirSelect.SetSelected("Scroll Up (Newest at Bottom)")
		}
	}
	v.RefreshChatOverlayPresets()
	if v.wsEnabledCheck != nil {
		v.wsEnabledCheck.SetChecked(v.cfg.WebSocket.Enabled)
	}
	if v.wsHostEntry != nil {
		v.wsHostEntry.SetText(v.cfg.WebSocket.Host)
	}
	if v.wsPortEntry != nil {
		v.wsPortEntry.SetText(strconv.Itoa(v.cfg.WebSocket.Port))
	}
	if v.wsTokenEntry != nil {
		v.wsTokenEntry.SetText(v.wsAuthToken())
	}
	if v.wsOverlayCustomEntry != nil {
		v.wsOverlayCustomEntry.SetText(v.cfg.WebSocket.OverlayHost)
	}
	v.listLANInterfaces(true)
	v.refreshListenSelectOptions()
	v.refreshOverlayHostSelectOptions()
	v.refreshWSStatusLabel()
	if v.checkUpdatesCheck != nil {
		v.checkUpdatesCheck.SetChecked(v.cfg.Update.CheckOnStartup)
	}
	if v.enableTranslationCheck != nil {
		v.translationEnabled = v.cfg.Translation.Enabled
		v.enableTranslationCheck.SetChecked(v.cfg.Translation.Enabled)
	}
	v.voiceDetectionEnabled = v.cfg.EffectiveVoiceDetectionEnabled()
	v.voiceSubtitlesEnabled = v.cfg.EffectiveVoiceSubtitlesEnabled()
	if v.enableVoiceDetectionCheck != nil {
		v.enableVoiceDetectionCheck.SetChecked(v.voiceDetectionEnabled)
	}
	if v.enableVoiceSubtitlesCheck != nil {
		v.enableVoiceSubtitlesCheck.SetChecked(v.cfg.VoiceSubtitles.Enabled)
	}
	v.syncVoiceSubtitlesPageVisibility()
	if v.generalBox != nil {
		v.generalBox.Refresh()
	}
	if v.generalPanel != nil {
		v.generalPanel.SyncVisibility()
	}
	if v.wsSubtitlesOverlayCheck != nil {
		v.wsSubtitlesOverlayCheck.SetChecked(v.cfg.WebSocket.SubtitlesOverlayEnabled)
	}
	if v.wsOverlayDesignerCheck != nil {
		v.wsOverlayDesignerCheck.SetChecked(v.cfg.WebSocket.OverlayDesignerEnabled)
	}
	if v.overlayCanvasEd != nil {
		v.overlayCanvasEd.RefreshFromConfig()
	}
	if v.pluginsTab != nil {
		v.pluginsTab.Refresh()
	}
	v.syncVoiceSubtitlesControlsFromConfig()
	v.refreshVoiceDetectionSummary()
	v.SyncSTTStatus(false, false, "")
	v.SyncPlatformTabVisibility()
	if v.translationTargetSelect != nil {
		v.translationTargetSelect.SetSelected(FormatTranslationTargetLangOption(v.cfg.Translation.TargetLang))
	}
	if v.translationConfSelect != nil {
		v.translationConfSelect.SetSelected(FormatTranslationConfidenceOption(v.cfg.Translation.MinConfidence))
	}
	if v.translationProviderSelect != nil {
		v.translationProviderSelect.SetSelected(FormatTranslationProviderOption(v.cfg.Translation.Provider))
	}
	if v.translationEndpointEntry != nil {
		v.translationEndpointEntry.SetText(v.cfg.Translation.EndpointURL)
	}
	if v.translationModelEntry != nil {
		v.translationModelEntry.SetText(v.cfg.Translation.Model)
	}
	if v.translationAPIKeyEntry != nil {
		keyVal := v.cfg.Translation.APIKey
		if v.session != nil {
			keyVal = v.session.TranslationAPIKey()
		}
		v.translationAPIKeyEntry.SetText(keyVal)
	}
	v.syncTranslationProviderFields()
	if v.translationIgnoreRefresh != nil {
		v.translationIgnoreRefresh()
	}
	v.refreshWSStatusLabel()
	if v.logsView != nil {
		uiRenderMu.Unlock()
		locked = false
		v.logsView.SyncFromConfig()
		uiRenderMu.Lock()
		locked = true
	}
	v.syncRemoteControlsFromConfig()
	v.RefreshGeneralSummary()
}

func (v *SettingsView) setStatus(msg string) {
	fyne.Do(func() {
		if v.statusLabel != nil {
			v.statusLabel.SetText(msg)
		}
		if v.onStatus != nil {
			v.onStatus(msg)
		}
	})
}

func (v *SettingsView) updateConfig(fn func(c *config.Config)) {
	if v.initializing {
		return
	}
	if v.session != nil {
		_ = v.session.UpdateConfig(fn)
		v.cfg = v.session.Config()
	} else {
		fn(v.cfg)
	}
	v.RefreshGeneralSummary()
	v.setStatus("Settings saved.")
}

// Build generates the Fyne CanvasObject containing the sub-tabbed Settings interface.
func (v *SettingsView) Build() fyne.CanvasObject {
	v.initializing = true
	defer func() { v.initializing = false }()

	v.statusLabel = widget.NewLabelWithStyle("Ready.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})

	// Register device fallback listener if player is present
	if v.player != nil {
		v.player.SetFallbackListener(func(reason string) {
			fyne.Do(func() {
				v.setStatus("Warning: Audio Alert: " + reason)
				dialog.ShowInformation("Audio Device Fallback", reason, v.window)
			})
		})
	}

	v.featuresCard = v.buildFeaturesCard()
	v.ttsOutputModeCard = v.buildTTSOutputModeCard()
	v.overlayCanvasEd = newOverlayCanvasEditor(v)
	v.overlayChatTTSEd = newChatTTSStyleEditor(v)
	v.overlaySubtitlesEd = newSubtitlesStyleEditor(v)
	v.overlayPluginEd = newPluginOverlayStyleEditor(v)
	v.wsControlCard, v.wsPluginOverlaysCard, v.wsAPICard = v.buildWSControlCards()
	servicesCard := v.buildServicesCard()
	trayCard := v.buildTrayCard()
	v.globalVoiceCard = v.buildGlobalVoiceCard()
	v.audioCard, v.micGateCard = v.buildAudioCards()
	v.spatialAudioCard = v.buildSpatialAudioCard()
	botsCard := v.buildBotsCard()
	displayCard := v.buildDisplayCard()
	backupCard, dataSafetyCard := v.buildBackupCards()
	ttsHardwareCard, ttsPacksCard := v.buildTTSCards()
	v.voiceBlender = NewVoiceBlenderView(
		v.window,
		v.session,
		v.setStatus,
		func() {
			v.RefreshVoices()
			if v.onModelsChanged != nil {
				v.onModelsChanged()
			}
			v.settingsSearchDirty = true
		},
		func() {
			if v.ttsPanel != nil {
				v.ttsPanel.ScrollTo(3)
			}
		},
	)
	rulesCard, voicesRulesCard := v.buildRulesCards()
	safetyCard := v.buildSafetyCard()

	if !v.ttsEnabled {
		v.ttsOutputModeCard.Hide()
		v.globalVoiceCard.Hide()
		v.micGateCard.Hide()
	}

	v.logsView = NewLogsView(v.window, v.session)
	v.logsView.SetStatusHandler(v.setStatus)
	v.logsView.SetOnAssignVoice(v.onAssignVoice)
	v.logsView.SetOnChatScaleChanged(v.onChatScaleChanged)
	v.logsView.SetOnLogLayoutChanged(v.onLogLayoutChanged)
	v.logsView.SetOnLogStyleChanged(v.onLogStyleChanged)
	v.logsView.SetOnAnimateEmotesChanged(v.onAnimateEmotesChanged)

	summaryCard := v.buildGeneralSummaryCard()
	v.generalPanel = newPagedSectionPanel([]panelSection{
		{Label: "Features & Services", Target: container.NewVBox(v.featuresCard, servicesCard, trayCard, newPaddingBox(0, 0, 0, 8, summaryCard))},
		{Label: "Display & Appearance", Target: container.NewVBox(displayCard, v.logsView.BuildChatDisplayCard(), v.logsView.BuildLogAppearanceCard())},
	})

	v.obsPanel = newPagedSectionPanel([]panelSection{
		{Label: "Core Overlays", Target: v.wsControlCard},
		{Label: "Stream Deck & API", Target: v.wsAPICard},
	})

	v.ttsPanel = newPagedSectionPanel([]panelSection{
		{Label: "Voice & Output Mode", Target: container.NewVBox(v.buildRemoteModeBanner("tts"), v.globalVoiceCard, newPaddingBox(0, 4, 0, 0, v.ttsOutputModeCard))},
		{Label: "Mic Gate", Target: v.micGateCard},
		{Label: "Performance & Impact", Target: ttsHardwareCard},
		{Label: "Model Packs & Tuning", Target: ttsPacksCard},
		{Label: "Voice Blender", Target: v.voiceBlender.Root()},
	})

	generalTabContent := v.generalPanel.Root()
	obsTabContent := v.obsPanel.Root()
	ttsTabContent := v.ttsPanel.Root()

	v.rulesPanel = newPagedSectionPanel([]panelSection{
		{Label: "Chat Rules", Target: rulesCard},
		{Label: "Auto-Voices", Target: voicesRulesCard},
		{Label: "Bot Filtering", Target: botsCard},
		{Label: "Safety & Hotkeys", Target: safetyCard},
	})
	rulesTabContent := v.rulesPanel.Root()

	v.logsEventPage = container.NewVBox(
		v.logsView.BuildRetentionCard(),
		v.logsView.BuildStorageMaintenanceCard(),
	)
	v.logsBackupsPage = container.NewVBox(backupCard, dataSafetyCard)
	if !v.loggingEnabled {
		v.logsEventPage.Hide()
	}
	v.logsPanel = newPagedSectionPanel([]panelSection{
		{Label: "Event Logs", Target: v.logsEventPage},
		{Label: "Backups & Recovery", Target: v.logsBackupsPage},
	})
	logsTabContent := v.logsPanel.Root()

	v.generalTabItem = container.NewTabItemWithIcon("General", theme.SettingsIcon(), generalTabContent)
	v.obsTabItem = container.NewTabItemWithIcon("OBS & Overlays", resTabOverlays, obsTabContent)
	v.pluginsTab = NewPluginsTabView(v.window, v.session, v.setStatus)
	v.pluginsTab.SetOnOpenTab(v.onPluginOpenTab)
	v.pluginsTabItem = container.NewTabItemWithIcon("Plugins", resTabPlugins, v.pluginsTab.Build())
	v.ttsTabItem = container.NewTabItemWithIcon("Text-to-Speech", theme.VolumeUpIcon(), ttsTabContent)
	v.translationTabItem = container.NewTabItemWithIcon("Translation", resTabTranslation, v.buildTranslationTab())
	v.speechRecTabItem = container.NewTabItemWithIcon("Speech Recognition", resTabSpeechRec, v.buildSpeechRecognitionTab())
	v.voiceSubtitlesTabItem = container.NewTabItemWithIcon("Subtitles", resTabVoiceSubtitles, v.buildVoiceSubtitlesTab())
	v.rulesTabItem = container.NewTabItemWithIcon("Rules & Safety", resTabRulesSafety, rulesTabContent)
	v.remoteTabItem = container.NewTabItemWithIcon("Remote Processing", theme.ComputerIcon(), v.buildRemoteProcessingTab())
	v.logsTabItem = container.NewTabItemWithIcon("Logs & Backups", resTabLogStorage, logsTabContent)

	v.soundsAlertsCard = v.buildSoundsAlertsCard()
	v.vsOBSMuteCard = v.buildOBSMicMuteCard()
	v.audioDevicesPanel = newPagedSectionPanel([]panelSection{
		{Label: "Input", Target: container.NewVBox(v.audioInputCard, newPaddingBox(0, 6, 0, 0, v.vsOBSMuteCard))},
		{Label: "Output", Target: container.NewVBox(v.audioCard, newPaddingBox(0, 6, 0, 0, v.spatialAudioCard))},
		{Label: "Sounds & Alerts", Target: v.soundsAlertsCard},
	})
	v.refreshMicMuteControls()
	v.audioDevicesTabItem = container.NewTabItemWithIcon("Audio & Devices", resTabAudioDevices, v.audioDevicesPanel.Root())

	if v.twitchTab != nil {
		v.twitchSettingsItem = container.NewTabItemWithIcon("Twitch", resPlatformTwitch, v.twitchTab.Build())
	}
	if v.youtubeTab != nil {
		v.youtubeSettingsItem = container.NewTabItemWithIcon("YouTube", resPlatformYouTube, v.youtubeTab.Build())
	}
	if v.tiktokTab != nil {
		v.tiktokSettingsItem = container.NewTabItemWithIcon("TikTok", resPlatformTikTok, v.tiktokTab.Build())
	}
	if v.kickTab != nil {
		v.kickSettingsItem = container.NewTabItemWithIcon("Kick", resPlatformKick, v.kickTab.Build())
	}

	v.wirePanelBreadcrumbCallbacks()
	v.subTabs = newSettingsTabModel(v.generalTabItem, v.audioDevicesTabItem, v.ttsTabItem, v.rulesTabItem, v.logsTabItem)
	sidebarRoot := v.buildSettingsSidebarRoot()
	if v.session != nil && v.session.PluginManager() != nil && v.pluginSubUnsub == nil {
		v.pluginSubUnsub = v.session.PluginManager().SubscribeStatusChange(func() {
			fyne.Do(func() {
				v.SyncPlatformTabVisibility()
				v.refreshWSStatusLabel()
				v.refreshAudioSourceStrips()
				v.syncMicGateEnablement(v.cfg.Audio.MicGateMode)
				v.updateMicGateStatusText(audio.MinCaptureDBFS, v.micGateActive.Load())
				v.SyncTTSState(v.ttsEnabled)
			})
		})
	}
	v.SyncPlatformTabVisibility()
	v.SyncTTSState(v.ttsEnabled)

	return sidebarRoot
}

func (v *SettingsView) buildFeaturesCard() *SectionCard {
	cfg := v.currentConfig()

	v.enableTTSCheck = widget.NewCheck("Enable Text-to-Speech (TTS)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.Enabled = checked
		})
		v.ttsEnabled = checked
		if !checked {
			if v.session != nil {
				if eng := v.session.Engine(); eng != nil {
					_ = eng.Close()
					v.session.SetEngine(nil)
				}
				tts.ReclaimOSMemory()
			}
			v.setStatus("Text-to-Speech disabled.")
		} else {
			v.setStatus("Enabling Text-to-Speech...")
			if v.session == nil || v.session.Engine() == nil {
				v.reloadTTSEngine(v.refreshPackLabels)
			} else {
				v.setStatus("Text-to-Speech enabled.")
			}
		}
		if v.ttsOutputModeCard != nil {
			if checked {
				v.ttsOutputModeCard.Show()
			} else {
				v.ttsOutputModeCard.Hide()
			}
		}
		if v.globalVoiceCard != nil {
			if checked {
				v.globalVoiceCard.Show()
			} else {
				v.globalVoiceCard.Hide()
			}
		}
		if v.micGateCard != nil {
			if checked {
				v.micGateCard.Show()
			} else {
				v.micGateCard.Hide()
			}
		}
		if v.generalBox != nil {
			v.generalBox.Refresh()
		}
		if v.ttsBox != nil {
			v.ttsBox.Refresh()
		}
		if v.ttsPanel != nil {
			v.ttsPanel.SyncVisibility()
		}
		v.SyncPlatformTabVisibility()
		if v.onTTSChanged != nil {
			v.onTTSChanged(checked)
		}
		v.SyncTTSState(checked)
	})
	v.enableTTSCheck.SetChecked(cfg.TTS.Enabled)

	v.enableLogCheck = widget.NewCheck("Enable Event Logging", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Logging.Enabled = checked
		})
		v.loggingEnabled = checked
		if v.session != nil && v.session.EventLogger() != nil {
			v.session.EventLogger().SetEnabled(checked)
		}
		if v.logsView != nil {
			v.logsView.SyncLoggingState(checked)
		}
		v.SyncPlatformTabVisibility()
		if v.onLoggingChanged != nil {
			v.onLoggingChanged(checked)
		}
		if checked {
			v.setStatus("Event logging enabled.")
		} else {
			v.setStatus("Event logging disabled.")
		}
	})
	v.enableLogCheck.SetChecked(cfg.Logging.Enabled)

	v.enableBotCheck = widget.NewCheck("Enable Bot Automation Engine", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Bot.Enabled = checked
		})
		v.botEnabled = checked
		if v.onBotChanged != nil {
			v.onBotChanged(checked)
		}
		if checked {
			v.setStatus("Bot Automation Engine enabled. Open the Bot tab in the top navigation bar.")
		} else {
			v.setStatus("Bot Automation Engine disabled.")
		}
	})
	v.enableBotCheck.SetChecked(cfg.Bot.Enabled)
	v.botEnabled = cfg.Bot.Enabled

	v.enableTranslationCheck = widget.NewCheck("Enable Chat Translation (Auto-Detect)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Translation.Enabled = checked
		})
		v.translationEnabled = checked
		v.SyncPlatformTabVisibility()
		v.refreshPlatformOverrides()
		if checked {
			v.setStatus("Chat Translation enabled. Configure target language and provider in the Translation tab.")
		} else {
			v.setStatus("Chat Translation disabled.")
		}
	})
	v.enableTranslationCheck.SetChecked(cfg.Translation.Enabled)

	v.enableVoiceDetectionCheck = widget.NewCheck("Enable Speech Recognition (Whisper STT)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.SetVoiceDetectionEnabled(checked)
		})
		v.applyVoiceDetectionUIState()
		if v.onVoiceDetectionChanged != nil {
			v.onVoiceDetectionChanged(checked)
		}
		if checked {
			v.setStatus("Voice Detection enabled. Configure microphone and Whisper model below.")
		} else {
			v.setStatus("Voice Detection disabled (Whisper unloaded; Voice Subtitles & Bot Voice Commands paused).")
		}
	})
	v.enableVoiceDetectionCheck.SetChecked(cfg.EffectiveVoiceDetectionEnabled())

	v.enableVoiceSubtitlesCheck = widget.NewCheck("Enable Voice Subtitles (OBS Overlay)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.VoiceSubtitles.Enabled = checked
			if checked {
				c.SetVoiceDetectionEnabled(true)
				if !c.WebSocket.SubtitlesOverlayEnabled {
					c.WebSocket.SubtitlesOverlayEnabled = true
				}
			}
		})
		v.applyVoiceDetectionUIState()
		if checked && v.onVoiceDetectionChanged != nil {
			v.onVoiceDetectionChanged(true)
		}
		if checked {
			v.setStatus("Voice Subtitles enabled. Configure languages and layout in the Voice Subtitles tab.")
		} else {
			v.setStatus("Voice Subtitles disabled.")
		}
	})
	v.enableVoiceSubtitlesCheck.SetChecked(cfg.VoiceSubtitles.Enabled)

	v.checkUpdatesCheck = widget.NewCheck("Automatically check for updates on startup", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Update.CheckOnStartup = checked
		})
	})
	v.checkUpdatesCheck.SetChecked(cfg.Update.CheckOnStartup)

	checkNowBtn := widget.NewButtonWithIcon("Check for Updates Now", theme.ViewRefreshIcon(), func() {
		TriggerManualUpdateCheck(v.window, v.session, v.setStatus)
	})
	checkNowBtn.Importance = widget.HighImportance

	updateRow := container.NewBorder(nil, nil, nil, checkNowBtn, v.checkUpdatesCheck)

	cardContent := container.NewVBox(
		NewSubsectionHeader("Core Subsystems"),
		NewSubgroupBox(container.NewGridWithColumns(
			2,
			v.enableTTSCheck,
			v.enableLogCheck,
			v.enableBotCheck,
			v.enableTranslationCheck,
			v.enableVoiceDetectionCheck,
			v.enableVoiceSubtitlesCheck,
		)),
		NewSubsectionHeader("Updates"),
		NewSubgroupBox(updateRow),
	)

	return NewSectionCard("Application Features", "Enable or disable core system features", cardContent)
}

func (v *SettingsView) buildGeneralSummaryCard() *SectionCard {
	subTile, subVal := NewStatTileWithValueRef("Core Subsystems", "", "", colorSkyBlue)
	platTile, platVal := NewStatTileWithValueRef("Streaming Platforms", "", "", colorSuccessGreen)
	v.generalSummarySubVal = subVal
	v.generalSummaryPlatVal = platVal
	v.RefreshGeneralSummary()

	return NewSectionCard(
		"System Overview",
		"",
		container.NewGridWithColumns(
			3,
			subTile,
			platTile,
			NewStatTile("Config Persistence", "Auto-Saved", "", colorWarningAmber),
		),
	)
}

// RefreshGeneralSummary updates the System Overview stat tiles in Settings -> General to match the active configuration.
func (v *SettingsView) RefreshGeneralSummary() {
	if v == nil {
		return
	}
	cfg := v.currentConfig()
	activeSub := 0
	activePlat := 0
	if cfg != nil {
		for _, on := range []bool{
			cfg.TTS.Enabled,
			cfg.Logging.Enabled,
			cfg.Bot.Enabled,
			cfg.Translation.Enabled,
			cfg.EffectiveVoiceDetectionEnabled(),
			cfg.VoiceSubtitles.Enabled,
		} {
			if on {
				activeSub++
			}
		}
		for _, id := range []string{"twitch", "youtube", "tiktok", "kick"} {
			if p, ok := cfg.Platforms[id]; !ok || p.EverEnabled || p.Enabled {
				activePlat++
			}
		}
	}
	if v.generalSummarySubVal != nil {
		v.generalSummarySubVal.Text = fmt.Sprintf("%d / 6 Active", activeSub)
		v.generalSummarySubVal.Refresh()
	}
	if v.generalSummaryPlatVal != nil {
		v.generalSummaryPlatVal.Text = fmt.Sprintf("%d / 4 Enabled", activePlat)
		v.generalSummaryPlatVal.Refresh()
	}
}

func (v *SettingsView) applyVoiceDetectionUIState() {
	cfg := v.currentConfig()
	vdOn := false
	vsOn := false
	vsRawOn := false
	if cfg != nil {
		vdOn = cfg.EffectiveVoiceDetectionEnabled()
		vsOn = cfg.EffectiveVoiceSubtitlesEnabled()
		vsRawOn = cfg.VoiceSubtitles.Enabled
	}
	v.voiceDetectionEnabled = vdOn
	v.voiceSubtitlesEnabled = vsOn

	prevInit := v.initializing
	v.initializing = true
	if v.enableVoiceDetectionCheck != nil {
		v.enableVoiceDetectionCheck.SetChecked(vdOn)
	}
	if v.enableVoiceSubtitlesCheck != nil {
		v.enableVoiceSubtitlesCheck.SetChecked(vsRawOn)
	}
	if v.wsSubtitlesOverlayCheck != nil && cfg != nil {
		v.wsSubtitlesOverlayCheck.SetChecked(cfg.WebSocket.SubtitlesOverlayEnabled)
	}
	v.initializing = prevInit

	v.syncVoiceSubtitlesPageVisibility()
	if v.generalBox != nil {
		v.generalBox.Refresh()
	}
	if v.generalPanel != nil {
		v.generalPanel.SyncVisibility()
	}
	v.refreshWSStatusLabel()
	v.SyncPlatformTabVisibility()
	v.refreshVoiceSubtitleModelStatus()
	v.refreshVoiceDetectionSummary()
	v.SyncSTTStatus(false, false, "")
	v.RefreshGeneralSummary()
}

// IdleTimeoutOptions lists selectable keyboard/mouse inactivity thresholds for Auto-AFK mode.
var IdleTimeoutOptions = []string{
	"5 seconds",
	"10 seconds",
	"15 seconds",
	"30 seconds",
	"60 seconds",
	"120 seconds",
	"300 seconds",
}

// FormatIdleTimeoutLabel returns the UI dropdown label for a timeout in seconds.
func FormatIdleTimeoutLabel(sec int) string {
	switch sec {
	case 5:
		return "5 seconds"
	case 10:
		return "10 seconds"
	case 15:
		return "15 seconds"
	case 30:
		return "30 seconds"
	case 60:
		return "60 seconds"
	case 120:
		return "120 seconds"
	case 300:
		return "300 seconds"
	default:
		if sec <= 0 {
			return "15 seconds"
		}
		return fmt.Sprintf("%d seconds", sec)
	}
}

// ParseIdleTimeoutLabel parses a UI dropdown label into seconds.
func ParseIdleTimeoutLabel(label string) int {
	var sec int
	if _, err := fmt.Sscanf(label, "%d", &sec); err == nil && sec > 0 {
		return sec
	}
	return config.DefaultIdleTimeoutSeconds
}

func (v *SettingsView) buildTTSOutputModeCard() *SectionCard {
	cfg := v.currentConfig()
	initialMode := config.NormalizeTTSOutputMode(cfg.TTS.OutputMode)
	initialTimeout := cfg.TTS.IdleTimeoutSeconds
	if initialTimeout <= 0 {
		initialTimeout = config.DefaultIdleTimeoutSeconds
	}

	speakingActive := initialMode == config.TTSModeAlwaysOn
	userIdle := false
	if v.session != nil {
		speakingActive = v.session.IsTTSSpeakingActive()
		userIdle = v.session.IsUserIdle()
	}

	v.ttsModeStatusDot = newStatusDotIcon(TTSModeStatusDotResource(initialMode, speakingActive, userIdle))
	v.ttsModeStatusLabel = widget.NewLabelWithStyle(
		FormatTTSModeStatusSummary(initialMode, speakingActive, userIdle, initialTimeout),
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)
	v.ttsModeBadgeSlot = container.NewHBox()
	v.setTTSModeBadge(initialMode, speakingActive, userIdle, initialTimeout)

	v.ttsOutputModeSelect = widget.NewSelect(TTSOutputModeOptions, func(selected string) {
		if v.initializing {
			return
		}
		mode := ParseTTSOutputModeLabel(selected)
		if v.session != nil {
			_ = v.session.SetTTSOutputMode(mode)
			v.cfg = v.session.Config()
		} else {
			v.updateConfig(func(c *config.Config) {
				c.TTS.OutputMode = mode
			})
		}
		if v.onTTSOutputModeChanged != nil {
			v.onTTSOutputModeChanged(mode)
		}
		active := mode == config.TTSModeAlwaysOn
		idle := false
		if v.session != nil {
			active = v.session.IsTTSSpeakingActive()
			idle = v.session.IsUserIdle()
		}
		if v.idleTimeoutSelect != nil {
			if config.NormalizeTTSOutputMode(mode) == config.TTSModeAutoIdle {
				v.idleTimeoutSelect.Enable()
			} else {
				v.idleTimeoutSelect.Disable()
			}
		}
		v.setTTSModeBadge(mode, active, idle, v.currentConfig().TTS.IdleTimeoutSeconds)
		v.setStatus("TTS Output Mode set to " + FormatTTSOutputModeLabel(mode))
	})
	v.ttsOutputModeSelect.SetSelected(FormatTTSOutputModeLabel(initialMode))

	v.idleTimeoutSelect = widget.NewSelect(IdleTimeoutOptions, func(selected string) {
		if v.initializing {
			return
		}
		sec := ParseIdleTimeoutLabel(selected)
		v.updateConfig(func(c *config.Config) {
			c.TTS.IdleTimeoutSeconds = sec
		})
		if v.session != nil {
			v.session.EvaluateIdleState()
		}
		curMode := config.NormalizeTTSOutputMode(v.currentConfig().TTS.OutputMode)
		active := curMode == config.TTSModeAlwaysOn
		idle := false
		if v.session != nil {
			active = v.session.IsTTSSpeakingActive()
			idle = v.session.IsUserIdle()
		}
		v.setTTSModeBadge(curMode, active, idle, sec)
		v.setStatus(fmt.Sprintf("Auto-AFK inactivity timeout set to %d seconds.", sec))
	})
	v.idleTimeoutSelect.SetSelected(FormatIdleTimeoutLabel(initialTimeout))
	if initialMode == config.TTSModeAutoIdle {
		v.idleTimeoutSelect.Enable()
	} else {
		v.idleTimeoutSelect.Disable()
	}

	modeRow := container.NewGridWithColumns(
		2,
		NewFormRow(136, "Output Mode:", wrapSelectMinWidth(v.ttsOutputModeSelect, TTSOutputModeOptions...)),
		newPaddingBox(18, 0, 0, 0, NewFormRow(136, "Auto-AFK Timeout:", wrapSelectMinWidth(v.idleTimeoutSelect, IdleTimeoutOptions...))),
	)

	descLabel := widget.NewLabel(
		"Models stay warm in RAM for 0ms switching. Auto-AFK Timeout only applies when Output Mode is set to Auto-AFK.",
	)
	descLabel.Wrapping = fyne.TextWrapWord

	v.playAlertCheck = widget.NewCheck("Play alert sound for incoming messages when TTS output is inactive (At Computer / Always Off)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.PlayAlertWhenDisabled = checked
		})
		v.refreshAudioSourceStrips()
	})
	v.playAlertCheck.SetChecked(cfg.TTS.PlayAlertWhenDisabled)

	alertEntry := NewScrollPassEntry()
	alertEntry.SetPlaceHolder("Built-in harmonic chime")
	alertEntry.SetText(cfg.TTS.AlertSoundPath)
	v.alertSoundEntry = alertEntry

	browseBtn := widget.NewButtonWithIcon("Browse", theme.FolderOpenIcon(), func() {
		fd := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if err != nil {
				v.setStatus("Warning: Failed to open file: " + err.Error())
				return
			}
			if reader == nil {
				return
			}
			_ = reader.Close()
			chosen := reader.URI().Path()
			alertEntry.SetText(chosen)
			v.setStatus("Custom alert sound set to " + chosen)
		}, v.window)
		fd.SetFilter(storage.NewExtensionFileFilter([]string{".wav", ".wave", ".mp3"}))
		fd.Show()
	})
	v.alertBrowseBtn = browseBtn

	clearBtn := widget.NewButtonWithIcon("Reset", theme.ContentClearIcon(), func() {
		alertEntry.SetText("")
		v.setStatus("Reset alert sound to built-in harmonic chime.")
	})
	v.alertClearBtn = clearBtn
	syncAlertClearBtn := func(pathText string) {
		if strings.TrimSpace(pathText) == "" {
			clearBtn.Disable()
		} else {
			clearBtn.Enable()
		}
	}
	syncAlertClearBtn(cfg.TTS.AlertSoundPath)
	alertEntry.OnChanged = func(text string) {
		syncAlertClearBtn(text)
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateConfig(func(c *config.Config) {
			c.TTS.AlertSoundPath = trimmed
		})
		v.refreshAudioSourceStrips()
	}

	testBtn := widget.NewButtonWithIcon("Test", theme.MediaPlayIcon(), func() {
		go func() {
			var err error
			if v.session != nil {
				err = v.session.PlayAlertSound(true)
			} else if v.player != nil {
				cache := audio.NewAlertSoundCache()
				samples, rate, loadErr := cache.Resolve(strings.TrimSpace(alertEntry.Text))
				if loadErr != nil {
					err = loadErr
				} else {
					err = v.player.Play(samples, rate)
				}
			}
			if err != nil {
				v.setStatus("Warning: Alert sound error: " + err.Error())
			} else {
				v.setStatus("Played alert sound preview.")
			}
		}()
	})
	v.alertTestBtn = testBtn

	v.ttsOutputDeviceLbl = widget.NewLabel("Default Audio Device")
	v.ttsOutputDeviceLbl.Truncation = fyne.TextTruncateEllipsis
	changeOutputBtn := widget.NewButton("Change in Audio & Devices →", func() {
		v.openAudioDevicesTab(1)
	})
	changeOutputBtn.Importance = widget.LowImportance

	v.ttsMicGateSummaryLbl = widget.NewLabel("Off (Disabled)")
	v.ttsMicGateSummaryLbl.Truncation = fyne.TextTruncateEllipsis
	openMicGateBtn := widget.NewButton("Open Mic Gate →", func() {
		if v.ttsPanel != nil {
			v.ttsPanel.ScrollTo(1)
		}
	})
	openMicGateBtn.Importance = widget.LowImportance

	v.ttsOfflineChimeLbl = widget.NewLabel("Off")
	v.ttsOfflineChimeLbl.Truncation = fyne.TextTruncateEllipsis
	editOfflineChimeBtn := widget.NewButton("Edit in Sounds & Alerts →", func() {
		v.openAudioDevicesTab(2)
	})
	editOfflineChimeBtn.Importance = widget.LowImportance

	cardContent := container.NewVBox(
		NewSubsectionHeader("Output Behavior"),
		NewSubgroupBox(container.NewVBox(
			modeRow,
			container.NewThemeOverride(descLabel, sharedMutedTextTheme),
		)),
		NewSubsectionHeader("Audio Routing & Chime"),
		NewSubgroupBox(container.NewVBox(
			NewFormRow(136, "Output Device:", container.NewBorder(nil, nil, nil, changeOutputBtn, container.NewThemeOverride(v.ttsOutputDeviceLbl, sharedMutedTextTheme))),
			NewFormRow(136, "Mic Gate:", container.NewBorder(nil, nil, nil, openMicGateBtn, container.NewThemeOverride(v.ttsMicGateSummaryLbl, sharedMutedTextTheme))),
			NewFormRow(136, "Offline Chime:", container.NewBorder(nil, nil, nil, editOfflineChimeBtn, container.NewThemeOverride(v.ttsOfflineChimeLbl, sharedMutedTextTheme))),
		)),
	)

	card := NewSectionCard("TTS Output Mode & Auto-AFK", "Control when chat is spoken aloud vs. alerted with a chime while at your computer", cardContent)
	card.SetHeaderRight(v.ttsModeBadgeSlot)
	return card
}

func (v *SettingsView) listLANInterfaces(refresh bool) []ws.NetworkInterface {
	v.mu.Lock()
	enumFn := v.wsIfaceEnumerator
	cached := v.wsLANIfaces
	v.mu.Unlock()

	if !refresh && cached != nil {
		return cached
	}
	var ifaces []ws.NetworkInterface
	if enumFn != nil {
		ifaces = append([]ws.NetworkInterface(nil), enumFn()...)
	} else {
		ifaces = ws.ListLANInterfaces()
	}
	ws.SortNetworkInterfaces(ifaces)
	v.mu.Lock()
	v.wsLANIfaces = ifaces
	v.mu.Unlock()
	return ifaces
}

func (v *SettingsView) wsAuthToken() string {
	if v.session != nil {
		return v.session.WebSocketAuthToken()
	}
	if cfg := v.currentConfig(); cfg != nil {
		return strings.TrimSpace(cfg.WebSocket.AuthToken)
	}
	return ""
}

func (v *SettingsView) saveWSAuthToken(newToken string) error {
	trimmed := strings.TrimSpace(newToken)
	if v.session != nil {
		return v.session.SetWebSocketAuthToken(trimmed)
	}
	v.updateConfig(func(c *config.Config) {
		c.WebSocket.AuthToken = trimmed
	})
	return nil
}

func (v *SettingsView) wsBindConfigState() (bindHost, prefOverlayHost string, port int, token string, loopbackBound bool) {
	cfg := v.currentConfig()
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
	token = v.wsAuthToken()
	loopbackBound = true
	if v.session != nil && v.session.WSServer() != nil && v.session.WSServer().IsRunning() {
		srv := v.session.WSServer()
		if bh := srv.BindHost(); bh != "" {
			bindHost = bh
		}
		if p := srv.Port(); p > 0 {
			port = p
		}
		loopbackBound = srv.IsLoopbackBound()
	}
	return bindHost, prefOverlayHost, port, token, loopbackBound
}

func (v *SettingsView) reachableOverlayHosts() []ws.OverlayHostOption {
	bindHost, _, _, _, loopbackBound := v.wsBindConfigState()
	return ws.ReachableOverlayHosts(bindHost, loopbackBound, v.listLANInterfaces(false))
}

func (v *SettingsView) resolvedOverlayHost() ws.OverlayHostOption {
	bindHost, prefOverlayHost, _, _, loopbackBound := v.wsBindConfigState()
	return ws.ResolveOverlayHost(bindHost, prefOverlayHost, loopbackBound, v.listLANInterfaces(false))
}

func (v *SettingsView) buildURLWithHost(host string, port int, token, path string, query map[string]string) string {
	u := &url.URL{
		Scheme: "http",
		Host:   ws.JoinHostPort(host, port),
		Path:   path,
	}
	vals := url.Values{}
	for k, val := range query {
		if strings.TrimSpace(val) != "" {
			vals.Set(k, val)
		}
	}
	if token != "" {
		vals.Set("token", token)
	}
	u.RawQuery = vals.Encode()
	return u.String()
}

func (v *SettingsView) overlayURL(path string, query map[string]string) string {
	_, _, port, token, _ := v.wsBindConfigState()
	opt := v.resolvedOverlayHost()
	return v.buildURLWithHost(opt.Host, port, token, path, query)
}

func (v *SettingsView) localOverlayURL(path string, query map[string]string) string {
	_, _, port, token, loopbackBound := v.wsBindConfigState()
	if loopbackBound {
		return v.buildURLWithHost("127.0.0.1", port, token, path, query)
	}
	return v.overlayURL(path, query)
}

func (v *SettingsView) displayOverlayURL(rawURL string) string {
	return ws.FormatMaskedURL(rawURL, v.resolvedOverlayHost().Label, v.wsRevealLANIPs)
}

func formatUniqueOptionLabel(opt ws.OverlayHostOption, revealIP bool, used map[string]int) string {
	label := ws.FormatOptionLabel(opt, revealIP)
	if opt.IsLoopback || revealIP {
		used[label]++
		return label
	}
	if used[label] == 0 {
		used[label] = 1
		return label
	}
	used[label]++
	if before, ok := strings.CutSuffix(label, " (LAN)"); ok {
		return fmt.Sprintf("%s #%d (LAN)", before, used[label])
	}
	return fmt.Sprintf("%s #%d", label, used[label])
}

func (v *SettingsView) syncRevealButtons() {
	label := "Show LAN IPs"
	icon := theme.VisibilityIcon()
	if v.wsRevealLANIPs {
		label = "Hide LAN IPs"
		icon = theme.VisibilityOffIcon()
	}
	for _, btn := range []*widget.Button{v.wsRevealOverlayBtn, v.wsRevealNetBtn} {
		if btn != nil {
			btn.SetText(label)
			btn.SetIcon(icon)
		}
	}
	if v.wsHostEntry != nil {
		txt := strings.TrimSpace(v.wsHostEntry.Text)
		v.wsHostEntry.Password = !v.wsRevealLANIPs && txt != "" && !ws.IsLoopbackHost(txt) && !ws.IsWildcardHost(txt)
		v.wsHostEntry.Refresh()
	}
	if v.wsOverlayCustomEntry != nil {
		txt := strings.TrimSpace(v.wsOverlayCustomEntry.Text)
		v.wsOverlayCustomEntry.Password = !v.wsRevealLANIPs && txt != "" && !ws.IsLoopbackHost(txt)
		v.wsOverlayCustomEntry.Refresh()
	}
}

func (v *SettingsView) toggleRevealLANIPs() {
	v.wsRevealLANIPs = !v.wsRevealLANIPs
	v.syncRevealButtons()
	v.refreshListenSelectOptions()
	v.refreshOverlayHostSelectOptions()
	v.refreshWSStatusLabel()
}

func (v *SettingsView) refreshListenSelectOptions() {
	if v.wsListenSelect == nil {
		return
	}
	cfg := v.currentConfig()
	curHost := config.DefaultWebSocketHost
	if cfg != nil {
		if h := ws.NormalizeHost(cfg.WebSocket.Host); h != "" {
			curHost = h
		}
	}

	ifaces := v.listLANInterfaces(false)
	optMap := make(map[string]string, len(ifaces)+3)
	options := make([]string, 0, len(ifaces)+3)
	used := make(map[string]int)

	localLabel := "Localhost only (127.0.0.1)"
	options = append(options, localLabel)
	optMap[localLabel] = "127.0.0.1"

	selectedLabel := ""
	if ws.IsLoopbackHost(curHost) && (curHost == "127.0.0.1" || strings.EqualFold(curHost, "localhost")) {
		selectedLabel = localLabel
	}

	for _, iface := range ifaces {
		opt := ws.OverlayHostOption{Host: iface.IP, Label: iface.Name, IsPrimary: iface.IsPrimary}
		lbl := formatUniqueOptionLabel(opt, v.wsRevealLANIPs, used)
		options = append(options, lbl)
		optMap[lbl] = iface.IP
		if strings.EqualFold(curHost, iface.IP) {
			selectedLabel = lbl
		}
	}

	allLabel := "All interfaces (0.0.0.0)"
	options = append(options, allLabel)
	optMap[allLabel] = "0.0.0.0"
	if ws.IsWildcardHost(curHost) && (curHost == "0.0.0.0" || curHost == "*") {
		selectedLabel = allLabel
	}

	customLabel := "Custom..."
	options = append(options, customLabel)
	optMap[customLabel] = "__custom__"
	if selectedLabel == "" {
		selectedLabel = customLabel
	}

	v.mu.Lock()
	v.wsListenMap = optMap
	v.mu.Unlock()

	prevInit := v.initializing
	v.initializing = true
	v.wsListenSelect.Options = options
	v.wsListenSelect.SetSelected(selectedLabel)
	v.initializing = prevInit
	v.wsListenSelect.Refresh()

	if v.wsCustomHostRow != nil {
		if selectedLabel == customLabel {
			v.wsCustomHostRow.Show()
		} else {
			v.wsCustomHostRow.Hide()
		}
	}
}

func (v *SettingsView) refreshOverlayHostSelectOptions() {
	if v.wsOverlayHostSelect == nil {
		return
	}
	cfg := v.currentConfig()
	prefHost := ""
	if cfg != nil {
		prefHost = ws.NormalizeHost(cfg.WebSocket.OverlayHost)
	}

	reachable := v.reachableOverlayHosts()
	optMap := make(map[string]ws.OverlayHostOption, len(reachable)+2)
	options := make([]string, 0, len(reachable)+2)
	used := make(map[string]int)

	selectedLabel := ""
	for _, opt := range reachable {
		lbl := formatUniqueOptionLabel(opt, v.wsRevealLANIPs, used)
		options = append(options, lbl)
		optMap[lbl] = opt
		if prefHost != "" && strings.EqualFold(prefHost, opt.Host) {
			selectedLabel = lbl
		}
	}

	customLabel := "Custom..."
	options = append(options, customLabel)
	optMap[customLabel] = ws.OverlayHostOption{Host: "__custom__", Label: "Custom LAN", IsCustom: true}

	if selectedLabel == "" {
		if prefHost != "" && !ws.IsWildcardHost(prefHost) && !ws.IsLoopbackHost(v.resolvedOverlayHost().Host) {
			selectedLabel = customLabel
		} else if len(options) > 0 {
			selectedLabel = options[0]
		}
	}

	v.mu.Lock()
	v.wsOverlayHostMap = optMap
	v.mu.Unlock()

	prevInit := v.initializing
	v.initializing = true
	v.wsOverlayHostSelect.Options = options
	if selectedLabel != "" {
		v.wsOverlayHostSelect.SetSelected(selectedLabel)
	}
	v.initializing = prevInit
	v.wsOverlayHostSelect.Refresh()

	if v.wsOverlayCustomRow != nil {
		if selectedLabel == customLabel && v.wsOverlayHostBar != nil && v.wsOverlayHostBar.Visible() {
			v.wsOverlayCustomRow.Show()
		} else {
			v.wsOverlayCustomRow.Hide()
		}
	}
}

func (v *SettingsView) openOverlayPreview() {
	v.openOverlayPreviewTarget("unified", nil)
}

func (v *SettingsView) openOverlayPreviewTarget(target string, extra map[string]string) {
	q := make(map[string]string, len(extra)+1)
	maps.Copy(q, extra)
	if strings.TrimSpace(target) != "" {
		q["target"] = target
	}
	targetURL := v.localOverlayURL("/overlay/preview", q)
	if parsed, err := url.Parse(targetURL); err == nil {
		_ = openExternalURL(parsed)
	}
	if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
		app.Clipboard().SetContent(targetURL)
	}
	v.setStatus("Opened Live Overlay Preview: " + v.displayOverlayURL(targetURL))
}

func (v *SettingsView) rebuildActiveOverlayModeUI(force bool) {
	cfg := v.currentConfig()
	mode := "unified"
	var ttsOn, chatOn, subOn bool
	if cfg != nil {
		mode = config.NormalizeOverlayMode(cfg.WebSocket.OverlayMode)
		ttsOn = cfg.WebSocket.TTSOverlayEnabled
		chatOn = cfg.WebSocket.ChatOverlayEnabled
		subOn = cfg.WebSocket.SubtitlesOverlayEnabled
	}
	if v.overlaySubtitlesEd != nil {
		v.overlaySubtitlesEd.SetMode(mode)
	}
	if v.session != nil {
		if srv := v.session.WSServer(); srv != nil {
			srv.SetOverlayMode(mode)
		}
	}
	if v.wsModeContentBox == nil {
		return
	}

	var pluginWidgets []ws.PluginOverlayWidget
	var pluginParts []string
	if v.session != nil {
		pluginWidgets = v.session.ListPluginOverlayWidgets()
		for _, pw := range pluginWidgets {
			pluginParts = append(pluginParts, pw.Key)
		}
	}
	sig := fmt.Sprintf("%s|%t:%t:%t|%t:%t:%t|%s",
		mode, v.ttsEnabled, v.loggingEnabled, v.voiceSubtitlesEnabled,
		ttsOn, chatOn, subOn, strings.Join(pluginParts, ","),
	)
	if !force && sig == v.lastOverlayModeUISig {
		return
	}
	v.lastOverlayModeUISig = sig

	// Detach every previously mounted child before rebuilding so no Fyne widget ever has two parents.
	v.wsModeContentBox.Objects = nil
	if v.overlayCanvasEd != nil {
		v.overlayCanvasEd.ClearLayers()
	}

	if mode == "unified" {
		if v.overlayCanvasEd != nil {
			v.overlayCanvasEd.RefreshFromConfig()
			v.wsModeContentBox.Objects = []fyne.CanvasObject{
				v.wsUnifiedSection,
				v.overlayCanvasEd.Content(),
			}
		} else {
			v.wsModeContentBox.Objects = []fyne.CanvasObject{v.wsUnifiedSection}
		}
		v.wsModeContentBox.Refresh()
		return
	}

	items := make([]fyne.CanvasObject, 0, 5+len(pluginWidgets))
	items = append(items, v.wsIndividualOverlaysHeader)

	if v.ttsEnabled && v.wsTTSOverlayGroup != nil {
		rows := []fyne.CanvasObject{
			container.NewBorder(nil, nil, nil, container.NewHBox(v.wsCopyTTSOverlayBtn, v.wsTTSPreviewBtn), v.wsTTSOverlayCheck),
		}
		if ttsOn {
			rows = append(rows, v.wsTTSOverlaySection)
			if v.overlayChatTTSEd != nil {
				rows = append(rows, newOverlayFoldingSection("Style & Options", v.overlayChatTTSEd.TTSContent(), v.refreshOverlayLayout))
			}
		}
		items = append(items, NewRowCard(container.NewVBox(rows...)))
	}

	if v.loggingEnabled && v.wsChatOverlayGroup != nil {
		rows := []fyne.CanvasObject{
			container.NewBorder(nil, nil, nil, container.NewHBox(v.wsCopyChatOverlayBtn, v.wsChatPreviewBtn), v.wsChatOverlayCheck),
		}
		if chatOn {
			rows = append(rows, v.wsChatOverlaySection)
			if v.overlayChatTTSEd != nil {
				rows = append(rows, newOverlayFoldingSection("Style & Options", v.overlayChatTTSEd.ChatContent(), v.refreshOverlayLayout))
			}
		}
		items = append(items, NewRowCard(container.NewVBox(rows...)))
	}

	if v.voiceSubtitlesEnabled && v.wsSubtitlesOverlayGroup != nil {
		rows := []fyne.CanvasObject{
			container.NewBorder(nil, nil, nil, container.NewHBox(v.wsCopySubtitlesOverlayBtn, v.wsSubtitlesPreviewBtn), v.wsSubtitlesOverlayCheck),
		}
		if subOn {
			rows = append(rows, v.wsSubtitlesOverlaySection)
			if v.overlaySubtitlesEd != nil {
				rows = append(rows, newOverlayFoldingSection("Style & Options", v.overlaySubtitlesEd.Content(), v.refreshOverlayLayout))
			}
		}
		items = append(items, NewRowCard(container.NewVBox(rows...)))
	}

	if len(pluginWidgets) > 0 {
		items = append(items, NewSubsectionHeader("Plugin Browser Sources"))
		for _, pw := range pluginWidgets {
			w := pw
			asset := strings.TrimSpace(strings.TrimPrefix(w.EntryAsset, "/"))
			pathRoute := "/plugins/" + url.PathEscape(w.PluginUUID) + "/overlay"
			if asset != "" && asset != "index.html" {
				pathRoute += "/" + asset
			}
			targetURL := v.overlayURL(pathRoute, map[string]string{"widget": w.WidgetID})
			title := widgetDisplayTitle(w)

			copyBtn := widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
				if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
					app.Clipboard().SetContent(targetURL)
				}
				v.setStatus("Copied Plugin Overlay URL: " + v.displayOverlayURL(targetURL))
			})
			copyBtn.Importance = widget.HighImportance

			previewBtn := widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
				v.openOverlayPreviewTarget("plugin:"+w.Key, map[string]string{
					"route":  pathRoute,
					"widget": w.WidgetID,
					"title":  title,
				})
			})
			previewBtn.Importance = widget.MediumImportance

			link := widget.NewHyperlink(v.displayOverlayURL(targetURL), nil)
			if parsed, err := url.Parse(targetURL); err == nil {
				link.SetURL(parsed)
			}

			cardRows := []fyne.CanvasObject{
				container.NewBorder(nil, nil, nil, container.NewHBox(copyBtn, previewBtn), widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})),
				container.NewHBox(widget.NewLabel("URL:"), link),
			}
			if v.overlayPluginEd != nil {
				cardRows = append(cardRows, newOverlayFoldingSection("Style & Options", v.overlayPluginEd.BuildWidgetContent(w), v.refreshOverlayLayout))
			}
			items = append(items, NewRowCard(container.NewVBox(cardRows...)))
		}
	}

	v.wsModeContentBox.Objects = items
	v.wsModeContentBox.Refresh()
}

func (v *SettingsView) refreshOverlayLayout() {
	if v == nil {
		return
	}
	if v.overlayCanvasEd != nil {
		v.overlayCanvasEd.RefreshLayout()
	}
	if v.wsModeContentBox != nil {
		v.wsModeContentBox.Refresh()
	}
	if v.wsControlCard != nil {
		v.wsControlCard.Refresh()
	}
	if v.obsBox != nil {
		v.obsBox.Refresh()
	}
	if v.obsPanel != nil {
		v.obsPanel.RefreshLayout()
	}
}

func (v *SettingsView) openOverlayDesignerTab(tab string) {
	var q map[string]string
	if strings.TrimSpace(tab) != "" {
		q = map[string]string{"tab": strings.TrimSpace(tab)}
	}
	targetURL := v.localOverlayURL("/overlay/designer", q)
	if parsed, err := url.Parse(targetURL); err == nil {
		_ = openExternalURL(parsed)
	}
	if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
		app.Clipboard().SetContent(targetURL)
	}
	v.setStatus("Opened Legacy Web Overlay Designer: " + v.displayOverlayURL(targetURL))
}

func (v *SettingsView) selectOBSSection(label string) {
	if v.subTabs != nil && v.obsTabItem != nil {
		v.subTabs.Select(v.obsTabItem)
	}
	if v.obsPanel == nil {
		return
	}
	for i, sec := range v.obsPanel.sections {
		if strings.EqualFold(strings.TrimSpace(sec.Label), strings.TrimSpace(label)) {
			if sec.Target != nil && !sec.Target.Visible() {
				sec.Target.Show()
				v.obsPanel.SyncVisibility()
			}
			v.obsPanel.ScrollTo(i)
			return
		}
	}
}

func (v *SettingsView) buildChatTTSBehaviorSection() fyne.CanvasObject {
	cfg := v.currentConfig()

	v.wsChatOverlayPresetSelect = widget.NewSelect(nil, func(selected string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		presetID := v.wsChatOverlayPresetMap[selected]
		v.mu.Unlock()
		if presetID == "" {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayPresetID = presetID
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		v.setStatus("OBS Chat Overlay Live Log set to: " + selected)
	})
	v.RefreshChatOverlayPresets()

	v.wsChatOverlayFadeSelect = widget.NewSelect(ChatOverlayFadeOptions, func(selected string) {
		if v.initializing {
			return
		}
		sec := parseChatOverlayFadeOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayFadeSeconds = sec
		})
		v.setStatus("OBS Chat Overlay Auto-Fade set to: " + selected)
	})
	v.wsChatOverlayFadeSelect.SetSelected(formatChatOverlayFadeOption(cfg.WebSocket.ChatOverlayFadeSeconds))

	v.wsChatOverlaySummaryPosSelect = widget.NewSelect([]string{"Bottom (Default)", "Top"}, func(selected string) {
		if v.initializing {
			return
		}
		pos := config.SummaryPositionBottom
		if strings.EqualFold(strings.TrimSpace(selected), "Top") {
			pos = config.SummaryPositionTop
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlaySummaryPosition = pos
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		v.setStatus("OBS Chat Overlay Events & Likes Bar set to: " + selected)
	})
	if config.NormalizeChatOverlaySummaryPosition(cfg.WebSocket.ChatOverlaySummaryPosition) == config.SummaryPositionTop {
		v.wsChatOverlaySummaryPosSelect.SetSelected("Top")
	} else {
		v.wsChatOverlaySummaryPosSelect.SetSelected("Bottom (Default)")
	}

	v.wsChatOverlayScrollDirSelect = widget.NewSelect([]string{"Scroll Up (Newest at Bottom)", "Scroll Down (Newest at Top)"}, func(selected string) {
		if v.initializing {
			return
		}
		dir := config.ScrollDirectionUp
		if strings.Contains(strings.ToLower(selected), "down") {
			dir = config.ScrollDirectionDown
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayScrollDirection = dir
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		v.setStatus("OBS Chat Overlay Scroll Direction set to: " + selected)
	})
	if config.NormalizeChatOverlayScrollDirection(cfg.WebSocket.ChatOverlayScrollDirection) == config.ScrollDirectionDown {
		v.wsChatOverlayScrollDirSelect.SetSelected("Scroll Down (Newest at Top)")
	} else {
		v.wsChatOverlayScrollDirSelect.SetSelected("Scroll Up (Newest at Bottom)")
	}

	v.wsChatOverlaySummaryCheck = widget.NewCheck("Show Events Summary", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayShowSummary = checked
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		if checked {
			v.setStatus("OBS Chat Overlay Events Summary enabled.")
		} else {
			v.setStatus("OBS Chat Overlay Events Summary disabled.")
		}
	})
	v.wsChatOverlaySummaryCheck.SetChecked(cfg.WebSocket.ChatOverlayShowSummary)

	v.wsChatOverlayTikTokLikesCounterCheck = widget.NewCheck("Show TikTok Live Likes Counter", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayShowTikTokLikesCounter = checked
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		if checked {
			v.setStatus("OBS Chat Overlay TikTok Live Likes Counter enabled.")
		} else {
			v.setStatus("OBS Chat Overlay TikTok Live Likes Counter disabled.")
		}
	})
	v.wsChatOverlayTikTokLikesCounterCheck.SetChecked(cfg.WebSocket.ChatOverlayShowTikTokLikesCounter)

	v.wsChatOverlayTikTokLikesModeSelect = widget.NewSelect([]string{
		"Off",
		"Bottom Popup (Compact)",
		"Chat Feed Rows (Debounced)",
	}, func(opt string) {
		if v.initializing {
			return
		}
		mode := parseChatOverlayTikTokLikesModeOption(opt)
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayTikTokLikesMode = mode
			c.WebSocket.ChatOverlayShowTikTokLikesFeed = mode != config.TikTokLikesModeOff
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		switch mode {
		case config.TikTokLikesModeTicker:
			v.setStatus("OBS Chat Overlay TikTok Likes set to Bottom Popup (Compact).")
		case config.TikTokLikesModeFeed:
			v.setStatus("OBS Chat Overlay TikTok Likes set to Chat Feed Rows (Debounced).")
		default:
			v.setStatus("OBS Chat Overlay TikTok Likes display disabled.")
		}
	})
	v.wsChatOverlayTikTokLikesModeSelect.SetSelected(formatChatOverlayTikTokLikesModeOption(cfg.WebSocket.EffectiveChatOverlayTikTokLikesMode()))

	v.wsChatOverlayGroupCheck = widget.NewCheck("Group Consecutive Messages from Same User", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayGroupMessages = checked
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().BroadcastOverlayReload()
		}
		if checked {
			v.setStatus("OBS Chat Overlay consecutive message grouping enabled.")
		} else {
			v.setStatus("OBS Chat Overlay consecutive message grouping disabled.")
		}
	})
	v.wsChatOverlayGroupCheck.SetChecked(cfg.WebSocket.ChatOverlayGroupMessages)

	return NewSubgroupBox(container.NewVBox(
		container.NewGridWithColumns(2,
			NewFormRow(84, "Live Log:", wrapSelectMinWidth(v.wsChatOverlayPresetSelect, "Latest Session (Default)")),
			NewFormRow(84, "Auto-Fade:", wrapSelectMinWidth(v.wsChatOverlayFadeSelect, "Never Fade (Default)")),
		),
		container.NewGridWithColumns(2,
			NewFormRow(140, "Events & Likes Bar:", wrapSelectMinWidth(v.wsChatOverlaySummaryPosSelect, "Bottom (Default)")),
			NewFormRow(140, "Chat Scroll Direction:", wrapSelectMinWidth(v.wsChatOverlayScrollDirSelect, "Scroll Up (Newest at Bottom)", "Scroll Down (Newest at Top)")),
		),
		NewFormRow(140, "TikTok Likes Display:", wrapSelectMinWidth(v.wsChatOverlayTikTokLikesModeSelect, "Off", "Bottom Popup (Compact)", "Chat Feed Rows (Debounced)")),
		container.NewGridWithColumns(2,
			v.wsChatOverlaySummaryCheck,
			v.wsChatOverlayTikTokLikesCounterCheck,
			v.wsChatOverlayGroupCheck,
		),
	))
}

func formatChatOverlayTikTokLikesModeOption(mode string) string {
	switch config.NormalizeChatOverlayTikTokLikesMode(mode) {
	case config.TikTokLikesModeTicker:
		return "Bottom Popup (Compact)"
	case config.TikTokLikesModeFeed:
		return "Chat Feed Rows (Debounced)"
	default:
		return "Off"
	}
}

func parseChatOverlayTikTokLikesModeOption(opt string) string {
	switch opt {
	case "Bottom Popup (Compact)":
		return config.TikTokLikesModeTicker
	case "Chat Feed Rows (Debounced)":
		return config.TikTokLikesModeFeed
	default:
		return config.TikTokLikesModeOff
	}
}

func (v *SettingsView) syncVoiceSubtitlesPartialSelect() {
	if v == nil || v.vsPartialModeSelect == nil {
		return
	}
	cfg := v.currentConfig()
	if cfg == nil {
		return
	}
	prevInit := v.initializing
	v.initializing = true
	v.vsPartialModeSelect.SetSelected(formatSubtitlePartialModeOption(cfg.VoiceSubtitles.EffectivePartialMode()))
	v.initializing = prevInit
}

func (v *SettingsView) syncVoiceSubtitlesMaxLinesSelect() {
	if v == nil || v.vsOverlayMaxLinesSelect == nil {
		return
	}
	cfg := v.currentConfig()
	if cfg == nil {
		return
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)
	prevInit := v.initializing
	v.initializing = true
	v.vsOverlayMaxLinesSelect.SetSelected(formatSubtitleMaxLinesOption(vs.OverlayMaxLines))
	v.initializing = prevInit
}

func (v *SettingsView) refreshWSStatusLabel() {
	cfg := v.currentConfig()
	var controlOn, ttsOverlayOn, chatOverlayOn, subtitlesOverlayOn, anyOn bool
	if cfg != nil {
		controlOn = cfg.WebSocket.Enabled
		ttsOverlayOn = cfg.WebSocket.TTSOverlayEnabled && v.ttsEnabled
		chatOverlayOn = cfg.WebSocket.ChatOverlayEnabled && v.loggingEnabled
		subtitlesOverlayOn = cfg.WebSocket.SubtitlesOverlayEnabled && v.voiceSubtitlesEnabled
		anyOn = controlOn || ttsOverlayOn || chatOverlayOn || subtitlesOverlayOn
	}

	if v.wsIndividualOverlaysHeader != nil {
		if v.ttsEnabled || v.loggingEnabled || v.voiceSubtitlesEnabled {
			v.wsIndividualOverlaysHeader.Show()
		} else {
			v.wsIndividualOverlaysHeader.Hide()
		}
	}
	if v.wsTTSOverlayGroup != nil {
		if v.ttsEnabled {
			v.wsTTSOverlayGroup.Show()
		} else {
			v.wsTTSOverlayGroup.Hide()
		}
	}
	if v.wsChatOverlayGroup != nil {
		if v.loggingEnabled {
			v.wsChatOverlayGroup.Show()
		} else {
			v.wsChatOverlayGroup.Hide()
		}
	}
	if v.wsSubtitlesOverlayGroup != nil {
		if v.voiceSubtitlesEnabled {
			v.wsSubtitlesOverlayGroup.Show()
		} else {
			v.wsSubtitlesOverlayGroup.Hide()
		}
	}

	if v.wsTTSOverlaySection != nil {
		if cfg != nil && cfg.WebSocket.TTSOverlayEnabled {
			v.wsTTSOverlaySection.Show()
		} else {
			v.wsTTSOverlaySection.Hide()
		}
	}
	if v.wsChatOverlaySection != nil {
		if cfg != nil && cfg.WebSocket.ChatOverlayEnabled {
			v.wsChatOverlaySection.Show()
		} else {
			v.wsChatOverlaySection.Hide()
		}
	}
	if v.wsSubtitlesOverlaySection != nil {
		if cfg != nil && cfg.WebSocket.SubtitlesOverlayEnabled {
			v.wsSubtitlesOverlaySection.Show()
		} else {
			v.wsSubtitlesOverlaySection.Hide()
		}
	}
	pluginWidgetsOn := v.refreshPluginOverlaysSection()
	if v.wsPluginOverlaysCard != nil {
		if pluginWidgetsOn {
			v.wsPluginOverlaysCard.Show()
		} else {
			v.wsPluginOverlaysCard.Hide()
		}
	}
	anyOn = anyOn || pluginWidgetsOn
	if v.wsControlSection != nil {
		if controlOn {
			v.wsControlSection.Show()
		} else {
			v.wsControlSection.Hide()
		}
	}
	if v.wsNetSection != nil {
		if anyOn {
			v.wsNetSection.Show()
		} else {
			v.wsNetSection.Hide()
		}
	}
	anyOverlayOn := ttsOverlayOn || chatOverlayOn || subtitlesOverlayOn || pluginWidgetsOn
	if v.wsOpenPreviewBtn != nil {
		if anyOverlayOn {
			v.wsOpenPreviewBtn.Enable()
		} else {
			v.wsOpenPreviewBtn.Disable()
		}
	}
	if v.wsTTSPreviewBtn != nil {
		if ttsOverlayOn {
			v.wsTTSPreviewBtn.Enable()
		} else {
			v.wsTTSPreviewBtn.Disable()
		}
	}
	if v.wsChatPreviewBtn != nil {
		if chatOverlayOn {
			v.wsChatPreviewBtn.Enable()
		} else {
			v.wsChatPreviewBtn.Disable()
		}
	}
	if v.wsSubtitlesPreviewBtn != nil {
		if subtitlesOverlayOn {
			v.wsSubtitlesPreviewBtn.Enable()
		} else {
			v.wsSubtitlesPreviewBtn.Disable()
		}
	}
	if v.wsOpenDesignerBtn != nil {
		if anyOverlayOn {
			v.wsOpenDesignerBtn.Enable()
		} else {
			v.wsOpenDesignerBtn.Disable()
		}
	}
	if v.wsOverlayDesignerSection != nil {
		if cfg != nil && cfg.WebSocket.OverlayDesignerEnabled && anyOverlayOn {
			v.wsOverlayDesignerSection.Show()
		} else {
			v.wsOverlayDesignerSection.Hide()
		}
	}
	if v.wsUnifiedSection != nil {
		if anyOverlayOn {
			v.wsUnifiedSection.Show()
		} else {
			v.wsUnifiedSection.Hide()
		}
	}

	updateOverlayLink := func(link *widget.Hyperlink, path string) {
		if link == nil {
			return
		}
		raw := v.overlayURL(path, nil)
		link.SetText(v.displayOverlayURL(raw))
		if parsed, err := url.Parse(raw); err == nil {
			link.SetURL(parsed)
		}
	}
	updateOverlayLink(v.wsUnifiedLink, "/overlay")
	updateOverlayLink(v.wsTTSOverlayLink, "/overlay/tts")
	updateOverlayLink(v.wsChatOverlayLink, "/overlay/chat")
	updateOverlayLink(v.wsSubtitlesOverlayLink, "/overlay/subtitles")
	updateOverlayLink(v.wsOverlayDesignerLink, "/overlay/designer")

	if v.wsOverlayHostBar != nil {
		reachable := v.reachableOverlayHosts()
		prefOverlay := ""
		if cfg != nil {
			prefOverlay = ws.NormalizeHost(cfg.WebSocket.OverlayHost)
		}
		if len(reachable) > 1 || (prefOverlay != "" && !ws.IsLoopbackHost(prefOverlay)) {
			v.wsOverlayHostBar.Show()
			if v.wsOverlayCustomRow != nil {
				if v.wsOverlayHostSelect != nil && v.wsOverlayHostSelect.Selected == "Custom..." {
					v.wsOverlayCustomRow.Show()
				} else {
					v.wsOverlayCustomRow.Hide()
				}
			}
		} else {
			v.wsOverlayHostBar.Hide()
			if v.wsOverlayCustomRow != nil {
				v.wsOverlayCustomRow.Hide()
			}
		}
	}
	if v.wsLANAuthWarnRow != nil {
		bindH := config.DefaultWebSocketHost
		if cfg != nil {
			if h := ws.NormalizeHost(cfg.WebSocket.Host); h != "" {
				bindH = h
			}
		}
		tok := v.wsAuthToken()
		if !ws.IsLoopbackHost(bindH) && tok == "" {
			v.wsLANAuthWarnRow.Show()
		} else {
			v.wsLANAuthWarnRow.Hide()
		}
	}

	if v.overlayChatTTSEd != nil {
		v.overlayChatTTSEd.RefreshFromConfig()
	}
	if v.overlaySubtitlesEd != nil {
		v.overlaySubtitlesEd.RefreshFromConfig()
	}
	if v.overlayPluginEd != nil {
		v.overlayPluginEd.RefreshWidgets()
	}
	v.rebuildActiveOverlayModeUI(false)
	activeMode := "unified"
	if cfg != nil {
		activeMode = config.NormalizeOverlayMode(cfg.WebSocket.OverlayMode)
	}
	if activeMode == "unified" && v.overlayCanvasEd != nil {
		v.overlayCanvasEd.RefreshFromConfig()
	}
	if v.wsControlCard != nil {
		v.wsControlCard.Refresh()
	}
	if v.wsAPICard != nil {
		v.wsAPICard.Refresh()
	}
	if v.obsBox != nil {
		v.obsBox.Refresh()
	}
	if v.obsPanel != nil {
		v.obsPanel.SyncVisibility()
	}
	if v.generalBox != nil {
		v.generalBox.Refresh()
	}

	if v.wsStatusLabel == nil {
		return
	}
	if !anyOn {
		setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotSlate, "Local Web Server Stopped (enable a feature above to start)")
		return
	}
	var activeFeatures []string
	if ttsOverlayOn {
		activeFeatures = append(activeFeatures, "Now-Speaking Overlay")
	}
	if chatOverlayOn {
		activeFeatures = append(activeFeatures, "Chat Overlay")
	}
	if subtitlesOverlayOn {
		activeFeatures = append(activeFeatures, "Voice Subtitles Overlay")
	}
	if pluginWidgetsOn {
		activeFeatures = append(activeFeatures, "Plugin Overlays")
	}
	if controlOn {
		activeFeatures = append(activeFeatures, "Control API / Stream Deck")
	}
	featSummary := strings.Join(activeFeatures, ", ")

	host := ws.NormalizeHost(cfg.WebSocket.Host)
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	port := cfg.WebSocket.Port
	if port <= 0 || port > 65535 {
		port = config.DefaultWebSocketPort
	}
	if v.session != nil && v.session.WSServer() != nil {
		srv := v.session.WSServer()
		if srv.IsRunning() {
			clients := srv.ClientCount()
			srvPort := srv.Port()
			if srvPort <= 0 {
				srvPort = port
			}
			bindHost := srv.BindHost()
			if bindHost == "" {
				bindHost = host
			}
			var statusMsg string
			switch {
			case ws.IsLoopbackHost(bindHost):
				statusMsg = fmt.Sprintf("Listening on %s [%s] (%d WS clients)", ws.JoinHostPort(bindHost, srvPort), featSummary, clients)
			case ws.IsWildcardHost(bindHost):
				if v.wsRevealLANIPs {
					ifaces := v.listLANInterfaces(false)
					ips := make([]string, 0, len(ifaces))
					for _, iface := range ifaces {
						ips = append(ips, iface.IP)
					}
					if len(ips) > 0 {
						statusMsg = fmt.Sprintf("Listening on all interfaces (port %d · %s) [%s] (%d WS clients)", srvPort, strings.Join(ips, ", "), featSummary, clients)
					} else {
						statusMsg = fmt.Sprintf("Listening on all interfaces (port %d · loopback only) [%s] (%d WS clients)", srvPort, featSummary, clients)
					}
				} else {
					statusMsg = fmt.Sprintf("Listening on all interfaces (port %d) [%s] (%d WS clients)", srvPort, featSummary, clients)
				}
			default:
				loopSuffix := ""
				if srv.IsLoopbackBound() {
					if v.wsRevealLANIPs {
						loopSuffix = " (+ 127.0.0.1)"
					} else {
						loopSuffix = " (+ localhost)"
					}
				}
				if v.wsRevealLANIPs {
					statusMsg = fmt.Sprintf("Listening on %s%s [%s] (%d WS clients)", ws.JoinHostPort(bindHost, srvPort), loopSuffix, featSummary, clients)
				} else {
					adapterLabel := "LAN"
					for _, iface := range v.listLANInterfaces(false) {
						if strings.EqualFold(iface.IP, bindHost) && strings.TrimSpace(iface.Name) != "" {
							adapterLabel = strings.TrimSpace(iface.Name)
							break
						}
					}
					statusMsg = fmt.Sprintf("Listening on %s (LAN):%d%s [%s] (%d WS clients)", adapterLabel, srvPort, loopSuffix, featSummary, clients)
				}
			}
			setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotGreen, statusMsg)
			return
		}
		if lastErr := srv.LastError(); lastErr != "" {
			if !v.wsRevealLANIPs && !ws.IsLoopbackHost(host) && !ws.IsWildcardHost(host) {
				setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotRed, fmt.Sprintf("Failed to bind LAN interface on port %d (click Show LAN IPs for details)", port))
			} else {
				setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotRed, fmt.Sprintf("Failed to listen on %s: %s", ws.JoinHostPort(host, port), lastErr))
			}
			return
		}
	}
	switch {
	case v.wsRevealLANIPs || ws.IsLoopbackHost(host):
		setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotGreen, fmt.Sprintf("Configured for http://%s [%s]", ws.JoinHostPort(host, port), featSummary))
	case ws.IsWildcardHost(host):
		setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotGreen, fmt.Sprintf("Configured for all interfaces (port %d) [%s]", port, featSummary))
	default:
		setStatusIndicator(v.wsStatusDot, v.wsStatusLabel, resStatusDotGreen, fmt.Sprintf("Configured for LAN interface (port %d) [%s]", port, featSummary))
	}
}

func (v *SettingsView) refreshPluginOverlaysSection() bool {
	if v.wsPluginOverlaysSection == nil {
		return false
	}
	if v.session == nil {
		v.wsPluginOverlaysSection.RemoveAll()
		v.wsPluginOverlaysSection.Hide()
		return false
	}
	widgets := v.session.ListPluginOverlayWidgets()
	v.wsPluginOverlaysSection.RemoveAll()
	if len(widgets) == 0 {
		v.wsPluginOverlaysSection.Hide()
		return false
	}
	v.wsPluginOverlaysSection.Add(widget.NewLabelWithStyle("Plugin OBS Overlays (Active Plugins)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}))

	for _, pw := range widgets {
		w := pw
		asset := strings.TrimSpace(strings.TrimPrefix(w.EntryAsset, "/"))
		pathRoute := "/plugins/" + url.PathEscape(w.PluginUUID) + "/overlay"
		if asset != "" && asset != "index.html" {
			pathRoute += "/" + asset
		}
		targetURL := v.overlayURL(pathRoute, map[string]string{"widget": w.WidgetID})
		title := w.Name
		if strings.TrimSpace(title) == "" {
			title = w.WidgetID
		}
		if strings.TrimSpace(w.PluginName) != "" {
			title = fmt.Sprintf("%s (%s)", title, w.PluginName)
		}

		copyBtn := widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
			if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
				app.Clipboard().SetContent(targetURL)
			}
			v.setStatus("Copied Plugin Overlay URL: " + v.displayOverlayURL(targetURL))
		})
		copyBtn.Importance = widget.HighImportance

		customizeBtn := widget.NewButtonWithIcon("Customize Style", theme.ColorPaletteIcon(), func() {
			if v.overlayPluginEd != nil {
				v.overlayPluginEd.SelectWidget(w.Key)
			}
			v.selectOBSSection("Core Overlays")
		})

		link := widget.NewHyperlink(v.displayOverlayURL(targetURL), nil)
		if parsed, err := url.Parse(targetURL); err == nil {
			link.SetURL(parsed)
		}

		v.wsPluginOverlaysSection.Add(container.NewVBox(
			container.NewBorder(nil, nil, nil, container.NewHBox(copyBtn, customizeBtn), widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})),
			container.NewHBox(widget.NewLabel("URL:"), link),
		))
	}
	v.wsPluginOverlaysSection.Show()
	v.wsPluginOverlaysSection.Refresh()
	return true
}

// RefreshChatOverlayPresets reloads the saved Live Log presets dropdown in the OBS Chat Overlay settings section.
func (v *SettingsView) RefreshChatOverlayPresets() {
	if v.wsChatOverlayPresetSelect == nil {
		return
	}
	cfg := v.currentConfig()
	var presets []config.LiveLogPreset
	if cfg != nil && len(cfg.Logging.LiveLogs) > 0 {
		presets = cfg.Logging.LiveLogs
	} else {
		presets = config.DefaultLiveLogPresets()
	}

	nameCounts := make(map[string]int, len(presets))
	for _, p := range presets {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = "Live Log"
		}
		nameCounts[name]++
	}

	options := make([]string, 0, len(presets))
	labelMap := make(map[string]string, len(presets))
	selectedLabel := ""
	targetID := ""
	if cfg != nil {
		targetID = strings.TrimSpace(cfg.WebSocket.ChatOverlayPresetID)
	}

	for i, p := range presets {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = fmt.Sprintf("Live Log %d", i+1)
		}
		label := name
		if nameCounts[name] > 1 {
			label = fmt.Sprintf("%s (%s)", name, p.ID)
		}
		options = append(options, label)
		labelMap[label] = p.ID
		if targetID != "" && (strings.EqualFold(p.ID, targetID) || strings.EqualFold(p.Name, targetID)) {
			selectedLabel = label
		}
	}
	if selectedLabel == "" && len(options) > 0 {
		selectedLabel = options[0]
	}

	v.mu.Lock()
	v.wsChatOverlayPresetMap = labelMap
	v.mu.Unlock()

	prevInit := v.initializing
	v.initializing = true
	v.wsChatOverlayPresetSelect.Options = options
	v.wsChatOverlayPresetSelect.SetSelected(selectedLabel)
	v.initializing = prevInit
	v.wsChatOverlayPresetSelect.Refresh()
}

func (v *SettingsView) buildWSControlCards() (*SectionCard, *SectionCard, *SectionCard) {
	cfg := v.currentConfig()

	v.wsStatusDot = newStatusDotIcon(resStatusDotSlate)
	v.wsStatusLabel = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	// 1. OBS "Now Speaking" Caption Overlay toggle + section
	v.wsTTSOverlayCheck = widget.NewCheck("Enable OBS 'Now Speaking' Caption Overlay (/overlay/tts)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.TTSOverlayEnabled = checked
		})
		v.refreshWSStatusLabel()
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("OBS 'Now Speaking' Caption Overlay enabled.")
		} else {
			v.setStatus("OBS 'Now Speaking' Caption Overlay disabled.")
		}
	})
	v.wsTTSOverlayCheck.SetChecked(cfg.WebSocket.TTSOverlayEnabled)

	v.wsCopyTTSOverlayBtn = widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
		targetURL := v.overlayURL("/overlay/tts", nil)
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(targetURL)
		}
		v.setStatus("Copied OBS Now-Speaking Overlay URL: " + v.displayOverlayURL(targetURL))
	})
	v.wsCopyTTSOverlayBtn.Importance = widget.MediumImportance

	v.wsOpenPreviewBtn = widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		v.openOverlayPreview()
	})
	v.wsOpenPreviewBtn.Importance = widget.MediumImportance

	v.wsOpenDesignerBtn = widget.NewButtonWithIcon("Open Web Designer", theme.ColorPaletteIcon(), func() {
		v.openOverlayDesignerTab("")
	})
	v.wsOpenDesignerBtn.Importance = widget.LowImportance

	v.wsCopyUnifiedBtn = widget.NewButtonWithIcon("Copy Unified Overlay URL", theme.ContentCopyIcon(), func() {
		targetURL := v.overlayURL("/overlay", nil)
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(targetURL)
		}
		v.setStatus("Copied Unified OBS Canvas Overlay URL: " + v.displayOverlayURL(targetURL))
	})
	v.wsCopyUnifiedBtn.Importance = widget.HighImportance

	v.wsUnifiedLink = widget.NewHyperlink("", nil)
	unifiedInfo := widget.NewLabel("Single OBS Browser Source · Drag, resize, and customize each enabled module below.")
	unifiedInfo.Wrapping = fyne.TextWrapWord

	v.wsUnifiedSection = container.NewVBox(
		NewSubsectionHeader("Unified Canvas Overlay"),
		NewAccentRowCard(container.NewVBox(
			container.NewBorder(
				nil, nil, nil,
				container.NewHBox(v.wsCopyUnifiedBtn, v.wsOpenPreviewBtn),
				container.NewHBox(
					widget.NewLabelWithStyle("Unified OBS Canvas Overlay (/overlay — All Enabled Modules)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
					NewBadgePill("Recommended", badgeSky),
				),
			),
			container.NewHBox(widget.NewLabel("URL:"), v.wsUnifiedLink),
			container.NewThemeOverride(unifiedInfo, sharedMutedTextTheme),
		), badgeSky),
	)

	ttsOverlayInfo := widget.NewLabel("Fills the OBS Browser Source window automatically (recommended: 800×200).")
	ttsOverlayInfo.Wrapping = fyne.TextWrapWord

	v.wsIndividualOverlaysHeader = NewSubsectionHeader("Individual Browser Sources")

	v.wsTTSPreviewBtn = widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		v.openOverlayPreviewTarget("tts", nil)
	})
	v.wsTTSPreviewBtn.Importance = widget.MediumImportance

	v.wsTTSOverlayLink = widget.NewHyperlink("", nil)
	v.wsTTSOverlaySection = container.NewVBox(
		container.NewHBox(widget.NewLabel("URL:"), v.wsTTSOverlayLink),
		container.NewThemeOverride(ttsOverlayInfo, sharedMutedTextTheme),
	)
	v.wsTTSOverlayGroup = container.NewVBox()

	// 2. OBS Live Chat & Alerts Overlay toggle + section
	v.wsChatOverlayCheck = widget.NewCheck("Enable OBS Live Chat & Alerts Overlay (/overlay/chat)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.ChatOverlayEnabled = checked
		})
		v.refreshWSStatusLabel()
		if v.logsView != nil {
			v.logsView.refreshLiveLogCards()
		}
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("OBS Live Chat & Alerts Overlay enabled.")
		} else {
			v.setStatus("OBS Live Chat & Alerts Overlay disabled.")
		}
	})
	v.wsChatOverlayCheck.SetChecked(cfg.WebSocket.ChatOverlayEnabled)

	v.wsCopyChatOverlayBtn = widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
		targetURL := v.overlayURL("/overlay/chat", nil)
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(targetURL)
		}
		v.setStatus("Copied OBS Chat Overlay URL: " + v.displayOverlayURL(targetURL))
	})
	v.wsCopyChatOverlayBtn.Importance = widget.MediumImportance

	v.wsChatPreviewBtn = widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		v.openOverlayPreviewTarget("chat", nil)
	})
	v.wsChatPreviewBtn.Importance = widget.MediumImportance

	chatOverlayInfo := widget.NewLabel("Fills the OBS Browser Source window automatically (recommended: 450×700).")
	chatOverlayInfo.Wrapping = fyne.TextWrapWord

	v.wsChatOverlayLink = widget.NewHyperlink("", nil)
	v.wsChatOverlaySection = container.NewVBox(
		container.NewHBox(widget.NewLabel("URL:"), v.wsChatOverlayLink),
		container.NewThemeOverride(chatOverlayInfo, sharedMutedTextTheme),
	)
	v.wsChatOverlayGroup = container.NewVBox()

	// 2b. OBS Multi-Language Voice Subtitles Overlay toggle + section
	v.wsSubtitlesOverlayCheck = widget.NewCheck("Enable OBS Multi-Language Voice Subtitles Overlay (/overlay/subtitles)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.SubtitlesOverlayEnabled = checked
		})
		v.refreshWSStatusLabel()
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("OBS Multi-Language Voice Subtitles Overlay enabled.")
		} else {
			v.setStatus("OBS Multi-Language Voice Subtitles Overlay disabled.")
		}
	})
	v.wsSubtitlesOverlayCheck.SetChecked(cfg.WebSocket.SubtitlesOverlayEnabled)

	v.wsCopySubtitlesOverlayBtn = widget.NewButtonWithIcon("Copy URL", theme.ContentCopyIcon(), func() {
		targetURL := v.overlayURL("/overlay/subtitles", nil)
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(targetURL)
		}
		v.setStatus("Copied OBS Voice Subtitles Overlay URL: " + v.displayOverlayURL(targetURL))
	})
	v.wsCopySubtitlesOverlayBtn.Importance = widget.MediumImportance

	subtitlesOverlayInfo := widget.NewLabel("Fills the OBS Browser Source window automatically and fits to page (recommended: 1100×280).")
	subtitlesOverlayInfo.Wrapping = fyne.TextWrapWord

	v.wsSubtitlesPreviewBtn = widget.NewButtonWithIcon("Open Live Preview", theme.VisibilityIcon(), func() {
		v.openOverlayPreviewTarget("subtitles", nil)
	})
	v.wsSubtitlesPreviewBtn.Importance = widget.MediumImportance

	v.wsSubtitlesOverlayLink = widget.NewHyperlink("", nil)
	v.wsSubtitlesOverlaySection = container.NewVBox(
		container.NewHBox(widget.NewLabel("URL:"), v.wsSubtitlesOverlayLink),
		container.NewThemeOverride(subtitlesOverlayInfo, sharedMutedTextTheme),
	)
	v.wsSubtitlesOverlayGroup = container.NewVBox()

	v.wsPluginOverlaysSection = container.NewVBox()
	v.wsPluginOverlaysSection.Hide()

	v.wsRevealOverlayBtn = widget.NewButtonWithIcon("Show LAN IPs", theme.VisibilityIcon(), func() {
		v.toggleRevealLANIPs()
	})
	v.wsRevealOverlayBtn.Importance = widget.LowImportance

	v.wsRevealNetBtn = widget.NewButtonWithIcon("Show LAN IPs", theme.VisibilityIcon(), func() {
		v.toggleRevealLANIPs()
	})
	v.wsRevealNetBtn.Importance = widget.LowImportance

	v.wsOverlayCustomEntry = NewScrollPassEntry()
	v.wsOverlayCustomEntry.SetPlaceHolder("e.g. 192.168.1.42 or gaming-pc.local")
	if cfg != nil {
		v.wsOverlayCustomEntry.SetText(cfg.WebSocket.OverlayHost)
	}
	applyCustomOverlayBtn := widget.NewButtonWithIcon("Apply", theme.ConfirmIcon(), func() {
		customHost := ws.NormalizeHost(v.wsOverlayCustomEntry.Text)
		if customHost == "" || ws.IsWildcardHost(customHost) {
			v.setStatus("Warning: Enter a valid hostname or IP for overlay URLs.")
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.OverlayHost = customHost
		})
		v.syncRevealButtons()
		v.refreshOverlayHostSelectOptions()
		v.refreshWSStatusLabel()
		if v.wsRevealLANIPs || ws.IsLoopbackHost(customHost) {
			v.setStatus("Overlay URL host set to: " + customHost)
		} else {
			v.setStatus("Overlay URL host updated (hidden).")
		}
	})
	v.wsOverlayCustomRow = container.NewBorder(nil, nil, widget.NewLabel("Custom Overlay Host:"), applyCustomOverlayBtn, v.wsOverlayCustomEntry)
	v.wsOverlayCustomRow.Hide()

	v.wsOverlayHostSelect = widget.NewSelect(nil, func(selected string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		opt, ok := v.wsOverlayHostMap[selected]
		v.mu.Unlock()
		if !ok {
			return
		}
		if opt.Host == "__custom__" {
			if v.wsOverlayCustomRow != nil {
				v.wsOverlayCustomRow.Show()
			}
			return
		}
		if v.wsOverlayCustomRow != nil {
			v.wsOverlayCustomRow.Hide()
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.OverlayHost = opt.Host
		})
		v.refreshWSStatusLabel()
		v.setStatus("Overlay URL host set to: " + formatUniqueOptionLabel(opt, v.wsRevealLANIPs, map[string]int{}))
	})

	refreshOverlayIfacesBtn := widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		v.listLANInterfaces(true)
		v.refreshListenSelectOptions()
		v.refreshOverlayHostSelectOptions()
		v.refreshWSStatusLabel()
		v.setStatus("Refreshed network interfaces.")
	})
	overlayHostControls := container.NewBorder(
		nil, nil,
		widget.NewLabel("Overlay URL Host:"),
		container.NewHBox(refreshOverlayIfacesBtn, v.wsRevealOverlayBtn),
		v.wsOverlayHostSelect,
	)
	v.wsOverlayHostBar = container.NewVBox(
		NewRowCard(container.NewVBox(
			overlayHostControls,
			v.wsOverlayCustomRow,
		)),
	)
	v.wsOverlayHostBar.Hide()

	// 3. External Control API & Elgato Stream Deck toggle + section
	v.wsEnabledCheck = widget.NewCheck("Enable External Control API & Elgato Stream Deck (/ws, /api/*)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.Enabled = checked
		})
		v.refreshWSStatusLabel()
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("External Control API & Stream Deck Server enabled.")
		} else {
			v.setStatus("External Control API & Stream Deck Server disabled.")
		}
	})
	v.wsEnabledCheck.SetChecked(cfg.WebSocket.Enabled)

	hostEntry := NewScrollPassEntry()
	hostEntry.SetPlaceHolder(config.DefaultWebSocketHost)
	host := ws.NormalizeHost(cfg.WebSocket.Host)
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	hostEntry.SetText(host)
	v.wsHostEntry = hostEntry

	v.wsListenSelect = widget.NewSelect(nil, func(selected string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		target, ok := v.wsListenMap[selected]
		v.mu.Unlock()
		if !ok {
			return
		}
		if target == "__custom__" {
			if v.wsCustomHostRow != nil {
				v.wsCustomHostRow.Show()
			}
			return
		}
		if v.wsCustomHostRow != nil {
			v.wsCustomHostRow.Hide()
		}
		if v.wsHostEntry != nil {
			v.wsHostEntry.SetText(target)
		}
	})

	refreshNetIfacesBtn := widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		v.listLANInterfaces(true)
		v.refreshListenSelectOptions()
		v.refreshOverlayHostSelectOptions()
		v.refreshWSStatusLabel()
		v.setStatus("Refreshed network interfaces.")
	})
	listenRow := container.NewBorder(
		nil, nil,
		widget.NewLabel("Listen On:"),
		container.NewHBox(refreshNetIfacesBtn, v.wsRevealNetBtn),
		v.wsListenSelect,
	)
	v.wsCustomHostRow = container.NewBorder(nil, nil, widget.NewLabel("Custom Bind Host:"), nil, hostEntry)
	v.wsCustomHostRow.Hide()

	portEntry := NewScrollPassEntry()
	portEntry.SetPlaceHolder(strconv.Itoa(config.DefaultWebSocketPort))
	port := cfg.WebSocket.Port
	if port <= 0 || port > 65535 {
		port = config.DefaultWebSocketPort
	}
	portEntry.SetText(strconv.Itoa(port))
	v.wsPortEntry = portEntry

	tokenEntry := NewScrollPassEntry()
	tokenEntry.Password = true
	tokenEntry.SetPlaceHolder("Optional shared secret (stored encrypted in OS Keyring)")
	tokenEntry.SetText(v.wsAuthToken())
	v.wsTokenEntry = tokenEntry

	applyNetBtn := widget.NewButtonWithIcon("Apply Network Settings", theme.ConfirmIcon(), func() {
		newHost := ""
		if v.wsListenSelect != nil {
			v.mu.Lock()
			selHost, ok := v.wsListenMap[v.wsListenSelect.Selected]
			v.mu.Unlock()
			if ok && selHost != "__custom__" {
				newHost = selHost
			}
		}
		if newHost == "" {
			newHost = ws.NormalizeHost(hostEntry.Text)
		}
		if newHost == "" {
			newHost = config.DefaultWebSocketHost
		}
		hostEntry.SetText(newHost)

		newPort, err := strconv.Atoi(strings.TrimSpace(portEntry.Text))
		if err != nil || newPort <= 0 || newPort > 65535 {
			v.setStatus("Warning: Invalid port number (must be 1..65535)")
			return
		}
		newToken := strings.TrimSpace(tokenEntry.Text)
		if v.session != nil {
			v.updateConfig(func(c *config.Config) {
				c.WebSocket.Host = newHost
				c.WebSocket.Port = newPort
				c.WebSocket.AuthToken = ""
			})
			if tokErr := v.saveWSAuthToken(newToken); tokErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Saved network settings, but failed to save Auth Token to OS Keyring: %v", tokErr))
				return
			}
		} else {
			v.updateConfig(func(c *config.Config) {
				c.WebSocket.Host = newHost
				c.WebSocket.Port = newPort
				c.WebSocket.AuthToken = newToken
			})
		}
		v.listLANInterfaces(true)
		v.syncRevealButtons()
		v.refreshListenSelectOptions()
		v.refreshOverlayHostSelectOptions()
		v.refreshWSStatusLabel()
		if v.logsView != nil {
			v.logsView.refreshLiveLogCards()
		}
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if v.wsRevealLANIPs || ws.IsLoopbackHost(newHost) || ws.IsWildcardHost(newHost) {
			v.setStatus(fmt.Sprintf("Local Web Server network settings updated (%s).", ws.JoinHostPort(newHost, newPort)))
		} else {
			v.setStatus(fmt.Sprintf("Local Web Server network settings updated (LAN interface, port %d).", newPort))
		}
	})
	v.wsApplyNetBtn = applyNetBtn

	v.wsGenerateTokenBtn = widget.NewButtonWithIcon("Generate", theme.ViewRefreshIcon(), func() {
		applyGenerated := func() {
			tok, genErr := ws.GenerateAuthToken()
			if genErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Failed to generate Auth Token: %v", genErr))
				return
			}
			if saveErr := v.saveWSAuthToken(tok); saveErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Failed to save Auth Token to OS Keyring: %v", saveErr))
				return
			}
			tokenEntry.SetText(tok)
			if appObj := fyne.CurrentApp(); appObj != nil && appObj.Clipboard() != nil {
				appObj.Clipboard().SetContent(tok)
			}
			v.refreshWSStatusLabel()
			if v.onOverlayChanged != nil {
				v.onOverlayChanged()
			}
			v.setStatus("Generated new Auth Token (saved in OS Keyring) and copied to clipboard.")
		}
		if v.wsAuthToken() != "" && v.window != nil {
			dialog.ShowConfirm(
				"Rotate Auth Token?",
				"Generate a new Auth Token?\n\nExisting OBS Browser Sources, Stream Deck, and PoundControl connections using the old token will need to be updated.",
				func(confirmed bool) {
					if confirmed {
						applyGenerated()
					}
				},
				v.window,
			)
			return
		}
		applyGenerated()
	})
	v.wsGenerateTokenBtn.Importance = widget.MediumImportance

	v.wsCopyTokenBtn = widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
		tok := strings.TrimSpace(tokenEntry.Text)
		if tok == "" {
			tok = v.wsAuthToken()
		}
		if tok == "" {
			v.setStatus("Warning: No Auth Token is set yet — click Generate to create one.")
			return
		}
		if appObj := fyne.CurrentApp(); appObj != nil && appObj.Clipboard() != nil {
			appObj.Clipboard().SetContent(tok)
		}
		v.setStatus("Copied Auth Token to clipboard.")
	})
	v.wsCopyTokenBtn.Importance = widget.MediumImportance

	portApplyRow := container.NewBorder(nil, nil, widget.NewLabel("Port:"), applyNetBtn, portEntry)
	tokenRow := container.NewBorder(nil, nil, widget.NewLabel("Auth Token:"), container.NewHBox(v.wsGenerateTokenBtn, v.wsCopyTokenBtn), tokenEntry)

	lanWarnLbl := widget.NewLabel("Warning: Listening on LAN without an Auth Token — consider setting a token so other devices on your network cannot trigger TTS or bot actions.")
	lanWarnLbl.Wrapping = fyne.TextWrapWord
	v.wsLANAuthWarnRow = container.NewVBox(
		container.NewThemeOverride(lanWarnLbl, sharedMutedTextTheme),
	)
	v.wsLANAuthWarnRow.Hide()

	v.wsNetSection = container.NewVBox(
		NewSubsectionHeader("Local Web Server & Auth"),
		NewSubgroupBox(container.NewVBox(
			newStatusIndicatorRow(v.wsStatusDot, v.wsStatusLabel),
			listenRow,
			v.wsCustomHostRow,
			portApplyRow,
			tokenRow,
			v.wsLANAuthWarnRow,
		)),
	)

	infoLabel := widget.NewLabelWithStyle(
		"Supports binary Protocol Buffers (proto/control/v1/control.proto) and JSON over WebSocket (/ws), plus HTTP REST webhooks (/api/status, /api/speak, /api/mode, /api/panic, /api/queue, /api/volume).",
		fyne.TextAlignLeading,
		fyne.TextStyle{Italic: true},
	)
	infoLabel.Wrapping = fyne.TextWrapWord

	v.streamDeckStatusLabel = widget.NewLabel("")
	v.streamDeckStatusLabel.Wrapping = fyne.TextWrapWord

	refreshStreamDeckUI := func(justInstalledPath string) {
		var st streamdeck.PluginStatus
		if testing.Testing() && v.streamDeckPluginsDir == "" {
			st = streamdeck.PluginStatus{
				Installed:      false,
				BundledVersion: streamdeck.BundledPluginVersion(),
			}
		} else {
			st = streamdeck.CheckPluginStatus(v.streamDeckPluginsDir)
		}
		if !st.Installed {
			v.streamDeckStatusLabel.SetText("Stream Deck Plugin: Not installed (Bundled: v" + st.BundledVersion + ")")
			if v.streamDeckInstallBtn != nil {
				v.streamDeckInstallBtn.SetText("Install Elgato Stream Deck Plugin (v" + st.BundledVersion + ")")
				v.streamDeckInstallBtn.Importance = widget.HighImportance
				v.streamDeckInstallBtn.Refresh()
			}
			return
		}
		if st.NeedsUpdate {
			v.streamDeckStatusLabel.SetText(fmt.Sprintf("↑ Stream Deck Plugin update available: v%s -> v%s", st.InstalledVersion, st.BundledVersion))
			if v.streamDeckInstallBtn != nil {
				v.streamDeckInstallBtn.SetText("Update Elgato Stream Deck Plugin to v" + st.BundledVersion)
				v.streamDeckInstallBtn.Importance = widget.HighImportance
				v.streamDeckInstallBtn.Refresh()
			}
			return
		}
		if justInstalledPath != "" {
			v.streamDeckStatusLabel.SetText(fmt.Sprintf("Installed Stream Deck plugin v%s to %s (restart Elgato Stream Deck app to load)", st.InstalledVersion, justInstalledPath))
		} else {
			v.streamDeckStatusLabel.SetText("Stream Deck Plugin v" + st.InstalledVersion + " installed (up to date)")
		}
		if v.streamDeckInstallBtn != nil {
			v.streamDeckInstallBtn.SetText("Reinstall Elgato Stream Deck Plugin (v" + st.BundledVersion + ")")
			v.streamDeckInstallBtn.Importance = widget.MediumImportance
			v.streamDeckInstallBtn.Refresh()
		}
	}

	v.streamDeckInstallBtn = widget.NewButtonWithIcon("Install Elgato Stream Deck Plugin", theme.DownloadIcon(), func() {
		installedPath, err := streamdeck.InstallPlugin(v.streamDeckPluginsDir)
		if err != nil {
			errMsg := fmt.Sprintf("Warning: Stream Deck plugin install failed: %v", err)
			v.streamDeckStatusLabel.SetText(errMsg)
			v.setStatus(errMsg)
			return
		}
		if cur := v.currentConfig(); cur != nil && !cur.WebSocket.Enabled {
			v.updateConfig(func(c *config.Config) {
				c.WebSocket.Enabled = true
			})
			v.initializing = true
			if v.wsEnabledCheck != nil {
				v.wsEnabledCheck.SetChecked(true)
			}
			v.initializing = false
			v.refreshWSStatusLabel()
		}
		refreshStreamDeckUI(installedPath)
		v.setStatus("Elgato Stream Deck plugin v" + streamdeck.BundledPluginVersion() + " installed & WebSocket control server enabled.")
	})
	v.streamDeckInstallBtn.Importance = widget.HighImportance
	refreshStreamDeckUI("")

	sdRow := container.NewBorder(nil, nil, v.streamDeckInstallBtn, nil, v.streamDeckStatusLabel)

	v.poundControlStatusLabel = widget.NewLabel("PoundControl Plugin: Install 1-click from PoundControl → Settings → Plugins → Curated Plugins")
	v.poundControlStatusLabel.Wrapping = fyne.TextWrapWord

	v.wsControlSection = container.NewVBox(
		infoLabel,
		sdRow,
		v.poundControlStatusLabel,
	)

	v.wsOverlayDesignerCheck = widget.NewCheck("Enable Legacy Web Overlay Designer (/overlay/designer)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.OverlayDesignerEnabled = checked
		})
		if v.session != nil && v.session.WSServer() != nil {
			v.session.WSServer().SetOverlayDesignerEnabled(checked)
		}
		v.refreshWSStatusLabel()
		if v.onOverlayChanged != nil {
			v.onOverlayChanged()
		}
		if checked {
			v.setStatus("Legacy Web Overlay Designer (/overlay/designer) enabled.")
		} else {
			v.setStatus("Legacy Web Overlay Designer (/overlay/designer) disabled.")
		}
	})
	v.wsOverlayDesignerCheck.SetChecked(cfg.WebSocket.OverlayDesignerEnabled)

	v.wsOverlayDesignerLink = widget.NewHyperlink("", nil)
	designerInfo := widget.NewLabel("Optional browser-based fallback for dual-PC or LAN tweaking. Native TownCrier controls above edit the exact same settings.")
	designerInfo.Wrapping = fyne.TextWrapWord
	v.wsOverlayDesignerSection = container.NewVBox(
		container.NewBorder(nil, nil, widget.NewLabel("URL:"), v.wsOpenDesignerBtn, v.wsOverlayDesignerLink),
		container.NewThemeOverride(designerInfo, sharedMutedTextTheme),
	)

	const (
		modeLabelUnified    = "Unified Canvas (Single OBS Browser Source)"
		modeLabelIndividual = "Individual Browser Sources (Separate OBS Sources)"
	)
	v.wsModeContentBox = container.NewVBox()
	v.wsOverlayModeRadio = widget.NewRadioGroup([]string{modeLabelUnified, modeLabelIndividual}, func(selected string) {
		if v.initializing {
			return
		}
		mode := "unified"
		if selected == modeLabelIndividual {
			mode = "individual"
		}
		v.updateConfig(func(c *config.Config) {
			c.WebSocket.OverlayMode = mode
		})
		if v.session != nil {
			if srv := v.session.WSServer(); srv != nil {
				srv.SetOverlayMode(mode)
				srv.BroadcastOverlayReload()
			}
		}
		v.rebuildActiveOverlayModeUI(true)
		v.refreshWSStatusLabel()
	})
	v.wsOverlayModeRadio.Horizontal = true

	initialMode := "unified"
	if cfg != nil {
		initialMode = config.NormalizeOverlayMode(cfg.WebSocket.OverlayMode)
	}
	if initialMode == "individual" {
		v.wsOverlayModeRadio.SetSelected(modeLabelIndividual)
	} else {
		v.wsOverlayModeRadio.SetSelected(modeLabelUnified)
	}

	globalThemeAccordion := NewRowCard(newOverlayFoldingSection(
		"Global Overlay Colors & Theme (Shared Defaults)",
		v.overlayChatTTSEd.GlobalThemeContent(),
		v.refreshOverlayLayout,
	))

	overlaysContent := container.NewVBox(
		v.wsOverlayHostBar,
		NewSubsectionHeader("Overlay Mode"),
		NewRowCard(v.wsOverlayModeRadio),
		globalThemeAccordion,
		v.wsModeContentBox,
		NewSubsectionHeader("Optional Browser Tools"),
		NewRowCard(container.NewVBox(
			v.wsOverlayDesignerCheck,
			v.wsOverlayDesignerSection,
		)),
	)

	apiContent := container.NewVBox(
		NewSubsectionHeader("Stream Deck & Control API"),
		v.wsEnabledCheck,
		v.wsControlSection,
		v.wsNetSection,
	)

	v.listLANInterfaces(true)
	v.syncRevealButtons()
	v.refreshListenSelectOptions()
	v.refreshOverlayHostSelectOptions()
	v.rebuildActiveOverlayModeUI(true)
	v.refreshWSStatusLabel()

	overlaysCard := NewSectionCard("OBS Browser Source Overlays", "Operate in Unified Canvas or Individual Browser Sources mode", overlaysContent)
	pluginOverlaysCard := NewSectionCard("Plugin Overlays", "OBS browser overlay routes registered by active TownCrier plugins", container.NewVBox())
	pluginOverlaysCard.Hide()
	apiCard := NewSectionCard("Stream Deck & Control API", "Elgato Stream Deck, PoundControl WASM, and local WebSocket/HTTP control server", apiContent)
	return overlaysCard, pluginOverlaysCard, apiCard
}

func (v *SettingsView) buildTrayCard() *SectionCard {
	cfg := v.currentConfig()

	restoreTrayChecks := func() {
		latest := v.currentConfig()
		prevInit := v.initializing
		v.initializing = true
		if v.keepInTrayCheck != nil {
			v.keepInTrayCheck.SetChecked(latest.Tray.EffectiveKeepInTrayOnClose())
		}
		if v.startMinimizedCheck != nil {
			v.startMinimizedCheck.SetChecked(latest.Tray.StartMinimizedToTray)
		}
		v.initializing = prevInit
	}

	saveTray := func(keepInTray, startMinimized bool) error {
		if v.session != nil {
			err := v.session.SaveTrayConfig(keepInTray, startMinimized)
			v.cfg = v.session.Config()
			return err
		}
		if v.cfg != nil {
			v.cfg.Tray.SetKeepInTrayOnClose(keepInTray)
			v.cfg.Tray.StartMinimizedToTray = startMinimized
		}
		return nil
	}

	v.keepInTrayCheck = widget.NewCheck("Keep in system tray on close", func(checked bool) {
		if v.initializing {
			return
		}
		cur := v.currentConfig()
		if err := saveTray(checked, cur.Tray.StartMinimizedToTray); err != nil {
			restoreTrayChecks()
			v.setStatus("Failed to save tray settings: " + err.Error())
			return
		}
		if checked {
			v.setStatus("Closing the window will keep TownCrier running in the system tray.")
		} else {
			v.setStatus("Closing the window will quit TownCrier.")
		}
	})
	v.keepInTrayCheck.SetChecked(cfg.Tray.EffectiveKeepInTrayOnClose())

	v.startMinimizedCheck = widget.NewCheck("Start minimized to system tray", func(checked bool) {
		if v.initializing {
			return
		}
		cur := v.currentConfig()
		if err := saveTray(cur.Tray.EffectiveKeepInTrayOnClose(), checked); err != nil {
			restoreTrayChecks()
			v.setStatus("Failed to save tray settings: " + err.Error())
			return
		}
		if checked {
			v.setStatus("TownCrier will start minimized to the system tray on next launch.")
		} else {
			v.setStatus("TownCrier will open normally on launch.")
		}
	})
	v.startMinimizedCheck.SetChecked(cfg.Tray.StartMinimizedToTray)

	return NewSectionCard(
		"System Tray & Startup",
		"Closing the window keeps TTS, chat connectors, bot automation, overlays, and plugins running in the background. Use the tray icon menu to quit. You can also pass --minimized on launch to start hidden in the tray.",
		container.NewVBox(v.keepInTrayCheck, v.startMinimizedCheck),
	)
}

func (v *SettingsView) buildServicesCard() *SectionCard {
	twitchCfg, hasTwitch := v.cfg.Platforms["twitch"]
	twitchVisible := !hasTwitch || twitchCfg.EverEnabled || twitchCfg.Enabled

	v.twitchCheck = widget.NewCheck("Twitch", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["twitch"]
			if !ok {
				p = config.DefaultConfig().Platforms["twitch"]
			}
			p.EverEnabled = checked
			p.Enabled = checked
			c.Platforms["twitch"] = p
		})
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
	})
	v.twitchCheck.SetChecked(twitchVisible)

	ytCfg, hasYT := v.cfg.Platforms["youtube"]
	ytVisible := !hasYT || ytCfg.EverEnabled || ytCfg.Enabled

	v.youtubeCheck = widget.NewCheck("YouTube Live", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["youtube"]
			if !ok {
				p = config.DefaultConfig().Platforms["youtube"]
			}
			p.EverEnabled = checked
			p.Enabled = checked
			c.Platforms["youtube"] = p
		})
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
	})
	v.youtubeCheck.SetChecked(ytVisible)

	ttCfg, hasTT := v.cfg.Platforms["tiktok"]
	ttVisible := !hasTT || ttCfg.EverEnabled || ttCfg.Enabled

	v.tiktokCheck = widget.NewCheck("TikTok Live", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["tiktok"]
			if !ok {
				p = config.DefaultConfig().Platforms["tiktok"]
			}
			p.EverEnabled = checked
			p.Enabled = checked
			c.Platforms["tiktok"] = p
		})
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
	})
	v.tiktokCheck.SetChecked(ttVisible)

	kickCfg, hasKick := v.cfg.Platforms["kick"]
	kickVisible := !hasKick || kickCfg.EverEnabled || kickCfg.Enabled

	v.kickCheck = widget.NewCheck("Kick", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if c.Platforms == nil {
				c.Platforms = make(map[string]config.PlatformConfig)
			}
			p, ok := c.Platforms["kick"]
			if !ok {
				p = config.DefaultConfig().Platforms["kick"]
			}
			p.EverEnabled = checked
			p.Enabled = checked
			c.Platforms["kick"] = p
		})
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
	})
	v.kickCheck.SetChecked(kickVisible)

	servicesGrid := container.NewGridWithColumns(
		2,
		v.twitchCheck,
		v.youtubeCheck,
		v.tiktokCheck,
		v.kickCheck,
	)

	cardContent := container.NewVBox(
		servicesGrid,
		NewCalloutBanner("Unchecking a streaming service hides its sidebar tab and unloads its chat connector until re-enabled.", badgeSky),
	)

	return NewSectionCard("Streaming Services", "Show/hide platform tabs and load or unload their connectors", cardContent)
}

func (v *SettingsView) buildGlobalVoiceCard() *SectionCard {
	cfg := v.currentConfig()

	selectedVoice := cfg.GlobalChatRules.DefaultVoice
	if strings.TrimSpace(selectedVoice) == "" {
		if labels := tts.VoiceDisplayLabelsForModels(cfg.TTS.EffectiveEnabledModels()); len(labels) > 0 {
			selectedVoice = tts.VoiceIDFromLabel(labels[0])
		}
	}
	sp := cfg.GlobalChatRules.DefaultSpeed
	if sp <= 0 {
		sp = 1.0
	}

	v.globalVoiceField = NewVoiceSpeedPitchField(
		v.window,
		v.session,
		"Edit Global Default Voice, Speed & Pitch",
		selectedVoice,
		sp,
		cfg.GlobalChatRules.DefaultPitch,
		func(voiceID string, speed, pitch float32) {
			v.updateConfig(func(c *config.Config) {
				c.GlobalChatRules.DefaultVoice = voiceID
				c.GlobalChatRules.DefaultSpeed = speed
				c.GlobalChatRules.DefaultPitch = config.ClampPitchSemitones(pitch)
			})
			v.refreshPlatformOverrides()
		},
		v.setStatus,
	)

	v.globalVoiceField.EditBtn.Importance = widget.MediumImportance
	var previewVoiceBtn *widget.Button
	previewVoiceBtn = widget.NewButtonWithIcon("Preview", theme.MediaPlayIcon(), func() {
		SynthesizeAndPlayPreviewWithPitch(
			v.session,
			"Welcome to TownCrier! Your voice and audio output are working cleanly.",
			v.globalVoiceField.VoiceID(),
			v.globalVoiceField.Speed(),
			v.globalVoiceField.Pitch(),
			previewVoiceBtn,
			v.setStatus,
		)
	})
	previewVoiceBtn.Importance = widget.MediumImportance

	voiceActionRow := container.NewBorder(
		nil,
		nil,
		v.globalVoiceField.OriginSlot,
		container.NewHBox(previewVoiceBtn, v.globalVoiceField.EditBtn),
		v.globalVoiceField.Label,
	)
	cardContent := NewFormRow(136, "Active Narrator:", voiceActionRow)

	return NewSectionCard("Global Default Voice", "Fallback narrator voice, speed, and pitch for chatters without overrides", cardContent)
}

func (v *SettingsView) buildAudioCards() (*SectionCard, *SectionCard) {
	v.deviceSelect = widget.NewSelect([]string{"Default Audio Device"}, func(selected string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		devHex := v.deviceMap[selected]
		v.mu.Unlock()

		v.updateConfig(func(c *config.Config) {
			c.Audio.DeviceName = selected
			c.Audio.DeviceID = devHex
		})
		v.refreshAudioSourceStrips()

		if v.player != nil {
			go func() {
				err := v.player.SwitchDevice(devHex)
				if err != nil {
					v.setStatus(fmt.Sprintf("Failed to switch audio device: %v", err))
				} else {
					v.setStatus("Active audio device: " + selected)
				}
			}()
		}
	})

	v.refreshDeviceList()

	refreshBtn := widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), func() {
		v.refreshDeviceList()
		v.setStatus("Audio device list refreshed.")
	})
	v.deviceRefreshBtn = refreshBtn

	testOutputBtn := widget.NewButtonWithIcon("Test Output", theme.MediaPlayIcon(), func() {
		go func() {
			var err error
			if v.session != nil {
				err = v.session.PlayAlertSound(true)
			} else if v.player != nil {
				cache := audio.NewAlertSoundCache()
				samples, rate, loadErr := cache.Resolve("")
				if loadErr != nil {
					err = loadErr
				} else {
					err = v.player.Play(samples, rate)
				}
			}
			if err != nil {
				v.setStatus("Warning: Audio output test failed: " + err.Error())
			} else {
				v.setStatus("Played test chime on active audio output.")
			}
		}()
	})

	deviceRow := NewFormRow(136, "Output Device:", container.NewBorder(nil, nil, nil, container.NewHBox(refreshBtn, testOutputBtn), v.deviceSelect))

	// --- Microphone VAD Gate & Ducking Controls ---
	v.micGateModeSelect = widget.NewSelect(MicGateModeOptions, func(selected string) {
		if v.initializing {
			return
		}
		mode := ParseMicGateModeLabel(selected)
		v.updateConfig(func(c *config.Config) {
			c.Audio.MicGateMode = mode
		})
		v.syncMicGateEnablement(mode)
		v.updateMicGateStatusText(audio.MinCaptureDBFS, false)
		v.refreshAudioSourceStrips()
		v.setStatus("Microphone VAD Gate mode set to: " + selected)
	})
	v.micGateModeSelect.SetSelected(FormatMicGateModeLabel(v.cfg.Audio.MicGateMode))

	v.micDeviceSelect = widget.NewSelect([]string{"Default Microphone"}, func(selected string) {
		if v.initializing {
			return
		}
		v.mu.Lock()
		devHex := v.micDeviceMap[selected]
		v.mu.Unlock()

		v.updateConfig(func(c *config.Config) {
			c.Audio.MicDeviceName = selected
			c.Audio.MicDeviceID = devHex
		})
		v.refreshAudioSourceStrips()
		v.setStatus("Active shared microphone input: " + selected)
	})
	v.refreshCaptureDeviceList()

	micRefreshBtn := widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), func() {
		v.refreshCaptureDeviceList()
		v.setStatus("Microphone input list refreshed.")
	})
	v.micDeviceRefreshBtn = micRefreshBtn

	initThresh := v.cfg.Audio.MicThresholdDB
	if initThresh == 0 {
		initThresh = config.DefaultMicThresholdDB
	}
	v.micThresholdLabel = widget.NewLabel(fmt.Sprintf("%.0f dB", initThresh))
	v.micThresholdSlider = widget.NewSlider(-55, -10)
	v.micThresholdSlider.Step = 1
	v.micThresholdSlider.SetValue(float64(initThresh))
	v.micThresholdSlider.OnChanged = func(val float64) {
		v.micThresholdLabel.SetText(fmt.Sprintf("%.0f dB", val))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.MicThresholdDB = float32(val)
		})
		v.refreshAudioSourceStrips()
	}

	initDuckPct := int(math.Round(float64(v.cfg.Audio.MicDuckLevel) * 100))
	if initDuckPct <= 0 || initDuckPct > 100 {
		initDuckPct = 20
	}
	v.micDuckLabel = widget.NewLabel(fmt.Sprintf("%d%%", initDuckPct))
	v.micDuckSlider = widget.NewSlider(5, 80)
	v.micDuckSlider.Step = 5
	v.micDuckSlider.SetValue(float64(initDuckPct))
	v.micDuckSlider.OnChanged = func(val float64) {
		pct := int(math.Round(val))
		v.micDuckLabel.SetText(fmt.Sprintf("%d%%", pct))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.MicDuckLevel = float32(pct) / 100.0
		})
		v.refreshAudioSourceStrips()
	}

	initRelMs := v.cfg.Audio.MicReleaseMs
	if initRelMs <= 0 {
		initRelMs = config.DefaultMicReleaseMs
	}
	v.micReleaseLabel = widget.NewLabel(fmt.Sprintf("%d ms", initRelMs))
	v.micReleaseSlider = widget.NewSlider(100, 2000)
	v.micReleaseSlider.Step = 50
	v.micReleaseSlider.SetValue(float64(initRelMs))
	v.micReleaseSlider.OnChanged = func(val float64) {
		ms := int(math.Round(val))
		v.micReleaseLabel.SetText(fmt.Sprintf("%d ms", ms))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.MicReleaseMs = ms
		})
	}

	v.micLevelBar = NewLevelMeter()
	v.audioInputMicBar = NewLevelMeter()
	v.audioInputMicStatus = widget.NewLabel("Listening")
	v.audioInputConsumersBox = container.NewHBox()
	v.micMuteStateLbl = widget.NewLabel("Active")
	v.micMuteBtn = widget.NewButtonWithIcon("Mute Mic", theme.VolumeUpIcon(), func() {
		if v.session == nil {
			return
		}
		muted := v.session.ToggleMicMuted()
		v.refreshMicMuteControls()
		v.refreshOBSMuteSyncStatus()
		switch {
		case muted:
			v.setStatus("Microphone muted across TownCrier.")
		case v.session.IsMicManualOverride():
			v.setStatus("Microphone unmuted in TownCrier (manual override while OBS source is muted).")
		default:
			v.setStatus("Microphone unmuted across TownCrier.")
		}
	})
	v.micMuteBtn.Importance = widget.LowImportance
	v.refreshMicMuteControls()

	v.micGateStatusLabel = widget.NewLabel("")
	v.updateMicGateStatusText(audio.MinCaptureDBFS, false)
	v.syncMicGateEnablement(v.cfg.Audio.MicGateMode)

	v.audioInputCard = NewSectionCard(
		"Microphone Input",
		"Single shared WASAPI microphone and voice activity gate used by TTS Mic Gate, Plugins, Speech Recognition, Live Subtitles, and Bot Voice Commands",
		container.NewVBox(
			NewSubgroupBox(container.NewVBox(
				NewFormRow(136, "Microphone Input:", container.NewBorder(nil, nil, nil, micRefreshBtn, v.micDeviceSelect)),
				NewFormRow(136, "Microphone Mute:", container.NewBorder(nil, nil, nil, v.micMuteBtn, v.micMuteStateLbl)),
				NewFormRow(136, "Live Mic Level:", container.NewBorder(nil, nil, nil, v.audioInputMicStatus, v.audioInputMicBar)),
				NewFormRow(136, "Active Consumers:", v.audioInputConsumersBox),
			)),
			NewSubsectionHeader("Voice Activity Gate (Shared by TTS & Plugins)"),
			NewSubgroupBox(container.NewVBox(
				NewFormRow(146, "Voice Threshold:", container.NewBorder(nil, nil, nil, v.micThresholdLabel, v.micThresholdSlider)),
				NewFormRow(146, "Release Hold Delay:", container.NewBorder(nil, nil, nil, v.micReleaseLabel, v.micReleaseSlider)),
				NewFormRow(146, "Gate Status:", container.NewThemeOverride(v.micGateStatusLabel, sharedMutedTextTheme)),
			)),
		),
	)

	outputConsumers := container.NewHBox(
		NewBadgePill("TTS Speech", badgeEmerald),
		NewBadgePill("Alert Chimes", badgeSky),
		NewBadgePill("Wake Beep", badgeSky),
		NewBadgePill("Translation Chime", badgeSky),
	)
	masterVolLbl := widget.NewLabel("Controlled by the Vol slider in the top header bar.")
	masterVolLbl.Wrapping = fyne.TextWrapWord

	v.extraOutputsBox = container.NewVBox()
	v.refreshExtraOutputs()

	addOutputBtn := widget.NewButtonWithIcon("Add Output", theme.ContentAddIcon(), func() {
		v.openAudioOutputDialog(-1)
	})
	addOutputBtn.Importance = widget.HighImportance
	extraHeader := container.NewBorder(nil, nil, NewSubsectionHeader("Additional Audio Outputs"), addOutputBtn)
	extraNote := widget.NewLabel("Define extra WASAPI outputs (e.g. private headphones) for Bot alerts, sound effects, and private TTS cues.")
	extraNote.Wrapping = fyne.TextWrapWord

	playbackCard := NewSectionCard(
		"Audio Output Device",
		"Primary WASAPI playback target and optional named secondary audio outputs",
		container.NewVBox(
			NewSubgroupBox(container.NewVBox(
				deviceRow,
				NewFormRow(136, "Active Consumers:", outputConsumers),
				NewFormRow(136, "Master Volume:", container.NewThemeOverride(masterVolLbl, sharedMutedTextTheme)),
			)),
			extraHeader,
			NewSubgroupBox(container.NewVBox(
				container.NewThemeOverride(extraNote, sharedMutedTextTheme),
				v.extraOutputsBox,
			)),
		),
	)

	v.micGateSourceLbl = widget.NewLabel("Default Microphone (Shared Microphone Input)")
	v.micGateSourceLbl.Truncation = fyne.TextTruncateEllipsis
	changeMicBtn := widget.NewButton("Configure in Audio & Devices →", func() {
		v.openAudioDevicesTab(0)
	})
	changeMicBtn.Importance = widget.LowImportance

	micGateNote := widget.NewLabel("Voice Threshold and Release Hold Delay are configured under Audio & Devices → Input and shared with plugins.")
	micGateNote.Wrapping = fyne.TextWrapWord

	micSourceRow := NewFormRow(146, "Shared Microphone:", container.NewBorder(nil, nil, nil, changeMicBtn, container.NewThemeOverride(v.micGateSourceLbl, sharedMutedTextTheme)))
	micModeRow := NewFormRow(146, "Mic VAD Gate Mode:", v.micGateModeSelect)
	micDuckRow := NewFormRow(146, "Ducked TTS Volume:", container.NewBorder(nil, nil, nil, v.micDuckLabel, v.micDuckSlider))
	micMeterRow := NewFormRow(146, "Live Level:", v.micLevelBar)

	micGateCard := NewSectionCard(
		"Microphone Voice Activity Gate & Ducking",
		"Automatically duck or pause TTS speech while you speak into your microphone",
		NewSubgroupBox(container.NewVBox(
			micSourceRow,
			micModeRow,
			micDuckRow,
			micMeterRow,
			container.NewThemeOverride(micGateNote, sharedMutedTextTheme),
		)),
	)

	return playbackCard, micGateCard
}

func formatSpatialWidthLabel(deg float64) string {
	d := int(math.Round(deg))
	tag := "Standard"
	switch {
	case d <= 45:
		tag = "Narrow"
	case d > 75:
		tag = "Wide"
	}
	return fmt.Sprintf("±%d° (%s)", d, tag)
}

func formatSpatialDistanceLabel(m float64) string {
	var tag string
	switch {
	case m <= 1.5:
		tag = "Close"
	case m <= 3.0:
		tag = "Medium"
	case m <= 4.5:
		tag = "Far"
	default:
		tag = "Very Far"
	}
	return fmt.Sprintf("%.1f m (%s)", m, tag)
}

func formatSpatialAmbienceLabel(pct float64) string {
	p := int(math.Round(pct))
	var tag string
	switch {
	case p <= 0:
		tag = "Dry"
	case p <= 35:
		tag = "Subtle"
	case p <= 70:
		tag = "Studio"
	default:
		tag = "Lively Room"
	}
	return fmt.Sprintf("%d%% (%s)", p, tag)
}

func (v *SettingsView) buildSpatialAudioCard() *SectionCard {
	spatialCfg := config.NormalizeSpatialAudioConfig(v.readConfig().Audio.SpatialAudio)

	v.spatialEnabledCheck = widget.NewCheck("Enable 3D Audience Spatial Audio", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.Enabled = checked
		})
		v.syncSpatialAudioEnablement(checked)
		if checked {
			v.setStatus("3D Audience Spatial Audio enabled.")
		} else {
			v.setStatus("3D Audience Spatial Audio disabled.")
		}
	})
	v.spatialEnabledCheck.SetChecked(spatialCfg.Enabled)

	v.spatialWidthLabel = widget.NewLabel(formatSpatialWidthLabel(float64(spatialCfg.StageWidthDeg)))
	v.spatialWidthSlider = widget.NewSlider(float64(config.MinSpatialStageWidthDeg), float64(config.MaxSpatialStageWidthDeg))
	v.spatialWidthSlider.Step = 5
	v.spatialWidthSlider.SetValue(float64(spatialCfg.StageWidthDeg))
	v.spatialWidthSlider.OnChanged = func(val float64) {
		v.spatialWidthLabel.SetText(formatSpatialWidthLabel(val))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.StageWidthDeg = float32(math.Round(val))
		})
	}

	v.spatialDistanceLabel = widget.NewLabel(formatSpatialDistanceLabel(float64(spatialCfg.DistanceM)))
	v.spatialDistanceSlider = widget.NewSlider(float64(config.MinSpatialDistanceM), float64(config.MaxSpatialDistanceM))
	v.spatialDistanceSlider.Step = 0.5
	v.spatialDistanceSlider.SetValue(float64(spatialCfg.DistanceM))
	v.spatialDistanceSlider.OnChanged = func(val float64) {
		rounded := math.Round(val*2.0) / 2.0
		v.spatialDistanceLabel.SetText(formatSpatialDistanceLabel(rounded))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.DistanceM = float32(rounded)
		})
	}

	initAmbPct := math.Round(float64(spatialCfg.RoomAmbience) * 100.0)
	v.spatialAmbienceLabel = widget.NewLabel(formatSpatialAmbienceLabel(initAmbPct))
	v.spatialAmbienceSlider = widget.NewSlider(0, 100)
	v.spatialAmbienceSlider.Step = 5
	v.spatialAmbienceSlider.SetValue(initAmbPct)
	v.spatialAmbienceSlider.OnChanged = func(val float64) {
		v.spatialAmbienceLabel.SetText(formatSpatialAmbienceLabel(val))
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.RoomAmbience = float32(math.Round(val)) / 100.0
		})
	}

	v.spatialAlertsCheck = widget.NewCheck("Spatialize alerts & events (otherwise front-and-center)", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Audio.SpatialAudio.SpatializeAlerts = checked
		})
	})
	v.spatialAlertsCheck.SetChecked(spatialCfg.SpatializeAlerts)

	v.spatialTestBtn = widget.NewButtonWithIcon("Test 3D Sweep", theme.MediaPlayIcon(), func() {
		if v.session == nil {
			v.setStatus("3D audio sweep requires an active session.")
			return
		}
		if !v.spatialTesting.CompareAndSwap(false, true) {
			return
		}
		v.setStatus("Playing 3D spatial sweep (Front Left → Center → Back Row Right → Front Right)...")
		go func() {
			defer v.spatialTesting.Store(false)
			err := v.session.TestSpatialAudioSweep(context.Background())
			switch {
			case errors.Is(err, app.ErrSpatialSweepInterrupted):
				v.setStatus("3D spatial sweep interrupted (Emergency Panic Mute active).")
			case errors.Is(err, app.ErrSpatialSweepPaused):
				v.setStatus("Resume speech before running the 3D spatial sweep.")
			case err != nil:
				v.setStatus("Warning: 3D spatial sweep failed: " + err.Error())
			default:
				v.setStatus("Completed 3D spatial sweep.")
			}
		}()
	})

	note := widget.NewLabel("Designed for headphones: each chatter is pinned to a consistent seat in front of you via MIT KEMAR HRTF on the active output device (so OBS captures the exact same mix).")
	note.Wrapping = fyne.TextWrapWord

	v.syncSpatialAudioEnablement(spatialCfg.Enabled)

	return NewSectionCard(
		"3D Audience Spatial Audio (Headphones)",
		"Place each chatter at a unique, consistent seat in front of you using MIT KEMAR binaural HRTF",
		NewSubgroupBox(container.NewVBox(
			container.NewBorder(nil, nil, nil, v.spatialTestBtn, v.spatialEnabledCheck),
			NewFormRow(136, "Stage Width:", container.NewBorder(nil, nil, nil, v.spatialWidthLabel, v.spatialWidthSlider)),
			NewFormRow(136, "Audience Distance:", container.NewBorder(nil, nil, nil, v.spatialDistanceLabel, v.spatialDistanceSlider)),
			NewFormRow(136, "Room Ambience:", container.NewBorder(nil, nil, nil, v.spatialAmbienceLabel, v.spatialAmbienceSlider)),
			v.spatialAlertsCheck,
			container.NewThemeOverride(note, sharedMutedTextTheme),
		)),
	)
}

func (v *SettingsView) syncSpatialAudioEnablement(enabled bool) {
	if v.spatialWidthSlider != nil {
		if enabled {
			v.spatialWidthSlider.Enable()
		} else {
			v.spatialWidthSlider.Disable()
		}
	}
	if v.spatialDistanceSlider != nil {
		if enabled {
			v.spatialDistanceSlider.Enable()
		} else {
			v.spatialDistanceSlider.Disable()
		}
	}
	if v.spatialAmbienceSlider != nil {
		if enabled {
			v.spatialAmbienceSlider.Enable()
		} else {
			v.spatialAmbienceSlider.Disable()
		}
	}
	if v.spatialAlertsCheck != nil {
		if enabled {
			v.spatialAlertsCheck.Enable()
		} else {
			v.spatialAlertsCheck.Disable()
		}
	}
}

func (v *SettingsView) syncSpatialAudioControlsFromConfig() {
	spatialCfg := config.NormalizeSpatialAudioConfig(v.readConfig().Audio.SpatialAudio)
	if v.spatialEnabledCheck != nil {
		v.spatialEnabledCheck.SetChecked(spatialCfg.Enabled)
	}
	if v.spatialWidthSlider != nil {
		v.spatialWidthSlider.SetValue(float64(spatialCfg.StageWidthDeg))
	}
	if v.spatialWidthLabel != nil {
		v.spatialWidthLabel.SetText(formatSpatialWidthLabel(float64(spatialCfg.StageWidthDeg)))
	}
	if v.spatialDistanceSlider != nil {
		v.spatialDistanceSlider.SetValue(float64(spatialCfg.DistanceM))
	}
	if v.spatialDistanceLabel != nil {
		v.spatialDistanceLabel.SetText(formatSpatialDistanceLabel(float64(spatialCfg.DistanceM)))
	}
	ambPct := math.Round(float64(spatialCfg.RoomAmbience) * 100.0)
	if v.spatialAmbienceSlider != nil {
		v.spatialAmbienceSlider.SetValue(ambPct)
	}
	if v.spatialAmbienceLabel != nil {
		v.spatialAmbienceLabel.SetText(formatSpatialAmbienceLabel(ambPct))
	}
	if v.spatialAlertsCheck != nil {
		v.spatialAlertsCheck.SetChecked(spatialCfg.SpatializeAlerts)
	}
	v.syncSpatialAudioEnablement(spatialCfg.Enabled)
}

func (v *SettingsView) buildSoundsAlertsCard() *SectionCard {
	var sections []fyne.CanvasObject

	// 1. Offline / Auto-AFK Fallback Chime
	if v.playAlertCheck != nil && v.alertSoundEntry != nil {
		alertHintLbl := widget.NewLabel("Leave blank for the built-in harmonic chime, or browse for a custom .wav / .mp3 file.")
		alertHintLbl.Wrapping = fyne.TextWrapWord
		sections = append(sections,
			NewSubsectionHeader("Offline / Auto-AFK Fallback Chime"),
			NewSubgroupBox(container.NewVBox(
				v.playAlertCheck,
				NewFormRow(136, "Sound File:", container.NewBorder(nil, nil, nil, container.NewHBox(v.alertBrowseBtn, v.alertClearBtn, v.alertTestBtn), v.alertSoundEntry)),
				container.NewThemeOverride(alertHintLbl, sharedMutedTextTheme),
			)),
		)
	}

	// 2. Wake Word Activation Beep
	if v.vdWakeSoundCheck != nil {
		wakeDesc := widget.NewLabel("Short confirmation chirp played through your active Audio Output when the Wake Phrase arms voice commands.")
		wakeDesc.Wrapping = fyne.TextWrapWord
		sections = append(sections,
			NewSubsectionHeader("Wake Phrase Activation Beep"),
			NewSubgroupBox(container.NewVBox(
				container.NewBorder(nil, nil, nil, v.vdWakeTestBtn, v.vdWakeSoundCheck),
				container.NewThemeOverride(wakeDesc, sharedMutedTextTheme),
			)),
		)
	}

	// 3. Chat Translation Notification Chime
	if v.translationChimeCheck != nil && v.translationChimeEntry != nil {
		chimeBtns := container.NewHBox(v.translationChimeBrowseBtn, v.translationChimeClearBtn, v.translationChimeTestBtn)
		transDesc := widget.NewLabel("Audio cue played immediately before a translated foreign chat message is spoken aloud.")
		transDesc.Wrapping = fyne.TextWrapWord
		sections = append(sections,
			NewSubsectionHeader("Chat Translation Notification Chime"),
			NewSubgroupBox(container.NewVBox(
				v.translationChimeCheck,
				NewFormRow(136, "Sound File:", container.NewBorder(nil, nil, nil, chimeBtns, v.translationChimeEntry)),
				container.NewThemeOverride(transDesc, sharedMutedTextTheme),
			)),
		)
	}

	// 4. Ignored-Mention Alert Sound
	if v.rulesPlayAlertIgnoredMentionCheck != nil {
		mentionDesc := widget.NewLabel("Plays a soft alert cue instead of speaking when Rules & Safety → Chat Rules filters out an @mention.")
		mentionDesc.Wrapping = fyne.TextWrapWord
		sections = append(sections,
			NewSubsectionHeader("Ignored-Mention Alert Sound"),
			NewSubgroupBox(container.NewVBox(
				v.rulesPlayAlertIgnoredMentionCheck,
				container.NewThemeOverride(mentionDesc, sharedMutedTextTheme),
			)),
		)
	}

	return NewSectionCard(
		"Sounds & Alert Chimes",
		"Canonical home for every non-speech audio cue routed through your Audio Output Device",
		container.NewVBox(sections...),
	)
}

// Display labels for Microphone VAD Gate modes in the Settings UI.
const (
	MicGateLabelOff   = "Off (Disabled)"
	MicGateLabelDuck  = "Duck TTS Volume While Speaking"
	MicGateLabelPause = "Pause Speech While Speaking (Resume Sentence)"
)

// MicGateModeOptions lists the display labels for Microphone VAD Gate modes.
var MicGateModeOptions = []string{
	MicGateLabelOff,
	MicGateLabelDuck,
	MicGateLabelPause,
}

// FormatMicGateModeLabel converts a canonical MicGateMode string into its UI dropdown label.
func FormatMicGateModeLabel(mode string) string {
	switch config.NormalizeMicGateMode(mode) {
	case config.MicGateModeDuck:
		return MicGateLabelDuck
	case config.MicGateModePause:
		return MicGateLabelPause
	default:
		return MicGateLabelOff
	}
}

// ParseMicGateModeLabel converts a UI dropdown label into a canonical MicGateMode string.
func ParseMicGateModeLabel(label string) string {
	switch label {
	case MicGateLabelDuck:
		return config.MicGateModeDuck
	case MicGateLabelPause, "Pause Speech Between Clauses While Speaking":
		return config.MicGateModePause
	default:
		return config.MicGateModeOff
	}
}

func (v *SettingsView) syncMicGateEnablement(mode string) {
	norm := config.NormalizeMicGateMode(mode)
	activeMode := norm == config.MicGateModeDuck || norm == config.MicGateModePause
	micNeeded := activeMode || v.hasRunningMicActivityPlugin()
	if v.micThresholdSlider != nil {
		if micNeeded {
			v.micThresholdSlider.Enable()
		} else {
			v.micThresholdSlider.Disable()
		}
	}
	if v.micDuckSlider != nil {
		if norm == config.MicGateModeDuck {
			v.micDuckSlider.Enable()
		} else {
			v.micDuckSlider.Disable()
		}
	}
	if v.micReleaseSlider != nil {
		if micNeeded {
			v.micReleaseSlider.Enable()
		} else {
			v.micReleaseSlider.Disable()
		}
	}
}

func (v *SettingsView) syncMicGateControlsFromConfig() {
	if v.micGateModeSelect != nil {
		v.micGateModeSelect.SetSelected(FormatMicGateModeLabel(v.cfg.Audio.MicGateMode))
	}
	if v.micThresholdSlider != nil {
		th := v.cfg.Audio.MicThresholdDB
		if th == 0 {
			th = config.DefaultMicThresholdDB
		}
		v.micThresholdSlider.SetValue(float64(th))
		if v.micThresholdLabel != nil {
			v.micThresholdLabel.SetText(fmt.Sprintf("%.0f dB", th))
		}
	}
	if v.micDuckSlider != nil {
		pct := int(math.Round(float64(v.cfg.Audio.MicDuckLevel) * 100))
		if pct <= 0 || pct > 100 {
			pct = 20
		}
		v.micDuckSlider.SetValue(float64(pct))
		if v.micDuckLabel != nil {
			v.micDuckLabel.SetText(fmt.Sprintf("%d%%", pct))
		}
	}
	if v.micReleaseSlider != nil {
		ms := v.cfg.Audio.MicReleaseMs
		if ms <= 0 {
			ms = config.DefaultMicReleaseMs
		}
		v.micReleaseSlider.SetValue(float64(ms))
		if v.micReleaseLabel != nil {
			v.micReleaseLabel.SetText(fmt.Sprintf("%d ms", ms))
		}
	}
	v.syncMicGateEnablement(v.cfg.Audio.MicGateMode)
	v.updateMicGateStatusText(audio.MinCaptureDBFS, false)
}

func (v *SettingsView) refreshMicMuteControls() {
	if v.micMuteBtn == nil && v.micMuteStateLbl == nil {
		return
	}
	muted := v.session != nil && v.session.IsMicMuted()
	obsMuted := v.session != nil && v.session.IsOBSMicMuted()
	override := v.session != nil && v.session.IsMicManualOverride()

	if v.micMuteBtn != nil {
		if muted {
			v.micMuteBtn.SetText("Unmute Mic")
			v.micMuteBtn.SetIcon(theme.VolumeMuteIcon())
			v.micMuteBtn.Importance = widget.WarningImportance
		} else {
			v.micMuteBtn.SetText("Mute Mic")
			v.micMuteBtn.SetIcon(theme.VolumeUpIcon())
			if override {
				v.micMuteBtn.Importance = widget.HighImportance
			} else {
				v.micMuteBtn.Importance = widget.LowImportance
			}
		}
		v.micMuteBtn.Refresh()
	}
	if v.micMuteStateLbl != nil {
		switch {
		case muted && obsMuted:
			v.micMuteStateLbl.SetText("Muted (synced with OBS)")
		case muted:
			v.micMuteStateLbl.SetText("Muted (manual)")
		case override && obsMuted:
			v.micMuteStateLbl.SetText("Unmuted (manual override — OBS muted)")
		default:
			v.micMuteStateLbl.SetText("Active")
		}
	}
}

func (v *SettingsView) updateMicGateStatusText(levelDB float32, active bool) {
	micMuted := v.session != nil && v.session.IsMicMuted()
	obsMuted := v.session != nil && v.session.IsOBSMicMuted()
	if micMuted {
		mutedText := "Muted (Manual)"
		if obsMuted {
			mutedText = "Muted (OBS)"
		}
		if v.audioInputMicStatus != nil {
			v.audioInputMicStatus.SetText(mutedText)
		}
		if v.micGateStatusLabel != nil {
			v.micGateStatusLabel.SetText(mutedText)
		}
		return
	}
	if v.audioInputMicStatus != nil {
		if active || levelDB > audio.MinCaptureDBFS+3 {
			v.audioInputMicStatus.SetText(fmt.Sprintf("%.0f dB • Active", levelDB))
		} else {
			v.audioInputMicStatus.SetText(fmt.Sprintf("%.0f dB • Listening", levelDB))
		}
	}
	if v.micGateStatusLabel == nil {
		return
	}
	mode := config.NormalizeMicGateMode(v.cfg.Audio.MicGateMode)
	if mode == config.MicGateModeOff {
		if v.hasRunningMicActivityPlugin() {
			if active {
				v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Plugins Ducking", levelDB))
			} else {
				v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Listening (Plugins)", levelDB))
			}
		} else {
			v.micGateStatusLabel.SetText("Gate Off")
		}
		return
	}
	if active {
		if mode == config.MicGateModeDuck {
			v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Ducking", levelDB))
		} else {
			v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Speech Paused", levelDB))
		}
		return
	}
	v.micGateStatusLabel.SetText(fmt.Sprintf("%.0f dB • Open", levelDB))
}

// SyncMicLevel updates the live microphone input level bar and gate status label on the Fyne UI thread.
// Coalesces high-frequency (~100 Hz) WASAPI audio callbacks so at most one UI frame (~20 Hz) is queued at a time.
func (v *SettingsView) SyncMicLevel(levelDB float32, active bool) {
	prevActive := v.micGateActive.Swap(active)
	prevDB := math.Float32frombits(v.micLevelBits.Swap(math.Float32bits(levelDB)))

	nowNano := time.Now().UnixNano()
	lastNano := v.lastMicUINano.Load()
	if active == prevActive && math.Abs(float64(levelDB-prevDB)) < 0.75 && nowNano-lastNano < int64(250*time.Millisecond) {
		return
	}
	if active == prevActive && nowNano-lastNano < int64(50*time.Millisecond) {
		return
	}
	if !v.micUIPending.CompareAndSwap(false, true) {
		return
	}
	v.lastMicUINano.Store(nowNano)

	fyne.Do(func() {
		v.micUIPending.Store(false)
		curDB := math.Float32frombits(v.micLevelBits.Load())
		curActive := v.micGateActive.Load()

		norm := (float64(curDB) - float64(audio.MinCaptureDBFS)) / (0.0 - float64(audio.MinCaptureDBFS))
		if norm < 0.0 {
			norm = 0.0
		} else if norm > 1.0 {
			norm = 1.0
		}
		if v.session != nil && v.session.IsMicMuted() {
			norm = 0.0
		}
		if v.micLevelBar != nil {
			v.micLevelBar.SetValue(norm)
		}
		if v.audioInputMicBar != nil {
			v.audioInputMicBar.SetValue(norm)
		}
		if v.vsMicLevelBar != nil {
			v.vsMicLevelBar.SetValue(norm)
		}
		v.updateMicGateStatusText(curDB, curActive)
	})
}

func (v *SettingsView) refreshCaptureDeviceList() {
	v.mu.Lock()
	enumFn := v.captureDeviceEnum
	if enumFn == nil {
		enumFn = audio.EnumerateCaptureDevices
	}
	v.mu.Unlock()

	devices, err := enumFn()

	options := []string{"Default Microphone"}
	newMap := make(map[string]string)
	newMap["Default Microphone"] = ""

	if err == nil {
		for _, dev := range devices {
			options = append(options, dev.Name)
			newMap[dev.Name] = dev.ID
		}
	}

	v.mu.Lock()
	v.micDeviceMap = newMap
	targetName := v.cfg.Audio.MicDeviceName
	targetID := v.cfg.Audio.MicDeviceID
	v.mu.Unlock()

	selected := "Default Microphone"
	if targetName != "" && slices.Contains(options, targetName) {
		selected = targetName
	}
	if selected == "Default Microphone" && targetID != "" && err == nil {
		for _, dev := range devices {
			if audio.MatchHexDeviceIDStrings(dev.ID, targetID) {
				selected = dev.Name
				break
			}
		}
	}

	prevInit := v.initializing
	v.initializing = true
	if v.micDeviceSelect != nil {
		v.micDeviceSelect.Options = options
		v.micDeviceSelect.SetSelected(selected)
	}
	if v.vsMicDeviceSelect != nil {
		v.vsMicDeviceSelect.Options = options
		v.vsMicDeviceSelect.SetSelected(selected)
	}
	v.initializing = prevInit
	v.refreshAudioSourceStrips()
}

func (v *SettingsView) refreshDeviceList() {
	v.mu.Lock()
	enumFn := v.deviceEnum
	if enumFn == nil {
		enumFn = audio.EnumeratePlaybackDevices
	}
	v.mu.Unlock()

	devices, err := enumFn()

	options := []string{"Default Audio Device"}
	newMap := make(map[string]string)
	newMap["Default Audio Device"] = ""

	if err == nil {
		for _, dev := range devices {
			options = append(options, dev.Name)
			newMap[dev.Name] = dev.ID
		}
	}

	v.mu.Lock()
	v.deviceOptions = slices.Clone(options)
	v.deviceMap = newMap
	targetName := v.cfg.Audio.DeviceName
	targetID := v.cfg.Audio.DeviceID
	v.mu.Unlock()

	if v.deviceSelect != nil {
		v.deviceSelect.Options = options
		selected := "Default Audio Device"
		if targetName != "" {
			for _, opt := range options {
				if opt == targetName {
					selected = opt
					break
				}
			}
		}
		if selected == "Default Audio Device" && targetID != "" && err == nil {
			for _, dev := range devices {
				if audio.MatchHexDeviceIDStrings(dev.ID, targetID) {
					selected = dev.Name
					break
				}
			}
		}
		v.deviceSelect.SetSelected(selected)
	}
	v.refreshAudioSourceStrips()
	v.refreshExtraOutputs()
}

func (v *SettingsView) refreshExtraOutputs() {
	if v.extraOutputsBox == nil {
		return
	}
	defer v.syncVoiceResponseOutputSelect()
	cfg := v.currentConfig()
	outputs := cfg.Audio.Outputs
	if len(outputs) == 0 {
		empty := widget.NewLabel("No extra outputs configured. Add one to route reminders or sounds privately (e.g. headphones only).")
		empty.Wrapping = fyne.TextWrapWord
		v.extraOutputsBox.Objects = []fyne.CanvasObject{
			container.NewThemeOverride(empty, sharedMutedTextTheme),
		}
		v.extraOutputsBox.Refresh()
		return
	}

	rows := make([]fyne.CanvasObject, 0, len(outputs))
	for idx, out := range outputs {
		outIdx := idx
		outCopy := out

		titleLbl := widget.NewLabelWithStyle(outCopy.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		devName := strings.TrimSpace(outCopy.DeviceName)
		if devName == "" {
			devName = "Default Audio Device"
		}
		volPct := int(outCopy.Volume*100 + 0.5)
		subLbl := widget.NewLabel(fmt.Sprintf("%s • Volume: %d%%", devName, volPct))
		subLbl.Wrapping = fyne.TextWrapWord

		testBtn := widget.NewButtonWithIcon("", theme.MediaPlayIcon(), func() {
			go func() {
				var err error
				if v.session != nil {
					err = v.session.TestAudioOutput(outCopy.ID)
				} else {
					err = errors.New("audio session unavailable")
				}
				if err != nil {
					v.setStatus(fmt.Sprintf("Warning: Test failed for %q: %v", outCopy.Name, err))
				} else {
					v.setStatus("Played test chime on output: " + outCopy.Name)
				}
			}()
		})
		testBtn.Importance = widget.LowImportance

		editBtn := widget.NewButtonWithIcon("", theme.DocumentCreateIcon(), func() {
			v.openAudioOutputDialog(outIdx)
		})
		delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
			v.updateConfig(func(c *config.Config) {
				if outIdx >= 0 && outIdx < len(c.Audio.Outputs) {
					c.Audio.Outputs = append(c.Audio.Outputs[:outIdx], c.Audio.Outputs[outIdx+1:]...)
				}
			})
			v.refreshExtraOutputs()
			v.setStatus("Removed audio output: " + outCopy.Name)
		})

		btns := container.NewHBox(testBtn, editBtn, container.NewThemeOverride(delBtn, sharedDangerButtonTheme))
		row := NewRowCard(container.NewBorder(
			nil, nil, nil,
			container.NewCenter(btns),
			container.NewVBox(titleLbl, container.NewThemeOverride(subLbl, sharedMutedTextTheme)),
		))
		rows = append(rows, row)
	}
	v.extraOutputsBox.Objects = rows
	v.extraOutputsBox.Refresh()
}

func (v *SettingsView) openAudioOutputDialog(idx int) {
	if v.window == nil {
		return
	}
	cfg := v.currentConfig()
	editing := idx >= 0 && idx < len(cfg.Audio.Outputs)
	var cur config.AudioOutputDef
	if editing {
		cur = cfg.Audio.Outputs[idx]
	} else {
		cur = config.AudioOutputDef{ID: newBotItemID("out"), Volume: 1.0}
	}

	v.mu.Lock()
	devOpts := slices.Clone(v.deviceOptions)
	devMap := maps.Clone(v.deviceMap)
	v.mu.Unlock()
	if len(devOpts) == 0 {
		devOpts = []string{"Default Audio Device"}
	}
	if devMap == nil {
		devMap = map[string]string{"Default Audio Device": ""}
	}

	selectedDev := "Default Audio Device"
	if strings.TrimSpace(cur.DeviceName) != "" {
		if slices.Contains(devOpts, cur.DeviceName) {
			selectedDev = cur.DeviceName
		} else {
			offlineLbl := cur.DeviceName + " (Offline)"
			devOpts = append(devOpts, offlineLbl)
			devMap[offlineLbl] = cur.DeviceID
			selectedDev = offlineLbl
		}
	} else if strings.TrimSpace(cur.DeviceID) != "" {
		for _, opt := range devOpts {
			if audio.MatchHexDeviceIDStrings(devMap[opt], cur.DeviceID) {
				selectedDev = opt
				break
			}
		}
	}

	nameEntry := widget.NewEntry()
	nameEntry.SetPlaceHolder("e.g. Headphones (Private)")
	nameEntry.SetText(cur.Name)

	devSelect := widget.NewSelect(devOpts, nil)
	devSelect.SetSelected(selectedDev)

	initPct := int(cur.Volume*100 + 0.5)
	volLbl := widget.NewLabel(fmt.Sprintf("%d%%", initPct))
	volSlider := widget.NewSlider(0, 100)
	volSlider.Step = 5
	volSlider.SetValue(float64(initPct))
	volSlider.OnChanged = func(val float64) {
		volLbl.SetText(fmt.Sprintf("%d%%", int(val+0.5)))
	}
	volRow := container.NewBorder(nil, nil, nil, volLbl, volSlider)

	form := widget.NewForm(
		widget.NewFormItem("Output Name", nameEntry),
		widget.NewFormItem("Playback Device", devSelect),
		widget.NewFormItem("Volume", volRow),
	)
	title := "Add Audio Output"
	if editing {
		title = "Edit Audio Output"
	}
	showCompactBotConfirm(title, "Save", "Cancel", form, func(ok bool) {
		if !ok {
			return
		}
		devLabel := devSelect.Selected
		devID := devMap[devLabel]
		cleanDevName := strings.TrimSuffix(devLabel, " (Offline)")
		name := strings.TrimSpace(nameEntry.Text)
		if name == "" {
			name = cleanDevName
		}
		cur.Name = name
		cur.DeviceID = devID
		cur.DeviceName = cleanDevName
		cur.Volume = float32(volSlider.Value) / 100.0

		v.updateConfig(func(c *config.Config) {
			if editing && idx < len(c.Audio.Outputs) {
				c.Audio.Outputs[idx] = cur
			} else {
				c.Audio.Outputs = append(c.Audio.Outputs, cur)
			}
			c.Audio.Outputs = config.NormalizeAudioOutputs(c.Audio.Outputs)
		})
		v.refreshExtraOutputs()
		v.setStatus("Saved audio output: " + cur.Name)
	}, v.window, 500, 320)
}

func (v *SettingsView) buildDisplayCard() *SectionCard {
	v.uiScaleSelect = widget.NewSelect(UIScaleOptions(), func(selected string) {
		if v.initializing {
			return
		}
		mode := ParseUIScaleLabel(selected)
		v.updateConfig(func(c *config.Config) {
			c.UIScale = mode
		})
		ApplyUIScale(fyne.CurrentApp(), mode)
		v.setStatus("UI Scale updated to " + selected)
	})
	v.uiScaleSelect.SetSelected(FormatUIScaleLabel(v.cfg.UIScale))

	scaleRow := container.NewHBox(widget.NewLabel("UI Scale:"), wrapSelectMinWidth(v.uiScaleSelect, UIScaleOptions()...))
	cardContent := container.NewVBox(
		scaleRow,
	)

	return NewSectionCard("Display & Scaling", "Lock DPI scaling or customize interface zoom", cardContent)
}

func (v *SettingsView) buildBackupCards() (*SectionCard, *SectionCard) {
	descLbl := widget.NewLabel(
		"Export portable .zip backups (config, viewer voices & logs — credentials excluded) or restore schema snapshots.",
	)
	descLbl.Wrapping = fyne.TextWrapWord

	applyImportedOrRestored := func(newCfg *config.Config, modelsChanged bool, dbRestored bool) {
		if newCfg != nil {
			v.cfg = newCfg.Clone()
		}
		v.SyncFromConfig()
		v.SyncTTSState(v.cfg.TTS.Enabled)
		v.SyncLoggingState(v.cfg.Logging.Enabled)
		v.SyncPlatformTabVisibility()
		if v.onServicesChanged != nil {
			v.onServicesChanged()
		}
		if v.onModelsChanged != nil {
			v.onModelsChanged()
		}
		if v.onBackupApplied != nil {
			v.onBackupApplied(v.cfg, dbRestored)
		}
		if modelsChanged && !testing.Testing() {
			v.reloadTTSEngine(nil)
		}
	}

	v.exportBackupBtn = widget.NewButtonWithIcon("Export Backup", theme.DownloadIcon(), func() {
		dlg := NewSupportBackupDialog(v.window, v.session, v.setStatus)
		dlg.Show()
	})
	v.exportBackupBtn.Importance = widget.HighImportance

	v.importBackupBtn = widget.NewButtonWithIcon("Import Backup", theme.UploadIcon(), func() {
		ShowBackupImportFilePicker(v.window, v.session, func(newCfg *config.Config, modelsChanged bool) {
			applyImportedOrRestored(newCfg, modelsChanged, true)
		}, v.setStatus)
	})
	v.importBackupBtn.Importance = widget.MediumImportance

	btnRow := newPaddingBox(0, 8, 0, 8, container.NewHBox(
		v.exportBackupBtn,
		v.importBackupBtn,
	))

	bundleStrip := container.NewGridWithColumns(
		3,
		NewStatTile("Settings", "config.json", "Rules, voices, hotkeys & routing", colorSkyBlue),
		NewStatTile("Viewers", "Profiles DB", "Custom chatter voices & blocks", colorSuccessGreen),
		NewStatTile("History", "Event Logs", "SQLite logs (no OAuth tokens)", colorWarningAmber),
	)

	cardContent := container.NewVBox(
		newPaddingBox(0, 0, 0, 6, container.NewThemeOverride(descLbl, sharedSubtleTextTheme)),
		bundleStrip,
		widget.NewSeparator(),
		btnRow,
	)

	snapDescLbl := widget.NewLabel("Automatic pre-migration snapshots capture config.json and databases before schema upgrades.")
	snapDescLbl.Wrapping = fyne.TextWrapWord

	configInfoLbl := widget.NewLabel("Stored locally in AppData; backups preserve settings, chatter voice rules, and searchable logs.")
	configInfoLbl.Wrapping = fyne.TextWrapWord
	oauthInfoLbl := widget.NewLabel("Protected in Windows Credential Manager and intentionally excluded from exported .zip backups.")
	oauthInfoLbl.Wrapping = fyne.TextWrapWord

	inspectSnapBtn := widget.NewButtonWithIcon("Inspect & Roll Back Snapshots", theme.HistoryIcon(), func() {
		ShowSchemaSnapshotsDialog(v.window, v.session, func(newCfg *config.Config, dbRestored bool) {
			applyImportedOrRestored(newCfg, false, dbRestored)
		}, v.setStatus)
	})
	inspectSnapBtn.Importance = widget.MediumImportance
	v.schemaSnapshotsBtn = inspectSnapBtn

	safetyContent := container.NewVBox(
		NewSubsectionHeader("Automatic Schema Snapshots"),
		NewSubgroupBox(container.NewBorder(nil, nil, NewBadgePill("Active", badgeEmerald), inspectSnapBtn, container.NewThemeOverride(snapDescLbl, sharedMutedTextTheme))),
		NewSubsectionHeader("Local Storage & Credential Isolation"),
		NewSubgroupBox(container.NewVBox(
			NewFormRow(175, "Local Profiles & DB:", container.NewThemeOverride(configInfoLbl, sharedMutedTextTheme)),
			NewFormRow(175, "OAuth & API Keys:", container.NewThemeOverride(oauthInfoLbl, sharedMutedTextTheme)),
		)),
		NewCalloutBanner("Export a portable .zip backup before migrating to a new streaming PC to carry over all custom voices, viewer overrides, and Event Logs.", badgeSky),
	)

	backupCard := NewSectionCard("Backup, Restore & Migration", "Export or import .zip backups across PCs or roll back schema snapshots", cardContent)
	dataSafetyCard := NewSectionCard("Local Storage & Automatic Protection", "How credentials, database snapshots, and migration safety work on this PC", safetyContent)
	return backupCard, dataSafetyCard
}

func (v *SettingsView) buildTTSCards() (*SectionCard, *SectionCard) {
	v.modelStatus = widget.NewLabel(v.formatModelStatusText())
	v.modelStatus.Wrapping = fyne.TextWrapWord

	var syncingControls bool

	// --- Hardware Impact Stacked Graphs & Tradeoff Notice ---
	ramDetail := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	ramDetail.Wrapping = fyne.TextWrapWord
	ramBreak := widget.NewLabel("")
	ramBreak.Wrapping = fyne.TextWrapWord
	ramBar := NewStackedImpactBar()

	cpuDetail := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	cpuDetail.Wrapping = fyne.TextWrapWord
	cpuBreak := widget.NewLabel("")
	cpuBreak.Wrapping = fyne.TextWrapWord
	cpuBar := NewStackedImpactBar()

	gpuDetail := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	gpuDetail.Wrapping = fyne.TextWrapWord
	gpuBreak := widget.NewLabel("")
	gpuBreak.Wrapping = fyne.TextWrapWord
	gpuBar := NewStackedImpactBar()

	latencyDetail := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	latencyDetail.Wrapping = fyne.TextWrapWord
	latencyBreak := widget.NewLabel("")
	latencyBreak.Wrapping = fyne.TextWrapWord
	latencyBar := NewStackedImpactBar()

	tradeoffLabel := widget.NewLabel("")
	tradeoffLabel.Wrapping = fyne.TextWrapWord
	tradeoffBgFill, tradeoffBorder, tradeoffAccent := badgeToneColors(badgeSky)
	tradeoffRect := canvas.NewRectangle(tradeoffBgFill)
	tradeoffRect.CornerRadius = 8
	tradeoffRect.StrokeColor = tradeoffBorder
	tradeoffRect.StrokeWidth = 1
	tradeoffBar := canvas.NewRectangle(tradeoffAccent)
	tradeoffBar.SetMinSize(fyne.NewSize(3, 16))
	tradeoffBar.CornerRadius = 2
	tradeoffBanner := container.NewStack(
		tradeoffRect,
		newPaddingBox(10, 8, 12, 8, container.NewBorder(
			nil,
			nil,
			container.NewHBox(tradeoffBar, container.NewCenter(widget.NewIcon(theme.InfoIcon()))),
			nil,
			container.NewThemeOverride(tradeoffLabel, sharedSubtleTextTheme),
		)),
	)

	ramScale := canvas.NewText("", colorSlateMuted)
	ramScale.TextStyle = fyne.TextStyle{Bold: true}
	ramScale.TextSize = 12
	ramHighBadgeSlot := container.NewHBox()
	cpuScale := canvas.NewText("", colorSlateMuted)
	cpuScale.TextStyle = fyne.TextStyle{Bold: true}
	cpuScale.TextSize = 12
	gpuScale := canvas.NewText("", colorSlateMuted)
	gpuScale.TextStyle = fyne.TextStyle{Bold: true}
	gpuScale.TextSize = 12
	latencyScale := canvas.NewText("", colorSlateMuted)
	latencyScale.TextStyle = fyne.TextStyle{Bold: true}
	latencyScale.TextSize = 12

	legendRow := container.NewHBox()

	var syncKokoroRuntimeUI func()

	updateImpactUI := func() {
		cfg := v.currentConfig()
		enabled := cfg.TTS.EffectiveEnabledModels()
		threads := cfg.TTS.NumThreads
		if threads <= 0 {
			threads = 4
		}
		hw := tts.DetectLocalHardware()
		impact := tts.EstimateHardwareImpactForMode(enabled, cfg.TTS.EffectiveKokoroComputeMode(), threads, hw)

		legendObjs := []fyne.CanvasObject{NewModelColorBadge("base", "Base App", false)}
		for _, id := range enabled {
			if spec, ok := tts.ModelSpecByID(id); ok {
				legendObjs = append(legendObjs, NewModelColorBadge(id, spec.ShortName, false))
			}
		}
		legendRow.Objects = legendObjs
		legendRow.Refresh()

		ramBreakText := impact.RAMBarText
		if _, after, ok := strings.Cut(ramBreakText, "Total ("); ok {
			ramBreakText = strings.TrimSuffix(after, ")")
		}
		ramDetail.SetText(impact.RAMText)
		ramBreak.SetText(ramBreakText)
		ramBar.SetData(impact.RAMSegments, ramBreakText)
		if hw.TotalRAMMB > 0 {
			ramScale.Text = fmt.Sprintf("~%.1f / %.0f GB RAM", float64(impact.ActiveRAMMB)/1024.0, float64(hw.TotalRAMMB)/1024.0)
		} else {
			ramScale.Text = fmt.Sprintf("%d / 1600 MB", impact.ActiveRAMMB)
		}
		ramScale.Refresh()
		if strings.Contains(impact.RAMText, "High)") {
			fill, border, fg := badgeToneColors(badgeAmber)
			pillBg := canvas.NewRectangle(fill)
			pillBg.CornerRadius = 7
			pillBg.StrokeColor = border
			pillBg.StrokeWidth = 1
			pillTxt := canvas.NewText("High Load", fg)
			pillTxt.TextStyle = fyne.TextStyle{Bold: true}
			pillTxt.TextSize = 11
			ramHighBadgeSlot.Objects = []fyne.CanvasObject{container.NewStack(pillBg, newPaddingBox(6, 1, 6, 1, pillTxt))}
		} else {
			ramHighBadgeSlot.Objects = nil
		}
		ramHighBadgeSlot.Refresh()

		cpuDetail.SetText(impact.CPUText)
		cpuBreak.SetText(impact.CPUBarText)
		cpuBar.SetData(impact.CPUSegments, impact.CPUBarText)
		if hw.CPUThreads > 0 {
			cpuScale.Text = fmt.Sprintf("%.0f%% (%d threads)", impact.CPUMeter*100, hw.CPUThreads)
		} else {
			cpuScale.Text = fmt.Sprintf("%.0f%% CPU", impact.CPUMeter*100)
		}
		cpuScale.Refresh()

		gpuDetail.SetText(impact.GPUText)
		gpuBreak.SetText(impact.GPUBarText)
		gpuBar.SetData(impact.GPUSegments, impact.GPUBarText)
		switch {
		case impact.VRAMMB > 0 && hw.VRAMTotalMB > 0:
			gpuScale.Text = fmt.Sprintf("~%.1f / %.0f GB VRAM", float64(impact.VRAMMB)/1024.0, float64(hw.VRAMTotalMB)/1024.0)
		case impact.VRAMMB > 0:
			gpuScale.Text = fmt.Sprintf("~%.1f GB VRAM", float64(impact.VRAMMB)/1024.0)
		case hw.VRAMTotalMB > 0:
			gpuScale.Text = fmt.Sprintf("0 / %.0f GB VRAM", float64(hw.VRAMTotalMB)/1024.0)
		default:
			gpuScale.Text = "0 MB VRAM"
		}
		gpuScale.Refresh()

		maxLeadSec := 0.2
		var slowestSeg tts.ImpactSegment
		for _, seg := range impact.LatencySegments {
			if seg.Value > maxLeadSec {
				maxLeadSec = seg.Value
				slowestSeg = seg
			}
		}
		var peakSegs []tts.ImpactSegment
		if slowestSeg.FamilyID != "" {
			slowestSeg.Fraction = min(maxLeadSec/3.5, 1.0)
			peakSegs = []tts.ImpactSegment{slowestSeg}
		}
		latencyDetail.SetText(impact.LatencyText)
		latencyBreak.SetText(impact.LatencyBarText)
		latencyBar.SetData(peakSegs, impact.LatencyBarText)
		latencyScale.Text = fmt.Sprintf("%.1fs typical · 3.5s cold max", maxLeadSec)
		latencyScale.Refresh()

		tradeoffLabel.SetText(strings.TrimSpace(impact.TradeoffNotice))
		if syncKokoroRuntimeUI != nil {
			syncKokoroRuntimeUI()
		}
	}

	makeMeterRow := func(title string, rightHeader fyne.CanvasObject, detail, breakdown *widget.Label, bar *StackedImpactBar) fyne.CanvasObject {
		titleLbl := canvas.NewText(strings.ToUpper(strings.TrimSpace(title)), colorSkySoft)
		titleLbl.TextStyle = fyne.TextStyle{Bold: true}
		titleLbl.TextSize = 12
		detail.TextStyle = fyne.TextStyle{Bold: true}
		return NewCompactRowCard(container.NewVBox(
			container.NewBorder(nil, nil, titleLbl, rightHeader),
			detail,
			container.NewThemeOverride(breakdown, sharedSubtleTextTheme),
			bar,
		))
	}

	// --- Hardware & Memory Controls ---
	presetLabels := make([]string, 0, len(tts.HardwarePresets))
	for _, p := range tts.HardwarePresets {
		presetLabels = append(presetLabels, p.Label)
	}
	presetSelect := widget.NewSelect(presetLabels, nil)
	v.presetSelect = presetSelect
	presetDescLabel := widget.NewLabel("")
	presetDescLabel.Wrapping = fyne.TextWrapWord

	const (
		kokoroModeLabelGPU       = "Graphics Card (GPU) — Instant (~0.3s), ~1.3 GB VRAM + ~1.3 GB RAM"
		kokoroModeLabelGPUCUDA   = "Graphics Card (GPU) — Instant (~0.3s), ~1.3 GB VRAM + ~1.6 GB RAM"
		kokoroModeLabelCPUFast   = "CPU (Faster) — 0 VRAM, ~1.3 GB RAM"
		kokoroModeLabelCPULowRAM = "CPU (Low RAM) — 0 VRAM, ~710 MB RAM, slower"
	)
	kokoroModeFromLabel := func(lbl string) string {
		switch {
		case strings.HasPrefix(lbl, "Graphics Card (GPU)"):
			return tts.ComputeModeGPU
		case lbl == kokoroModeLabelCPUFast:
			return tts.ComputeModeCPUFast
		default:
			return tts.ComputeModeCPULowRAM
		}
	}
	kokoroModeLabel := func(mode string, gpuProv string) string {
		hasGPUProv := gpuProv == "directml" || gpuProv == "cuda" || gpuProv == "coreml"
		switch tts.NormalizeComputeMode(mode, false) {
		case tts.ComputeModeGPU:
			if gpuProv == "cuda" {
				return kokoroModeLabelGPUCUDA
			}
			if hasGPUProv {
				return kokoroModeLabelGPU
			}
			return kokoroModeLabelCPUFast
		case tts.ComputeModeCPUFast:
			return kokoroModeLabelCPUFast
		default:
			return kokoroModeLabelCPULowRAM
		}
	}

	kokoroModeSelect := widget.NewSelect([]string{kokoroModeLabelGPU, kokoroModeLabelCPUFast, kokoroModeLabelCPULowRAM}, nil)
	v.kokoroModeSelect = kokoroModeSelect
	gpuHintLbl := widget.NewLabel("")
	gpuHintLbl.Wrapping = fyne.TextWrapWord
	kokoroRemoteHintLbl := widget.NewLabel("")
	kokoroRemoteHintLbl.Wrapping = fyne.TextWrapWord
	kokoroRemoteHintLbl.Hide()
	v.kokoroRemoteHintLbl = kokoroRemoteHintLbl
	kokoroModeBadgeSlot := container.NewHBox()

	syncKokoroRuntimeUI = func() {
		cfg := v.currentConfig()
		hw := tts.DetectLocalHardware()
		hasGPUProv := hw.GPUProvider == "directml" || hw.GPUProvider == "cuda" || hw.GPUProvider == "coreml"
		effMode := cfg.TTS.EffectiveKokoroComputeMode()

		opts := []string{kokoroModeLabelCPUFast, kokoroModeLabelCPULowRAM}
		if hw.GPUProvider == "cuda" {
			opts = []string{kokoroModeLabelGPUCUDA, kokoroModeLabelCPUFast, kokoroModeLabelCPULowRAM}
		} else if hasGPUProv {
			opts = []string{kokoroModeLabelGPU, kokoroModeLabelCPUFast, kokoroModeLabelCPULowRAM}
		}
		conn, rc, info := v.connectedRemoteInfo()
		isRemoteKokoro := isTTSFamilyRemote(cfg, conn, info, tts.ModelKokoro)
		wasSyncing := syncingControls
		syncingControls = true
		kokoroModeSelect.SetOptions(opts)
		kokoroModeSelect.SetSelected(kokoroModeLabel(effMode, hw.GPUProvider))
		syncingControls = wasSyncing
		if isRemoteKokoro {
			kokoroModeSelect.Disable()
		} else if enabled := cfg.TTS.EffectiveEnabledModels(); slices.Contains(enabled, tts.ModelKokoro) || slices.Contains(enabled, tts.ModelKokoroIntl) {
			kokoroModeSelect.Enable()
		} else {
			kokoroModeSelect.Disable()
		}

		remoteHint := "Managed by remote server (" + firstNonEmpty(strings.TrimSpace(rc.EndpointURL), "LAN GPU") + ") — local Kokoro GPU/CPU compute mode is not used."
		kokoroRemoteHintLbl.SetText(remoteHint)

		switch {
		case isRemoteKokoro:
			gpuHintLbl.SetText(remoteHint)
		case hasGPUProv:
			gpuHintLbl.SetText("GPU mode uses both GPU VRAM and system RAM. Choose CPU (Faster) or CPU (Low RAM) to keep 0 MB VRAM used (restart TownCrier after switching off GPU to fully release driver memory).")
		default:
			gpuHintLbl.SetText("This build runs Kokoro on your CPU (0 GPU memory used). Choose CPU (Faster) if your PC has 16+ GB RAM, CPU (Low RAM) to save ~600 MB RAM, or use Supertonic for instant CPU voices.")
		}

		if v.kokoroLocalRuntimeBox != nil {
			if isRemoteKokoro {
				v.kokoroLocalRuntimeBox.Hide()
				kokoroRemoteHintLbl.Show()
			} else {
				v.kokoroLocalRuntimeBox.Show()
				kokoroRemoteHintLbl.Hide()
			}
		}

		if isRemoteKokoro {
			kokoroModeBadgeSlot.Objects = nil
			kokoroModeBadgeSlot.Refresh()
			return
		}
		var modeText string
		var modeTone badgeTone
		switch {
		case cfg != nil && cfg.IsTTSModelOffloaded(tts.ModelKokoro):
			modeText = "Offloaded to LAN"
			modeTone = badgeSky
		case hasGPUProv && effMode == tts.ComputeModeGPU:
			modeText = "Running on GPU"
			modeTone = badgeEmerald
		case effMode == tts.ComputeModeCPUFast || (effMode == tts.ComputeModeGPU && !hasGPUProv):
			modeText = "Running on CPU (Faster)"
			modeTone = badgeSky
		default:
			modeText = "Running on CPU (Low RAM)"
			modeTone = badgeSlate
		}
		kokoroModeBadgeSlot.Objects = []fyne.CanvasObject{NewBadgePill(modeText, modeTone)}
		kokoroModeBadgeSlot.Refresh()
	}

	initThreads := v.cfg.TTS.NumThreads
	if initThreads <= 0 {
		initThreads = 4
	}
	threadsValLabel := widget.NewLabel(fmt.Sprintf("%d threads", initThreads))
	threadsSlider := widget.NewSlider(1, 12)
	threadsSlider.Step = 1
	threadsSlider.SetValue(float64(initThreads))
	v.threadsSlider = threadsSlider

	idleOptions := []string{
		"Never (Keep Models Warm in RAM)",
		"After 5 minutes idle",
		"After 10 minutes idle",
		"After 15 minutes idle",
		"After 30 minutes idle",
	}
	idleMinutesFromLabel := func(lbl string) int {
		switch lbl {
		case "After 5 minutes idle":
			return 5
		case "After 10 minutes idle":
			return 10
		case "After 15 minutes idle":
			return 15
		case "After 30 minutes idle":
			return 30
		default:
			return 0
		}
	}
	idleLabelFromMinutes := func(m int) string {
		switch m {
		case 5:
			return "After 5 minutes idle"
		case 10:
			return "After 10 minutes idle"
		case 15:
			return "After 15 minutes idle"
		case 30:
			return "After 30 minutes idle"
		default:
			return "Never (Keep Models Warm in RAM)"
		}
	}
	idleSelect := widget.NewSelect(idleOptions, nil)
	v.idleSelect = idleSelect

	// --- Voice Model Pack Checkboxes ---
	modelChecks := make(map[string]*widget.Check, len(tts.AllModelFamilies))
	modelBadgeSlots := make(map[string]*fyne.Container, len(tts.AllModelFamilies))
	modelOriginSlots := make(map[string]*fyne.Container, len(tts.AllModelFamilies))
	v.modelChecks = modelChecks
	v.modelOriginSlots = modelOriginSlots
	modelPackRows := container.NewVBox()

	presetDisplayDesc := func(p tts.PresetSpec) string {
		if p.ID == tts.PresetCustom {
			return "Customize GPU acceleration, CPU threads, and voice packs in the Model Packs & Tuning tab."
		}
		return p.Description
	}

	v.modelUpdateStatuses = tts.InspectAllLocalModelStatuses(v.modelDir, v.currentConfig().TTS.NeedsKokoroFP32())
	v.modelUpdatesStatusLbl = widget.NewLabel("")
	v.modelUpdatesStatusLbl.Wrapping = fyne.TextWrapWord

	formatPackBadge := func(spec tts.ModelFamilySpec) (string, badgeTone, bool) {
		cfg := v.currentConfig()
		needsFP32 := cfg.TTS.NeedsKokoroFP32()
		v.mu.Lock()
		st, hasSt := v.modelUpdateStatuses[spec.ID]
		v.mu.Unlock()
		if !hasSt {
			st = tts.InspectLocalModelStatus(v.modelDir, spec.ID, needsFP32)
		}

		switch {
		case st.UpdateAvailable && spec.ID == tts.ModelKokoroIntl:
			return "Update Available (Shares Kokoro)", badgeAmber, true
		case st.UpdateAvailable:
			return fmt.Sprintf("Update Available (~%d MB)", spec.DownloadSizeMB), badgeAmber, true
		case spec.ID == tts.ModelKokoroIntl && tts.IsModelFamilyInstalled(v.modelDir, tts.ModelKokoro, needsFP32):
			return "Installed (Shares Kokoro)", badgeEmerald, false
		case tts.IsModelFamilyInstalled(v.modelDir, spec.ID, needsFP32):
			return "Installed", badgeEmerald, false
		default:
			return fmt.Sprintf("~%d MB On Demand", spec.DownloadSizeMB), badgeSlate, false
		}
	}

	formatPackCheckLabel := func(spec tts.ModelFamilySpec) string {
		_, _, hasUpd := formatPackBadge(spec)
		if hasUpd {
			return spec.Name + " (Update Available)"
		}
		return spec.Name
	}

	syncModelUpdateControls := func() {
		v.mu.Lock()
		outdated := tts.OutdatedModelFamilies(v.modelUpdateStatuses)
		v.mu.Unlock()
		if v.updateModelsBtn != nil {
			if len(outdated) > 0 {
				v.updateModelsBtn.SetText(fmt.Sprintf("Update Voice Models (%d)", len(outdated)))
				v.updateModelsBtn.Enable()
			} else {
				v.updateModelsBtn.SetText("Update Voice Models")
				v.updateModelsBtn.Disable()
			}
		}
		if v.modelUpdatesStatusLbl != nil && v.modelUpdatesStatusLbl.Text == "" && len(outdated) > 0 {
			names := make([]string, 0, len(outdated))
			for _, id := range outdated {
				if spec, ok := tts.ModelSpecByID(id); ok {
					names = append(names, spec.ShortName)
				} else {
					names = append(names, id)
				}
			}
			v.modelUpdatesStatusLbl.SetText(fmt.Sprintf("↑ %d voice model update(s) available: %s", len(outdated), strings.Join(names, ", ")))
		}
	}

		refreshPackLabels := func() {
			cfg := v.currentConfig()
			localSt := tts.InspectAllLocalModelStatuses(v.modelDir, cfg.TTS.NeedsKokoroFP32())
			v.mu.Lock()
			if v.modelUpdateStatuses == nil {
				v.modelUpdateStatuses = localSt
			} else {
				for k, lst := range localSt {
					if prev, ok := v.modelUpdateStatuses[k]; ok && prev.UpdateAvailable && lst.Installed {
						// Preserve remote-detected update flag until updated
						v.modelUpdateStatuses[k] = prev
					} else {
						v.modelUpdateStatuses[k] = lst
					}
				}
			}
			v.mu.Unlock()

			conn, rc, info := v.connectedRemoteInfo()
			strict, allowedSet := effectiveRemoteAllowedTTSSet(cfg, conn, info)

			for _, spec := range tts.AllModelFamilies {
				if originSlot, ok := modelOriginSlots[spec.ID]; ok {
					originSlot.Objects = []fyne.CanvasObject{newOriginBadgePill(originLocal, "Local")}
					originSlot.Refresh()
				}
				if chk, ok := modelChecks[spec.ID]; ok {
					chk.SetText(formatPackCheckLabel(spec))
					chk.Enable()
					chk.Refresh()
				}
				if slot, ok := modelBadgeSlots[spec.ID]; ok {
					bText, bTone, _ := formatPackBadge(spec)
					slot.Objects = []fyne.CanvasObject{NewBadgePill(bText, bTone)}
					slot.Refresh()
				}
			}
			if v.ttsRemotePacksListBox != nil {
				v.ttsRemotePacksListBox.Objects = nil
				if strict {
					if conn && len(allowedSet) == 0 {
						noTTSLbl := widget.NewLabel("Text-to-Speech is not enabled on the connected remote server.")
						noTTSLbl.Wrapping = fyne.TextWrapWord
						v.ttsRemotePacksListBox.Add(container.NewThemeOverride(noTTSLbl, sharedMutedTextTheme))
					} else {
						for _, spec := range tts.AllModelFamilies {
							canon := canonicalRemoteTTSFamily(spec.ID)
							if !allowedSet[canon] {
								continue
							}
							var mState remote.ModelState
							hasState := false
							if conn && len(info.Models) > 0 {
								mState, hasState = info.Models[remote.ModelKey(remote.ModelKindTTS, canon)]
							}
							summaryLbl := widget.NewLabel(spec.Summary)
							summaryLbl.Wrapping = fyne.TextWrapWord
							titleLbl := widget.NewLabelWithStyle(spec.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
							titleLbl.Truncation = fyne.TextTruncateEllipsis
							rowHead := container.NewBorder(
								nil, nil,
								NewModelColorBadge(spec.ID, "", false),
								container.NewHBox(
									newOriginBadgePill(originRemote, "Remote"),
									formatRemotePackStatusPill(conn, hasState, mState),
								),
								titleLbl,
							)
							v.ttsRemotePacksListBox.Add(NewRowCard(container.NewVBox(
								rowHead,
								indentLeft(22, container.NewThemeOverride(summaryLbl, sharedMutedTextTheme)),
							)))
						}
					}
				}
				v.ttsRemotePacksListBox.Refresh()
			}
			if presetSelect != nil {
				if strict {
					presetSelect.Disable()
					presetDescLabel.SetText("Locked while Remote TTS offload is active — voice models are managed by your remote server.")
				} else {
					presetSelect.Enable()
					activePreset := tts.PresetByID(cfg.TTS.Preset)
					if cfg.TTS.Preset == tts.PresetCustom {
						for _, p := range tts.HardwarePresets {
							if p.ID == tts.PresetCustom {
								activePreset = p
								break
							}
						}
					}
					presetDescLabel.SetText(presetDisplayDesc(activePreset))
				}
			}
			if v.ttsRemotePresetDescLbl != nil {
				host := firstNonEmpty(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rc.EndpointURL), "http://"), "https://"), "remote server")
				v.ttsRemotePresetDescLbl.SetText(fmt.Sprintf("Voice models run on your remote server (%s) and stay loaded automatically — local presets, downloads, and RAM/VRAM estimates do not apply.", host))
			}
			if v.ttsLocalPresetBox != nil {
				if strict {
					v.ttsLocalPresetBox.Hide()
				} else {
					v.ttsLocalPresetBox.Show()
				}
			}
			if v.ttsRemotePresetBox != nil {
				if strict {
					v.ttsRemotePresetBox.Show()
				} else {
					v.ttsRemotePresetBox.Hide()
				}
			}
			if v.ttsLocalPacksBox != nil {
				if strict {
					v.ttsLocalPacksBox.Hide()
				} else {
					v.ttsLocalPacksBox.Show()
				}
			}
			if v.ttsRemotePacksBox != nil {
				if strict {
					v.ttsRemotePacksBox.Show()
				} else {
					v.ttsRemotePacksBox.Hide()
				}
			}
			if v.ttsLocalUpdatesBox != nil {
				if strict {
					v.ttsLocalUpdatesBox.Hide()
				} else {
					v.ttsLocalUpdatesBox.Show()
				}
			}
			if v.ttsLocalTuningBox != nil {
				if strict {
					v.ttsLocalTuningBox.Hide()
				} else {
					v.ttsLocalTuningBox.Show()
				}
			}
			if v.modelStatus != nil {
				v.modelStatus.SetText(v.formatModelStatusText())
			}
			syncModelUpdateControls()
			if syncKokoroRuntimeUI != nil {
				syncKokoroRuntimeUI()
			}
		}
	v.refreshPackLabels = refreshPackLabels

	v.checkModelUpdatesBtn = widget.NewButtonWithIcon("Check for Voice Updates", theme.ViewRefreshIcon(), func() {
		cfg := v.currentConfig()
		v.checkModelUpdatesBtn.Disable()
		v.modelUpdatesStatusLbl.SetText("Checking GitHub Releases for voice model updates...")
		v.setStatus("Checking for updated neural TTS voice models...")

		runCheck := func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			statuses, err := tts.CheckModelUpdates(ctx, v.modelDir, cfg.TTS.NeedsKokoroFP32())
			applyResult := func() {
				v.checkModelUpdatesBtn.Enable()
				v.mu.Lock()
				v.modelUpdateStatuses = statuses
				v.mu.Unlock()
				outdated := tts.OutdatedModelFamilies(statuses)
				if err != nil && len(outdated) == 0 {
					msg := fmt.Sprintf("Warning: Could not check remote voice updates: %v", err)
					v.modelUpdatesStatusLbl.SetText(msg)
					v.setStatus(msg)
					refreshPackLabels()
					return
				}
				if len(outdated) > 0 {
					names := make([]string, 0, len(outdated))
					for _, id := range outdated {
						if spec, ok := tts.ModelSpecByID(id); ok {
							names = append(names, spec.ShortName)
						} else {
							names = append(names, id)
						}
					}
					msg := fmt.Sprintf("↑ %d voice model update(s) available: %s", len(outdated), strings.Join(names, ", "))
					v.modelUpdatesStatusLbl.SetText(msg)
					v.setStatus(msg)
				} else {
					msg := "All installed voice model packs are up to date."
					v.modelUpdatesStatusLbl.SetText(msg)
					v.setStatus(msg)
				}
				refreshPackLabels()
			}
			if testing.Testing() {
				applyResult()
			} else {
				fyne.Do(applyResult)
			}
		}
		if testing.Testing() {
			runCheck()
		} else {
			go runCheck()
		}
	})

	v.updateModelsBtn = widget.NewButtonWithIcon("Update Voice Models", theme.DownloadIcon(), func() {
		v.mu.Lock()
		outdated := tts.OutdatedModelFamilies(v.modelUpdateStatuses)
		v.mu.Unlock()
		if len(outdated) == 0 {
			return
		}
		v.updateOutdatedModels(outdated, refreshPackLabels)
	})
	v.updateModelsBtn.Importance = widget.HighImportance
	syncModelUpdateControls()

	syncWidgetsFromConfig := func() {
		cfg := v.currentConfig()
		syncingControls = true
		defer func() { syncingControls = false }()

		activePreset := tts.PresetByID(cfg.TTS.Preset)
		if cfg.TTS.Preset == tts.PresetCustom {
			for _, p := range tts.HardwarePresets {
				if p.ID == tts.PresetCustom {
					activePreset = p
					break
				}
			}
		}
		presetSelect.SetSelected(activePreset.Label)
		presetDescLabel.SetText(presetDisplayDesc(activePreset))

		enabledSet := make(map[string]bool)
		for _, m := range cfg.TTS.EffectiveEnabledModels() {
			enabledSet[m] = true
		}
		for _, spec := range tts.AllModelFamilies {
			if chk, ok := modelChecks[spec.ID]; ok {
				chk.SetChecked(enabledSet[spec.ID])
			}
		}

		if enabledSet[tts.ModelKokoro] || enabledSet[tts.ModelKokoroIntl] {
			kokoroModeSelect.Enable()
		} else {
			kokoroModeSelect.Disable()
		}
		if syncKokoroRuntimeUI != nil {
			syncKokoroRuntimeUI()
		}

		th := cfg.TTS.NumThreads
		if th <= 0 {
			th = 4
		}
		threadsSlider.SetValue(float64(th))
		threadsValLabel.SetText(fmt.Sprintf("%d threads", th))

		idleSelect.SetSelected(idleLabelFromMinutes(cfg.TTS.IdleUnloadMinutes))
		refreshPackLabels()
		updateImpactUI()
		if v.voiceBlender != nil {
			v.voiceBlender.RefreshFromConfig()
		}

		v.mu.Lock()
		if len(v.prevModels) == 0 {
			v.prevModels = slices.Clone(cfg.TTS.EffectiveEnabledModels())
			v.prevPreset = cfg.TTS.Preset
			v.prevUseGPU = cfg.TTS.UseGPU
			v.prevComputeMode = cfg.TTS.EffectiveKokoroComputeMode()
		}
		v.mu.Unlock()
	}
	v.syncTTSControls = syncWidgetsFromConfig

	markCustomPreset := func() {
		syncingControls = true
		for _, p := range tts.HardwarePresets {
			if p.ID == tts.PresetCustom {
				presetSelect.SetSelected(p.Label)
				presetDescLabel.SetText(presetDisplayDesc(p))
				break
			}
		}
		syncingControls = false
	}

	for _, spec := range tts.AllModelFamilies {
		famSpec := spec
		chk := widget.NewCheck(formatPackCheckLabel(famSpec), nil)
		modelChecks[famSpec.ID] = chk

		summaryLbl := widget.NewLabel(famSpec.Summary)
		summaryLbl.Wrapping = fyne.TextWrapWord
		bText, bTone, _ := formatPackBadge(famSpec)
		badgeSlot := container.NewHBox(NewBadgePill(bText, bTone))
		modelBadgeSlots[famSpec.ID] = badgeSlot
		originSlot := container.NewHBox(newOriginBadgePill(originLocal, "Local"))
		modelOriginSlots[famSpec.ID] = originSlot

		chk.OnChanged = func(checked bool) {
			if v.initializing || syncingControls {
				return
			}
			cfg := v.currentConfig()
			conn, _, info := v.connectedRemoteInfo()
			if strict, allowedSet := effectiveRemoteAllowedTTSSet(cfg, conn, info); strict && checked && !allowedSet[canonicalRemoteTTSFamily(famSpec.ID)] {
				syncingControls = true
				chk.SetChecked(false)
				chk.Disable()
				syncingControls = false
				v.setStatus("Warning: Locked while Remote TTS is active — only server-supported models can be enabled.")
				return
			}

			var selectedModels []string
			for _, s := range tts.AllModelFamilies {
				if c, ok := modelChecks[s.ID]; ok && c.Checked {
					selectedModels = append(selectedModels, s.ID)
				}
			}
			if len(selectedModels) == 0 {
				syncingControls = true
				chk.SetChecked(true)
				syncingControls = false
				v.setStatus("Warning: At least one voice model pack must remain enabled.")
				return
			}

			if !checked {
				if usages := tts.FindVoiceUsages(cfg, []string{famSpec.ID}); len(usages) > 0 {
					syncingControls = true
					chk.SetChecked(true)
					syncingControls = false
					v.setStatus(fmt.Sprintf("Warning: %s has %d assigned voice(s) — choose replacement voices to disable.", famSpec.ShortName, len(usages)))
					v.activeReplacementWizard = ShowVoiceReplacementWizard(
						v.window,
						v.session,
						cfg,
						usages,
						selectedModels,
						func(replacements []tts.VoiceReplacement) {
							v.activeReplacementWizard = nil
							syncingControls = true
							chk.SetChecked(false)
							syncingControls = false

							if slices.Contains(selectedModels, tts.ModelKokoro) || slices.Contains(selectedModels, tts.ModelKokoroIntl) {
								kokoroModeSelect.Enable()
							} else {
								kokoroModeSelect.Disable()
							}

							v.updateConfig(func(c *config.Config) {
								tts.ApplyVoiceUsageReplacements(c, usages, replacements)
								c.TTS.Preset = tts.PresetCustom
								c.TTS.EnabledModels = selectedModels
							})
							markCustomPreset()
							updateImpactUI()
							v.RefreshVoices()
							if v.onModelsChanged != nil {
								v.onModelsChanged()
							}
							v.reloadTTSEngine(refreshPackLabels)
						},
						func() {
							v.activeReplacementWizard = nil
							v.setStatus("Model pack removal cancelled.")
						},
						v.onStatus,
					)
					return
				}
			}

			if slices.Contains(selectedModels, tts.ModelKokoro) || slices.Contains(selectedModels, tts.ModelKokoroIntl) {
				kokoroModeSelect.Enable()
			} else {
				kokoroModeSelect.Disable()
			}

			v.updateConfig(func(c *config.Config) {
				c.TTS.Preset = tts.PresetCustom
				c.TTS.EnabledModels = selectedModels
			})
			markCustomPreset()
			updateImpactUI()
			if v.onModelsChanged != nil {
				v.onModelsChanged()
			}
			v.reloadTTSEngine(refreshPackLabels)
		}

		colorDot := NewModelColorBadge(famSpec.ID, "", false)
		rightBadges := container.NewHBox(originSlot, badgeSlot)
		if famSpec.ID == tts.ModelKokoro {
			rightBadges = container.NewHBox(originSlot, kokoroModeBadgeSlot, badgeSlot)
		}
		checkHeader := container.NewBorder(nil, nil, colorDot, rightBadges, chk)
		bodyItems := []fyne.CanvasObject{
			checkHeader,
			indentLeft(22, container.NewThemeOverride(summaryLbl, sharedMutedTextTheme)),
		}
		if famSpec.ID == tts.ModelKokoro {
			modeLbl := widget.NewLabel("Kokoro Speed & Memory:")
			modeRow := container.NewBorder(nil, nil, modeLbl, nil, kokoroModeSelect)
			localRuntimeBox := container.NewVBox(
				indentLeft(22, modeRow),
				indentLeft(22, container.NewThemeOverride(gpuHintLbl, sharedSubtleTextTheme)),
			)
			v.kokoroLocalRuntimeBox = localRuntimeBox
			bodyItems = append(bodyItems,
				localRuntimeBox,
				indentLeft(22, container.NewThemeOverride(kokoroRemoteHintLbl, sharedSubtleTextTheme)),
			)
		}
		modelPackRows.Add(NewRowCard(container.NewVBox(bodyItems...)))
	}

	presetSelect.OnChanged = func(selected string) {
		if v.initializing || syncingControls {
			return
		}
		cfg := v.currentConfig()
		conn, _, info := v.connectedRemoteInfo()
		if strict, _ := effectiveRemoteAllowedTTSSet(cfg, conn, info); strict {
			syncWidgetsFromConfig()
			v.setStatus("Performance presets are locked while Remote TTS offload is active.")
			return
		}
		pSpec, ok := tts.PresetByLabel(selected)
		if !ok {
			return
		}
		if pSpec.ID == tts.PresetCustom {
			presetDescLabel.SetText(presetDisplayDesc(pSpec))
			v.updateConfig(func(c *config.Config) {
				c.TTS.Preset = tts.PresetCustom
			})
			return
		}

		disabledFamilies := tts.DisabledModelFamilies(cfg.TTS.EffectiveEnabledModels(), pSpec.EnabledModels)
		if usages := tts.FindVoiceUsages(cfg, disabledFamilies); len(usages) > 0 {
			syncWidgetsFromConfig()
			v.setStatus(fmt.Sprintf("Warning: Switching to %s disables a pack with %d assigned voice(s) — choose replacements to continue.", pSpec.Label, len(usages)))
			v.activeReplacementWizard = ShowVoiceReplacementWizard(
				v.window,
				v.session,
				cfg,
				usages,
				pSpec.EnabledModels,
				func(replacements []tts.VoiceReplacement) {
					v.activeReplacementWizard = nil
					presetDescLabel.SetText(presetDisplayDesc(pSpec))
					v.updateConfig(func(c *config.Config) {
						tts.ApplyVoiceUsageReplacements(c, usages, replacements)
						c.TTS.Preset = pSpec.ID
						c.TTS.EnabledModels = slices.Clone(pSpec.EnabledModels)
						c.TTS.UseGPU = pSpec.UseGPU
						c.TTS.KokoroComputeMode = tts.NormalizeComputeMode("", pSpec.UseGPU)
						c.TTS.NumThreads = pSpec.NumThreads
						c.TTS.MaxClauseWords = pSpec.MaxClauseWords
						c.TTS.IdleUnloadMinutes = pSpec.IdleUnloadMinutes
					})

					syncWidgetsFromConfig()
					v.RefreshVoices()
					if v.onModelsChanged != nil {
						v.onModelsChanged()
					}
					v.reloadTTSEngine(refreshPackLabels)
				},
				func() {
					v.activeReplacementWizard = nil
					v.setStatus("Preset change cancelled.")
				},
				v.onStatus,
			)
			return
		}

		presetDescLabel.SetText(presetDisplayDesc(pSpec))
		v.updateConfig(func(c *config.Config) {
			c.TTS.Preset = pSpec.ID
			c.TTS.EnabledModels = slices.Clone(pSpec.EnabledModels)
			c.TTS.UseGPU = pSpec.UseGPU
			c.TTS.KokoroComputeMode = tts.NormalizeComputeMode("", pSpec.UseGPU)
			c.TTS.NumThreads = pSpec.NumThreads
			c.TTS.MaxClauseWords = pSpec.MaxClauseWords
			c.TTS.IdleUnloadMinutes = pSpec.IdleUnloadMinutes
		})

		syncWidgetsFromConfig()
		if v.onModelsChanged != nil {
			v.onModelsChanged()
		}
		v.reloadTTSEngine(refreshPackLabels)
	}

	kokoroModeSelect.OnChanged = func(selected string) {
		cfg := v.currentConfig()
		prevMode := cfg.TTS.EffectiveKokoroComputeMode()
		mode := kokoroModeFromLabel(selected)
		if v.initializing || syncingControls || prevMode == mode {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.Preset = tts.PresetCustom
			c.TTS.KokoroComputeMode = mode
			c.TTS.UseGPU = mode == tts.ComputeModeGPU
		})
		markCustomPreset()
		updateImpactUI()
		v.reloadTTSEngine(func() {
			refreshPackLabels()
			if prevMode == tts.ComputeModeGPU && mode != tts.ComputeModeGPU {
				v.setStatus("Switched Kokoro to CPU mode (restart TownCrier to fully release GPU driver memory).")
			}
		})
	}

	threadsSlider.OnChanged = func(val float64) {
		cfg := v.currentConfig()
		th := max(int(val), 1)
		threadsValLabel.SetText(fmt.Sprintf("%d threads", th))
		if v.initializing || syncingControls || cfg.TTS.NumThreads == th {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.Preset = tts.PresetCustom
			c.TTS.NumThreads = th
		})
		markCustomPreset()
		updateImpactUI()
		v.reloadTTSEngine(refreshPackLabels)
	}

	idleSelect.OnChanged = func(selected string) {
		cfg := v.currentConfig()
		mins := idleMinutesFromLabel(selected)
		if v.initializing || syncingControls || cfg.TTS.IdleUnloadMinutes == mins {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.TTS.Preset = tts.PresetCustom
			c.TTS.IdleUnloadMinutes = mins
		})
		markCustomPreset()
		v.reloadTTSEngine(refreshPackLabels)
	}

	syncWidgetsFromConfig()

	presetRow := NewFormRow(145, "Performance Preset:", wrapCompactSelect(presetSelect, 360))

	metersBox := container.NewVBox(
		NewSubsectionHeader("Estimated Hardware & Latency Impact"),
		NewSubgroupBox(container.NewVBox(
			legendRow,
			widget.NewSeparator(),
			container.NewGridWithColumns(
				2,
				makeMeterRow("Memory Footprint (RAM)", container.NewHBox(ramHighBadgeSlot, container.NewCenter(ramScale)), ramDetail, ramBreak, ramBar),
				makeMeterRow("CPU Compute Load", cpuScale, cpuDetail, cpuBreak, cpuBar),
				makeMeterRow("GPU / DirectML Load", gpuScale, gpuDetail, gpuBreak, gpuBar),
				makeMeterRow("Speech Startup Delay", latencyScale, latencyDetail, latencyBreak, latencyBar),
			),
			tradeoffBanner,
		)),
	)

	threadsRow := container.NewBorder(
		nil,
		nil,
		widget.NewLabel("CPU Inference Threads (4 recommended):"),
		threadsValLabel,
		threadsSlider,
	)
	idleRow := NewFormRow(210, "Idle Model Auto-Unload:", wrapSelectMinWidth(idleSelect, idleOptions...))

	modelUpdatesActionRow := container.NewHBox(
		v.checkModelUpdatesBtn,
		v.updateModelsBtn,
	)

	openPacksBtn := widget.NewButton("Model Packs & Tuning →", func() {
		if v.ttsPanel != nil {
			v.ttsPanel.ScrollTo(3)
		}
	})
	openPacksBtn.Importance = widget.LowImportance

	localPresetBox := container.NewVBox(
		NewSubsectionHeader("Performance Preset"),
		NewRowCard(container.NewVBox(
			presetRow,
			container.NewBorder(nil, nil, nil, container.NewCenter(openPacksBtn), container.NewThemeOverride(presetDescLabel, sharedMutedTextTheme)),
		)),
		metersBox,
	)
	v.ttsLocalPresetBox = localPresetBox

	remotePresetDescLbl := widget.NewLabel("All enabled voice packs run on your remote server — local performance presets, downloads, and RAM/VRAM estimates do not apply.")
	remotePresetDescLbl.Wrapping = fyne.TextWrapWord
	v.ttsRemotePresetDescLbl = remotePresetDescLbl
	remoteSettingsBtn := widget.NewButtonWithIcon("Remote Settings", theme.SettingsIcon(), func() {
		v.OpenRemoteProcessingTab()
	})
	remoteSettingsBtn.Importance = widget.LowImportance
	remotePresetBox := NewRowCard(container.NewBorder(
		nil,
		nil,
		newOriginBadgePill(originRemote, "Remote"),
		remoteSettingsBtn,
		remotePresetDescLbl,
	))
	remotePresetWrap := container.NewVBox(remotePresetBox)
	remotePresetWrap.Hide()
	v.ttsRemotePresetBox = remotePresetWrap

	localUpdatesBox := container.NewVBox(
		modelUpdatesActionRow,
		v.modelUpdatesStatusLbl,
	)
	v.ttsLocalUpdatesBox = localUpdatesBox

	localTuningBox := container.NewVBox(
		NewSubsectionHeader("CPU & Memory Tuning"),
		NewSubgroupBox(container.NewVBox(threadsRow, idleRow)),
	)
	v.ttsLocalTuningBox = localTuningBox

	remotePacksSettingsBtn := widget.NewButtonWithIcon("Remote Settings", theme.SettingsIcon(), func() {
		v.OpenRemoteProcessingTab()
	})
	remotePacksSettingsBtn.Importance = widget.LowImportance
	remotePacksNote := widget.NewLabel("Available server models stay loaded automatically — choose any voice in these packs without local downloads.")
	remotePacksNote.Wrapping = fyne.TextWrapWord
	v.ttsRemotePacksListBox = container.NewVBox()
	remotePacksBox := container.NewVBox(
		container.NewBorder(nil, nil, NewSubsectionHeader("Remote Voice Models (Managed by Server)"), remotePacksSettingsBtn, widget.NewLabel("")),
		container.NewThemeOverride(remotePacksNote, sharedSubtleTextTheme),
		v.ttsRemotePacksListBox,
	)
	remotePacksBox.Hide()
	v.ttsRemotePacksBox = remotePacksBox

	localPacksBox := container.NewVBox(
		NewSubsectionHeader("Enabled Voice Model Packs"),
		modelPackRows,
		localUpdatesBox,
		localTuningBox,
	)
	v.ttsLocalPacksBox = localPacksBox

	hwContent := container.NewVBox(
		container.NewThemeOverride(v.modelStatus, sharedSubtleTextTheme),
		localPresetBox,
		remotePresetWrap,
	)

	packsContent := container.NewVBox(
		remotePacksBox,
		localPacksBox,
	)

	refreshPackLabels()

	hwCard := NewSectionCard("TTS Hardware Presets & Impact", "Configure performance presets, CPU/GPU tradeoffs, and RAM footprint", hwContent)
	packsCard := NewSectionCard("Voice Model Packs & Downloads", "Enable neural voice model packs and check for model updates", packsContent)
	return hwCard, packsCard
}

func formatRemotePackStatusPill(conn bool, hasState bool, st remote.ModelState) fyne.CanvasObject {
	if !conn {
		return NewBadgePill("Connecting...", badgeSlate)
	}
	if !hasState {
		return NewBadgePill("Available on Server", badgeSlate)
	}
	switch st.Status {
	case remote.ModelStatusReady:
		prov := strings.TrimSpace(st.Provider)
		switch {
		case prov == "":
			return NewBadgePill("Ready", badgeEmerald)
		case strings.EqualFold(prov, "cuda"):
			return NewBadgePill("Ready (CUDA)", badgeEmerald)
		default:
			clean := strings.ReplaceAll(prov, " (peer: ", " · ")
			clean = strings.TrimSuffix(clean, ")")
			clean = strings.Replace(clean, "cpu ", "CPU ", 1)
			return NewBadgePill("Ready ("+clean+")", badgeEmerald)
		}
	case remote.ModelStatusDownloading:
		return NewBadgePill(fmt.Sprintf("Downloading (%d%%)", st.ProgressPct), badgeSky)
	case remote.ModelStatusLoading, remote.ModelStatusQueued:
		return NewBadgePill("Loading...", badgeSky)
	case remote.ModelStatusUpdating:
		return NewBadgePill("Updating...", badgeAmber)
	case remote.ModelStatusError:
		return NewBadgePill("Error", badgeAmber)
	default:
		return NewBadgePill("Available on Server", badgeSlate)
	}
}

func (v *SettingsView) formatModelStatusText() string {
	cfg := v.currentConfig()
	conn, rc, info := v.connectedRemoteInfo()
	strict, allowedSet := effectiveRemoteAllowedTTSSet(cfg, conn, info)
	if strict {
		var remNames []string
		for _, spec := range tts.AllModelFamilies {
			if spec.ID == tts.ModelKokoroIntl {
				continue
			}
			if allowedSet[canonicalRemoteTTSFamily(spec.ID)] {
				remNames = append(remNames, spec.ShortName)
			}
		}
		host := firstNonEmpty(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rc.EndpointURL), "http://"), "https://"), "remote server")
		if len(remNames) == 0 {
			return "Active Remote Packs: None  •  Server: " + host
		}
		return fmt.Sprintf("Active Remote Packs: %s  •  Server: %s", strings.Join(remNames, ", "), host)
	}

	enabled := cfg.TTS.EffectiveEnabledModels()
	names := make([]string, 0, len(enabled))
	for _, id := range enabled {
		if spec, ok := tts.ModelSpecByID(id); ok {
			names = append(names, spec.ShortName)
		} else {
			names = append(names, id)
		}
	}
	mode := "CPU INT8"
	if cfg.TTS.UseGPU && slices.Contains(enabled, tts.ModelKokoro) {
		mode = "DirectML GPU (Kokoro) + CPU"
	}
	return fmt.Sprintf("Active Packs: %s  •  Mode: %s", strings.Join(names, ", "), mode)
}

func (v *SettingsView) missingModelFamilies(enabledModels []string, useGPU bool) []string {
	var missing []string
	for _, fam := range enabledModels {
		if fam == tts.ModelKokoro || fam == tts.ModelKokoroIntl {
			if !tts.IsKokoroInstalledForMode(v.modelDir, useGPU) {
				if !slices.Contains(missing, tts.ModelKokoro) {
					missing = append(missing, tts.ModelKokoro)
				}
			}
			continue
		}
		if !tts.IsModelFamilyInstalled(v.modelDir, fam, useGPU) {
			if !slices.Contains(missing, fam) {
				missing = append(missing, fam)
			}
		}
	}
	return missing
}

func (v *SettingsView) rollbackTTSConfig(prevModels []string, prevPreset string, prevUseGPU bool, prevComputeMode string, threads, maxClause, idleMin int) {
	if len(prevModels) == 0 {
		prevModels = []string{tts.ModelKokoro}
	}
	normPrevMode := tts.NormalizeComputeMode(prevComputeMode, prevUseGPU)
	v.updateConfig(func(c *config.Config) {
		c.TTS.EnabledModels = slices.Clone(prevModels)
		if prevPreset != "" {
			c.TTS.Preset = prevPreset
		}
		c.TTS.UseGPU = prevUseGPU
		c.TTS.KokoroComputeMode = normPrevMode
	})

	fyne.Do(func() {
		v.mu.Lock()
		syncFn := v.syncTTSControls
		v.mu.Unlock()
		if syncFn != nil {
			syncFn()
		}
		if v.onModelsChanged != nil {
			v.onModelsChanged()
		}
	})

	eng, err := tts.NewMultiEngineWithComputeMode(v.modelDir, prevModels, threads, normPrevMode, maxClause, idleMin)
	fyne.Do(func() {
		v.mu.Lock()
		if err == nil && eng != nil {
			v.engine = eng
			v.prevModels = slices.Clone(prevModels)
			v.prevPreset = prevPreset
			v.prevUseGPU = prevUseGPU
			v.prevComputeMode = normPrevMode
		}
		v.mu.Unlock()
		if v.session != nil && eng != nil {
			v.session.SetEngine(eng)
		}
	})
}

func (v *SettingsView) reloadTTSEngine(onDoneUI func()) {
	curCfg := v.currentConfig()
	if curCfg.EffectiveRemoteTTSEnabled() && v.session != nil && v.session.RemoteClient() != nil &&
		len(v.session.ResolveRemoteTTSModels(curCfg)) > 0 {
		v.reloadRemoteTTSEngine(curCfg, onDoneUI)
		return
	}

	v.reloadLocalTTSEngine(onDoneUI)
}

func (v *SettingsView) reloadLocalTTSEngine(onDoneUI func()) {
	// Skip background model downloads/reloads in headless unit tests where base modelDir is not populated
	if !tts.IsAnyModelFamilyInstalled(v.modelDir) {
		return
	}

	v.mu.Lock()
	v.reloadSeq++
	mySeq := v.reloadSeq
	enabledModels := v.cfg.TTS.EffectiveEnabledModels()
	useGPU := v.cfg.TTS.UseGPU
	computeMode := v.cfg.TTS.EffectiveKokoroComputeMode()
	needsFP32 := v.cfg.TTS.NeedsKokoroFP32()
	threads := v.cfg.TTS.NumThreads
	if threads <= 0 {
		threads = 4
	}
	maxClause := v.cfg.TTS.MaxClauseWords
	if maxClause <= 0 {
		maxClause = tts.DefaultMaxClauseWords
	}
	idleMin := v.cfg.TTS.IdleUnloadMinutes

	prevModels := slices.Clone(v.prevModels)
	prevPreset := v.prevPreset
	prevUseGPU := v.prevUseGPU
	prevComputeMode := v.prevComputeMode
	v.mu.Unlock()

	missing := v.missingModelFamilies(enabledModels, needsFP32)

	cancelCtx, cancelFn := context.WithCancel(context.Background())

	var modal *ModelDownloadModal
	if len(missing) > 0 && v.window != nil {
		firstSpec, _ := tts.ModelSpecByID(missing[0])
		modal = NewModelDownloadModal(v.window, firstSpec.ShortName, firstSpec.DownloadSizeMB, func() {
			cancelFn()
		})
	}

	go func() {
		defer cancelFn()

		// 1. Detach and close the existing engine FIRST so old and new models are never held in RAM simultaneously
		v.mu.Lock()
		if v.reloadSeq != mySeq {
			v.mu.Unlock()
			if modal != nil {
				modal.Dismiss()
			}
			return
		}
		oldEng := v.engine
		v.engine = nil
		v.mu.Unlock()

		if v.session != nil {
			v.session.SetEngine(nil)
		}
		if oldEng != nil {
			_ = oldEng.Close()
		}
		tts.ReclaimOSMemory()

		// 2. Download any missing enabled model families
		if len(missing) > 0 {
			for idx, fam := range missing {
				v.mu.Lock()
				canceled := v.reloadSeq != mySeq
				v.mu.Unlock()
				if canceled || cancelCtx.Err() != nil {
					if modal != nil {
						modal.Dismiss()
					}
					v.rollbackTTSConfig(prevModels, prevPreset, prevUseGPU, prevComputeMode, threads, maxClause, idleMin)
					return
				}

				spec, _ := tts.ModelSpecByID(fam)
				if modal != nil {
					modal.SetStep(idx+1, len(missing), spec.ShortName, spec.DownloadSizeMB)
				}

				onProg := func(cur, tot int64) {
					if modal != nil {
						modal.UpdateProgress(cur, tot)
					} else if tot > 0 {
						v.setStatus(fmt.Sprintf("Downloading %s (%d%%)...", spec.ShortName, cur*100/tot))
					}
				}

				var dlErr error
				if fam == tts.ModelKokoro || fam == tts.ModelKokoroIntl {
					v.setStatus("Downloading Kokoro-82M model files...")
					dlErr = tts.DownloadKokoroModelForModeWithContext(cancelCtx, v.modelDir, needsFP32, onProg)
				} else {
					v.setStatus(fmt.Sprintf("Downloading %s (~%d MB)...", spec.ShortName, spec.DownloadSizeMB))
					dlErr = tts.DownloadModelFamilyWithContext(cancelCtx, v.modelDir, fam, needsFP32, onProg)
				}

				if dlErr != nil {
					if modal != nil {
						modal.Dismiss()
					}
					if errors.Is(dlErr, context.Canceled) || cancelCtx.Err() != nil {
						v.setStatus("Voice model download cancelled.")
					} else {
						v.setStatus(fmt.Sprintf("Warning: Failed to download %s: %v", spec.ShortName, dlErr))
						fyne.Do(func() {
							if v.window != nil {
								dialog.ShowError(fmt.Errorf("failed to download %s: %w", spec.ShortName, dlErr), v.window)
							}
						})
					}
					v.rollbackTTSConfig(prevModels, prevPreset, prevUseGPU, prevComputeMode, threads, maxClause, idleMin)
					return
				}
			}
		}

		if modal != nil {
			modal.Dismiss()
		}

		v.mu.Lock()
		if v.reloadSeq != mySeq {
			v.mu.Unlock()
			return
		}
		v.mu.Unlock()

		v.setStatus("Reloading neural TTS engine(s)...")
		curCfg := v.currentConfig()
		tts.SetAutoVoiceBlends(tts.EffectiveAutoBlends(
			enabledModels,
			curCfg.GlobalChatRules.DisabledChatterVoices,
			curCfg.GlobalChatRules.HashChatterVoices,
			curCfg.GlobalChatRules.AutoBlendCount,
		))
		eng, err := tts.NewMultiEngineWithComputeMode(v.modelDir, enabledModels, threads, computeMode, maxClause, idleMin)

		fyne.Do(func() {
			v.mu.Lock()
			if v.reloadSeq != mySeq {
				v.mu.Unlock()
				if eng != nil {
					_ = eng.Close()
				}
				return
			}
			if err == nil && eng != nil {
				v.engine = eng
				v.prevModels = slices.Clone(enabledModels)
				v.prevPreset = v.cfg.TTS.Preset
				v.prevUseGPU = useGPU
				v.prevComputeMode = computeMode
			}
			v.mu.Unlock()

			if onDoneUI != nil {
				onDoneUI()
			}
			if v.voiceBlender != nil {
				v.voiceBlender.RefreshFromConfig()
			}
			if v.onModelsChanged != nil {
				v.onModelsChanged()
			}

			if err != nil {
				v.setStatus(fmt.Sprintf("Failed to reload TTS engine: %v", err))
			} else {
				if v.session != nil {
					v.session.SetEngine(eng)
				}
				v.setStatus("TTS engine reloaded: " + eng.Provider())
			}
		})
	}()
}

func (v *SettingsView) updateOutdatedModels(outdated []string, onDoneUI func()) {
	if len(outdated) == 0 {
		return
	}

	v.mu.Lock()
	v.reloadSeq++
	mySeq := v.reloadSeq
	enabledModels := v.cfg.TTS.EffectiveEnabledModels()
	computeMode := v.cfg.TTS.EffectiveKokoroComputeMode()
	needsFP32 := v.cfg.TTS.NeedsKokoroFP32()
	threads := v.cfg.TTS.NumThreads
	if threads <= 0 {
		threads = 4
	}
	maxClause := v.cfg.TTS.MaxClauseWords
	if maxClause <= 0 {
		maxClause = tts.DefaultMaxClauseWords
	}
	idleMin := v.cfg.TTS.IdleUnloadMinutes
	v.mu.Unlock()

	cancelCtx, cancelFn := context.WithCancel(context.Background())

	var modal *ModelDownloadModal
	if !testing.Testing() && v.window != nil {
		firstSpec, _ := tts.ModelSpecByID(outdated[0])
		modal = NewModelDownloadModal(v.window, firstSpec.ShortName, firstSpec.DownloadSizeMB, func() {
			cancelFn()
		})
	}

	runUpdate := func() {
		defer cancelFn()

		// 1. Detach and close the existing engine FIRST so open ONNX files can be replaced on Windows
		v.mu.Lock()
		if v.reloadSeq != mySeq {
			v.mu.Unlock()
			if modal != nil {
				modal.Dismiss()
			}
			return
		}
		oldEng := v.engine
		v.engine = nil
		v.mu.Unlock()

		if v.session != nil {
			v.session.SetEngine(nil)
		}
		if oldEng != nil {
			_ = oldEng.Close()
		}
		tts.ReclaimOSMemory()

		// 2. Force-download and replace each outdated model pack
		for idx, fam := range outdated {
			v.mu.Lock()
			canceled := v.reloadSeq != mySeq
			v.mu.Unlock()
			if canceled || cancelCtx.Err() != nil {
				if modal != nil {
					modal.Dismiss()
				}
				return
			}

			spec, _ := tts.ModelSpecByID(fam)
			if modal != nil {
				modal.SetStep(idx+1, len(outdated), spec.ShortName, spec.DownloadSizeMB)
			}

			onProg := func(cur, tot int64) {
				if modal != nil {
					modal.UpdateProgress(cur, tot)
				} else if tot > 0 {
					v.setStatus(fmt.Sprintf("Updating %s (%d%%)...", spec.ShortName, cur*100/tot))
				}
			}

			v.setStatus(fmt.Sprintf("Updating %s (~%d MB)...", spec.ShortName, spec.DownloadSizeMB))
			if dlErr := tts.ForceUpdateModelFamilyWithContext(cancelCtx, v.modelDir, fam, needsFP32, onProg); dlErr != nil {
				if modal != nil {
					modal.Dismiss()
				}
				msg := fmt.Sprintf("Warning: Failed to update %s: %v", spec.ShortName, dlErr)
				v.setStatus(msg)
				finishErrUI := func() {
					if v.modelUpdatesStatusLbl != nil {
						v.modelUpdatesStatusLbl.SetText(msg)
					}
					if onDoneUI != nil {
						onDoneUI()
					}
				}
				if testing.Testing() {
					finishErrUI()
				} else {
					fyne.Do(finishErrUI)
				}
				return
			}
		}

		if modal != nil {
			modal.Dismiss()
		}

		v.mu.Lock()
		v.modelUpdateStatuses = tts.InspectAllLocalModelStatuses(v.modelDir, needsFP32)
		v.mu.Unlock()

		var eng tts.Engine
		var engErr error
		if !testing.Testing() {
			v.setStatus("Reloading neural TTS engine(s)...")
			curCfg := v.currentConfig()
			tts.SetAutoVoiceBlends(tts.EffectiveAutoBlends(
				enabledModels,
				curCfg.GlobalChatRules.DisabledChatterVoices,
				curCfg.GlobalChatRules.HashChatterVoices,
				curCfg.GlobalChatRules.AutoBlendCount,
			))
			eng, engErr = tts.NewMultiEngineWithComputeMode(v.modelDir, enabledModels, threads, computeMode, maxClause, idleMin)
		}

		finishUI := func() {
			v.mu.Lock()
			if engErr == nil && eng != nil {
				v.engine = eng
			}
			v.mu.Unlock()

			if v.session != nil && eng != nil {
				v.session.SetEngine(eng)
			}
			if v.modelUpdatesStatusLbl != nil {
				v.modelUpdatesStatusLbl.SetText("Voice model packs updated to latest release!")
			}
			if onDoneUI != nil {
				onDoneUI()
			}
			v.RefreshVoices()
			if v.onModelsChanged != nil {
				v.onModelsChanged()
			}
			v.setStatus("Voice model packs updated!")
		}
		if testing.Testing() {
			finishUI()
		} else {
			fyne.Do(finishUI)
		}
	}

	if testing.Testing() {
		runUpdate()
	} else {
		go runUpdate()
	}
}

var DuplicateWordsOptions = []string{"Off (Unlimited)", "1", "2 (Default)", "3"}

func DuplicateWordsToOption(val int) string {
	switch val {
	case -1:
		return "Off (Unlimited)"
	case 1:
		return "1"
	case 2, 0:
		return "2 (Default)"
	case 3:
		return "3"
	default:
		if val < 0 {
			return "Off (Unlimited)"
		}
		return strconv.Itoa(val)
	}
}

func OptionToDuplicateWords(opt string) int {
	switch opt {
	case "Off (Unlimited)":
		return -1
	case "1":
		return 1
	case "2 (Default)":
		return 2
	case "3":
		return 3
	default:
		var n int
		if _, err := fmt.Sscanf(opt, "%d", &n); err == nil && n >= 0 {
			return n
		}
		return 2
	}
}

var CoalesceSpeakerOptions = []string{
	"Off (Always Speak Name)",
	"10 seconds",
	"15 seconds",
	"20 seconds (Default)",
	"30 seconds",
	"60 seconds",
}

func CoalesceSecondsToOption(val int) string {
	switch val {
	case -1:
		return "Off (Always Speak Name)"
	case 10:
		return "10 seconds"
	case 15:
		return "15 seconds"
	case 20, 0:
		return "20 seconds (Default)"
	case 30:
		return "30 seconds"
	case 60:
		return "60 seconds"
	default:
		if val < 0 {
			return "Off (Always Speak Name)"
		}
		return fmt.Sprintf("%d seconds", val)
	}
}

func OptionToCoalesceSeconds(opt string) int {
	switch opt {
	case "Off (Always Speak Name)", "off", "-1":
		return -1
	case "10 seconds", "10":
		return 10
	case "15 seconds", "15":
		return 15
	case "20 seconds (Default)", "20":
		return 20
	case "30 seconds", "30":
		return 30
	case "60 seconds", "60":
		return 60
	default:
		var n int
		if _, err := fmt.Sscanf(opt, "%d", &n); err == nil && n > 0 {
			return n
		}
		return config.DefaultCoalesceConsecutiveSeconds
	}
}

var CopypastaWindowOptions = []string{
	"Off (Allow All)",
	"15 seconds",
	"30 seconds (Default)",
	"60 seconds",
}

func CopypastaSecondsToOption(val int) string {
	switch val {
	case -1:
		return "Off (Allow All)"
	case 15:
		return "15 seconds"
	case 30, 0:
		return "30 seconds (Default)"
	case 60:
		return "60 seconds"
	default:
		if val < 0 {
			return "Off (Allow All)"
		}
		return fmt.Sprintf("%d seconds", val)
	}
}

func OptionToCopypastaSeconds(opt string) int {
	switch opt {
	case "Off (Allow All)", "off", "-1":
		return -1
	case "15 seconds", "15":
		return 15
	case "30 seconds (Default)", "30":
		return 30
	case "60 seconds", "60":
		return 60
	default:
		var n int
		if _, err := fmt.Sscanf(opt, "%d", &n); err == nil && n > 0 {
			return n
		}
		return config.DefaultCopypastaWindowSeconds
	}
}

const (
	IgnoreMentionsOptionOff               = "Read All Mentions & Replies"
	IgnoreMentionsOptionRepliesAndLeading = "Ignore Replies & Starting @ Mentions"
	IgnoreMentionsOptionAll               = "Ignore All @ Mentions & Replies"
)

func formatAutoBlendSummary(enabledModels, disabledVoices []string, hashEnabled bool, count int) string {
	if !tts.HasBlendCapableModel(enabledModels) {
		return "Unavailable (enable Kokoro or Supertonic)"
	}
	cnt := config.NormalizeAutoBlendCount(count)
	if cnt <= 0 {
		return "0 (Off)"
	}
	actual, ramMB, diskMB := tts.EstimateAutoBlendFootprint(enabledModels, disabledVoices, cnt)
	if actual <= 0 {
		return "0 (no blendable pairs available)"
	}
	suffix := ""
	if !hashEnabled {
		suffix = " [inactive]"
	}
	return fmt.Sprintf("%d voices (~%.1f MB RAM, ~%.1f MB disk)%s", actual, ramMB, diskMB, suffix)
}

func (v *SettingsView) syncAutoBlendUIState(cfg *config.Config) {
	if cfg == nil {
		return
	}
	models := cfg.TTS.EffectiveEnabledModels()
	hasBlendable := tts.HasBlendCapableModel(models)
	if v.rulesAutoBlendValueLabel != nil {
		v.rulesAutoBlendValueLabel.SetText(formatAutoBlendSummary(
			models,
			cfg.GlobalChatRules.DisabledChatterVoices,
			cfg.GlobalChatRules.HashChatterVoices,
			cfg.GlobalChatRules.AutoBlendCount,
		))
	}
	if v.rulesAutoBlendSlider != nil {
		if cfg.GlobalChatRules.HashChatterVoices && hasBlendable {
			v.rulesAutoBlendSlider.Enable()
		} else {
			v.rulesAutoBlendSlider.Disable()
		}
	}
	if v.rulesViewAutoBlendsBtn != nil {
		if cfg.GlobalChatRules.HashChatterVoices && hasBlendable && config.NormalizeAutoBlendCount(cfg.GlobalChatRules.AutoBlendCount) > 0 {
			v.rulesViewAutoBlendsBtn.Enable()
		} else {
			v.rulesViewAutoBlendsBtn.Disable()
		}
	}
}

func (v *SettingsView) syncAutoBlendsAsync() {
	cfg := v.currentConfig()
	autoBlends := tts.EffectiveAutoBlends(
		cfg.TTS.EffectiveEnabledModels(),
		cfg.GlobalChatRules.DisabledChatterVoices,
		cfg.GlobalChatRules.HashChatterVoices,
		cfg.GlobalChatRules.AutoBlendCount,
	)
	tts.SetAutoVoiceBlends(autoBlends)

	if v.session == nil {
		v.setStatus("Updated pre-compiled blended voice pool.")
		return
	}
	eng := v.session.Engine()
	me, ok := eng.(*tts.MultiEngine)
	if !ok || me == nil {
		v.setStatus("Updated pre-compiled blended voice pool.")
		return
	}
	if testing.Testing() {
		return
	}

	v.setStatus("Compiling pre-compiled blended voice pool...")
	go func() {
		syncErr := me.SyncAutoBlends(autoBlends)
		fyne.Do(func() {
			if syncErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Auto-blend pool saved, but engine reload failed: %v", syncErr))
				return
			}
			if len(autoBlends) == 0 {
				v.setStatus("Disabled pre-compiled blended voice pool.")
			} else {
				v.setStatus(fmt.Sprintf("Ready: %d pre-compiled blended voices active.", len(autoBlends)))
			}
		})
	}()
}

var IgnoreMentionsOptions = []string{
	IgnoreMentionsOptionOff,
	IgnoreMentionsOptionRepliesAndLeading,
	IgnoreMentionsOptionAll,
}

func IgnoreMentionsModeToOption(mode string) string {
	switch config.NormalizeIgnoreMentionsMode(mode) {
	case config.IgnoreMentionsRepliesAndLeading:
		return IgnoreMentionsOptionRepliesAndLeading
	case config.IgnoreMentionsAll:
		return IgnoreMentionsOptionAll
	default:
		return IgnoreMentionsOptionOff
	}
}

func OptionToIgnoreMentionsMode(opt string) string {
	switch opt {
	case IgnoreMentionsOptionRepliesAndLeading:
		return config.IgnoreMentionsRepliesAndLeading
	case IgnoreMentionsOptionAll:
		return config.IgnoreMentionsAll
	default:
		return config.IgnoreMentionsOff
	}
}

const (
	UnknownGenderOptionBalanced        = "Balanced 50/50 (Feminine & Masculine)"
	UnknownGenderOptionPreferFeminine  = "Prefer Feminine Voices"
	UnknownGenderOptionPreferMasculine = "Prefer Masculine Voices"
	UnknownGenderOptionPreferNeutral   = "Prefer Neutral / Blended Voices"
	UnknownGenderOptionDefaultVoice    = "Use Global Default Voice"
)

var UnknownGenderPolicyOptions = []string{
	UnknownGenderOptionBalanced,
	UnknownGenderOptionPreferFeminine,
	UnknownGenderOptionPreferMasculine,
	UnknownGenderOptionPreferNeutral,
	UnknownGenderOptionDefaultVoice,
}

func UnknownGenderPolicyToOption(policy string) string {
	switch config.NormalizeUnknownGenderPolicy(policy) {
	case config.UnknownGenderPreferFeminine:
		return UnknownGenderOptionPreferFeminine
	case config.UnknownGenderPreferMasculine:
		return UnknownGenderOptionPreferMasculine
	case config.UnknownGenderPreferNeutral:
		return UnknownGenderOptionPreferNeutral
	case config.UnknownGenderDefaultVoice:
		return UnknownGenderOptionDefaultVoice
	default:
		return UnknownGenderOptionBalanced
	}
}

func OptionToUnknownGenderPolicy(opt string) string {
	switch opt {
	case UnknownGenderOptionPreferFeminine:
		return config.UnknownGenderPreferFeminine
	case UnknownGenderOptionPreferMasculine:
		return config.UnknownGenderPreferMasculine
	case UnknownGenderOptionPreferNeutral:
		return config.UnknownGenderPreferNeutral
	case UnknownGenderOptionDefaultVoice:
		return config.UnknownGenderDefaultVoice
	default:
		return config.UnknownGenderBalanced
	}
}

func wrapCompactSelect(sel *widget.Select, width float32) fyne.CanvasObject {
	return container.NewBorder(nil, nil, container.New(&fixedWidthLayout{width: width}, sel), nil, nil)
}

func (v *SettingsView) buildRulesCards() (*SectionCard, *SectionCard) {
	coalesceSelect := widget.NewSelect(CoalesceSpeakerOptions, func(s string) {
		val := OptionToCoalesceSeconds(s)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.CoalesceConsecutiveSeconds = val
		})
		v.refreshPlatformOverrides()
	})
	coalesceSelect.SetSelected(CoalesceSecondsToOption(v.cfg.GlobalChatRules.CoalesceConsecutiveSeconds))
	if !v.cfg.GlobalChatRules.SpeakNames {
		coalesceSelect.Disable()
	}
	v.rulesCoalesceSelect = coalesceSelect
	coalesceRow := NewFormRow(250, "Coalesce Same-Speaker Delay:", wrapCompactSelect(coalesceSelect, 290))

	checkNames := widget.NewCheck("Speak Chatter Names (e.g. 'User says...')", func(b bool) {
		if b {
			coalesceSelect.Enable()
		} else {
			coalesceSelect.Disable()
		}
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.SpeakNames = b
		})
		v.refreshPlatformOverrides()
	})
	checkNames.SetChecked(v.cfg.GlobalChatRules.SpeakNames)
	v.rulesNamesCheck = checkNames

	checkNaturalize := widget.NewCheck("Naturalize Usernames (CamelCase / snake_case)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.NaturalizeNames = b
		})
		v.refreshPlatformOverrides()
	})
	checkNaturalize.SetChecked(v.cfg.GlobalChatRules.NaturalizeNames)
	v.rulesNaturalizeCheck = checkNaturalize

	dedupeLabel := func(speakOn bool) string {
		if speakOn {
			return "Deduplicate Emotes per Sentence"
		}
		return "Deduplicate Emotes per Sentence (requires Speak Emotes)"
	}
	checkDedupe := widget.NewCheck(dedupeLabel(v.cfg.GlobalChatRules.SpeakEmotes), func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.DeduplicateEmotes = b
		})
		v.refreshPlatformOverrides()
	})
	checkDedupe.SetChecked(v.cfg.GlobalChatRules.DeduplicateEmotes)
	if !v.cfg.GlobalChatRules.SpeakEmotes {
		checkDedupe.Disable()
	}
	v.rulesDedupeCheck = checkDedupe

	stripPrefixLabel := func(speakOn bool) string {
		if speakOn {
			return "Strip Twitch Emote Prefixes"
		}
		return "Strip Twitch Emote Prefixes (requires Speak Emotes)"
	}
	checkStripEmotePrefixes := widget.NewCheck(stripPrefixLabel(v.cfg.GlobalChatRules.SpeakEmotes), func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.StripEmotePrefixes = b
		})
		v.refreshPlatformOverrides()
	})
	checkStripEmotePrefixes.SetChecked(v.cfg.GlobalChatRules.StripEmotePrefixes)
	if !v.cfg.GlobalChatRules.SpeakEmotes {
		checkStripEmotePrefixes.Disable()
	}
	v.rulesStripEmotePrefixesCheck = checkStripEmotePrefixes

	checkEmotes := widget.NewCheck("Speak Emotes & Emojis", func(b bool) {
		checkDedupe.SetText(dedupeLabel(b))
		checkStripEmotePrefixes.SetText(stripPrefixLabel(b))
		if b {
			checkDedupe.Enable()
			checkStripEmotePrefixes.Enable()
		} else {
			checkDedupe.Disable()
			checkStripEmotePrefixes.Disable()
		}
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.SpeakEmotes = b
		})
		v.refreshPlatformOverrides()
	})
	checkEmotes.SetChecked(v.cfg.GlobalChatRules.SpeakEmotes)
	v.rulesEmotesCheck = checkEmotes

	dupWordsSelect := widget.NewSelect(DuplicateWordsOptions, func(s string) {
		val := OptionToDuplicateWords(s)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.MaxDuplicateWords = val
		})
		v.refreshPlatformOverrides()
	})
	dupWordsSelect.SetSelected(DuplicateWordsToOption(v.cfg.GlobalChatRules.MaxDuplicateWords))
	v.rulesDupWordsSelect = dupWordsSelect
	dupWordsRow := NewFormRow(250, "Max Consecutive Duplicate Words:", wrapCompactSelect(dupWordsSelect, 290))

	checkStripZalgo := widget.NewCheck("Strip Zalgo Combining Marks", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.StripZalgo = b
		})
		v.refreshPlatformOverrides()
	})
	checkStripZalgo.SetChecked(v.cfg.GlobalChatRules.StripZalgo)
	v.rulesStripZalgoCheck = checkStripZalgo

	checkStripASCIIArt := widget.NewCheck("Strip Braille & ASCII Symbol Art", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.StripASCIIArt = b
		})
		v.refreshPlatformOverrides()
	})
	checkStripASCIIArt.SetChecked(v.cfg.GlobalChatRules.StripASCIIArt)
	v.rulesStripASCIIArtCheck = checkStripASCIIArt

	copypastaSelect := widget.NewSelect(CopypastaWindowOptions, func(s string) {
		val := OptionToCopypastaSeconds(s)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.DeduplicateCopypastaWindowSeconds = val
		})
		v.refreshPlatformOverrides()
	})
	copypastaSelect.SetSelected(CopypastaSecondsToOption(v.cfg.GlobalChatRules.DeduplicateCopypastaWindowSeconds))
	v.rulesCopypastaSelect = copypastaSelect
	copypastaRow := NewFormRow(250, "Suppress Copypasta Waves:", wrapCompactSelect(copypastaSelect, 290))

	checkPlatform := widget.NewCheck("Speak Platform Name Prefix (e.g. '[Twitch]')", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.SpeakPlatformName = b
		})
		v.refreshPlatformOverrides()
	})
	checkPlatform.SetChecked(v.cfg.GlobalChatRules.SpeakPlatformName)
	v.rulesPlatformCheck = checkPlatform

	allowBroadcasterCheck := widget.NewCheck("Allow @ mentions to broadcaster", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.AllowBroadcasterMentions = b
		})
		v.refreshPlatformOverrides()
	})
	allowBroadcasterCheck.SetChecked(v.cfg.GlobalChatRules.AllowBroadcasterMentions)
	v.rulesAllowBroadcasterCheck = allowBroadcasterCheck

	playAlertIgnoredCheck := widget.NewCheck("Play alert sound on ignored mention", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.PlayAlertOnIgnoredMention = b
		})
		v.refreshPlatformOverrides()
		v.refreshAudioSourceStrips()
	})
	playAlertIgnoredCheck.SetChecked(v.cfg.GlobalChatRules.PlayAlertOnIgnoredMention)
	v.rulesPlayAlertIgnoredMentionCheck = playAlertIgnoredCheck

	syncMentionChecksState := func(mode string) {
		if config.NormalizeIgnoreMentionsMode(mode) != config.IgnoreMentionsOff {
			allowBroadcasterCheck.Enable()
			playAlertIgnoredCheck.Enable()
		} else {
			allowBroadcasterCheck.Disable()
			playAlertIgnoredCheck.Disable()
		}
	}
	syncMentionChecksState(v.cfg.GlobalChatRules.IgnoreMentionsMode)

	mentionsModeSelect := widget.NewSelect(IgnoreMentionsOptions, func(s string) {
		mode := OptionToIgnoreMentionsMode(s)
		syncMentionChecksState(mode)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.IgnoreMentionsMode = mode
		})
		v.refreshPlatformOverrides()
	})
	mentionsModeSelect.SetSelected(IgnoreMentionsModeToOption(v.cfg.GlobalChatRules.IgnoreMentionsMode))
	v.rulesMentionsModeSelect = mentionsModeSelect
	mentionsModeRow := NewFormRow(250, "@ Mentions & Replies:", wrapCompactSelect(mentionsModeSelect, 290))

	unknownGenderSelect := widget.NewSelect(UnknownGenderPolicyOptions, func(s string) {
		pol := OptionToUnknownGenderPolicy(s)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.UnknownGenderPolicy = pol
		})
	})
	unknownGenderSelect.SetSelected(UnknownGenderPolicyToOption(v.cfg.GlobalChatRules.UnknownGenderPolicy))
	v.rulesUnknownGenderSelect = unknownGenderSelect
	unknownGenderRow := NewFormRow(234, "Unknown Gender Voice Pool:", wrapSelectMinWidth(unknownGenderSelect, UnknownGenderPolicyOptions...))

	permittedVoicesLabel := widget.NewLabel(FormatPermittedVoicesSummary(v.cfg.TTS.EffectiveEnabledModels(), v.cfg.GlobalChatRules.DisabledChatterVoices))
	v.rulesPermittedVoicesLabel = permittedVoicesLabel

	permittedVoicesBtn := widget.NewButtonWithIcon("Select Voices...", theme.ListIcon(), func() {
		cfg := v.currentConfig()
		ShowPermittedVoicesDialog(
			v.window,
			v.session,
			cfg.TTS.EffectiveEnabledModels(),
			cfg.GlobalChatRules.DisabledChatterVoices,
			func(disabledVoices []string) {
				v.updateConfig(func(c *config.Config) {
					c.GlobalChatRules.DisabledChatterVoices = slices.Clone(disabledVoices)
				})
				cfgNow := v.currentConfig()
				permittedVoicesLabel.SetText(FormatPermittedVoicesSummary(cfgNow.TTS.EffectiveEnabledModels(), cfgNow.GlobalChatRules.DisabledChatterVoices))
				v.syncAutoBlendUIState(cfgNow)
				if cfgNow.GlobalChatRules.HashChatterVoices && cfgNow.GlobalChatRules.AutoBlendCount > 0 {
					v.syncAutoBlendsAsync()
				} else {
					v.setStatus("Permitted auto-assign voices updated.")
				}
			},
			v.setStatus,
		)
	})
	v.rulesPermittedVoicesBtn = permittedVoicesBtn

	permittedVoicesRow := NewFormRow(234, "Permitted Auto-Assign Voices:", container.NewBorder(nil, nil, nil, permittedVoicesBtn, permittedVoicesLabel))

	avoidReservedCheck := widget.NewCheck("Avoid assigning default & saved viewer voices to newcomers (when others are free)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.AvoidReservedChatterVoices = b
		})
	})
	avoidReservedCheck.SetChecked(v.cfg.GlobalChatRules.AvoidReservedChatterVoices)
	v.rulesAvoidReservedCheck = avoidReservedCheck

	autoBlendValueLabel := widget.NewLabel(formatAutoBlendSummary(
		v.cfg.TTS.EffectiveEnabledModels(),
		v.cfg.GlobalChatRules.DisabledChatterVoices,
		v.cfg.GlobalChatRules.HashChatterVoices,
		v.cfg.GlobalChatRules.AutoBlendCount,
	))
	autoBlendValueLabel.Truncation = fyne.TextTruncateEllipsis
	v.rulesAutoBlendValueLabel = autoBlendValueLabel

	viewAutoBlendsBtn := widget.NewButtonWithIcon("View Blends...", theme.VisibilityIcon(), func() {
		cur := v.currentConfig()
		ShowAutoBlendsDialog(
			v.window,
			v.session,
			cur.TTS.EffectiveEnabledModels(),
			cur.GlobalChatRules.DisabledChatterVoices,
			cur.GlobalChatRules.AutoBlendCount,
			v.setStatus,
		)
	})
	v.rulesViewAutoBlendsBtn = viewAutoBlendsBtn

	autoBlendSlider := widget.NewSlider(0, float64(config.MaxAutoBlendCount))
	autoBlendSlider.Step = float64(config.AutoBlendStep)
	autoBlendSlider.SetValue(float64(config.NormalizeAutoBlendCount(v.cfg.GlobalChatRules.AutoBlendCount)))
	autoBlendSlider.OnChanged = func(val float64) {
		if v.initializing {
			return
		}
		cnt := config.NormalizeAutoBlendCount(int(math.Round(val)))
		cur := v.currentConfig()
		autoBlendValueLabel.SetText(formatAutoBlendSummary(
			cur.TTS.EffectiveEnabledModels(),
			cur.GlobalChatRules.DisabledChatterVoices,
			cur.GlobalChatRules.HashChatterVoices,
			cnt,
		))
		if cur.GlobalChatRules.HashChatterVoices && tts.HasBlendCapableModel(cur.TTS.EffectiveEnabledModels()) && cnt > 0 {
			viewAutoBlendsBtn.Enable()
		} else {
			viewAutoBlendsBtn.Disable()
		}
	}
	autoBlendSlider.OnChangeEnded = func(val float64) {
		if v.initializing {
			return
		}
		cnt := config.NormalizeAutoBlendCount(int(math.Round(val)))
		prev := v.currentConfig().GlobalChatRules.AutoBlendCount
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.AutoBlendCount = cnt
		})
		cur := v.currentConfig()
		v.syncAutoBlendUIState(cur)
		if cnt != prev && cur.GlobalChatRules.HashChatterVoices {
			v.syncAutoBlendsAsync()
		}
	}
	v.rulesAutoBlendSlider = autoBlendSlider
	autoBlendTrailing := container.NewHBox(
		container.New(&minWidthLayout{minWidth: 230}, autoBlendValueLabel),
		viewAutoBlendsBtn,
	)
	autoBlendRow := NewFormRow(234, "Pre-Compiled Blended Pool:", container.NewBorder(nil, nil, nil, autoBlendTrailing, autoBlendSlider))

	smartGenderCheck := widget.NewCheck("Smart Gender Detection (Chat Pronouns + Username Analysis)", func(b bool) {
		if v.cfg.GlobalChatRules.HashChatterVoices && b {
			unknownGenderSelect.Enable()
		} else {
			unknownGenderSelect.Disable()
		}
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.SmartGenderVoices = b
		})
		v.refreshPlatformOverrides()
	})
	smartGenderCheck.SetChecked(v.cfg.GlobalChatRules.SmartGenderVoices)
	v.rulesSmartGenderCheck = smartGenderCheck

	hashVoicesCheck := widget.NewCheck("Assign Unique Voices to Chatters Automatically (Collision-Aware Hash — Never Pollutes Viewers List)", func(b bool) {
		if b {
			smartGenderCheck.Enable()
			permittedVoicesBtn.Enable()
			avoidReservedCheck.Enable()
			if smartGenderCheck.Checked {
				unknownGenderSelect.Enable()
			} else {
				unknownGenderSelect.Disable()
			}
		} else {
			smartGenderCheck.Disable()
			unknownGenderSelect.Disable()
			permittedVoicesBtn.Disable()
			avoidReservedCheck.Disable()
		}
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.HashChatterVoices = b
		})
		cur := v.currentConfig()
		v.syncAutoBlendUIState(cur)
		if cur.GlobalChatRules.AutoBlendCount > 0 {
			v.syncAutoBlendsAsync()
		}
		v.refreshPlatformOverrides()
	})
	hashVoicesCheck.SetChecked(v.cfg.GlobalChatRules.HashChatterVoices)
	v.rulesHashVoicesCheck = hashVoicesCheck

	if !v.cfg.GlobalChatRules.HashChatterVoices {
		smartGenderCheck.Disable()
		unknownGenderSelect.Disable()
		permittedVoicesBtn.Disable()
		avoidReservedCheck.Disable()
	} else if !v.cfg.GlobalChatRules.SmartGenderVoices {
		unknownGenderSelect.Disable()
	}
	v.syncAutoBlendUIState(v.cfg)

	speakerGroup := NewSubgroupBox(container.NewVBox(
		checkNames,
		coalesceRow,
		container.NewGridWithColumns(2, checkNaturalize, checkPlatform),
	))
	emotesSpamGroup := NewSubgroupBox(container.NewVBox(
		checkEmotes,
		indentLeft(22, container.NewGridWithColumns(2, checkDedupe, checkStripEmotePrefixes)),
		container.NewGridWithColumns(2, checkStripZalgo, checkStripASCIIArt),
		dupWordsRow,
		copypastaRow,
	))
	autoVoiceGroup := NewSubgroupBox(container.NewVBox(
		hashVoicesCheck,
		indentLeft(22, container.NewVBox(
			smartGenderCheck,
			unknownGenderRow,
			permittedVoicesRow,
			avoidReservedCheck,
			autoBlendRow,
		)),
	))
	mentionHintLbl := widget.NewLabel("Reads all @ mentions and replies normally. Choose an ignore mode above to reveal broadcaster exception and chime controls.")
	mentionHintLbl.Wrapping = fyne.TextWrapWord

	v.rulesMentionSoundSummaryLbl = widget.NewLabel("Off")
	v.rulesMentionSoundSummaryLbl.Truncation = fyne.TextTruncateEllipsis
	editMentionSoundBtn := widget.NewButton("Edit in Sounds & Alerts →", func() {
		v.openAudioDevicesTab(2)
	})
	editMentionSoundBtn.Importance = widget.LowImportance
	mentionSoundRow := NewFormRow(156, "Ignored-Mention Sound:", container.NewBorder(nil, nil, nil, editMentionSoundBtn, container.NewThemeOverride(v.rulesMentionSoundSummaryLbl, sharedMutedTextTheme)))

	mentionSubBox := indentLeft(250, container.NewVBox(
		allowBroadcasterCheck,
		mentionSoundRow,
	))
	mentionHintWrap := indentLeft(250, container.NewThemeOverride(mentionHintLbl, sharedMutedTextTheme))
	v.rulesMentionSubBox = mentionSubBox
	v.rulesMentionHintWrap = mentionHintWrap

	syncMentionVisibility := func(mode string) {
		if config.NormalizeIgnoreMentionsMode(mode) != config.IgnoreMentionsOff {
			allowBroadcasterCheck.Enable()
			playAlertIgnoredCheck.Enable()
			mentionSubBox.Show()
			mentionHintWrap.Hide()
		} else {
			allowBroadcasterCheck.Disable()
			playAlertIgnoredCheck.Disable()
			mentionSubBox.Hide()
			mentionHintWrap.Show()
		}
		v.refreshAudioSourceStrips()
	}
	syncMentionVisibility(v.cfg.GlobalChatRules.IgnoreMentionsMode)
	mentionsModeSelect.OnChanged = func(s string) {
		mode := OptionToIgnoreMentionsMode(s)
		syncMentionVisibility(mode)
		v.updateConfig(func(c *config.Config) {
			c.GlobalChatRules.IgnoreMentionsMode = mode
		})
		v.refreshPlatformOverrides()
	}

	mentionsGroup := NewSubgroupBox(container.NewVBox(
		mentionsModeRow,
		mentionSubBox,
		mentionHintWrap,
	))

	rulesContent := container.NewVBox(
		NewCalloutBanner("Platform tabs (Twitch, YouTube, TikTok, Kick) inherit these Global Chat Rules by default and can override any setting per service.", badgeSky),
		NewSubsectionHeader("Speaker & Username Formatting"),
		speakerGroup,
		NewSubsectionHeader("Emotes, Symbols & Spam Protection"),
		emotesSpamGroup,
		NewSubsectionHeader("@ Mentions & Replies"),
		mentionsGroup,
	)

	autoVoicesContent := container.NewVBox(
		autoVoiceGroup,
		NewCalloutBanner("Deterministic hash assignment picks consistent voices per viewer without adding clutter to your manual Viewers list.", badgeSky),
	)

	rulesCard := NewSectionCard("Chat Rules (Global Defaults)", "Speaker formatting, spam protection, and mention behavior across all connected platforms", rulesContent)
	autoVoicesCard := NewSectionCard("Auto-Assigned Chatter Voices", "Deterministic voice pool assignment for returning viewers without manual overrides", autoVoicesContent)
	return rulesCard, autoVoicesCard
}

func (v *SettingsView) buildSafetyCard() *SectionCard {
	curHotkey := v.cfg.Safety.PanicHotkey
	if curHotkey == "" {
		curHotkey = "Ctrl+Shift+M"
	}
	parsedSpec, parseErr := ParseHotkey(curHotkey)
	if parseErr != nil {
		parsedSpec, _ = ParseHotkey("Ctrl+Shift+M")
	}

	hotkeyDisplay := widget.NewLabelWithStyle(
		fmt.Sprintf("System-Wide Panic Hotkey: %s (plus Esc when TownCrier window is focused)", parsedSpec.String()),
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)
	hotkeyDisplay.Wrapping = fyne.TextWrapWord

	var syncingHotkeyUI bool

	ctrlCheck := widget.NewCheck("Ctrl", nil)
	shiftCheck := widget.NewCheck("Shift", nil)
	altCheck := widget.NewCheck("Alt", nil)
	keySelect := widget.NewSelect(SupportedHotkeyKeys, nil)

	v.hotkeyCtrlCheck = ctrlCheck
	v.hotkeyShiftCheck = shiftCheck
	v.hotkeyAltCheck = altCheck
	v.hotkeyKeySelect = keySelect

	syncWidgetsFromSpec := func(spec HotkeySpec) {
		syncingHotkeyUI = true
		ctrlCheck.SetChecked(spec.Ctrl)
		shiftCheck.SetChecked(spec.Shift)
		altCheck.SetChecked(spec.Alt)
		keySelect.SetSelected(spec.Key)
		hotkeyDisplay.SetText(fmt.Sprintf("System-Wide Panic Hotkey: %s (plus Esc when TownCrier window is focused)", spec.String()))
		syncingHotkeyUI = false
	}

	applyNewHotkey := func(candidate string) {
		spec, err := ParseHotkey(candidate)
		if err != nil {
			v.setStatus("Warning: Invalid hotkey: " + err.Error())
			return
		}
		canonical := spec.String()
		v.updateConfig(func(c *config.Config) {
			c.Safety.PanicHotkey = canonical
		})
		syncWidgetsFromSpec(spec)
		if v.onHotkeyChanged != nil {
			if regErr := v.onHotkeyChanged(canonical); regErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Hotkey saved (%s), but OS registration failed: %v", canonical, regErr))
				return
			}
		}
		v.setStatus("Global Panic Mute hotkey set to " + canonical)
	}

	onComboChanged := func() {
		if v.initializing || syncingHotkeyUI {
			return
		}
		tempSpec := HotkeySpec{
			Ctrl:  ctrlCheck.Checked,
			Shift: shiftCheck.Checked,
			Alt:   altCheck.Checked,
			Key:   keySelect.Selected,
		}
		applyNewHotkey(tempSpec.String())
	}

	syncWidgetsFromSpec(parsedSpec)

	ctrlCheck.OnChanged = func(bool) { onComboChanged() }
	shiftCheck.OnChanged = func(bool) { onComboChanged() }
	altCheck.OnChanged = func(bool) { onComboChanged() }
	keySelect.OnChanged = func(string) { onComboChanged() }

	recordBtn := widget.NewButtonWithIcon("Record Keypress...", theme.MediaRecordIcon(), func() {
		v.showRecordHotkeyDialog(parsedSpec, func(recorded string) {
			applyNewHotkey(recorded)
		})
	})
	v.hotkeyRecordBtn = recordBtn

	resetHotkeyBtn := widget.NewButtonWithIcon("Reset Default", theme.ViewRefreshIcon(), func() {
		applyNewHotkey("Ctrl+Shift+M")
	})
	v.hotkeyResetBtn = resetHotkeyBtn

	hotkeyControlsRow := container.NewHBox(
		widget.NewLabel("Modifiers:"),
		ctrlCheck,
		shiftCheck,
		altCheck,
		widget.NewLabel("Key:"),
		keySelect,
		recordBtn,
		resetHotkeyBtn,
	)

	// --- System-Wide TTS Mode Toggle Hotkey ---
	curModeHotkey := v.cfg.Safety.ModeToggleHotkey
	if curModeHotkey == "" {
		curModeHotkey = config.DefaultModeToggleHotkey
	}
	parsedModeSpec, parseModeErr := ParseHotkey(curModeHotkey)
	if parseModeErr != nil {
		parsedModeSpec, _ = ParseHotkey(config.DefaultModeToggleHotkey)
	}

	modeHotkeyDisplay := widget.NewLabelWithStyle(
		fmt.Sprintf("System-Wide TTS Mode Toggle Hotkey: %s (cycles Always On → Auto-AFK → Always Off)", parsedModeSpec.String()),
		fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true},
	)
	modeHotkeyDisplay.Wrapping = fyne.TextWrapWord

	var syncingModeHotkeyUI bool

	modeCtrlCheck := widget.NewCheck("Ctrl", nil)
	modeShiftCheck := widget.NewCheck("Shift", nil)
	modeAltCheck := widget.NewCheck("Alt", nil)
	modeKeySelect := widget.NewSelect(SupportedHotkeyKeys, nil)

	v.modeHotkeyCtrlCheck = modeCtrlCheck
	v.modeHotkeyShiftCheck = modeShiftCheck
	v.modeHotkeyAltCheck = modeAltCheck
	v.modeHotkeyKeySelect = modeKeySelect

	syncModeWidgetsFromSpec := func(spec HotkeySpec) {
		syncingModeHotkeyUI = true
		modeCtrlCheck.SetChecked(spec.Ctrl)
		modeShiftCheck.SetChecked(spec.Shift)
		modeAltCheck.SetChecked(spec.Alt)
		modeKeySelect.SetSelected(spec.Key)
		modeHotkeyDisplay.SetText(fmt.Sprintf("System-Wide TTS Mode Toggle Hotkey: %s (cycles Always On → Auto-AFK → Always Off)", spec.String()))
		syncingModeHotkeyUI = false
	}

	applyNewModeHotkey := func(candidate string) {
		spec, err := ParseHotkey(candidate)
		if err != nil {
			v.setStatus("Warning: Invalid mode toggle hotkey: " + err.Error())
			return
		}
		canonical := spec.String()
		v.updateConfig(func(c *config.Config) {
			c.Safety.ModeToggleHotkey = canonical
		})
		syncModeWidgetsFromSpec(spec)
		if v.onModeToggleHotkeyChanged != nil {
			if regErr := v.onModeToggleHotkeyChanged(canonical); regErr != nil {
				v.setStatus(fmt.Sprintf("Warning: Mode hotkey saved (%s), but OS registration failed: %v", canonical, regErr))
				return
			}
		}
		v.setStatus("Global TTS Mode Toggle hotkey set to " + canonical)
	}

	onModeComboChanged := func() {
		if v.initializing || syncingModeHotkeyUI {
			return
		}
		tempSpec := HotkeySpec{
			Ctrl:  modeCtrlCheck.Checked,
			Shift: modeShiftCheck.Checked,
			Alt:   modeAltCheck.Checked,
			Key:   modeKeySelect.Selected,
		}
		applyNewModeHotkey(tempSpec.String())
	}

	syncModeWidgetsFromSpec(parsedModeSpec)

	modeCtrlCheck.OnChanged = func(bool) { onModeComboChanged() }
	modeShiftCheck.OnChanged = func(bool) { onModeComboChanged() }
	modeAltCheck.OnChanged = func(bool) { onModeComboChanged() }
	modeKeySelect.OnChanged = func(string) { onModeComboChanged() }

	modeRecordBtn := widget.NewButtonWithIcon("Record Keypress...", theme.MediaRecordIcon(), func() {
		v.showRecordHotkeyDialog(parsedModeSpec, func(recorded string) {
			applyNewModeHotkey(recorded)
		})
	})
	v.modeHotkeyRecordBtn = modeRecordBtn

	modeResetHotkeyBtn := widget.NewButtonWithIcon("Reset Default", theme.ViewRefreshIcon(), func() {
		applyNewModeHotkey(config.DefaultModeToggleHotkey)
	})
	v.modeHotkeyResetBtn = modeResetHotkeyBtn

	modeHotkeyControlsRow := container.NewHBox(
		widget.NewLabel("Modifiers:"),
		modeCtrlCheck,
		modeShiftCheck,
		modeAltCheck,
		widget.NewLabel("Key:"),
		modeKeySelect,
		modeRecordBtn,
		modeResetHotkeyBtn,
	)

	wordListContainer := container.NewVBox()

	var refreshWords func()
	refreshWords = func() {
		wordListContainer.Objects = nil
		v.wordDeleteBtns = nil
		if len(v.cfg.Safety.BlockedWords) == 0 {
			wordListContainer.Add(widget.NewLabelWithStyle("No words currently blocked.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}))
		} else {
			for _, w := range v.cfg.Safety.BlockedWords {
				word := w
				delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
					v.updateConfig(func(c *config.Config) {
						var filtered []string
						for _, item := range c.Safety.BlockedWords {
							if item != word {
								filtered = append(filtered, item)
							}
						}
						c.Safety.BlockedWords = filtered
					})
					refreshWords()
					v.setStatus(fmt.Sprintf("Removed %q from blocklist.", word))
				})
				delBtn.Importance = widget.LowImportance
				if !v.ttsEnabled {
					delBtn.Disable()
				}
				v.wordDeleteBtns = append(v.wordDeleteBtns, delBtn)
				row := container.NewBorder(nil, nil, widget.NewLabel("• "+word), delBtn)
				wordListContainer.Add(row)
			}
		}
		wordListContainer.Refresh()
	}

	refreshWords()
	v.refreshWords = refreshWords

	newWordEntry := NewScrollPassEntry()
	newWordEntry.SetPlaceHolder("Enter word or pattern to block (e.g. slurs, bad words)")
	v.newWordEntry = newWordEntry

	addBtn := widget.NewButtonWithIcon("Block Word", theme.ContentAddIcon(), func() {
		text := strings.TrimSpace(newWordEntry.Text)
		if text == "" {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Safety.BlockedWords = append(c.Safety.BlockedWords, text)
		})
		newWordEntry.SetText("")
		refreshWords()
		v.setStatus(fmt.Sprintf("Added %q to blocklist.", text))
	})
	v.addWordBtn = addBtn

	addRow := container.NewBorder(nil, nil, nil, addBtn, newWordEntry)

	defaultBadWordsCheck := widget.NewCheck("Block Default Bad Words (built-in stream-safe profanity & slur list)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.Safety.BlockDefaultBadWords = b
		})
	})
	defaultBadWordsCheck.SetChecked(v.cfg.Safety.BlockDefaultBadWords)
	v.defaultBadWordsCheck = defaultBadWordsCheck

	cardContent := container.NewVBox(
		hotkeyDisplay,
		hotkeyControlsRow,
		widget.NewSeparator(),
		modeHotkeyDisplay,
		modeHotkeyControlsRow,
		widget.NewSeparator(),
		defaultBadWordsCheck,
		widget.NewLabel("Custom Blocked Words (masked with '***' before TTS):"),
		wordListContainer,
		addRow,
	)

	return NewSectionCard("Streamer Safety & Blocklist", "System-wide emergency hotkey and profanity filters", cardContent)
}

func (v *SettingsView) showRecordHotkeyDialog(initial HotkeySpec, onSave func(hotkey string)) {
	recCtrl := widget.NewCheck("Ctrl", nil)
	recCtrl.SetChecked(initial.Ctrl)
	recShift := widget.NewCheck("Shift", nil)
	recShift.SetChecked(initial.Shift)
	recAlt := widget.NewCheck("Alt", nil)
	recAlt.SetChecked(initial.Alt)

	capturedKey := initial.Key
	promptLabel := widget.NewLabelWithStyle(
		fmt.Sprintf("Press any key (A-Z, 0-9, F1-F12, Space...) — Current key: [%s]", capturedKey),
		fyne.TextAlignCenter,
		fyne.TextStyle{Bold: true},
	)

	prevTypedKey := v.window.Canvas().OnTypedKey()
	restoreHook := func() {
		v.window.Canvas().SetOnTypedKey(prevTypedKey)
	}

	v.window.Canvas().SetOnTypedKey(func(ke *fyne.KeyEvent) {
		if canonical, ok := CanonicalKeyFromFyne(ke.Name); ok {
			capturedKey = canonical
			// If a single character key was pressed with no modifiers checked, default to Ctrl+Shift
			if len(capturedKey) == 1 && !recCtrl.Checked && !recShift.Checked && !recAlt.Checked {
				recCtrl.SetChecked(true)
				recShift.SetChecked(true)
			}
			promptLabel.SetText(fmt.Sprintf("Captured Key: [%s]", capturedKey))
		}
	})

	modRow := container.NewHBox(widget.NewLabel("Modifiers:"), recCtrl, recShift, recAlt)
	content := container.NewVBox(
		modRow,
		promptLabel,
	)

	dialog.ShowCustomConfirm("Record Panic Hotkey", "Save Hotkey", "Cancel", content, func(confirmed bool) {
		restoreHook()
		if !confirmed {
			return
		}
		spec := HotkeySpec{
			Ctrl:  recCtrl.Checked,
			Shift: recShift.Checked,
			Alt:   recAlt.Checked,
			Key:   capturedKey,
		}
		onSave(spec.String())
	}, v.window)
}

func (v *SettingsView) buildBotsCard() *SectionCard {
	knownBotsCheck := widget.NewCheck("Ignore Known Stream Bots (Nightbot, StreamElements, Fossabot, etc.)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.Bots.IgnoreKnownBots = b
		})
	})
	knownBotsCheck.SetChecked(v.cfg.Bots.IgnoreKnownBots)
	v.knownBotsCheck = knownBotsCheck

	ignoreBroadcasterCheck := widget.NewCheck("Ignore Broadcaster / Streamer Self-Chat (skip reading your own chat messages aloud)", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.Bots.IgnoreBroadcaster = b
		})
	})
	ignoreBroadcasterCheck.SetChecked(v.cfg.Bots.IgnoreBroadcaster)
	v.ignoreBroadcasterCheck = ignoreBroadcasterCheck

	botListVersionText := func() string {
		if v.session != nil && v.session.Bots() != nil {
			return fmt.Sprintf("List v%d", v.session.Bots().Version())
		}
		return ""
	}
	botVersionLabel := widget.NewLabel(botListVersionText())

	autoUpdateBotsCheck := widget.NewCheck("Auto-update bot list from GitHub", func(b bool) {
		v.updateConfig(func(c *config.Config) {
			c.Bots.AutoUpdate = b
		})
		if b && v.session != nil {
			go func() {
				updated, ver, err := v.session.CheckKnownBotsUpdate(context.Background())
				fyne.Do(func() {
					botVersionLabel.SetText(botListVersionText())
					if err != nil {
						v.setStatus("Failed to check bot list updates.")
					} else if updated {
						v.setStatus(fmt.Sprintf("Updated known bots list to v%d.", ver))
					}
				})
			}()
		}
	})
	autoUpdateBotsCheck.SetChecked(v.cfg.Bots.AutoUpdate)
	v.autoUpdateBotsCheck = autoUpdateBotsCheck

	checkBotsNowBtn := widget.NewButtonWithIcon("Check Now", theme.ViewRefreshIcon(), func() {
		if v.session == nil {
			return
		}
		v.setStatus("Checking GitHub for known bots list updates...")
		go func() {
			updated, ver, err := v.session.CheckKnownBotsUpdate(context.Background())
			fyne.Do(func() {
				botVersionLabel.SetText(botListVersionText())
				switch {
				case err != nil:
					v.setStatus(fmt.Sprintf("Bot list update check failed: %v", err))
				case updated:
					v.setStatus(fmt.Sprintf("Updated known bots list to v%d.", ver))
				default:
					v.setStatus(fmt.Sprintf("Known bots list is up to date (v%d).", ver))
				}
			})
		}()
	})
	autoUpdateRow := container.NewBorder(nil, nil, nil, container.NewHBox(botVersionLabel, checkBotsNowBtn), autoUpdateBotsCheck)

	botListContainer := container.NewVBox()
	var refreshBots func()
	refreshBots = func() {
		v.currentConfig()
		botListContainer.Objects = nil
		if len(v.cfg.Bots.CustomBots) == 0 {
			botListContainer.Add(widget.NewLabelWithStyle("No custom bot accounts added.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}))
		} else {
			for i, botEntry := range v.cfg.Bots.CustomBots {
				idx := i
				plat, bName := bots.ParseCustomBotEntry(botEntry)
				display := bName
				if plat == "all" {
					display = bName + " (All Platforms)"
				} else {
					display = fmt.Sprintf("[%s] %s", plat, bName)
				}
				delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
					v.updateConfig(func(c *config.Config) {
						if idx >= 0 && idx < len(c.Bots.CustomBots) {
							c.Bots.CustomBots = append(c.Bots.CustomBots[:idx], c.Bots.CustomBots[idx+1:]...)
						}
					})
					refreshBots()
					v.setStatus(fmt.Sprintf("Removed %q from custom bots.", display))
				})
				row := container.NewBorder(nil, nil, nil, delBtn, widget.NewLabel(display))
				botListContainer.Add(row)
			}
		}
		botListContainer.Refresh()
	}
	refreshBots()
	v.refreshBots = refreshBots

	botPlatformSelect := widget.NewSelect([]string{"All Platforms", "Twitch", "YouTube", "Kick", "TikTok"}, nil)
	botPlatformSelect.SetSelected("All Platforms")

	newBotEntry := NewScrollPassEntry()
	newBotEntry.SetPlaceHolder("Enter custom bot username (e.g. mychannelbot)...")
	addBotBtn := widget.NewButtonWithIcon("Add Bot", theme.ContentAddIcon(), func() {
		plat := botPlatformSelect.Selected
		entry := bots.FormatCustomBotEntry(plat, newBotEntry.Text)
		if entry == "" {
			return
		}
		v.updateConfig(func(c *config.Config) {
			if !slices.Contains(c.Bots.CustomBots, entry) {
				c.Bots.CustomBots = append(c.Bots.CustomBots, entry)
			}
		})
		newBotEntry.SetText("")
		refreshBots()
		v.setStatus(fmt.Sprintf("Added %q to custom bots.", entry))
	})

	addRow := container.NewBorder(nil, nil, botPlatformSelect, addBotBtn, newBotEntry)

	cardContent := container.NewVBox(
		knownBotsCheck,
		autoUpdateRow,
		ignoreBroadcasterCheck,
		widget.NewSeparator(),
		widget.NewLabel("Custom Bot Usernames (ignored by TTS and hidden when 'Hide Bots' is active):"),
		botListContainer,
		addRow,
	)

	return NewSectionCard("Bot Filters", "Filter out automated stream bots and optionally skip your own broadcaster chat messages", cardContent)
}

// TranslationProviderOptions lists the selectable translation backends in the UI.
var TranslationProviderOptions = []string{
	"MyMemory Translated API (Free — Zero Setup, 5k–50k chars/day)",
	"Google Cloud Translation API v2 (Official API Key — 500k chars/mo Free)",
	"DeepL API Free / Pro (Official API Key — 500k chars/mo Free)",
	"LibreTranslate (Local / Self-Hosted)",
	"Local LLM (Ollama / OpenAI API)",
}

// FormatTranslationProviderOption converts a canonical provider identifier into its UI display label.
func FormatTranslationProviderOption(provider string) string {
	switch config.NormalizeTranslationProvider(provider) {
	case config.TranslationProviderGoogle:
		return "Google Cloud Translation API v2 (Official API Key — 500k chars/mo Free)"
	case config.TranslationProviderDeepL:
		return "DeepL API Free / Pro (Official API Key — 500k chars/mo Free)"
	case config.TranslationProviderLibreTranslate:
		return "LibreTranslate (Local / Self-Hosted)"
	case config.TranslationProviderOllama:
		return "Local LLM (Ollama / OpenAI API)"
	case config.TranslationProviderRemote:
		return "Remote Processing (LAN / Cloud)"
	default:
		return "MyMemory Translated API (Free — Zero Setup, 5k–50k chars/day)"
	}
}

// ParseTranslationProviderOption converts a UI display label back into its canonical provider identifier.
func ParseTranslationProviderOption(option string) string {
	switch option {
	case "Google Cloud Translation API v2 (Official API Key — 500k chars/mo Free)":
		return config.TranslationProviderGoogle
	case "DeepL API Free / Pro (Official API Key — 500k chars/mo Free)":
		return config.TranslationProviderDeepL
	case "LibreTranslate (Local / Self-Hosted)":
		return config.TranslationProviderLibreTranslate
	case "Local LLM (Ollama / OpenAI API)":
		return config.TranslationProviderOllama
	default:
		return config.TranslationProviderMyMemory
	}
}

// TranslationConfidenceOptions lists the selectable language detection sensitivity presets.
var TranslationConfidenceOptions = []string{
	"Strict (0.80 — High certainty only)",
	"Balanced (0.65 — Recommended)",
	"Aggressive (0.45 — Translate short phrases)",
}

// FormatTranslationConfidenceOption converts a numeric confidence threshold into its UI preset label.
func FormatTranslationConfidenceOption(val float64) string {
	norm := config.NormalizeTranslationMinConfidence(val)
	switch {
	case norm >= 0.75:
		return "Strict (0.80 — High certainty only)"
	case norm <= 0.55:
		return "Aggressive (0.45 — Translate short phrases)"
	default:
		return "Balanced (0.65 — Recommended)"
	}
}

// ParseTranslationConfidenceOption converts a UI preset label into its numeric confidence threshold.
func ParseTranslationConfidenceOption(option string) float64 {
	switch option {
	case "Strict (0.80 — High certainty only)":
		return 0.80
	case "Aggressive (0.45 — Translate short phrases)":
		return 0.45
	default:
		return 0.65
	}
}

// TranslationTargetLangOptions returns the selectable target language labels (`Name (code)`).
func TranslationTargetLangOptions() []string {
	opts := make([]string, 0, len(translate.TargetLanguages))
	for _, lang := range translate.TargetLanguages {
		opts = append(opts, fmt.Sprintf("%s (%s)", lang.Name, lang.Code))
	}
	return opts
}

// FormatTranslationTargetLangOption formats a canonical ISO-639-1 code into its UI dropdown label.
func FormatTranslationTargetLangOption(code string) string {
	norm := config.NormalizeTranslationTargetLang(code)
	for _, lang := range translate.TargetLanguages {
		if lang.Code == norm {
			return fmt.Sprintf("%s (%s)", lang.Name, lang.Code)
		}
	}
	return "English (en)"
}

// ParseTranslationTargetLangOption extracts the canonical ISO-639-1 code from a UI dropdown label.
func ParseTranslationTargetLangOption(option string) string {
	if openIdx := strings.LastIndex(option, "("); openIdx >= 0 {
		if closeIdx := strings.LastIndex(option, ")"); closeIdx > openIdx+1 {
			return config.NormalizeTranslationTargetLang(option[openIdx+1 : closeIdx])
		}
	}
	return config.NormalizeTranslationTargetLang(option)
}

const (
	TranslationRoutingOptionPriority   = "Priority Fallback (Top-to-Bottom — Default)"
	TranslationRoutingOptionRoundRobin = "Round-Robin Load Balancing"
)

// TranslationRoutingOptions lists the selectable multi-provider routing strategies.
var TranslationRoutingOptions = []string{
	TranslationRoutingOptionPriority,
	TranslationRoutingOptionRoundRobin,
}

// FormatTranslationRoutingOption converts a canonical routing mode into its UI display label.
func FormatTranslationRoutingOption(mode string) string {
	if config.NormalizeTranslationRoutingMode(mode) == config.TranslationRoutingRoundRobin {
		return TranslationRoutingOptionRoundRobin
	}
	return TranslationRoutingOptionPriority
}

// ParseTranslationRoutingOption converts a UI routing label into its canonical routing mode.
func ParseTranslationRoutingOption(option string) string {
	if option == TranslationRoutingOptionRoundRobin {
		return config.TranslationRoutingRoundRobin
	}
	return config.TranslationRoutingPriority
}

// TranslationProviderShortName returns a concise human-readable title for a translation provider node.
func TranslationProviderShortName(provider string) string {
	switch config.NormalizeTranslationProvider(provider) {
	case config.TranslationProviderGoogle:
		return "Google Cloud Translation v2"
	case config.TranslationProviderDeepL:
		return "DeepL API (Free / Pro)"
	case config.TranslationProviderLibreTranslate:
		return "LibreTranslate"
	case config.TranslationProviderOllama:
		return "Local LLM (Ollama / OpenAI)"
	case config.TranslationProviderRemote:
		return "Remote Processing (LAN / Cloud)"
	default:
		return "MyMemory Translated API (Free)"
	}
}

// FormatTranslationNodeStatus returns the SVG icon resource, compact status badge text, and detailed
// mouseover tooltip string for a translation provider node.
func FormatTranslationNodeStatus(entry config.TranslationProviderEntry, st translate.ProviderStatus, now time.Time) (fyne.Resource, string, string) {
	name := TranslationProviderShortName(entry.Provider)
	if !entry.Enabled {
		return resNodeDisabled,
			"Disabled",
			fmt.Sprintf("Node: %s — Disabled (Check the box to enable in routing chain)", name)
	}
	if st.InBackoff(now) {
		rem := max(st.CooldownUntil.Sub(now).Round(time.Second), time.Second)
		reason := strings.TrimSpace(st.LastError)
		if reason == "" {
			reason = "Rate limit or transient error"
		}
		tip := fmt.Sprintf("Warning: Backoff Reason: %s • %s (%s remaining, failure #%d • %d ok / %d failed)", reason, name, rem, st.ConsecutiveFail, st.SuccessCount, st.FailureCount)
		return resNodeBackoff, fmt.Sprintf("Backoff (%s)", rem), tip
	}
	badge := "Healthy (Ready)"
	if st.SuccessCount > 0 {
		badge = fmt.Sprintf("Healthy (%d ok, %dms)", st.SuccessCount, st.LastLatency.Milliseconds())
	}
	tip := fmt.Sprintf("Node: %s — Healthy (Ready) • Session: %d translated / %d failed", name, st.SuccessCount, st.FailureCount)
	if st.LastLatency > 0 {
		tip += fmt.Sprintf(" • Last Latency: %dms", st.LastLatency.Milliseconds())
	}
	if st.LastError != "" {
		tip += " • Last Error: " + st.LastError
	}
	return resNodeHealthy, badge, tip
}

// nodeDragHandle is a compact drag-and-drop grip ("≡") that reorders a provider node row when dragged vertically.
type nodeDragHandle struct {
	widget.Label
	onMove func(deltaSteps int)
	accumY float32
}

var (
	_ fyne.Draggable     = (*nodeDragHandle)(nil)
	_ desktop.Cursorable = (*nodeDragHandle)(nil)
)

func newNodeDragHandle(onMove func(deltaSteps int)) *nodeDragHandle {
	h := &nodeDragHandle{onMove: onMove}
	h.Text = "≡"
	h.Alignment = fyne.TextAlignCenter
	h.TextStyle = fyne.TextStyle{Bold: true}
	h.ExtendBaseWidget(h)
	return h
}

func (h *nodeDragHandle) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

func (h *nodeDragHandle) Dragged(ev *fyne.DragEvent) {
	if ev == nil || h.onMove == nil {
		return
	}
	h.accumY += ev.Dragged.DY
	const stepThreshold = 32.0
	if h.accumY <= -stepThreshold {
		h.accumY = 0
		h.onMove(-1)
	} else if h.accumY >= stepThreshold {
		h.accumY = 0
		h.onMove(1)
	}
}

func (h *nodeDragHandle) DragEnd() {
	h.accumY = 0
}

// FormatTranslationRateLimitSummary returns the dynamic rate limit & pricing guidance text for the active provider.
func FormatTranslationRateLimitSummary(provider string, hasAPIKey bool, hasEmail bool) string {
	switch config.NormalizeTranslationProvider(provider) {
	case config.TranslationProviderGoogle:
		base := "Rate Limits & 4-Step Setup (Google Cloud Translation Basic v2 — Official API Key Required):\n"
		if hasAPIKey {
			base = "Rate Limits & Pricing (Google Cloud Translation Basic v2 — Active API Key):\n"
		}
		return base +
			"• Why Basic (v2): Google's docs call v2 'Basic' and v3 'Advanced'. Basic (v2) accepts a simple API key and includes 500,000 FREE characters/month (~10,000 chat messages).\n" +
			"• 4-Step Console Setup: (1) Create/Select a GCP Project → (2) Enable Cloud Translation API → (3) Go to APIs & Services > Credentials > + Create Credentials > API key → (4) In IAM & Admin > Quotas, set 'v2 and v3 general model characters per day' to 15,000 to guarantee $0.00 overages."
	case config.TranslationProviderDeepL:
		return "Rate Limits & Pricing (DeepL API Free / Pro — Official API Key Required):\n" +
			"• Free Tier: 500,000 characters/month FREE (~10,000 chat messages) with a free DeepL developer key (ends in ':fx', hard-capped so you can never be charged overages).\n" +
			"• DeepL Pro: Unlimited pay-as-you-go volume."
	case config.TranslationProviderLibreTranslate:
		return "Rate Limits & Pricing (LibreTranslate):\n" +
			"• Local / Self-Hosted (http://localhost:5000): Unlimited messages, 100% offline & free.\n" +
			"• Public / Hosted Instances: Subject to the instance operator's rate limits (API key optional)."
	case config.TranslationProviderOllama:
		return "Rate Limits & Pricing (Local LLM / OpenAI-Compatible API):\n" +
			"• Local Ollama / LM Studio (http://localhost:11434): Unlimited messages, 100% offline & free on your GPU/CPU (recommended model: qwen2.5:3b).\n" +
			"• Hosted OpenAI-Compatible Endpoints: Subject to your provider's token rate limits and pricing."
	default:
		if hasEmail {
			return "Rate Limits & Pricing (MyMemory Translated API — 10x Email Quota Active):\n" +
				"• Free Quota: Up to 50,000 characters/day (~1,000 foreign chat messages/day) FREE.\n" +
				"• Official public REST API by Translated.net (no account signup, password, or credit card required)."
		}
		return "Rate Limits & Pricing (MyMemory Translated API — Default Zero-Setup Free Mode):\n" +
			"• Anonymous Free Quota: 5,000 characters/day (~100 foreign chat messages/day) with zero setup.\n" +
			"• 10x Free Upgrade: Enter your email address below to boost your free quota to 50,000 characters/day (~1,000 messages/day) with no signup or credit card."
	}
}

// TranslationProviderGuideURL returns the anchored URL on the TownCrier website for a provider's setup guide.
func TranslationProviderGuideURL(provider string) string {
	norm := config.NormalizeTranslationProvider(provider)
	return "https://mrpoundsign.com/TownCrier/translation-guides.html#" + norm
}

// TranslationProviderLinks returns the display text and URLs for getting an API key/setup guide and viewing the provider's Terms of Service.
func TranslationProviderLinks(provider string) (keyText, keyURL, tosText, tosURL string) {
	switch config.NormalizeTranslationProvider(provider) {
	case config.TranslationProviderGoogle:
		return "Open Google Cloud Credentials (Create API Key)",
			"https://console.cloud.google.com/apis/credentials",
			"Google Cloud Terms & Pricing",
			"https://cloud.google.com/terms/service-terms"
	case config.TranslationProviderDeepL:
		return "Get Free DeepL API Key (500k chars/mo)",
			"https://www.deepl.com/pro-api",
			"DeepL API Terms & Privacy Policy",
			"https://www.deepl.com/pro-license"
	case config.TranslationProviderLibreTranslate:
		return "LibreTranslate Self-Host Guide & API Keys",
			"https://github.com/LibreTranslate/LibreTranslate",
			"LibreTranslate Public Portal & Terms",
			"https://portal.libretranslate.com"
	case config.TranslationProviderOllama:
		return "Download Ollama & Local LLM Setup",
			"https://ollama.com/download",
			"Ollama Terms of Service & Privacy",
			"https://ollama.com/terms"
	default:
		return "MyMemory API & Free Quota Docs",
			"https://mymemory.translated.net/doc/usagelimits.php",
			"MyMemory Terms of Service & GDPR Privacy",
			"https://mymemory.translated.net/doc/terms.php"
	}
}

func (v *SettingsView) selectedTranslationProvider() string {
	if v.translationSelectedNode != "" {
		return config.NormalizeTranslationProvider(v.translationSelectedNode)
	}
	cfg := v.currentConfig()
	return config.NormalizeTranslationProvider(cfg.Translation.Provider)
}

func (v *SettingsView) providerEntryFor(provider string) config.TranslationProviderEntry {
	norm := config.NormalizeTranslationProvider(provider)
	cfg := v.currentConfig()
	tCfg := cfg.Translation
	config.NormalizeTranslationProviders(&tCfg)
	for _, p := range tCfg.Providers {
		if config.NormalizeTranslationProvider(p.Provider) == norm {
			return p
		}
	}
	return config.TranslationProviderEntry{Provider: norm}
}

func (v *SettingsView) updateProviderEntry(provider string, fn func(entry *config.TranslationProviderEntry)) {
	norm := config.NormalizeTranslationProvider(provider)
	v.updateConfig(func(c *config.Config) {
		config.NormalizeTranslationProviders(&c.Translation)
		for i := range c.Translation.Providers {
			if config.NormalizeTranslationProvider(c.Translation.Providers[i].Provider) == norm {
				fn(&c.Translation.Providers[i])
				if norm == config.TranslationProviderMyMemory {
					c.Translation.ContactEmail = c.Translation.Providers[i].ContactEmail
				}
				if c.Translation.Provider == norm {
					c.Translation.EndpointURL = c.Translation.Providers[i].EndpointURL
					c.Translation.Model = c.Translation.Providers[i].Model
				}
				break
			}
		}
	})
	if v.session != nil && v.session.Translator() != nil {
		v.session.Translator().ResetProviderBackoff(norm)
	}
}

func (v *SettingsView) syncTranslationProviderFields() {
	prov := v.selectedTranslationProvider()
	entry := v.providerEntryFor(prov)

	wasInit := v.initializing
	v.initializing = true
	if v.translationProviderSelect != nil {
		v.translationProviderSelect.SetSelected(FormatTranslationProviderOption(prov))
	}
	if v.translationEmailEntry != nil {
		v.translationEmailEntry.SetText(entry.ContactEmail)
	}
	if v.translationEndpointEntry != nil {
		v.translationEndpointEntry.SetText(entry.EndpointURL)
	}
	if v.translationModelEntry != nil {
		v.translationModelEntry.SetText(entry.Model)
	}
	var keyVal string
	if v.session != nil {
		keyVal = v.session.TranslationProviderAPIKey(prov)
	} else {
		keyVal = entry.APIKey
	}
	if v.translationAPIKeyEntry != nil {
		v.translationAPIKeyEntry.SetText(keyVal)
	}
	v.initializing = wasInit

	hasKey := strings.TrimSpace(keyVal) != ""
	hasEmail := strings.TrimSpace(entry.ContactEmail) != ""

	if v.translationLimitLabel != nil {
		v.translationLimitLabel.SetText(FormatTranslationRateLimitSummary(prov, hasKey, hasEmail))
	}

	if v.translationGuideLink != nil {
		v.translationGuideLink.SetText("Setup Guide (" + TranslationProviderShortName(prov) + ")")
		if u, err := url.Parse(TranslationProviderGuideURL(prov)); err == nil {
			v.translationGuideLink.SetURL(u)
		}
	}

	keyText, keyRawURL, tosText, tosRawURL := TranslationProviderLinks(prov)
	if v.translationKeyLink != nil {
		v.translationKeyLink.SetText(keyText)
		if u, err := url.Parse(keyRawURL); err == nil {
			v.translationKeyLink.SetURL(u)
		}
	}
	if v.translationTOSLink != nil {
		v.translationTOSLink.SetText(tosText)
		if u, err := url.Parse(tosRawURL); err == nil {
			v.translationTOSLink.SetURL(u)
		}
	}
	if v.translationQuotaLink != nil && v.translationQuotaSep != nil {
		if prov == config.TranslationProviderGoogle {
			v.translationQuotaSep.Show()
			v.translationQuotaLink.Show()
		} else {
			v.translationQuotaSep.Hide()
			v.translationQuotaLink.Hide()
		}
	}

	if v.translationEmailBox != nil {
		if prov == config.TranslationProviderMyMemory {
			v.translationEmailBox.Show()
		} else {
			v.translationEmailBox.Hide()
		}
	}

	if v.translationAPIKeyEntry != nil {
		switch prov {
		case config.TranslationProviderGoogle:
			v.translationAPIKeyEntry.SetPlaceHolder("Required — Enter Google Cloud Translation API v2 key (stored in OS Keyring)")
		case config.TranslationProviderDeepL:
			v.translationAPIKeyEntry.SetPlaceHolder("Required — Enter DeepL API Free (:fx) or Pro key (stored in OS Keyring)")
		default:
			v.translationAPIKeyEntry.SetPlaceHolder("Optional — Leave blank for free mode, or enter API key (stored in OS Keyring)")
		}
	}

	if v.translationEndpointBox != nil {
		switch prov {
		case config.TranslationProviderLibreTranslate:
			if v.translationEndpointEntry != nil {
				v.translationEndpointEntry.SetPlaceHolder(config.DefaultLibreTranslateURL)
			}
			v.translationEndpointBox.Show()
		case config.TranslationProviderOllama:
			if v.translationEndpointEntry != nil {
				v.translationEndpointEntry.SetPlaceHolder(config.DefaultOllamaURL)
			}
			v.translationEndpointBox.Show()
		default:
			v.translationEndpointBox.Hide()
		}
	}

	if v.translationModelBox != nil {
		if prov == config.TranslationProviderOllama {
			v.translationModelBox.Show()
		} else {
			v.translationModelBox.Hide()
		}
	}

	if v.translationConfigDrawer != nil {
		if v.translationSelectedNode != "" {
			v.translationConfigDrawer.Show()
		} else {
			v.translationConfigDrawer.Hide()
		}
	}

	if v.translationTestBtn != nil {
		if v.translationSelectedNode != "" {
			v.translationTestBtn.SetText("Test " + TranslationProviderShortName(v.translationSelectedNode))
		} else {
			v.translationTestBtn.SetText("Test Translation Chain")
		}
	}
}

func (v *SettingsView) showTranslationTooltip(obj fyne.CanvasObject, tip string, hovered bool) {
	defaultHoverMsg := "Hover over any node status icon or badge above to inspect live health, latency, and backoff reason."
	if v.translationNodeHoverLbl != nil {
		if hovered && tip != "" {
			v.translationNodeHoverLbl.SetText("" + tip)
			v.translationNodeHoverLbl.Show()
		} else {
			v.translationNodeHoverLbl.SetText(defaultHoverMsg)
			v.translationNodeHoverLbl.Hide()
		}
	}
	if !hovered || tip == "" {
		if v.translationTooltipBubble != nil {
			v.translationTooltipBubble.Hide()
			if v.window != nil && v.window.Canvas() != nil {
				v.window.Canvas().Refresh(v.translationTooltipBubble)
			}
		}
		return
	}
	if v.translationTooltipBubble == nil || v.translationTooltipText == nil || v.translationTooltipLayer == nil {
		return
	}
	shortTip := truncateTooltip(tip, 125)
	v.translationTooltipText.Text = shortTip
	v.translationTooltipText.Refresh()
	bubbleSize := v.translationTooltipBubble.MinSize()
	v.translationTooltipBubble.Resize(bubbleSize)

	appInstance := fyne.CurrentApp()
	if appInstance == nil || appInstance.Driver() == nil {
		return
	}
	objPos := appInstance.Driver().AbsolutePositionForObject(obj)
	layerPos := appInstance.Driver().AbsolutePositionForObject(v.translationTooltipLayer)
	relX := objPos.X - layerPos.X
	relY := objPos.Y - layerPos.Y

	layerWidth := v.translationTooltipLayer.Size().Width
	if layerWidth <= 0 && v.window != nil && v.window.Canvas() != nil {
		layerWidth = v.window.Canvas().Size().Width - 32
	}
	if layerWidth <= 0 {
		layerWidth = 880
	}

	x := max(relX-bubbleSize.Width+obj.Size().Width, float32(8))
	if x+bubbleSize.Width > layerWidth-8 {
		x = max(layerWidth-bubbleSize.Width-8, float32(8))
	}
	y := relY - bubbleSize.Height - 4
	if y < 4 {
		y = relY + obj.Size().Height + 4
	}
	v.translationTooltipBubble.Move(fyne.NewPos(x, y))
	v.translationTooltipBubble.Show()
	v.translationTooltipBubble.Refresh()
	if v.window != nil && v.window.Canvas() != nil {
		v.window.Canvas().Refresh(v.translationTooltipBubble)
	}
}

// FormatTestTranslationOutput formats the multi-line test result showing input, per-sentence cache/API resolution, and final output.
func FormatTestTranslationOutput(input, detName, detISO, tgtName, tgtLang, elapsedStr string, res translate.Result) string {
	srcLang := res.SourceLang
	if srcLang == "" || srcLang == "auto" {
		srcLang = detISO
	}
	srcName := translate.LanguageName(srcLang)
	if strings.TrimSpace(res.TranslatedText) == "" {
		hasIgnored := false
		for _, st := range res.Sentences {
			if st.SkippedIgnored {
				hasIgnored = true
				break
			}
		}
		if hasIgnored {
			return fmt.Sprintf(
				"Input — %s (%s): %q\nOutput — Ignored by translation phrase list (0 API characters used).",
				srcName, srcLang, input,
			)
		}
		return fmt.Sprintf(
			"Input — %s (%s): %q\nOutput — Already matches target language %s (%s) (short-circuited locally, 0 API characters used).",
			srcName, srcLang, input, tgtName, tgtLang,
		)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Input — %s (%s): %q\n", srcName, srcLang, input)

	for _, st := range res.Sentences {
		tier := "RAM"
		if st.PromotedToDisk {
			tier = "RAM + Disk"
		}
		provName := TranslationProviderShortName(st.Provider)
		switch {
		case st.FromCache && st.LiveTranslated != "":
			fmt.Fprintf(&b, "  • Sentence #%d [Cached (Hits: %d, %s) + Live API Verified via %s]:\n      Cached: %q | Live API: %q\n",
				st.Index, st.CacheHits, tier, provName, st.Translated, st.LiveTranslated)
		case st.FromCache:
			fmt.Fprintf(&b, "  • Sentence #%d [Cached — Hits: %d, %s (skipped API)]: %q → %q\n",
				st.Index, st.CacheHits, tier, st.Original, st.Translated)
		case st.SkippedIgnored:
			fmt.Fprintf(&b, "  • Sentence #%d [Skipped — Ignored phrase]: %q\n",
				st.Index, st.Original)
		case st.SkippedTarget:
			fmt.Fprintf(&b, "  • Sentence #%d [Skipped — Already %s (%s)]: %q\n",
				st.Index, tgtName, tgtLang, st.Original)
		default:
			fmt.Fprintf(&b, "  • Sentence #%d [Live API — %s, saved to %s cache (Hits: %d)]: %q → %q\n",
				st.Index, provName, tier, max(st.CacheHits, 1), st.Original, st.Translated)
		}
	}

	viaStr := elapsedStr
	if res.Provider != "" {
		viaStr = fmt.Sprintf("%s, %s", TranslationProviderShortName(res.Provider), elapsedStr)
	}
	fmt.Fprintf(&b, "Output — %s (%s) (%s): %q", tgtName, tgtLang, viaStr, res.TranslatedText)
	return b.String()
}

func (v *SettingsView) buildTranslationTab() fyne.CanvasObject {
	v.updateConfig(func(c *config.Config) {
		config.NormalizeTranslationProviders(&c.Translation)
	})
	cfg := v.currentConfig()

	v.translationTooltipBubble, v.translationTooltipText = buildTooltipBubble()
	v.translationTooltipLayer = container.NewWithoutLayout(v.translationTooltipBubble)

	v.translationTargetSelect = widget.NewSelect(TranslationTargetLangOptions(), func(selected string) {
		if v.initializing {
			return
		}
		code := ParseTranslationTargetLangOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.Translation.TargetLang = code
		})
		v.setStatus("Target translation language set to " + selected)
	})
	v.translationTargetSelect.SetSelected(FormatTranslationTargetLangOption(cfg.Translation.TargetLang))

	v.translationConfSelect = widget.NewSelect(TranslationConfidenceOptions, func(selected string) {
		if v.initializing {
			return
		}
		conf := ParseTranslationConfidenceOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.Translation.MinConfidence = conf
		})
		v.setStatus(fmt.Sprintf("Language detection sensitivity set to %.2f", conf))
	})
	v.translationConfSelect.SetSelected(FormatTranslationConfidenceOption(cfg.Translation.MinConfidence))

	makeFieldRow := func(label string, ctrl fyne.CanvasObject) *fyne.Container {
		lbl := widget.NewLabel(label)
		return container.NewBorder(nil, nil, container.NewGridWrap(fyne.NewSize(230, 36), lbl), nil, ctrl)
	}

	detectDesc := widget.NewLabelWithStyle(
		"Foreign chat messages are automatically detected in-process (<0.1ms) and split into sentences so repeated greetings, copypastas, and mixed-language messages resolve cached or target-language sentences locally at 0 API cost.",
		fyne.TextAlignLeading,
		fyne.TextStyle{Italic: true},
	)
	detectDesc.Wrapping = fyne.TextWrapWord

	v.translationCacheStatsLbl = widget.NewLabel("")
	v.translationRefreshCacheStats = func() {
		if v.translationCacheStatsLbl == nil {
			return
		}
		memCount, diskCount := 0, 0
		if v.session != nil {
			memCount, diskCount = v.session.TranslationCacheStats()
		}
		v.translationCacheStatsLbl.SetText(fmt.Sprintf("%d in RAM (L1) • %d promoted to Disk (L2, ≥2 hits)", memCount, diskCount))
	}
	v.translationClearCacheBtn = widget.NewButtonWithIcon("Clear Translation Cache", theme.DeleteIcon(), func() {
		if v.session != nil {
			_ = v.session.ClearTranslationCache()
		}
		if v.translationRefreshCacheStats != nil {
			v.translationRefreshCacheStats()
		}
		v.setStatus("Cleared RAM and Disk translation caches.")
	})
	v.translationClearCacheBtn.Importance = widget.MediumImportance
	v.translationRefreshCacheStats()
	cacheRow := makeFieldRow("Sentence Cache (Spam Protection):", container.NewBorder(nil, nil, nil, container.NewThemeOverride(v.translationClearCacheBtn, sharedDangerButtonTheme), v.translationCacheStatsLbl))

	ignoreDesc := widget.NewLabelWithStyle(
		"Phrases matching this list are never translated (case-insensitive, punctuation-insensitive, and stretched-letter tolerant so \"hiii nanaaa\" matches \"hi nana\"). Use parentheses for array expansion: (hi, hello) nana or (, hi, hey) nana.",
		fyne.TextAlignLeading,
		fyne.TextStyle{Italic: true},
	)
	ignoreDesc.Wrapping = fyne.TextWrapWord

	v.translationIgnoreListBox = container.NewVBox()
	v.translationIgnorePreviewLbl = widget.NewLabel("")
	v.translationIgnorePreviewLbl.Wrapping = fyne.TextWrapWord
	v.translationIgnorePreviewLbl.Hide()

	v.translationIgnoreRefresh = func() {
		if v.translationIgnoreListBox == nil {
			return
		}
		cur := v.currentConfig()
		phrases := cur.Translation.IgnorePhrases
		v.translationIgnoreListBox.Objects = nil
		if len(phrases) == 0 {
			emptyLbl := widget.NewLabelWithStyle("No ignored phrases configured.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
			v.translationIgnoreListBox.Add(container.NewThemeOverride(emptyLbl, sharedMutedTextTheme))
		} else {
			for _, pat := range phrases {
				pattern := pat
				delBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
					v.updateConfig(func(c *config.Config) {
						filtered := make([]string, 0, len(c.Translation.IgnorePhrases))
						for _, item := range c.Translation.IgnorePhrases {
							if !strings.EqualFold(strings.TrimSpace(item), strings.TrimSpace(pattern)) {
								filtered = append(filtered, item)
							}
						}
						c.Translation.IgnorePhrases = filtered
					})
					v.translationIgnoreRefresh()
					v.setStatus(fmt.Sprintf("Removed %q from ignored translation phrases.", pattern))
				})
				delBtn.Importance = widget.LowImportance

				expanded := translate.ExpandIgnorePhrase(pattern)
				var trailing fyne.CanvasObject = delBtn
				if len(expanded) > 1 {
					countLbl := widget.NewLabel(fmt.Sprintf("(%d phrases)", len(expanded)))
					trailing = container.NewHBox(container.NewThemeOverride(countLbl, sharedMutedTextTheme), delBtn)
				}
				row := container.NewBorder(nil, nil, widget.NewLabel("• "+pattern), trailing)
				v.translationIgnoreListBox.Add(row)
			}
		}
		v.translationIgnoreListBox.Refresh()
	}

	v.translationIgnoreEntry = NewScrollPassEntry()
	v.translationIgnoreEntry.SetPlaceHolder("e.g. (hi, hello) nana or nana")
	v.translationIgnoreEntry.OnChanged = func(text string) {
		if v.translationIgnorePreviewLbl == nil {
			return
		}
		expanded := translate.ExpandIgnorePhrase(text)
		if len(expanded) <= 1 {
			v.translationIgnorePreviewLbl.SetText("")
			v.translationIgnorePreviewLbl.Hide()
			return
		}
		limit := min(len(expanded), 6)
		quoted := make([]string, limit)
		for i := range limit {
			quoted[i] = fmt.Sprintf("%q", expanded[i])
		}
		suffix := ""
		if len(expanded) > limit {
			suffix = ", …"
		}
		v.translationIgnorePreviewLbl.SetText(fmt.Sprintf("Expands to %d phrases: %s%s", len(expanded), strings.Join(quoted, ", "), suffix))
		v.translationIgnorePreviewLbl.Show()
	}

	addIgnorePhrase := func() {
		text := strings.TrimSpace(v.translationIgnoreEntry.GetText())
		if text == "" {
			return
		}
		cur := v.currentConfig()
		for _, existing := range cur.Translation.IgnorePhrases {
			if strings.EqualFold(strings.TrimSpace(existing), text) {
				v.setStatus(fmt.Sprintf("%q is already in ignored translation phrases.", text))
				return
			}
		}
		v.updateConfig(func(c *config.Config) {
			c.Translation.IgnorePhrases = append(c.Translation.IgnorePhrases, text)
		})
		v.translationIgnoreEntry.SetText("")
		v.translationIgnoreRefresh()
		v.setStatus(fmt.Sprintf("Added %q to ignored translation phrases.", text))
	}
	v.translationIgnoreEntry.OnSubmitted = func(string) {
		addIgnorePhrase()
	}
	v.translationIgnoreAddBtn = widget.NewButtonWithIcon("Add Phrase", theme.ContentAddIcon(), addIgnorePhrase)
	v.translationIgnoreRefresh()

	ignoreAddRow := container.NewBorder(nil, nil, nil, v.translationIgnoreAddBtn, v.translationIgnoreEntry)

	v.translationChimeSummaryLbl = widget.NewLabel("Off")
	v.translationChimeSummaryLbl.Truncation = fyne.TextTruncateEllipsis
	editTransChimeBtn := widget.NewButton("Edit in Sounds & Alerts →", func() {
		v.openAudioDevicesTab(2)
	})
	editTransChimeBtn.Importance = widget.LowImportance

	v.chatTranslationLangCard = NewSectionCard(
		"Incoming Chat Translation (Target Language & Detection)",
		"Choose your chat target language and foreign-message detection sensitivity",
		container.NewVBox(
			detectDesc,
			makeFieldRow("Chat Target Language:", v.translationTargetSelect),
			makeFieldRow("Detection Sensitivity:", v.translationConfSelect),
			makeFieldRow("Translation Chime:", container.NewBorder(nil, nil, nil, editTransChimeBtn, container.NewThemeOverride(v.translationChimeSummaryLbl, sharedMutedTextTheme))),
			NewSubsectionHeader("Ignored Phrases (Never Translate)"),
			container.NewThemeOverride(ignoreDesc, sharedMutedTextTheme),
			ignoreAddRow,
			container.NewThemeOverride(v.translationIgnorePreviewLbl, sharedMutedTextTheme),
			v.translationIgnoreListBox,
		),
	)

	// --- Translation Notification Chime Controls (mounted in Audio & Devices -> Sounds & Alerts) ---
	v.translationChimeCheck = widget.NewCheck("Play 3-note notification chime before speaking translated messages", func(checked bool) {
		if v.initializing {
			return
		}
		v.updateConfig(func(c *config.Config) {
			c.Translation.PlayChimeBeforeSpeak = checked
		})
		v.refreshAudioSourceStrips()
	})
	v.translationChimeCheck.SetChecked(cfg.Translation.PlayChimeBeforeSpeak)

	chimeEntry := NewScrollPassEntry()
	chimeEntry.SetPlaceHolder("Built-in 3-note ascending chime")
	chimeEntry.SetText(cfg.Translation.ChimeSoundPath)
	chimeEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateConfig(func(c *config.Config) {
			c.Translation.ChimeSoundPath = trimmed
		})
		v.refreshAudioSourceStrips()
	}
	v.translationChimeEntry = chimeEntry

	chimeBrowseBtn := widget.NewButtonWithIcon("Browse...", theme.FolderOpenIcon(), func() {
		fd := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if err != nil {
				v.setStatus("Warning: Failed to open file: " + err.Error())
				return
			}
			if reader == nil {
				return
			}
			_ = reader.Close()
			chosen := reader.URI().Path()
			chimeEntry.SetText(chosen)
			v.setStatus("Custom translation chime set to " + chosen)
		}, v.window)
		fd.SetFilter(storage.NewExtensionFileFilter([]string{".wav", ".wave", ".mp3"}))
		fd.Show()
	})
	v.translationChimeBrowseBtn = chimeBrowseBtn

	chimeClearBtn := widget.NewButtonWithIcon("Use Built-in 3-Note Chime", theme.ContentClearIcon(), func() {
		chimeEntry.SetText("")
		v.setStatus("Reset translation sound to built-in 3-note harmonic chime.")
	})
	v.translationChimeClearBtn = chimeClearBtn

	chimeTestBtn := widget.NewButtonWithIcon("Test Sound", theme.MediaPlayIcon(), func() {
		go func() {
			var err error
			if v.session != nil {
				err = v.session.PlayTranslationChime()
			} else if v.player != nil {
				cache := audio.NewAlertSoundCache()
				samples, rate, loadErr := cache.ResolveTranslationChime(strings.TrimSpace(chimeEntry.Text))
				if loadErr != nil {
					err = loadErr
				} else {
					err = v.player.Play(samples, rate)
				}
			}
			if err != nil {
				v.setStatus("Warning: Translation chime error: " + err.Error())
			} else {
				v.setStatus("Played 3-note translation notification chime preview.")
			}
		}()
	})
	v.translationChimeTestBtn = chimeTestBtn

	chimeBtns := container.NewHBox(chimeBrowseBtn, chimeClearBtn, chimeTestBtn)
	_ = chimeBtns

	// --- Multi-Provider Routing Mode & Reorderable Node List ---
	v.translationRoutingSelect = widget.NewSelect(TranslationRoutingOptions, func(selected string) {
		if v.initializing {
			return
		}
		mode := ParseTranslationRoutingOption(selected)
		v.updateConfig(func(c *config.Config) {
			c.Translation.RoutingMode = mode
		})
		v.setStatus("Translation routing mode set to " + selected)
	})
	v.translationRoutingSelect.SetSelected(FormatTranslationRoutingOption(cfg.Translation.RoutingMode))

	v.translationChainDesc = widget.NewLabel("")
	v.translationChainDesc.Wrapping = fyne.TextWrapWord

	v.translationNodesBox = container.NewVBox()
	defaultHoverMsg := ""
	v.translationNodeHoverLbl = widget.NewLabel(defaultHoverMsg)
	v.translationNodeHoverLbl.Wrapping = fyne.TextWrapWord
	v.translationNodeHoverLbl.Hide()

	moveNode := func(fromIdx, delta int) {
		cur := v.currentConfig()
		tCfg := cur.Translation
		config.NormalizeTranslationProviders(&tCfg)
		toIdx := fromIdx + delta
		if fromIdx < 0 || fromIdx >= len(tCfg.Providers) || toIdx < 0 || toIdx >= len(tCfg.Providers) {
			return
		}
		v.updateConfig(func(c *config.Config) {
			config.NormalizeTranslationProviders(&c.Translation)
			c.Translation.Providers[fromIdx], c.Translation.Providers[toIdx] = c.Translation.Providers[toIdx], c.Translation.Providers[fromIdx]
			for _, p := range c.Translation.Providers {
				if p.Enabled {
					c.Translation.Provider = p.Provider
					break
				}
			}
		})
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
	}

	v.translationRefreshNodes = func() {
		if v.translationNodesBox == nil {
			return
		}
		cur := v.currentConfig()
		tCfg := cur.Translation
		config.NormalizeTranslationProviders(&tCfg)

		var statuses map[string]translate.ProviderStatus
		if v.session != nil && v.session.Translator() != nil {
			statuses = v.session.Translator().ProviderStatuses()
		}
		now := time.Now()
		v.translationNodesBox.Objects = nil

		remoteActive := cur.EffectiveRemoteTranslateEnabled()
		if v.translationChainDesc != nil {
			switch {
			case remoteActive && cur.Remote.FallbackToLocal:
				v.translationChainDesc.SetText("Remote LAN worker runs first as Primary; enabled providers below act as fallback on errors (15s–1h exponential backoff). Drag '≡' or use ▲/▼ to reorder fallbacks.")
			case remoteActive && !cur.Remote.FallbackToLocal:
				v.translationChainDesc.SetText("Remote LAN worker runs strictly as Primary (local fallback is disabled in Remote Processing; providers below are bypassed).")
			default:
				v.translationChainDesc.SetText("Falls through on HTTP 429, quota, or offline errors (15s–1h exponential backoff). Drag '≡' or use ▲/▼ to reorder.")
			}
		}

		if remoteActive {
			host := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(cur.Remote.EndpointURL), "http://"), "https://")
			if host == "" {
				host = "unconfigured"
			}
			serverModel := ""
			remSt := statuses[translate.ProviderRemote]
			iconRes, badgeText, tipText := FormatTranslationNodeStatus(config.TranslationProviderEntry{
				Provider: config.TranslationProviderRemote,
				Enabled:  true,
			}, remSt, now)
			statusTone := badgeEmerald
			switch {
			case remSt.InBackoff(now):
				statusTone = badgeAmber
			case v.session != nil && v.session.RemoteClient() != nil:
				if conn, info, lastErr := v.session.RemoteClient().Status(); !conn {
					iconRes = resNodeBackoff
					badgeText = "Offline"
					statusTone = badgeAmber
					tipText = fmt.Sprintf("Node: Remote Processing (%s) — Offline (%s)", host, firstNonEmpty(lastErr, "disconnected"))
				} else {
					serverModel = strings.TrimSpace(info.TranslateModel)
				}
			default:
				badgeText = "Connecting..."
				statusTone = badgeSky
			}
			model := firstNonEmpty(serverModel, "server-configured model")

			remHoverIcon := &hoverIconWidget{
				res:     iconRes,
				minSize: fyne.NewSize(20, 20),
				tooltip: tipText,
				onHover: v.showTranslationTooltip,
			}
			remHoverIcon.ExtendBaseWidget(remHoverIcon)

			fill, border, fg := badgeToneColors(statusTone)
			remBadgeBg := canvas.NewRectangle(fill)
			remBadgeBg.CornerRadius = 10
			remBadgeBg.StrokeColor = border
			remBadgeBg.StrokeWidth = 1
			remBadgeLbl := canvas.NewText(badgeText, fg)
			remBadgeLbl.TextStyle = fyne.TextStyle{Bold: true}
			remBadgeLbl.TextSize = 12.5
			remBadgePill := container.NewCenter(container.NewStack(remBadgeBg, newPaddingBox(10, 4, 10, 4, remBadgeLbl)))

			v.remoteUIMu.Lock()
			v.translationRemoteBadgeBg = remBadgeBg
			v.translationRemoteBadgeLbl = remBadgeLbl
			v.remoteUIMu.Unlock()

			remRight := []fyne.CanvasObject{remHoverIcon, remBadgePill}
			if remSt.InBackoff(now) {
				resetRemBtn := widget.NewButtonWithIcon("Reset", theme.ViewRefreshIcon(), func() {
					if v.session != nil && v.session.Translator() != nil {
						v.session.Translator().ResetProviderBackoff(translate.ProviderRemote)
					}
					if v.translationRefreshNodes != nil {
						v.translationRefreshNodes()
					}
					v.setStatus("Cleared backoff cooldown for Remote Processing (LAN / Cloud)")
				})
				remRight = append(remRight, resetRemBtn)
			}
			remSettingsBtn := widget.NewButtonWithIcon("Remote Settings", theme.SettingsIcon(), func() {
				v.OpenRemoteProcessingTab()
			})
			remSettingsBtn.Importance = widget.LowImportance
			remRight = append(remRight, remSettingsBtn)

			remLeft := container.NewHBox(
				NewBadgePill("Primary", badgeEmerald),
				newOriginBadgePill(originRemote, "Remote"),
				widget.NewLabelWithStyle(fmt.Sprintf("Remote Processing (%s • %s)", host, model), fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			)
			v.translationNodesBox.Add(NewRowCard(container.NewBorder(nil, nil, remLeft, container.NewHBox(remRight...), widget.NewLabel(""))))
		} else {
			v.remoteUIMu.Lock()
			v.translationRemoteBadgeBg = nil
			v.translationRemoteBadgeLbl = nil
			v.remoteUIMu.Unlock()
		}

		strictBypassed := remoteActive && !cur.Remote.FallbackToLocal
		if v.translationRoutingHeader != nil {
			if strictBypassed {
				v.translationRoutingHeader.Hide()
			} else {
				v.translationRoutingHeader.Show()
			}
		}
		if strictBypassed && v.translationSelectedNode != "" {
			v.translationSelectedNode = ""
			v.syncTranslationProviderFields()
		}
		if strictBypassed {
			noteLbl := widget.NewLabel("Local & cloud fallback providers are hidden because Offline Fallback is disabled in Remote Processing.")
			noteLbl.Wrapping = fyne.TextWrapWord
			v.translationNodesBox.Add(container.NewThemeOverride(noteLbl, sharedSubtleTextTheme))
			v.translationNodesBox.Refresh()
			return
		}
		for idx, entry := range tCfg.Providers {
			rowIdx := idx
			nodeEntry := entry
			prov := config.NormalizeTranslationProvider(nodeEntry.Provider)
			st := statuses[prov]

			iconRes, badgeText, tipText := FormatTranslationNodeStatus(nodeEntry, st, now)

			dragGrip := newNodeDragHandle(func(deltaSteps int) {
				if strictBypassed {
					return
				}
				moveNode(rowIdx, deltaSteps)
			})

			upBtn := widget.NewButtonWithIcon("", theme.MoveUpIcon(), func() {
				moveNode(rowIdx, -1)
			})
			upBtn.Importance = widget.LowImportance
			if rowIdx == 0 || strictBypassed {
				upBtn.Disable()
			}
			downBtn := widget.NewButtonWithIcon("", theme.MoveDownIcon(), func() {
				moveNode(rowIdx, 1)
			})
			downBtn.Importance = widget.LowImportance
			if rowIdx == len(tCfg.Providers)-1 || strictBypassed {
				downBtn.Disable()
			}

			rankTone := badgeSlate
			if !strictBypassed && nodeEntry.Enabled {
				rankTone = badgeSky
			}
			rankLbl := NewBadgePill(fmt.Sprintf("#%d", rowIdx+1), rankTone)

			enableChk := widget.NewCheck(TranslationProviderShortName(prov), func(checked bool) {
				v.updateProviderEntry(prov, func(e *config.TranslationProviderEntry) {
					e.Enabled = checked
				})
				if v.translationRefreshNodes != nil {
					v.translationRefreshNodes()
				}
			})
			enableChk.Checked = nodeEntry.Enabled
			if strictBypassed {
				enableChk.Disable()
			}

			hoverIcon := &hoverIconWidget{
				res:     iconRes,
				minSize: fyne.NewSize(20, 20),
				tooltip: tipText,
				onHover: v.showTranslationTooltip,
			}
			hoverIcon.ExtendBaseWidget(hoverIcon)

			statusTone := badgeSlate
			if strictBypassed {
				badgeText = "Bypassed (Remote Only)"
				statusTone = badgeSlate
			} else if nodeEntry.Enabled {
				if st.InBackoff(now) {
					statusTone = badgeAmber
				} else {
					statusTone = badgeEmerald
				}
			}

			isConfiguring := !strictBypassed && v.translationSelectedNode == prov
			cfgBtnLabel := "Configure"
			cfgBtnIcon := theme.SettingsIcon()
			cfgBtnImp := widget.MediumImportance
			if !nodeEntry.Enabled && !isConfiguring {
				cfgBtnImp = widget.LowImportance
			}
			if isConfiguring {
				cfgBtnLabel = "Done"
				cfgBtnIcon = theme.ConfirmIcon()
				cfgBtnImp = widget.HighImportance
			}
			cfgBtn := widget.NewButtonWithIcon(cfgBtnLabel, cfgBtnIcon, func() {
				if v.translationSelectedNode == prov {
					v.translationSelectedNode = ""
				} else {
					v.translationSelectedNode = prov
				}
				v.syncTranslationProviderFields()
				if v.translationRefreshNodes != nil {
					v.translationRefreshNodes()
				}
			})
			cfgBtn.Importance = cfgBtnImp
			if strictBypassed {
				cfgBtn.Disable()
			}

			originPill := newOriginBadgePill(originCloud, "Cloud")
			if prov == config.TranslationProviderOllama {
				originPill = newOriginBadgePill(originLocal, "Local")
			}

			rightControls := []fyne.CanvasObject{hoverIcon}
			if remoteActive && cur.Remote.FallbackToLocal && nodeEntry.Enabled {
				rightControls = append(rightControls, NewBadgePill("Offline Fallback", badgeAmber))
			}
			rightControls = append(rightControls, NewBadgePill(badgeText, statusTone))
			if !strictBypassed && st.InBackoff(now) {
				resetNodeBtn := widget.NewButtonWithIcon("Reset", theme.ViewRefreshIcon(), func() {
					if v.session != nil && v.session.Translator() != nil {
						v.session.Translator().ResetProviderBackoff(prov)
					}
					if v.translationRefreshNodes != nil {
						v.translationRefreshNodes()
					}
					v.setStatus("Cleared backoff cooldown for " + TranslationProviderShortName(prov))
				})
				rightControls = append(rightControls, resetNodeBtn)
			}
			rightControls = append(rightControls, cfgBtn)

			leftControls := container.NewHBox(
				container.NewGridWrap(fyne.NewSize(24, 32), dragGrip),
				newPaddingBox(0, 0, 4, 0, upBtn),
				newPaddingBox(0, 0, 4, 0, downBtn),
				rankLbl,
				originPill,
				enableChk,
			)
			row := NewRowCard(container.NewBorder(nil, nil, leftControls, container.NewHBox(rightControls...), widget.NewLabel("")))
			v.translationNodesBox.Add(row)
		}
		v.translationNodesBox.Refresh()
	}

	resetAllBtn := widget.NewButtonWithIcon("Reset All Backoffs", theme.ViewRefreshIcon(), func() {
		if v.session != nil && v.session.Translator() != nil {
			v.session.Translator().ResetAllBackoffs()
		}
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
		v.setStatus("Reset all translation provider backoff timers.")
	})

	routingHeader := container.NewBorder(
		nil,
		nil,
		container.NewGridWrap(fyne.NewSize(230, 36), widget.NewLabel("Routing & Failover Mode:")),
		resetAllBtn,
		v.translationRoutingSelect,
	)
	v.translationRoutingHeader = routingHeader

	// --- Collapsible Selected Provider Configuration Drawer ---
	v.translationLimitLabel = widget.NewLabel("")
	v.translationLimitLabel.Wrapping = fyne.TextWrapWord
	limitBannerRow := container.NewBorder(
		nil,
		nil,
		container.NewVBox(widget.NewIcon(theme.InfoIcon())),
		nil,
		v.translationLimitLabel,
	)

	v.translationGuideLink = widget.NewHyperlink("", nil)
	v.translationKeyLink = widget.NewHyperlink("", nil)
	v.translationTOSLink = widget.NewHyperlink("", nil)
	quotaURL, _ := url.Parse("https://console.cloud.google.com/iam-admin/quotas")
	v.translationQuotaLink = widget.NewHyperlink("Set $0 Daily Quota Cap (Prevent Overages)", quotaURL)
	v.translationQuotaSep = widget.NewLabel("•")
	linksRow := container.NewHBox(
		widget.NewIcon(theme.HelpIcon()),
		v.translationGuideLink,
		widget.NewLabel("•"),
		v.translationKeyLink,
		widget.NewLabel("•"),
		widget.NewIcon(theme.DocumentIcon()),
		v.translationTOSLink,
		v.translationQuotaSep,
		v.translationQuotaLink,
	)

	v.translationProviderSelect = widget.NewSelect(TranslationProviderOptions, func(selected string) {
		if v.initializing {
			return
		}
		prov := ParseTranslationProviderOption(selected)
		v.translationSelectedNode = prov
		v.syncTranslationProviderFields()
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
	})

	v.translationDoneConfigBtn = widget.NewButtonWithIcon("Done Configuring", theme.ConfirmIcon(), func() {
		v.translationSelectedNode = ""
		v.syncTranslationProviderFields()
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
	})
	v.translationDoneConfigBtn.Importance = widget.HighImportance

	configHeaderRow := makeFieldRow(
		"Configuring Provider Node:",
		container.NewBorder(nil, nil, nil, v.translationDoneConfigBtn, v.translationProviderSelect),
	)

	v.translationEmailEntry = NewScrollPassEntry()
	v.translationEmailEntry.SetPlaceHolder("Optional — Enter your email to boost free MyMemory quota 10x (50,000 chars/day, no signup)")
	v.translationEmailEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateProviderEntry(v.selectedTranslationProvider(), func(e *config.TranslationProviderEntry) {
			e.ContactEmail = trimmed
		})
		v.syncTranslationProviderFields()
	}
	v.translationEmailBox = makeFieldRow("Email (10x Free Quota):", v.translationEmailEntry)

	v.translationEndpointEntry = NewScrollPassEntry()
	v.translationEndpointEntry.SetPlaceHolder(config.DefaultLibreTranslateURL)
	v.translationEndpointEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateProviderEntry(v.selectedTranslationProvider(), func(e *config.TranslationProviderEntry) {
			e.EndpointURL = trimmed
		})
	}
	v.translationEndpointBox = makeFieldRow("Server Endpoint URL:", v.translationEndpointEntry)

	v.translationModelEntry = NewScrollPassEntry()
	v.translationModelEntry.SetPlaceHolder(config.DefaultOllamaModel + " (e.g. qwen2.5:3b, llama3.2:3b, gemma2:2b)")
	v.translationModelEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		v.updateProviderEntry(v.selectedTranslationProvider(), func(e *config.TranslationProviderEntry) {
			e.Model = trimmed
		})
	}
	v.translationModelBox = makeFieldRow("LLM Model Name:", v.translationModelEntry)

	v.translationAPIKeyEntry = NewScrollPassEntry()
	v.translationAPIKeyEntry.Password = true
	v.translationAPIKeyEntry.SetPlaceHolder("Optional — Leave blank for free zero-setup mode, or enter API key (stored in OS Keyring)")
	v.translationAPIKeyEntry.OnChanged = func(text string) {
		if v.initializing {
			return
		}
		trimmed := strings.TrimSpace(text)
		prov := v.selectedTranslationProvider()
		if v.session != nil {
			_ = v.session.SetTranslationProviderAPIKey(prov, trimmed)
		}
		v.updateProviderEntry(prov, func(e *config.TranslationProviderEntry) {
			e.APIKey = ""
		})
		v.syncTranslationProviderFields()
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
	}

	clearKeyBtn := widget.NewButtonWithIcon("Clear Key", theme.ContentClearIcon(), func() {
		prov := v.selectedTranslationProvider()
		v.translationAPIKeyEntry.SetText("")
		if v.session != nil {
			_ = v.session.SetTranslationProviderAPIKey(prov, "")
		}
		v.syncTranslationProviderFields()
		if v.translationRefreshNodes != nil {
			v.translationRefreshNodes()
		}
		v.setStatus("Cleared API key for " + TranslationProviderShortName(prov))
	})
	v.translationAPIKeyBox = makeFieldRow("API Key (OS Keyring):", container.NewBorder(nil, nil, nil, clearKeyBtn, v.translationAPIKeyEntry))

	v.translationConfigDrawer = container.NewVBox(
		widget.NewSeparator(),
		configHeaderRow,
		limitBannerRow,
		linksRow,
		widget.NewSeparator(),
		v.translationEmailBox,
		v.translationEndpointBox,
		v.translationModelBox,
		v.translationAPIKeyBox,
	)

	v.translationTestEntry = NewScrollPassEntry()
	v.translationTestEntry.SetPlaceHolder("Enter foreign text (single or multi-sentence) to test...")
	v.translationTestEntry.SetText("Hola amigos, este directo está increíble hoy!")

	v.translationTestResultLbl = widget.NewLabel("")
	v.translationTestResultLbl.Wrapping = fyne.TextWrapWord

	v.translationTestBtn = widget.NewButtonWithIcon("Test Translation Chain", theme.MediaPlayIcon(), func() {
		sample := strings.TrimSpace(v.translationTestEntry.GetText())
		if sample == "" {
			sample = "Hola amigos, este directo está increíble hoy!"
		}
		curCfg := v.currentConfig()
		targetLang := config.NormalizeTranslationTargetLang(curCfg.Translation.TargetLang)
		targetName := translate.LanguageName(targetLang)
		detectedISO := translate.DetectSourceLangWithOptions(sample, translate.DetectOptions{
			TargetLang:    targetLang,
			MinConfidence: curCfg.Translation.MinConfidence,
			IgnorePhrases: curCfg.Translation.IgnorePhrases,
		})
		detectedName := translate.LanguageName(detectedISO)
		targetProv := v.translationSelectedNode

		v.translationTestBtn.Disable()
		v.translationTestResultLbl.SetText(fmt.Sprintf("Detected Language: %s (%s) → Translating to %s (%s)...", detectedName, detectedISO, targetName, targetLang))

		go func(input, detISO, detName, tgtLang, tgtName, specificProv string) {
			var res translate.Result
			var elapsedStr string
			var err error
			if v.session != nil {
				r, dur, e := v.session.TestTranslationForProvider(context.Background(), specificProv, input)
				res = r
				elapsedStr = fmt.Sprintf("%dms", dur.Milliseconds())
				err = e
			} else {
				svc := translate.NewService()
				prov := v.selectedTranslationProvider()
				entry := v.providerEntryFor(prov)
				r, e := svc.TranslateChain(context.Background(), input, tgtLang, detISO, config.TranslationRoutingPriority, []translate.Options{
					{
						Provider:      prov,
						TargetLang:    tgtLang,
						SourceLang:    detISO,
						ContactEmail:  entry.ContactEmail,
						EndpointURL:   entry.EndpointURL,
						Model:         entry.Model,
						APIKey:        strings.TrimSpace(v.translationAPIKeyEntry.GetText()),
						IgnorePhrases: slices.Clone(curCfg.Translation.IgnorePhrases),
					},
				})
				res = r
				elapsedStr = "ok"
				err = e
			}
			fyne.Do(func() {
				v.translationTestBtn.Enable()
				if v.translationRefreshNodes != nil {
					v.translationRefreshNodes()
				}
				if v.translationRefreshCacheStats != nil {
					v.translationRefreshCacheStats()
				}
				if err != nil {
					msg := fmt.Sprintf("Warning: Input — %s (%s): %q\nError: %v", detName, detISO, input, err)
					v.translationTestResultLbl.SetText(msg)
					v.setStatus("Warning: Translation test failed: " + err.Error())
					return
				}
				outMsg := FormatTestTranslationOutput(input, detName, detISO, tgtName, tgtLang, elapsedStr, res)
				v.translationTestResultLbl.SetText(outMsg)
				v.setStatus("Translation test complete.")
			})
		}(sample, detectedISO, detectedName, targetLang, targetName, targetProv)
	})

	testRow := makeFieldRow("Test Sample Phrase:", container.NewBorder(nil, nil, nil, v.translationTestBtn, v.translationTestEntry))
	v.translationTestBtn.Importance = widget.HighImportance

	v.syncTranslationProviderFields()
	v.translationRefreshNodes()

	targetCode := config.NormalizeTranslationTargetLang(cfg.Translation.TargetLang)
	openTargetBtn := widget.NewButton(fmt.Sprintf("Target: %s →", translate.LanguageName(targetCode)), func() {
		if v.translationPanel != nil {
			v.translationPanel.ScrollTo(1)
		}
	})
	openTargetBtn.Importance = widget.MediumImportance

	providerCard := NewSectionCard(
		"Shared Translation Service (Providers, Failover & Cache)",
		"Shared by both Chat Translation and Voice Subtitles — click 'Configure' on any provider to edit API keys or local endpoints",
		container.NewVBox(
			NewSubsectionHeader("Routing & Provider Chain"),
			routingHeader,
			container.NewThemeOverride(v.translationChainDesc, sharedMutedTextTheme),
			v.translationNodesBox,
			v.translationNodeHoverLbl,
			v.translationConfigDrawer,
			NewSubsectionHeader("Cache & Diagnostics"),
			cacheRow,
			testRow,
			v.translationTestResultLbl,
		),
	)
	providerCard.SetHeaderRight(openTargetBtn)

	v.syncChatTranslationCardsVisibility()

	v.translationPanel = newPagedSectionPanel([]panelSection{
		{Label: "Providers & Cache", Target: container.NewVBox(v.buildRemoteModeBanner("translate"), providerCard)},
		{Label: "Target Language", Target: v.chatTranslationLangCard},
	})
	return container.NewStack(v.translationPanel.Root(), v.translationTooltipLayer)
}

func (v *SettingsView) syncChatTranslationCardsVisibility() {
	if v.chatTranslationLangCard != nil {
		if v.translationEnabled {
			v.chatTranslationLangCard.Show()
		} else {
			v.chatTranslationLangCard.Hide()
		}
	}
	if v.chatTranslationChimeCard != nil {
		if v.translationEnabled {
			v.chatTranslationChimeCard.Show()
		} else {
			v.chatTranslationChimeCard.Hide()
		}
	}
	if v.translationScrollBody != nil {
		v.translationScrollBody.Refresh()
	}
	if v.translationPanel != nil {
		v.translationPanel.SyncVisibility()
	}
	v.settingsSearchDirty = true
}
