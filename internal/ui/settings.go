package ui

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// Typed UIBus events owned by SettingsView.
type (
	settingsStatusEvent struct {
		target *SettingsView
		msg    string
	}
	settingsMicLevelEvent struct {
		target *SettingsView
	}
	settingsOBSStatusEvent struct {
		target *SettingsView
		status obs.ClientStatus
	}
	settingsSubtitlesPauseEvent struct {
		target *SettingsView
	}
	settingsMicMuteEvent struct {
		target *SettingsView
	}
	settingsPluginStatusEvent struct {
		target *SettingsView
	}
	settingsRemoteStatusEvent struct {
		target *SettingsView
	}
	settingsAudioFallbackEvent struct {
		target *SettingsView
		reason string
	}
	settingsTTSStateEvent struct {
		target  *SettingsView
		enabled bool
	}
	settingsTTSModeStateEvent struct {
		target         *SettingsView
		mode           string
		speakingActive bool
		userIdle       bool
	}
	settingsLoggingStateEvent struct {
		target  *SettingsView
		enabled bool
	}
	settingsRefreshVoicesEvent struct {
		target *SettingsView
	}
)

func (settingsStatusEvent) uiEvent()         {}
func (settingsMicLevelEvent) uiEvent()       {}
func (settingsOBSStatusEvent) uiEvent()      {}
func (settingsSubtitlesPauseEvent) uiEvent() {}
func (settingsMicMuteEvent) uiEvent()        {}
func (settingsPluginStatusEvent) uiEvent()   {}
func (settingsRemoteStatusEvent) uiEvent()   {}
func (settingsAudioFallbackEvent) uiEvent()  {}
func (settingsTTSStateEvent) uiEvent()       {}
func (settingsTTSModeStateEvent) uiEvent()   {}
func (settingsLoggingStateEvent) uiEvent()   {}
func (settingsRefreshVoicesEvent) uiEvent()  {}

func (settingsMicLevelEvent) CoalesceKey() string       { return "settings.mic_level" }
func (settingsOBSStatusEvent) CoalesceKey() string      { return "settings.obs_status" }
func (settingsSubtitlesPauseEvent) CoalesceKey() string { return "settings.subtitles_pause" }
func (settingsMicMuteEvent) CoalesceKey() string        { return "settings.mic_mute" }
func (settingsPluginStatusEvent) CoalesceKey() string   { return "settings.plugin_status" }
func (settingsRemoteStatusEvent) CoalesceKey() string   { return "settings.remote_status" }
func (settingsTTSStateEvent) CoalesceKey() string       { return "settings.tts_state" }
func (settingsTTSModeStateEvent) CoalesceKey() string   { return "settings.tts_mode_state" }
func (settingsLoggingStateEvent) CoalesceKey() string   { return "settings.logging_state" }
func (settingsRefreshVoicesEvent) CoalesceKey() string  { return "settings.refresh_voices" }

type remotePackItemData struct {
	spec     tts.ModelFamilySpec
	conn     bool
	hasState bool
	state    remote.ModelState
}

// SettingsView provides the UI controls for audio, TTS, and global rules configuration.
type pluginOverlayLinkRef struct {
	pathRoute string
	widgetID  string
	link      *widget.Hyperlink
}

type SettingsView struct {
	window      fyne.Window
	cfg         *config.Config
	player      audio.Player
	engine      tts.Engine
	session     *app.Session
	modelDir    string
	sttModelDir string

	bus               *UIBus
	ownBus            bool
	busSubscribed     bool
	busUnsubs         []func()
	tasks             *TaskRunner
	closed            atomic.Bool
	hiddenByLifecycle atomic.Bool
	trayHidden        bool
	viewActive        bool
	tabBuilders       map[*container.TabItem]func() fyne.CanvasObject
	tabBuilt          map[*container.TabItem]bool
	onPlatformBuilt   func(platform string)

	reloadSeq                 atomic.Uint64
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
	avatarCache               *AvatarCache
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
	ttsModeStatusDot                     *cachedSVGImage
	ttsModeStatusLabel                   *widget.Label
	ttsModeBadgeSlot                     *fyne.Container
	ttsModeBadgePill                     *StatusPill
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
	wsPluginOverlayLinks                 []pluginOverlayLinkRef
	wsEnabledCheck                       *widget.Check
	wsControlSection                     *fyne.Container
	wsNetSection                         *fyne.Container
	wsHostEntry                          *ScrollPassEntry
	wsPortEntry                          *ScrollPassEntry
	wsTokenEntry                         *ScrollPassEntry
	wsGenerateTokenBtn                   *widget.Button
	wsCopyTokenBtn                       *widget.Button
	wsStatusDot                          *cachedSVGImage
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
	wsListenCtrl                         *ListenHostControl
	wsListenSelect                       *widget.Select
	wsListenMap                          map[string]string
	wsCustomHostRow                      fyne.CanvasObject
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
	translationIgnoreKeyed               *KeyedContainer[string, string]
	translationIgnoreEmptyLbl            fyne.CanvasObject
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
	translationRemotePill                *StatusPill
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
	audioConsumerPills                   [5]*StatusPill
	extraOutputsKeyed                    *KeyedContainer[string, config.AudioOutputDef]
	extraOutputsEmptyLbl                 fyne.CanvasObject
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
	ttsRemotePacksKeyed                  *KeyedContainer[string, remotePackItemData]
	ttsRemotePacksEmptyLbl               *widget.Label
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
	remoteServerStatusDot                *cachedSVGImage
	remoteServerStatusLbl                *widget.Label
	remoteIdleInfoLbl                    *widget.Label
	remoteModelsListBox                  *fyne.Container
	remoteModelsKeyed                    *KeyedContainer[string, remote.ModelState]
	remoteModelsEmptyLbl                 *widget.Label
	remoteCheckUpdatesBtn                *widget.Button
	remoteApplyUpdatesBtn                *widget.Button
	remoteSyncModelsBtn                  *widget.Button
	remoteStatusUnsub                    func()
	remoteLastToken                      string
	remoteModelsSig                      string
	remoteModeBanners                    map[string]*remoteModeBanner

	// Voice Detection & Subtitles controls (internal/ui/voice_subtitles_tab.go)
	vsMicDeviceSelect       *widget.Select
	vsMicRefreshBtn         *widget.Button
	vsMicLevelBar           *LevelMeter
	vsSTTStatusDot          *cachedSVGImage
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
	return NewSettingsViewWithBus(w, cfg, player, engine, nil)
}

// NewSettingsViewWithBus constructs a SettingsView attached to a shared UIBus.
func NewSettingsViewWithBus(w fyne.Window, cfg *config.Config, player audio.Player, engine tts.Engine, bus *UIBus) *SettingsView {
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
	if testguard.Active() {
		defaultModelDir = ""
		defaultSTTModelDir = ""
	}
	v := &SettingsView{
		window:                w,
		cfg:                   cfg,
		player:                player,
		engine:                engine,
		bus:                   bus,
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
		tabBuilders:           make(map[*container.TabItem]func() fyne.CanvasObject),
		tabBuilt:              make(map[*container.TabItem]bool),
		viewActive:            true,
	}
	v.ensureBus()
	return v
}

// SetBus attaches a shared UIBus before Build() is called.
func (v *SettingsView) SetBus(bus *UIBus) {
	if bus == nil || v.bus == bus {
		return
	}
	v.unsubscribeBus()
	if v.tasks != nil {
		v.tasks.Close()
		v.tasks = nil
	}
	if v.ownBus && v.bus != nil {
		v.bus.Close()
		v.ownBus = false
	}
	v.bus = bus
	v.subscribeBusEvents()
}

// SetOnPlatformTabBuilt registers a callback invoked right after a lazy platform sub-tab is built.
func (v *SettingsView) SetOnPlatformTabBuilt(fn func(platform string)) {
	v.onPlatformBuilt = fn
}

// SetAvatarCache shares a UI AvatarCache with the Settings LogsView sub-tab.
func (v *SettingsView) SetAvatarCache(cache *AvatarCache) {
	if v == nil {
		return
	}
	v.avatarCache = cache
	if v.logsView != nil {
		v.logsView.SetAvatarCache(cache)
	}
}

func (v *SettingsView) ensureBus() *UIBus {
	if v.bus == nil {
		v.bus = NewUIBus()
		v.ownBus = true
	}
	if !v.busSubscribed {
		v.subscribeBusEvents()
	}
	return v.bus
}

func (v *SettingsView) ensureTasks() *TaskRunner {
	if v.tasks == nil {
		v.tasks = NewTaskRunner(context.Background(), v.ensureBus())
	}
	return v.tasks
}

func (v *SettingsView) subscribeBusEvents() {
	if v.bus == nil || v.busSubscribed {
		return
	}
	v.busSubscribed = true
	v.busUnsubs = append(v.busUnsubs, v.bus.SubscribeAll(func(ev UIEvent) {
		v.OnEvent(ev)
	}))
}

func (v *SettingsView) unsubscribeBus() {
	for _, unsub := range v.busUnsubs {
		if unsub != nil {
			unsub()
		}
	}
	v.busUnsubs = nil
	v.busSubscribed = false
}

// OnShow marks the Settings view visible and resumes live VU meter updates.
func (v *SettingsView) OnShow() {
	v.viewActive = true
	v.hiddenByLifecycle.Store(v.trayHidden)
	if !v.trayHidden {
		v.SyncFromConfig()
	}
}

// OnHide marks the Settings view hidden and pauses live VU meter updates.
func (v *SettingsView) OnHide() {
	v.viewActive = false
	v.hiddenByLifecycle.Store(true)
	v.DismissSearch()
}

// SetTrayHidden pauses visual updates (including mic VU meters) while minimized to the system tray.
func (v *SettingsView) SetTrayHidden(hidden bool) {
	v.trayHidden = hidden
	v.hiddenByLifecycle.Store(hidden || !v.viewActive)
}

// Dispose implements TabController.
func (v *SettingsView) Dispose() {
	v.Close()
}

// OnEvent handles typed UIBus events on the Fyne UI thread.
func (v *SettingsView) OnEvent(ev UIEvent) {
	if v.closed.Load() {
		return
	}
	switch e := ev.(type) {
	case settingsStatusEvent:
		if e.target != v {
			return
		}
		if v.statusLabel != nil {
			v.statusLabel.SetText(e.msg)
		}
		if v.onStatus != nil {
			v.onStatus(e.msg)
		}
	case settingsMicLevelEvent:
		if e.target != v {
			return
		}
		v.applyMicLevelUI()
	case settingsOBSStatusEvent:
		if e.target != v {
			return
		}
		v.refreshOBSMuteSyncStatus()
		if e.status.State == obs.StateConnected {
			v.refreshOBSMuteSourceOptions(false)
		}
	case settingsSubtitlesPauseEvent:
		if e.target != v {
			return
		}
		v.refreshOBSMuteSyncStatus()
	case settingsMicMuteEvent:
		if e.target != v {
			return
		}
		v.refreshMicMuteControls()
		v.refreshOBSMuteSyncStatus()
		v.updateMicGateStatusText(audio.MinCaptureDBFS, false)
		if v.session != nil && v.session.IsMicMuted() {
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
	case settingsPluginStatusEvent:
		if e.target != v {
			return
		}
		v.SyncPlatformTabVisibility()
		v.refreshWSStatusLabel()
		v.refreshAudioSourceStrips()
		if v.cfg != nil {
			v.syncMicGateEnablement(v.cfg.Audio.MicGateMode)
		}
		v.updateMicGateStatusText(audio.MinCaptureDBFS, v.micGateActive.Load())
		v.applyTTSStateUI(v.ttsEnabled)
	case settingsRemoteStatusEvent:
		if e.target != v {
			return
		}
		v.refreshRemoteStatusUI()
		v.refreshRemoteModeBanners()
	case settingsAudioFallbackEvent:
		if e.target != v {
			return
		}
		v.setStatus("Warning: Audio Alert: " + e.reason)
		if v.window != nil {
			dialog.ShowInformation("Audio Device Fallback", e.reason, v.window)
		}
	case settingsTTSStateEvent:
		if e.target != v {
			return
		}
		v.applyTTSStateUI(e.enabled)
	case settingsTTSModeStateEvent:
		if e.target != v {
			return
		}
		v.applyTTSModeStateUI(e.mode, e.speakingActive, e.userIdle)
	case settingsLoggingStateEvent:
		if e.target != v {
			return
		}
		v.applyLoggingStateUI(e.enabled)
	case settingsRefreshVoicesEvent:
		if e.target != v {
			return
		}
		v.applyRefreshVoicesUI()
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
	if v == nil || v.closed.Load() {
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
	v.wsIfaceEnumerator = fn
	v.wsLANIfaces = nil
}

// SetModelDir overrides the base TTS model directory (useful for tests or custom model paths).
func (v *SettingsView) SetModelDir(dir string) {
	v.modelDir = dir
}

// SetSTTModelDir overrides the base STT model directory (useful for tests or custom model paths).
func (v *SettingsView) SetSTTModelDir(dir string) {
	v.sttModelDir = dir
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
			if v.closed.Load() {
				return
			}
			v.ensureBus().Emit(settingsOBSStatusEvent{target: v, status: st})
		})
		s.AddOnSubtitlesPauseState(func() {
			if v.closed.Load() {
				return
			}
			v.ensureBus().Emit(settingsSubtitlesPauseEvent{target: v})
		})
		s.AddOnMicMuteState(func() {
			if v.closed.Load() {
				return
			}
			v.ensureBus().Emit(settingsMicMuteEvent{target: v})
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
		v.EnsureTabBuilt(v.remoteTabItem)
		v.subTabs.Select(v.remoteTabItem)
		v.applySelectedSettingsTab(v.remoteTabItem)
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
// Callers must run on the Fyne UI thread in production (serialized via UIBus.RunUI in headless tests).
func (v *SettingsView) SelectPlatformTab(platform string) {
	if v == nil {
		return
	}
	v.ensureBus().RunUI(func() {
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
			v.EnsureTabBuilt(target)
			found := slices.Contains(v.subTabs.Items, target)
			if !found {
				v.subTabs.Append(target)
			}
			v.subTabs.Select(target)
			v.applySelectedSettingsTab(v.subTabs.Selected())
		}
	})
}

// SelectPluginsTab switches the active Settings sub-tab to Plugins and refreshes plugin cards.
// Callers must run on the Fyne UI thread in production (serialized via UIBus.RunUI in headless tests).
func (v *SettingsView) SelectPluginsTab() {
	if v == nil {
		return
	}
	v.ensureBus().RunUI(func() {
		if v.subTabs == nil || v.pluginsTabItem == nil {
			return
		}
		v.SyncPlatformTabVisibility()
		v.EnsureTabBuilt(v.pluginsTabItem)
		if !slices.Contains(v.subTabs.Items, v.pluginsTabItem) {
			v.subTabs.Append(v.pluginsTabItem)
		}
		v.subTabs.Select(v.pluginsTabItem)
		v.applySelectedSettingsTab(v.subTabs.Selected())
		if v.pluginsTab != nil {
			v.pluginsTab.Refresh()
		}
	})
}

// SyncPlatformTabVisibility shows or hides platform sub-tabs in Settings based on enabled status.
func (v *SettingsView) SyncPlatformTabVisibility() {
	if v.subTabs == nil {
		return
	}
	cfg := v.readConfig()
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
	v.EnsureTabBuilt(v.audioDevicesTabItem)
	v.subTabs.Select(v.audioDevicesTabItem)
	v.applySelectedSettingsTab(v.audioDevicesTabItem)
	if v.audioDevicesPanel != nil && subIdx >= 0 {
		v.audioDevicesPanel.ScrollTo(subIdx)
	}
}

func (v *SettingsView) openSpeechRecognitionTab(subIdx int) {
	if v.subTabs == nil || v.speechRecTabItem == nil {
		return
	}
	v.SyncPlatformTabVisibility()
	v.EnsureTabBuilt(v.speechRecTabItem)
	v.subTabs.Select(v.speechRecTabItem)
	v.applySelectedSettingsTab(v.speechRecTabItem)
	if v.speechRecPanel != nil && subIdx >= 0 {
		v.speechRecPanel.ScrollTo(subIdx)
	}
}

// registerLazyTab registers a Settings sub-tab whose content is built on first selection.
func (v *SettingsView) registerLazyTab(item *container.TabItem, buildFn func() fyne.CanvasObject) {
	if item == nil {
		return
	}
	if v.tabBuilders == nil {
		v.tabBuilders = make(map[*container.TabItem]func() fyne.CanvasObject)
	}
	if v.tabBuilt == nil {
		v.tabBuilt = make(map[*container.TabItem]bool)
	}
	v.tabBuilders[item] = buildFn
}

// isTabBuilt reports whether the given Settings sub-tab has already constructed its widget tree.
func (v *SettingsView) isTabBuilt(item *container.TabItem) bool {
	if item == nil {
		return false
	}
	return item.Content != nil || v.tabBuilt[item]
}

// EnsureTabBuilt lazily constructs and wires the widget tree for item if not already built.
// Callers must run on the Fyne UI thread in production (serialized via UIBus.RunUI in headless tests).
func (v *SettingsView) EnsureTabBuilt(item *container.TabItem) bool {
	if v == nil || item == nil {
		return false
	}
	var built bool
	v.ensureBus().RunUI(func() {
		if v.tabBuilt[item] || item.Content != nil {
			return
		}
		builder := v.tabBuilders[item]
		if builder == nil {
			return
		}
		if liveCfg := v.currentConfig(); liveCfg != nil {
			v.cfg = liveCfg
		}
		prevInit := v.initializing
		v.initializing = true
		v.tabBuilt[item] = true
		content := builder()
		item.Content = content
		v.initializing = prevInit

		v.wirePanelBreadcrumbCallbacks()
		v.settingsSearchDirty = true
		built = true
	})
	return built
}

// EnsureAllTabsBuilt mounts every registered Settings sub-tab on demand (useful for tests & docshots).
func (v *SettingsView) EnsureAllTabsBuilt() {
	if v == nil {
		return
	}
	order := []*container.TabItem{
		v.audioDevicesTabItem,
		v.ttsTabItem,
		v.speechRecTabItem,
		v.voiceSubtitlesTabItem,
		v.rulesTabItem,
		v.translationTabItem,
		v.obsTabItem,
		v.logsTabItem,
		v.remoteTabItem,
		v.pluginsTabItem,
		v.twitchSettingsItem,
		v.youtubeSettingsItem,
		v.tiktokSettingsItem,
		v.kickSettingsItem,
	}
	for _, item := range order {
		v.EnsureTabBuilt(item)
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
			host := NewPluginTabHostWithBus(mgr, v.window, v.pluginSubImageCache, wv.pluginUUID, wv.pluginName, wv.desc.GetId(), v.setStatus, v.ensureBus())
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
	v.closed.Store(true)
	v.hiddenByLifecycle.Store(true)
	if v.tasks != nil {
		v.tasks.CloseWithTimeout(2 * time.Second)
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
	if v.voiceBlender != nil {
		v.voiceBlender.Close()
	}
	if v.twitchTab != nil {
		v.twitchTab.Close()
	}
	if v.youtubeTab != nil {
		v.youtubeTab.Close()
	}
	if v.tiktokTab != nil {
		v.tiktokTab.Close()
	}
	if v.kickTab != nil {
		v.kickTab.Close()
	}
	v.unsubscribeBus()
	if v.ownBus && v.bus != nil {
		v.bus.Close()
		v.ownBus = false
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
	if v.remoteStatusUnsub != nil {
		v.remoteStatusUnsub()
		v.remoteStatusUnsub = nil
	}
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
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Emit(settingsRefreshVoicesEvent{target: v})
}

func (v *SettingsView) applyRefreshVoicesUI() {
	cfg := v.readConfig()
	prevInit := v.initializing
	v.initializing = true
	defer func() { v.initializing = prevInit }()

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
	if v == nil || v.closed.Load() {
		return
	}
	v.ttsEnabled = enabled
	v.ensureBus().Emit(settingsTTSStateEvent{target: v, enabled: enabled})
}

func (v *SettingsView) applyTTSStateUI(enabled bool) {
	v.ttsEnabled = enabled
	if v.enableTTSCheck != nil && v.enableTTSCheck.Checked != enabled {
		prevInit := v.initializing
		v.initializing = true
		v.enableTTSCheck.SetChecked(enabled)
		v.initializing = prevInit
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
}

// SyncTTSModeState synchronizes the Settings TTS Output Mode controls and live status indicator.
func (v *SettingsView) SyncTTSModeState(mode string, speakingActive bool, userIdle bool) {
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Emit(settingsTTSModeStateEvent{
		target:         v,
		mode:           mode,
		speakingActive: speakingActive,
		userIdle:       userIdle,
	})
}

func (v *SettingsView) applyTTSModeStateUI(mode string, speakingActive bool, userIdle bool) {
	cfg := v.readConfig()
	prevInit := v.initializing
	v.initializing = true
	defer func() { v.initializing = prevInit }()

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
}

// SyncLoggingState synchronizes settings log retention controls with logging enabled state.
func (v *SettingsView) SyncLoggingState(enabled bool) {
	if v == nil || v.closed.Load() {
		return
	}
	v.loggingEnabled = enabled
	v.ensureBus().Emit(settingsLoggingStateEvent{target: v, enabled: enabled})
}

func (v *SettingsView) applyLoggingStateUI(enabled bool) {
	v.loggingEnabled = enabled
	if v.enableLogCheck != nil && v.enableLogCheck.Checked != enabled {
		prevInit := v.initializing
		v.initializing = true
		v.enableLogCheck.SetChecked(enabled)
		v.initializing = prevInit
	}
	if v.logsView != nil {
		v.logsView.SyncLoggingState(enabled)
	}
	v.syncLogsPageVisibility()
	v.SyncPlatformTabVisibility()
	v.RefreshGeneralSummary()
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
		v.remotePanel,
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
	v.cfg = v.currentConfig()
	prevInit := v.initializing
	v.initializing = true
	defer func() { v.initializing = prevInit }()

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
	if v.isTabBuilt(v.obsTabItem) {
		v.listLANInterfaces(true)
		v.refreshListenSelectOptions()
		v.refreshOverlayHostSelectOptions()
		v.refreshWSStatusLabel()
	}
	if v.isTabBuilt(v.twitchSettingsItem) && v.twitchTab != nil {
		v.twitchTab.SyncFromConfig()
	}
	if v.isTabBuilt(v.youtubeSettingsItem) && v.youtubeTab != nil {
		v.youtubeTab.SyncFromConfig()
	}
	if v.isTabBuilt(v.tiktokSettingsItem) && v.tiktokTab != nil {
		v.tiktokTab.SyncFromConfig()
	}
	if v.isTabBuilt(v.kickSettingsItem) && v.kickTab != nil {
		v.kickTab.SyncFromConfig()
	}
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
		v.logsView.SyncFromConfig()
	}
	v.syncRemoteControlsFromConfig()
	v.RefreshGeneralSummary()
}

func (v *SettingsView) setStatus(msg string) {
	if v == nil || v.closed.Load() {
		return
	}
	v.ensureBus().Emit(settingsStatusEvent{target: v, msg: msg})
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
// Only the General sub-tab builds eagerly; all other Settings sub-tabs mount lazily on first visit.
func (v *SettingsView) Build() fyne.CanvasObject {
	v.ensureBus()
	if liveCfg := v.currentConfig(); liveCfg != nil {
		v.cfg = liveCfg
		v.ttsEnabled = liveCfg.TTS.Enabled
		v.loggingEnabled = liveCfg.Logging.Enabled
		v.translationEnabled = liveCfg.Translation.Enabled
		v.voiceDetectionEnabled = liveCfg.EffectiveVoiceDetectionEnabled()
		v.voiceSubtitlesEnabled = liveCfg.EffectiveVoiceSubtitlesEnabled()
		v.prevModels = slices.Clone(liveCfg.TTS.EffectiveEnabledModels())
		v.prevPreset = liveCfg.TTS.Preset
		v.prevUseGPU = liveCfg.TTS.UseGPU
		v.prevComputeMode = liveCfg.TTS.EffectiveKokoroComputeMode()
	}
	v.initializing = true
	defer func() { v.initializing = false }()

	v.statusLabel = widget.NewLabelWithStyle("Ready.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	clear(v.tabBuilders)
	clear(v.tabBuilt)

	// Register device fallback listener if player is present
	if v.player != nil {
		v.player.SetFallbackListener(func(reason string) {
			if v.closed.Load() {
				return
			}
			v.ensureBus().Emit(settingsAudioFallbackEvent{target: v, reason: reason})
		})
	}

	// Build General tab eagerly (initial active Settings view).
	v.featuresCard = v.buildFeaturesCard()
	servicesCard := v.buildServicesCard()
	trayCard := v.buildTrayCard()
	displayCard := v.buildDisplayCard()
	summaryCard := v.buildGeneralSummaryCard()

	v.logsView = NewLogsViewWithBus(v.window, v.session, v.ensureBus())
	if v.avatarCache != nil {
		v.logsView.SetAvatarCache(v.avatarCache)
	}
	v.logsView.SetStatusHandler(v.setStatus)
	v.logsView.SetOnAssignVoice(v.onAssignVoice)
	v.logsView.SetOnChatScaleChanged(v.onChatScaleChanged)
	v.logsView.SetOnLogLayoutChanged(v.onLogLayoutChanged)
	v.logsView.SetOnLogStyleChanged(v.onLogStyleChanged)
	v.logsView.SetOnAnimateEmotesChanged(v.onAnimateEmotesChanged)

	v.generalPanel = newPagedSectionPanel([]panelSection{
		{Label: "Features & Services", Target: container.NewVBox(v.featuresCard, servicesCard, trayCard, newPaddingBox(0, 0, 0, 8, summaryCard))},
		{Label: "Display & Appearance", Target: container.NewVBox(displayCard, v.logsView.BuildChatDisplayCard(), v.logsView.BuildLogAppearanceCard())},
	})
	v.generalTabItem = container.NewTabItemWithIcon("General", theme.SettingsIcon(), v.generalPanel.Root())
	v.tabBuilt[v.generalTabItem] = true

	// Register all remaining built-in Settings sub-tabs lazily (mounted on first visit or search jump).
	v.audioDevicesTabItem = container.NewTabItemWithIcon("Audio & Devices", resTabAudioDevices, nil)
	v.registerLazyTab(v.audioDevicesTabItem, func() fyne.CanvasObject {
		v.audioCard = v.buildAudioInputOutputCards()
		v.spatialAudioCard = v.buildSpatialAudioCard()
		v.soundsAlertsCard = v.buildSoundsAlertsCard()
		v.vsOBSMuteCard = v.buildOBSMicMuteCard()
		v.audioDevicesPanel = newPagedSectionPanel([]panelSection{
			{Label: "Input", Target: container.NewVBox(v.audioInputCard, newPaddingBox(0, 6, 0, 0, v.vsOBSMuteCard))},
			{Label: "Output", Target: container.NewVBox(v.audioCard, newPaddingBox(0, 6, 0, 0, v.spatialAudioCard))},
			{Label: "Sounds & Alerts", Target: v.soundsAlertsCard},
		})
		v.refreshMicMuteControls()
		v.refreshAudioSourceStrips()
		return v.audioDevicesPanel.Root()
	})

	v.ttsTabItem = container.NewTabItemWithIcon("Text-to-Speech", theme.VolumeUpIcon(), nil)
	v.registerLazyTab(v.ttsTabItem, func() fyne.CanvasObject {
		v.globalVoiceCard = v.buildGlobalVoiceCard()
		v.ttsOutputModeCard = v.buildTTSOutputModeCard()
		v.micGateCard = v.buildMicGateCard()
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
		v.voiceBlender.SetBus(v.ensureBus())
		if !v.ttsEnabled {
			v.ttsOutputModeCard.Hide()
			v.globalVoiceCard.Hide()
			v.micGateCard.Hide()
		}
		v.ttsPanel = newPagedSectionPanel([]panelSection{
			{Label: "Voice & Output Mode", Target: container.NewVBox(v.buildRemoteModeBanner("tts"), v.globalVoiceCard, newPaddingBox(0, 4, 0, 0, v.ttsOutputModeCard))},
			{Label: "Mic Gate", Target: v.micGateCard},
			{Label: "Performance & Impact", Target: ttsHardwareCard},
			{Label: "Model Packs & Tuning", Target: ttsPacksCard},
			{Label: "Voice Blender", Target: v.voiceBlender.Root()},
		})
		v.refreshAudioSourceStrips()
		return v.ttsPanel.Root()
	})

	v.speechRecTabItem = container.NewTabItemWithIcon("Speech Recognition", resTabSpeechRec, nil)
	v.registerLazyTab(v.speechRecTabItem, func() fyne.CanvasObject {
		content := v.buildSpeechRecognitionTab()
		v.syncVoiceSubtitlesPageVisibility()
		v.refreshAudioSourceStrips()
		return content
	})

	v.voiceSubtitlesTabItem = container.NewTabItemWithIcon("Subtitles", resTabVoiceSubtitles, nil)
	v.registerLazyTab(v.voiceSubtitlesTabItem, func() fyne.CanvasObject {
		content := v.buildVoiceSubtitlesTab()
		v.syncVoiceSubtitlesPageVisibility()
		return content
	})

	v.rulesTabItem = container.NewTabItemWithIcon("Rules & Safety", resTabRulesSafety, nil)
	v.registerLazyTab(v.rulesTabItem, func() fyne.CanvasObject {
		rulesCard, voicesRulesCard := v.buildRulesCards()
		botsCard := v.buildBotsCard()
		safetyCard := v.buildSafetyCard()
		v.rulesPanel = newPagedSectionPanel([]panelSection{
			{Label: "Chat Rules", Target: rulesCard},
			{Label: "Auto-Voices", Target: voicesRulesCard},
			{Label: "Bot Filtering", Target: botsCard},
			{Label: "Safety & Hotkeys", Target: safetyCard},
		})
		v.refreshAudioSourceStrips()
		return v.rulesPanel.Root()
	})

	v.translationTabItem = container.NewTabItemWithIcon("Translation", resTabTranslation, nil)
	v.registerLazyTab(v.translationTabItem, func() fyne.CanvasObject {
		content := v.buildTranslationTab()
		v.syncChatTranslationCardsVisibility()
		v.refreshAudioSourceStrips()
		return content
	})

	v.obsTabItem = container.NewTabItemWithIcon("OBS & Overlays", resTabOverlays, nil)
	v.registerLazyTab(v.obsTabItem, func() fyne.CanvasObject {
		v.overlayCanvasEd = newOverlayCanvasEditor(v)
		v.overlayChatTTSEd = newChatTTSStyleEditor(v)
		v.overlaySubtitlesEd = newSubtitlesStyleEditor(v)
		v.overlayPluginEd = newPluginOverlayStyleEditor(v)
		v.wsControlCard, v.wsPluginOverlaysCard, v.wsAPICard = v.buildWSControlCards()
		v.obsPanel = newPagedSectionPanel([]panelSection{
			{Label: "Core Overlays", Target: v.wsControlCard},
			{Label: "Stream Deck & API", Target: v.wsAPICard},
		})
		return v.obsPanel.Root()
	})

	v.logsTabItem = container.NewTabItemWithIcon("Logs & Backups", resTabLogStorage, nil)
	v.registerLazyTab(v.logsTabItem, func() fyne.CanvasObject {
		backupCard, dataSafetyCard := v.buildBackupCards()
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
		return v.logsPanel.Root()
	})

	v.remoteTabItem = container.NewTabItemWithIcon("Remote Processing", theme.ComputerIcon(), nil)
	v.registerLazyTab(v.remoteTabItem, func() fyne.CanvasObject {
		return v.buildRemoteProcessingTab()
	})

	v.pluginsTabItem = container.NewTabItemWithIcon("Plugins", resTabPlugins, nil)
	v.registerLazyTab(v.pluginsTabItem, func() fyne.CanvasObject {
		v.pluginsTab = NewPluginsTabView(v.window, v.session, v.setStatus)
		v.pluginsTab.SetBus(v.ensureBus())
		v.pluginsTab.SetOnOpenTab(v.onPluginOpenTab)
		return v.pluginsTab.Build()
	})

	if v.twitchTab != nil {
		v.twitchSettingsItem = container.NewTabItemWithIcon("Twitch", resPlatformTwitch, nil)
		v.registerLazyTab(v.twitchSettingsItem, func() fyne.CanvasObject {
			content := v.twitchTab.Build()
			if v.onPlatformBuilt != nil {
				v.onPlatformBuilt("twitch")
			}
			return content
		})
	}
	if v.youtubeTab != nil {
		v.youtubeSettingsItem = container.NewTabItemWithIcon("YouTube", resPlatformYouTube, nil)
		v.registerLazyTab(v.youtubeSettingsItem, func() fyne.CanvasObject {
			content := v.youtubeTab.Build()
			if v.onPlatformBuilt != nil {
				v.onPlatformBuilt("youtube")
			}
			return content
		})
	}
	if v.tiktokTab != nil {
		v.tiktokSettingsItem = container.NewTabItemWithIcon("TikTok", resPlatformTikTok, nil)
		v.registerLazyTab(v.tiktokSettingsItem, func() fyne.CanvasObject {
			content := v.tiktokTab.Build()
			if v.onPlatformBuilt != nil {
				v.onPlatformBuilt("tiktok")
			}
			return content
		})
	}
	if v.kickTab != nil {
		v.kickSettingsItem = container.NewTabItemWithIcon("Kick", resPlatformKick, nil)
		v.registerLazyTab(v.kickSettingsItem, func() fyne.CanvasObject {
			content := v.kickTab.Build()
			if v.onPlatformBuilt != nil {
				v.onPlatformBuilt("kick")
			}
			return content
		})
	}

	v.wirePanelBreadcrumbCallbacks()
	v.subTabs = newSettingsTabModel(v.generalTabItem, v.audioDevicesTabItem, v.ttsTabItem, v.rulesTabItem, v.logsTabItem)
	sidebarRoot := v.buildSettingsSidebarRoot()
	if v.session != nil && v.session.PluginManager() != nil && v.pluginSubUnsub == nil {
		v.pluginSubUnsub = v.session.PluginManager().SubscribeStatusChange(func() {
			if v.closed.Load() {
				return
			}
			v.ensureBus().Emit(settingsPluginStatusEvent{target: v})
		})
	}
	if v.session != nil && v.remoteStatusUnsub == nil {
		v.remoteStatusUnsub = v.session.AddOnRemoteStatus(func(bool, remote.InfoResponse, string) {
			if v.closed.Load() {
				return
			}
			v.ensureBus().Emit(settingsRemoteStatusEvent{target: v})
		})
	}
	v.SyncPlatformTabVisibility()
	v.applyTTSStateUI(v.ttsEnabled)

	return sidebarRoot
}

