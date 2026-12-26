package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/phrase"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

// SetSTTModelDir overrides the directory where Silero VAD and Whisper models are stored (used in tests).
func (s *Session) SetSTTModelDir(dir string) {
	s.sttMu.Lock()
	s.sttModelDir = strings.TrimSpace(dir)
	s.sttMu.Unlock()
}

// STTModelDir returns the active directory where Silero VAD and Whisper models are stored.
func (s *Session) STTModelDir() string {
	s.sttMu.Lock()
	dir := s.sttModelDir
	s.sttMu.Unlock()
	if dir != "" {
		return dir
	}
	if testguard.Active() {
		return ""
	}
	return stt.DefaultSTTModelDir()
}

// SetSTTFactories overrides the STT engine and VAD segmenter constructors (used in headless unit tests).
func (s *Session) SetSTTFactories(
	engineFn func(family, baseDir string, numThreads int, useGPU bool) (stt.Engine, error),
	segFn func(cfg stt.SegmenterConfig) (stt.Segmenter, error),
) {
	s.sttMu.Lock()
	s.sttEngineFactory = engineFn
	s.sttSegFactory = segFn
	s.sttMu.Unlock()
}

// SetOnVoiceSubtitle registers a UI listener invoked whenever a voice subtitle event is emitted or cleared.
func (s *Session) SetOnVoiceSubtitle(fn func(ev ws.SubtitleEvent)) {
	s.sttMu.Lock()
	s.onVoiceSubtitle = fn
	s.sttMu.Unlock()
}

// SetOnSTTStatus registers the primary UI listener invoked when live speech detection, transcription state, or STT errors change.
func (s *Session) SetOnSTTStatus(fn func(speaking bool, transcribing bool, errText string)) {
	s.sttMu.Lock()
	s.onSTTStatus = fn
	s.sttMu.Unlock()
}

// AddOnSTTStatus appends an additional UI listener invoked on STT speaking/transcribing/error updates.
func (s *Session) AddOnSTTStatus(fn func(speaking bool, transcribing bool, errText string)) {
	if fn == nil {
		return
	}
	s.sttMu.Lock()
	s.extraSTTStatus = append(s.extraSTTStatus, fn)
	s.sttMu.Unlock()
}

func (s *Session) notifySTTStatus(errText string) {
	s.sttMu.Lock()
	primary := s.onSTTStatus
	extras := slices.Clone(s.extraSTTStatus)
	s.sttMu.Unlock()
	speaking := s.sttSpeaking.Load()
	transcribing := s.sttTranscribing.Load()
	if primary != nil {
		primary(speaking, transcribing, errText)
	}
	for _, fn := range extras {
		if fn != nil {
			fn(speaking, transcribing, errText)
		}
	}
}

const maxRecentVoiceTranscripts = 25

// AddOnVoiceTranscript appends a UI listener invoked whenever Whisper finishes transcribing an utterance
// (regardless of whether Voice Subtitles or Bot Voice Commands are enabled).
func (s *Session) AddOnVoiceTranscript(fn func(bot.VoiceTranscriptEvent)) {
	if fn == nil {
		return
	}
	s.sttMu.Lock()
	s.onVoiceTranscripts = append(s.onVoiceTranscripts, fn)
	s.sttMu.Unlock()
}

// RecentVoiceTranscripts returns a copy of the most recent Whisper transcripts (oldest-to-newest, max 25).
func (s *Session) RecentVoiceTranscripts() []bot.VoiceTranscriptEvent {
	s.sttMu.Lock()
	defer s.sttMu.Unlock()
	out := make([]bot.VoiceTranscriptEvent, len(s.recentVoiceTranscripts))
	for i, ev := range s.recentVoiceTranscripts {
		ev.Matches = slices.Clone(ev.Matches)
		out[i] = ev
	}
	return out
}

// ClearRecentVoiceTranscripts clears the in-memory Whisper live transcript history.
func (s *Session) ClearRecentVoiceTranscripts() {
	s.sttMu.Lock()
	s.recentVoiceTranscripts = nil
	s.sttMu.Unlock()
}

func (s *Session) recordAndNotifyVoiceTranscript(ev bot.VoiceTranscriptEvent) {
	evCopy := ev
	evCopy.Matches = slices.Clone(ev.Matches)
	s.sttMu.Lock()
	s.recentVoiceTranscripts = append(s.recentVoiceTranscripts, evCopy)
	if len(s.recentVoiceTranscripts) > maxRecentVoiceTranscripts {
		s.recentVoiceTranscripts = s.recentVoiceTranscripts[len(s.recentVoiceTranscripts)-maxRecentVoiceTranscripts:]
	}
	listeners := slices.Clone(s.onVoiceTranscripts)
	s.sttMu.Unlock()
	for _, fn := range listeners {
		if fn != nil {
			notifyCopy := ev
			notifyCopy.Matches = slices.Clone(ev.Matches)
			fn(notifyCopy)
		}
	}
}

// ActiveSTTProvider returns the active compute backend string of the loaded STT engine (or "" when unloaded).
func (s *Session) ActiveSTTProvider() string {
	s.sttMu.Lock()
	eng := s.sttEngine
	s.sttMu.Unlock()
	if eng == nil {
		return ""
	}
	return eng.Provider()
}

// LastSTTDecodeMs returns the decode latency in milliseconds of the most recent recognized utterance (or 0).
func (s *Session) LastSTTDecodeMs() int64 {
	return s.sttLastDecodeMs.Load()
}

// ReloadSTTEngine re-evaluates and loads the configured Silero VAD and Whisper model (e.g. after a model download completes).
func (s *Session) ReloadSTTEngine() {
	s.syncVoiceSubtitles(s.Config())
	s.syncMicMonitor(s.Config())
}

// IsMicMuted reports whether TownCrier's microphone input is currently muted app-wide (via OBS sync or manual toggle).
func (s *Session) IsMicMuted() bool {
	return s.micMuted.Load()
}

// IsOBSMicMuted reports whether the synced OBS audio input is currently muted.
func (s *Session) IsOBSMicMuted() bool {
	return s.obsMicMuted.Load()
}

// IsMicManualOverride reports whether the user manually overrode TownCrier's mic mute state relative to OBS.
func (s *Session) IsMicManualOverride() bool {
	return s.micManualOverride.Load()
}

// IsOBSSubtitlesMuted reports whether Voice Subtitles (CC) are currently paused due to OBS mic mute sync.
func (s *Session) IsOBSSubtitlesMuted() bool {
	return s.micMuted.Load() && s.obsMicMuted.Load()
}

// IsBotSubtitlesPaused reports whether Voice Subtitles (CC) were paused via a Bot Automation sub-action.
func (s *Session) IsBotSubtitlesPaused() bool {
	return s.botSubtitlesPaused.Load()
}

// IsVoiceSubtitlesPaused reports whether Voice Subtitles (CC) output is currently paused (by app-wide mic mute or Bot action).
func (s *Session) IsVoiceSubtitlesPaused() bool {
	return s.micMuted.Load() || s.botSubtitlesPaused.Load()
}

// AddOnMicMuteState registers a listener invoked whenever app-wide mic mute or OBS override state changes.
func (s *Session) AddOnMicMuteState(fn func()) {
	if fn == nil {
		return
	}
	s.sttMu.Lock()
	s.onMicMuteState = append(s.onMicMuteState, fn)
	s.sttMu.Unlock()
}

func (s *Session) notifyMicMuteState() {
	if s.closed.Load() {
		return
	}
	s.sttMu.Lock()
	listeners := slices.Clone(s.onMicMuteState)
	s.sttMu.Unlock()
	for _, fn := range listeners {
		if fn != nil {
			fn()
		}
	}
}

// SetMicMuted manually mutes or unmutes TownCrier's microphone across the entire app,
// allowing temporary overrides even while OBS Mic Mute Sync is active.
func (s *Session) SetMicMuted(muted bool) {
	s.micManualOverride.Store(muted != s.obsMicMuted.Load())
	s.applyEffectiveMicMute(muted)
}

// ToggleMicMuted toggles TownCrier's app-wide microphone mute state and returns the new muted state.
func (s *Session) ToggleMicMuted() bool {
	next := !s.IsMicMuted()
	s.SetMicMuted(next)
	return next
}

func (s *Session) applyEffectiveMicMute(muted bool) {
	wasSubPaused := s.IsVoiceSubtitlesPaused()
	prev := s.micMuted.Swap(muted)
	if muted && !prev {
		s.clearRecentSTTSpeech()
		s.sealSTTLogCoalescer(true)
	}
	if mon := s.MicMonitor(); mon != nil {
		mon.SetMuted(muted)
	}
	nowSubPaused := s.IsVoiceSubtitlesPaused()
	if (!wasSubPaused && nowSubPaused) || (muted && !prev) {
		s.onSubtitlesPausedTransition(false)
	} else if prev != muted {
		s.notifySubtitlesPauseState()
	}
	s.notifyMicMuteState()
}

// AddOnSubtitlesPauseState registers a listener invoked whenever runtime CC pause state changes.
func (s *Session) AddOnSubtitlesPauseState(fn func()) {
	if fn == nil {
		return
	}
	s.sttMu.Lock()
	s.onSubtitlesPauseState = append(s.onSubtitlesPauseState, fn)
	s.sttMu.Unlock()
}

func (s *Session) notifySubtitlesPauseState() {
	if s.closed.Load() {
		return
	}
	s.sttMu.Lock()
	listeners := slices.Clone(s.onSubtitlesPauseState)
	s.sttMu.Unlock()
	for _, fn := range listeners {
		if fn != nil {
			fn()
		}
	}
	s.notifySTTStatus("")
}

// ControlVoiceSubtitles pauses, resumes, toggles, or clears live Voice Subtitles (CC) at runtime without altering saved config.
func (s *Session) ControlVoiceSubtitles(operation string) error {
	switch strings.ToLower(strings.TrimSpace(operation)) {
	case "pause", "disable", "off":
		wasPaused := s.IsVoiceSubtitlesPaused()
		s.botSubtitlesPaused.Store(true)
		if !wasPaused {
			s.onSubtitlesPausedTransition(false)
		} else {
			s.notifySubtitlesPauseState()
		}
		return nil
	case "resume", "enable", "on":
		s.botSubtitlesPaused.Store(false)
		s.notifySubtitlesPauseState()
		return nil
	case "toggle", "":
		wasPaused := s.IsVoiceSubtitlesPaused()
		s.botSubtitlesPaused.Store(!s.botSubtitlesPaused.Load())
		if !wasPaused && s.IsVoiceSubtitlesPaused() {
			s.onSubtitlesPausedTransition(false)
		} else {
			s.notifySubtitlesPauseState()
		}
		return nil
	case "clear":
		s.ClearVoiceSubtitles()
		return nil
	default:
		return fmt.Errorf("unknown voice subtitles operation %q", operation)
	}
}

func (s *Session) onSubtitlesPausedTransition(muteAllMic bool) {
	s.sttUttGen.Add(1)
	cfg := s.Config()
	voiceCmdsActive := cfg != nil && cfg.EffectiveVoiceCommandsEnabled()

	s.sttMu.Lock()
	seg := s.sttSegmenter
	uttCh := s.sttUttCh
	partialCh := s.sttPartialCh
	var clearPartial bool
	if s.latestSubtitle != nil && s.latestSubtitle.IsPartial {
		s.latestSubtitle = nil
		clearPartial = true
	}
	subFn := s.onVoiceSubtitle
	s.sttMu.Unlock()

	if partialCh != nil {
		select {
		case <-partialCh:
		default:
		}
	}
	if muteAllMic || !voiceCmdsActive {
		if muteAllMic {
			s.clearRecentSTTSpeech()
			s.sealSTTLogCoalescer(false)
			s.drainSTTRefineCh()
		}
		if uttCh != nil {
		drainUtt:
			for {
				select {
				case <-uttCh:
				default:
					break drainUtt
				}
			}
		}
		if seg != nil {
			seg.Reset()
		}
		s.sttSpeaking.Store(false)
	}

	if s.sttOverlaySpeaking.Swap(false) && s.wsServer != nil {
		s.wsServer.BroadcastSubtitleEvent(ws.SubtitleEvent{
			Kind:      "speaking",
			Speaking:  false,
			Timestamp: time.Now().UTC(),
		})
	}
	if clearPartial {
		clearEv := ws.SubtitleEvent{
			Kind:      "clear",
			Timestamp: time.Now().UTC(),
		}
		if s.wsServer != nil {
			s.wsServer.BroadcastSubtitleEvent(clearEv)
		}
		if subFn != nil {
			subFn(clearEv)
		}
	}
	s.notifySubtitlesPauseState()
}

func (s *Session) applyOBSMuteTarget(muted bool) {
	s.obsMicMuted.Store(muted)
	s.micManualOverride.Store(false)
	s.applyEffectiveMicMute(muted)
}

func (s *Session) failOpenOBSMute() {
	prevObs := s.obsMicMuted.Swap(false)
	if !s.micManualOverride.Load() {
		if s.micMuted.Load() {
			s.applyEffectiveMicMute(false)
			return
		}
		if prevObs {
			s.notifyMicMuteState()
		}
		return
	}
	prevOv := false
	if !s.micMuted.Load() {
		prevOv = s.micManualOverride.Swap(false)
	}
	if prevObs || prevOv {
		s.notifyMicMuteState()
	}
}

func (s *Session) cancelOBSMuteSyncLocked() {
	if s.obsMuteSyncCancel != nil {
		s.obsMuteSyncCancel()
		s.obsMuteSyncCancel = nil
	}
}

func (s *Session) cancelOBSMuteSync() {
	s.obsMuteSyncMu.Lock()
	s.obsMuteSyncGen.Add(1)
	s.cancelOBSMuteSyncLocked()
	s.obsMuteSyncMu.Unlock()
}

func (s *Session) syncOBSMuteSync(cfg *config.Config) {
	s.syncOBSMuteSyncForce(cfg, false)
}

func (s *Session) syncOBSMuteSyncForce(cfg *config.Config, force bool) {
	s.obsMuteSyncMu.Lock()
	if cfg == nil || !cfg.EffectiveOBSMicMuteSyncEnabled() {
		s.cancelOBSMuteSyncLocked()
		s.obsMuteSyncGen.Add(1)
		s.lastOBSMuteSyncKey = ""
		s.failOpenOBSMute()
		s.obsMuteSyncMu.Unlock()
		return
	}
	input := cfg.EffectiveOBSMicMuteSyncInput()
	if input == "" {
		s.cancelOBSMuteSyncLocked()
		s.obsMuteSyncGen.Add(1)
		s.lastOBSMuteSyncKey = ""
		s.failOpenOBSMute()
		s.obsMuteSyncMu.Unlock()
		return
	}
	client := s.OBSClient()
	if client == nil || !client.IsConnected() {
		s.cancelOBSMuteSyncLocked()
		s.obsMuteSyncGen.Add(1)
		s.lastOBSMuteSyncKey = ""
		// Fail-open: default to open mic when OBS is disconnected.
		s.failOpenOBSMute()
		s.obsMuteSyncMu.Unlock()
		return
	}

	key := strings.ToLower(input)
	if !force && s.lastOBSMuteSyncKey == key {
		s.obsMuteSyncMu.Unlock()
		return
	}
	s.cancelOBSMuteSyncLocked()
	s.lastOBSMuteSyncKey = key
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	s.obsMuteSyncCancel = cancel
	gen := s.obsMuteSyncGen.Add(1)
	s.obsMuteSyncMu.Unlock()

	go func() {
		defer cancel()
		muted, err := client.GetInputMute(ctx, input)
		s.obsMuteSyncMu.Lock()
		if s.obsMuteSyncGen.Load() != gen || ctx.Err() != nil {
			s.obsMuteSyncMu.Unlock()
			return
		}
		if err != nil {
			// Fail-open if source is missing or query fails.
			s.failOpenOBSMute()
		} else {
			s.applyOBSMuteTarget(muted)
		}
		s.obsMuteSyncMu.Unlock()
	}()
}

func (s *Session) handleOBSStatusForVoiceSubtitles(st obs.ClientStatus) {
	if st.State == obs.StateConnected {
		s.syncOBSMuteSyncForce(s.Config(), true)
		return
	}
	s.obsMuteSyncMu.Lock()
	s.cancelOBSMuteSyncLocked()
	s.obsMuteSyncGen.Add(1)
	s.lastOBSMuteSyncKey = ""
	s.failOpenOBSMute()
	s.obsMuteSyncMu.Unlock()
}

func (s *Session) handleOBSEventForVoiceSubtitles(ev obs.Event) {
	cfg := s.Config()
	if cfg == nil || !cfg.EffectiveOBSMicMuteSyncEnabled() {
		return
	}
	target := cfg.EffectiveOBSMicMuteSyncInput()
	if target == "" {
		return
	}
	switch ev.Type {
	case "InputMuteStateChanged":
		inputName, _ := ev.Data["inputName"].(string)
		if !strings.EqualFold(strings.TrimSpace(inputName), target) {
			return
		}
		muted, _ := ev.Data["inputMuted"].(bool)
		s.obsMuteSyncMu.Lock()
		s.cancelOBSMuteSyncLocked()
		s.obsMuteSyncGen.Add(1)
		s.applyOBSMuteTarget(muted)
		s.obsMuteSyncMu.Unlock()
	case "InputNameChanged":
		oldName, _ := ev.Data["oldInputName"].(string)
		newName, _ := ev.Data["inputName"].(string)
		newName = strings.TrimSpace(newName)
		if newName != "" && strings.EqualFold(strings.TrimSpace(oldName), target) && !strings.EqualFold(target, newName) {
			s.obsMuteSyncMu.Lock()
			s.lastOBSMuteSyncKey = strings.ToLower(newName)
			s.obsMuteSyncMu.Unlock()
			go func(expectedOld, next string) {
				_ = s.UpdateConfig(func(c *config.Config) {
					if strings.EqualFold(c.EffectiveOBSMicMuteSyncInput(), expectedOld) {
						c.Audio.OBSMicMuteSyncInput = next
						c.VoiceSubtitles.OBSMuteSyncInput = ""
					}
				})
			}(target, newName)
		}
	case "InputRemoved":
		inputName, _ := ev.Data["inputName"].(string)
		if strings.EqualFold(strings.TrimSpace(inputName), target) {
			s.obsMuteSyncMu.Lock()
			s.cancelOBSMuteSyncLocked()
			s.obsMuteSyncGen.Add(1)
			s.failOpenOBSMute()
			s.obsMuteSyncMu.Unlock()
		}
	}
}

// SnapshotOverlaySubtitles implements ws.SubtitlesOverlayProvider, returning layout preferences and the latest subtitle card.
func (s *Session) SnapshotOverlaySubtitles() ws.SubtitleOverlaySnapshot {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	vs := cfg.VoiceSubtitles
	vs.TargetLanguages = slices.Clone(vs.TargetLanguages)
	config.NormalizeVoiceSubtitlesConfig(&vs)

	partialMode := vs.EffectivePartialMode()

	s.sttMu.Lock()
	var latestCopy *ws.SubtitleEvent
	if s.latestSubtitle != nil && (partialMode != config.SubtitlePartialModeOff || !s.latestSubtitle.IsPartial) {
		cp := *s.latestSubtitle
		cp.Lines = slices.Clone(s.latestSubtitle.Lines)
		latestCopy = &cp
	}
	s.sttMu.Unlock()

	customCSS := vs.OverlayCustomCSS
	if customCSS == "" && vs.OverlayStyleJSON == "" {
		customCSS = cfg.WebSocket.OverlayCustomCSS
	}

	return ws.SubtitleOverlaySnapshot{
		Position:        vs.OverlayPosition,
		Align:           vs.OverlayAlign,
		FadeSeconds:     vs.OverlayFadeSeconds,
		Scale:           vs.OverlayScale,
		MaxLines:        vs.OverlayMaxLines,
		PartialMode:     partialMode,
		TargetLanguages: slices.Clone(vs.TargetLanguages),
		CustomCSS:       customCSS,
		StyleJSON:       vs.OverlayStyleJSON,
		Speaking:        s.sttSpeaking.Load() && !s.IsVoiceSubtitlesPaused(),
		Latest:          latestCopy,
	}
}

// GetSubtitlesOverlayStyle returns the persisted Voice Subtitles overlay CSS and style JSON.
func (s *Session) GetSubtitlesOverlayStyle() (customCSS, styleJSON string) {
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		return "", ""
	}
	return cfg.VoiceSubtitles.OverlayCustomCSS, cfg.VoiceSubtitles.OverlayStyleJSON
}

// SaveSubtitlesOverlayStyle persists updated Voice Subtitles overlay CSS and style JSON to config.
func (s *Session) SaveSubtitlesOverlayStyle(customCSS, styleJSON string) error {
	var parsed struct {
		SubPartialMode string `json:"subPartialMode"`
	}
	hasParsedMode := false
	if trimmed := strings.TrimSpace(styleJSON); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil && strings.TrimSpace(parsed.SubPartialMode) != "" {
			hasParsedMode = true
		}
	}
	return s.UpdateConfig(func(c *config.Config) {
		c.VoiceSubtitles.OverlayCustomCSS = customCSS
		c.VoiceSubtitles.OverlayStyleJSON = styleJSON
		if strings.TrimSpace(styleJSON) == "" {
			c.VoiceSubtitles.SetPartialMode(config.SubtitlePartialModeItalic)
		} else if hasParsedMode {
			c.VoiceSubtitles.SetPartialMode(parsed.SubPartialMode)
		}
	})
}

// ClearVoiceSubtitles resets active VAD buffers, discards queued utterances, and clears the OBS /overlay/subtitles card.
func (s *Session) ClearVoiceSubtitles() {
	s.sttUttGen.Add(1)
	s.clearRecentSTTSpeech()
	s.sealSTTLogCoalescer(false)
	s.drainSTTRefineCh()
	s.sttMu.Lock()
	seg := s.sttSegmenter
	uttCh := s.sttUttCh
	partialCh := s.sttPartialCh
	s.latestSubtitle = nil
	subFn := s.onVoiceSubtitle
	s.sttMu.Unlock()

	if uttCh != nil {
	drainLoop:
		for {
			select {
			case <-uttCh:
			default:
				break drainLoop
			}
		}
	}
	if partialCh != nil {
		select {
		case <-partialCh:
		default:
		}
	}
	if seg != nil {
		seg.Reset()
	}
	s.sttSpeaking.Store(false)
	s.sttOverlaySpeaking.Store(false)
	s.sttTranscribing.Store(false)
	s.notifySTTStatus("")

	clearEv := ws.SubtitleEvent{
		Kind:      "clear",
		Timestamp: time.Now().UTC(),
	}
	if s.wsServer != nil {
		s.wsServer.BroadcastSubtitleEvent(clearEv)
	}
	if subFn != nil {
		subFn(clearEv)
	}
}

func (s *Session) handleCapturedMicSamples(samples []float32) {
	if len(samples) == 0 || s.IsPanicked() {
		return
	}
	s.mu.RLock()
	enabled := s.running && s.cfg != nil && s.cfg.EffectiveVoiceDetectionEnabled()
	voiceCmdsOn := s.cfg != nil && s.cfg.EffectiveVoiceCommandsEnabled()
	s.mu.RUnlock()
	if !enabled {
		return
	}
	if s.IsVoiceSubtitlesPaused() && !voiceCmdsOn {
		return
	}

	s.sttMu.Lock()
	seg := s.sttSegmenter
	s.sttMu.Unlock()
	if seg != nil {
		seg.FeedSamples(samples)
	}
}

func (s *Session) syncVoiceSubtitles(cfg *config.Config) {
	if cfg == nil {
		return
	}
	if !s.syncVoiceSubtitlesInPlace {
		cfgCopy := cfg.Clone()
		go s.syncVoiceSubtitlesSync(cfgCopy)
		return
	}
	s.syncVoiceSubtitlesSync(cfg)
}

func (s *Session) syncVoiceSubtitlesSync(cfg *config.Config) {
	if cfg == nil {
		return
	}
	s.sttSyncMu.Lock()
	defer s.sttSyncMu.Unlock()

	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	s.mu.RLock()
	running := s.running
	s.mu.RUnlock()

	if !running || !cfg.EffectiveVoiceDetectionEnabled() {
		s.stopVoiceSubtitlesLocked(true)
		return
	}

	baseDir := s.STTModelDir()
	s.sttMu.Lock()
	hasCustomEngineFactory := s.sttEngineFactory != nil
	hasCustomFactories := s.sttEngineFactory != nil || s.sttSegFactory != nil
	s.sttMu.Unlock()

	remCli := s.RemoteClient()
	useRemoteSTT := cfg.EffectiveRemoteSTTEnabled() && remCli != nil && !hasCustomEngineFactory

	if useRemoteSTT {
		if !stt.IsVadInstalled(baseDir) {
			if s.disableAutoNetworkProbes && !hasCustomFactories {
				s.stopVoiceSubtitlesLocked(false)
				s.notifySTTStatus("Silero VAD model missing — download required for voice activity detection.")
				return
			}
			vadCtx, vadCancel := context.WithTimeout(context.Background(), 30*time.Second)
			vadErr := stt.EnsureVadModel(vadCtx, baseDir)
			vadCancel()
			if vadErr != nil {
				s.stopVoiceSubtitlesLocked(false)
				s.notifySTTStatus("VAD download failed: " + vadErr.Error())
				return
			}
		}
	} else if !hasCustomFactories && !stt.IsModelInstalled(baseDir, vs.ModelFamily) {
		s.stopVoiceSubtitlesLocked(false)
		s.notifySTTStatus("Model not installed — click 'Download Model' to enable offline recognition.")
		return
	}

	wantEngineKey := fmt.Sprintf("%s|%s|%d|%s|remote=%t|%s|fb=%t",
		vs.ModelFamily, baseDir, vs.NumThreads, vs.ComputeDevice,
		useRemoteSTT, strings.TrimSpace(cfg.Remote.EndpointURL), cfg.Remote.FallbackToLocal,
	)
	livePartials := vs.EffectiveLivePartials()
	wantSegKey := fmt.Sprintf("%s|%.3f|%d|%d|%t|%d", baseDir, vs.VadThreshold, vs.MinSilenceMs, vs.MaxSpeechSeconds, livePartials, vs.PartialIntervalMs)

	s.sttMu.Lock()
	needNewEngine := s.sttEngine == nil || s.sttEngineKey != wantEngineKey
	needNewSeg := s.sttSegmenter == nil || s.sttSegKey != wantSegKey
	engFactory := s.sttEngineFactory
	segFactory := s.sttSegFactory
	oldEng := s.sttEngine
	oldSeg := s.sttSegmenter
	needWorker := s.sttStopCh == nil
	if needWorker {
		s.sttUttCh = make(chan sttUtterance, 8)
		s.sttRefineCh = make(chan sttRefineJob, 4)
		s.sttPartialCh = make(chan []float32, 1)
		s.sttStopCh = make(chan struct{})
		uttCh := s.sttUttCh
		refineCh := s.sttRefineCh
		partialCh := s.sttPartialCh
		stopCh := s.sttStopCh
		s.sttWg.Go(func() {
			s.voiceSubtitleWorker(uttCh, refineCh, partialCh, stopCh)
		})
	}
	s.sttMu.Unlock()

	var newEng stt.Engine
	if needNewEngine {
		var err error
		switch {
		case engFactory != nil:
			newEng, err = engFactory(vs.ModelFamily, baseDir, vs.NumThreads, vs.ComputeDevice != "cpu")
		case useRemoteSTT:
			var remSTT *stt.RemoteEngine
			remSTT, err = stt.NewRemoteEngine(remCli, vs.ModelFamily)
			if err == nil {
				localFamily := vs.ModelFamily
				localThreads := vs.NumThreads
				localDev := vs.ComputeDevice
				newEng, err = stt.NewFailoverEngine(stt.FailoverConfig{
					Remote:          remSTT,
					FallbackToLocal: cfg.Remote.FallbackToLocal,
					LocalReadyCheck: func() bool {
						return stt.IsModelInstalled(baseDir, localFamily)
					},
					LocalFactory: func() (stt.Engine, error) {
						return stt.NewBestEngine(localFamily, baseDir, localThreads, localDev)
					},
					OnModeChange: func(mode, detail string) {
						switch mode {
						case stt.ModeLocalFallback:
							s.notifySTTStatus("Remote offline — using local Whisper fallback")
						case stt.ModeOffline:
							s.notifySTTStatus("Remote STT offline (no local fallback)")
						case stt.ModeRemote:
							s.notifySTTStatus("")
						}
					},
				})
				if err == nil && !s.disableAutoNetworkProbes {
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
						defer cancel()
						_, _ = s.EnsureRemoteModels(ctx)
					}()
				}
			}
		default:
			newEng, err = stt.NewBestEngine(vs.ModelFamily, baseDir, vs.NumThreads, vs.ComputeDevice)
		}
		if err != nil {
			log.Printf("[Session] Failed to load STT engine (%s): %v", vs.ModelFamily, err)
			s.notifySTTStatus("STT model load failed: " + err.Error())
			return
		}
		s.sttLastDecodeMs.Store(0)
	}

	var newSeg stt.Segmenter
	if needNewSeg {
		segCfg := stt.SegmenterConfig{
			VadModelPath:     stt.VadModelPath(baseDir),
			SampleRate:       stt.DefaultSampleRate,
			Threshold:        vs.VadThreshold,
			MinSilenceMs:     vs.MinSilenceMs,
			MinSpeechMs:      stt.DefaultMinSpeechMs,
			MaxSpeechSeconds: vs.MaxSpeechSeconds,
			NumThreads:       1,
			OnSpeechState:    s.handleSTTSpeechState,
			OnSegment:        s.enqueueUtteranceSamples,
		}
		if livePartials {
			segCfg.PartialIntervalMs = vs.PartialIntervalMs
			segCfg.OnPartial = s.enqueuePartialSamples
		}
		var err error
		if segFactory != nil {
			newSeg, err = segFactory(segCfg)
		} else {
			newSeg, err = stt.NewSherpaSegmenter(segCfg)
		}
		if err != nil {
			if newEng != nil {
				_ = newEng.Close()
			}
			log.Printf("[Session] Failed to start Silero VAD segmenter: %v", err)
			s.notifySTTStatus("VAD init failed: " + err.Error())
			return
		}
	}

	var clearPartial bool
	var subFn func(ws.SubtitleEvent)
	s.sttMu.Lock()
	if needNewEngine {
		s.sttEngine = newEng
		s.sttEngineKey = wantEngineKey
	} else {
		oldEng = nil
	}
	if s.sttEngine != nil {
		s.sttEngine.SetIdleTimeout(time.Duration(vs.IdleUnloadMinutes) * time.Minute)
	}
	if needNewSeg {
		s.sttSegmenter = newSeg
		s.sttSegKey = wantSegKey
	} else {
		oldSeg = nil
	}
	if !livePartials && s.latestSubtitle != nil && s.latestSubtitle.IsPartial {
		s.latestSubtitle = nil
		clearPartial = true
		subFn = s.onVoiceSubtitle
	}
	s.sttMu.Unlock()

	if clearPartial {
		clearEv := ws.SubtitleEvent{
			Kind:      "clear",
			Timestamp: time.Now().UTC(),
		}
		if s.wsServer != nil {
			s.wsServer.BroadcastSubtitleEvent(clearEv)
		}
		if subFn != nil {
			subFn(clearEv)
		}
	}

	if oldSeg != nil {
		go func(seg stt.Segmenter) {
			_ = seg.Close()
		}(oldSeg)
	}
	if oldEng != nil {
		go func(eng stt.Engine) {
			_ = eng.Close()
		}(oldEng)
	}
	s.notifySTTStatus("")
}

func (s *Session) stopVoiceSubtitles() {
	s.sttSyncMu.Lock()
	defer s.sttSyncMu.Unlock()
	s.stopVoiceSubtitlesLocked(true)
}

func (s *Session) stopVoiceSubtitlesLocked(broadcastClear bool) {
	s.sttUttGen.Add(1)
	s.clearRecentSTTSpeech()
	s.sealSTTLogCoalescer(false)
	s.sttMu.Lock()
	stopCh := s.sttStopCh
	s.sttStopCh = nil
	s.sttUttCh = nil
	refineCh := s.sttRefineCh
	s.sttRefineCh = nil
	s.sttPartialCh = nil
	seg := s.sttSegmenter
	s.sttSegmenter = nil
	s.sttSegKey = ""
	eng := s.sttEngine
	s.sttEngine = nil
	s.sttEngineKey = ""
	hadSubtitle := s.latestSubtitle != nil
	s.latestSubtitle = nil
	subFn := s.onVoiceSubtitle
	s.sttMu.Unlock()

	if refineCh != nil {
	drainRefine:
		for {
			select {
			case <-refineCh:
			default:
				break drainRefine
			}
		}
	}
	if stopCh != nil {
		close(stopCh)
	}
	if eng != nil {
		// Close the STT engine before waiting on sttWg so an external helper process
		// (e.g., WhisperCppEngine / towncrier-whisper.exe) is terminated immediately
		// and any in-flight Transcribe() unblocks rather than stalling shutdown.
		_ = eng.Close()
	}
	if stopCh != nil {
		s.sttWg.Wait()
	}
	if seg != nil {
		_ = seg.Close()
	}

	wasSpeaking := s.sttSpeaking.Swap(false)
	wasOverlaySpeaking := s.sttOverlaySpeaking.Swap(false)
	s.sttTranscribing.Store(false)
	s.notifySTTStatus("")

	if broadcastClear && (hadSubtitle || wasSpeaking || wasOverlaySpeaking) {
		clearEv := ws.SubtitleEvent{
			Kind:      "clear",
			Timestamp: time.Now().UTC(),
		}
		if s.wsServer != nil {
			s.wsServer.BroadcastSubtitleEvent(clearEv)
		}
		if subFn != nil {
			subFn(clearEv)
		}
	}
}

func (s *Session) handleSTTSpeechState(speaking bool) {
	if s.IsPanicked() {
		speaking = false
	}
	s.sttSpeaking.Swap(speaking)
	s.notifySTTStatus("")

	overlaySpeaking := speaking && !s.IsVoiceSubtitlesPaused()
	prevOverlay := s.sttOverlaySpeaking.Swap(overlaySpeaking)
	if prevOverlay != overlaySpeaking && s.wsServer != nil {
		s.wsServer.BroadcastSubtitleEvent(ws.SubtitleEvent{
			Kind:      "speaking",
			Speaking:  overlaySpeaking,
			Timestamp: time.Now().UTC(),
		})
	}
}

func (s *Session) enqueueUtteranceSamples(samples []float32) {
	if len(samples) == 0 || s.IsPanicked() {
		return
	}
	s.sttMu.Lock()
	uttCh := s.sttUttCh
	s.sttMu.Unlock()
	if uttCh == nil {
		return
	}
	utt := sttUtterance{
		samples:    samples,
		capturedAt: s.nowSTT(),
	}
	select {
	case uttCh <- utt:
	default:
		// If transcription falls 8+ utterances behind, drop the oldest queued segment to stay near real-time.
		select {
		case <-uttCh:
		default:
		}
		select {
		case uttCh <- utt:
		default:
		}
	}
}

func (s *Session) nowSTT() time.Time {
	s.sttMu.Lock()
	fn := s.sttNowFunc
	s.sttMu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (s *Session) hasPendingSTTUtterances() bool {
	s.sttMu.Lock()
	uttCh := s.sttUttCh
	s.sttMu.Unlock()
	return len(uttCh) > 0
}

func (s *Session) isSTTSpeechBusy() bool {
	return s.sttSpeaking.Load() || s.sttTranscribing.Load() || s.hasPendingSTTUtterances()
}

func (s *Session) ensureSTTLogCoalescer() *sttLogCoalescer {
	s.sttMu.Lock()
	c := s.sttLogCoalescer
	if c == nil {
		c = newSTTLogCoalescer(s.isSTTSpeechBusy, s.enqueueSTTRefineJob)
		s.sttLogCoalescer = c
	}
	s.sttMu.Unlock()
	return c
}

func (s *Session) sealSTTLogCoalescer(enqueueRefine bool) {
	s.sttMu.Lock()
	c := s.sttLogCoalescer
	s.sttMu.Unlock()
	if c != nil {
		c.Seal(enqueueRefine)
	}
}

func (s *Session) drainSTTRefineCh() {
	s.sttMu.Lock()
	refineCh := s.sttRefineCh
	s.sttMu.Unlock()
	if refineCh == nil {
		return
	}
	for {
		select {
		case <-refineCh:
		default:
			return
		}
	}
}

func (s *Session) enqueueSTTRefineJob(job sttRefineJob) {
	if len(job.samples) == 0 || job.entryID == "" || s.IsPanicked() || s.closed.Load() {
		return
	}
	s.sttMu.Lock()
	refineCh := s.sttRefineCh
	stopCh := s.sttStopCh
	s.sttMu.Unlock()
	if refineCh == nil || stopCh == nil {
		return
	}
	select {
	case <-stopCh:
		return
	default:
	}
	select {
	case <-stopCh:
	case refineCh <- job:
	default:
		// Latest-wins if refinement falls behind.
		select {
		case <-refineCh:
		default:
		}
		select {
		case <-stopCh:
		case refineCh <- job:
		default:
		}
	}
}

func (s *Session) enqueuePartialSamples(samples []float32) {
	if len(samples) == 0 || s.IsPanicked() {
		return
	}
	s.sttMu.Lock()
	partialCh := s.sttPartialCh
	s.sttMu.Unlock()
	if partialCh == nil {
		return
	}
	select {
	case partialCh <- samples:
	default:
		// Latest-wins: discard stale unconsumed interim snapshot and push the newer one.
		select {
		case <-partialCh:
		default:
		}
		select {
		case partialCh <- samples:
		default:
		}
	}
}

type partialToken struct {
	norm  string
	start int
	end   int
}

// partialStabilizer implements LocalAgreement prefix stabilization across rolling
// interim Whisper decodes so confirmed words lock in monotonically while only the
// trailing unconfirmed tail remains provisional.
type partialStabilizer struct {
	prevText    string
	prevTokens  []partialToken
	lockedCount int
}

func (p *partialStabilizer) Reset() {
	p.prevText = ""
	p.prevTokens = nil
	p.lockedCount = 0
}

func isCJKRune(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func isTrimEdgePunct(r rune) bool {
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}

func tokenizeForStabilize(s string) []partialToken {
	var tokens []partialToken
	tokStart := -1
	flush := func(end int) {
		if tokStart < 0 || end <= tokStart {
			tokStart = -1
			return
		}
		raw := s[tokStart:end]
		norm := strings.ToLower(strings.TrimFunc(raw, isTrimEdgePunct))
		tokens = append(tokens, partialToken{norm: norm, start: tokStart, end: end})
		tokStart = -1
	}

	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		switch {
		case unicode.IsSpace(r):
			flush(i)
		case isCJKRune(r):
			flush(i)
			tokens = append(tokens, partialToken{norm: s[i : i+w], start: i, end: i + w})
		default:
			if tokStart < 0 {
				tokStart = i
			}
		}
		i += w
	}
	flush(len(s))
	return tokens
}

func isSentenceAbbreviation(lowerWord string) bool {
	switch lowerWord {
	case "mr.", "mrs.", "ms.", "dr.", "st.", "jr.", "sr.", "vs.", "etc.", "e.g.", "i.e.", "u.s.", "a.m.", "p.m.":
		return true
	default:
		return false
	}
}

func lastCompletedSentenceTokenIdx(text string, cur []partialToken) int {
	sentAgree := 0
	for i := 0; i < len(cur)-1; i++ {
		raw := strings.TrimRight(text[cur[i].start:cur[i].end], "\"'”’)]}」』）")
		if raw == "" {
			continue
		}
		lastR, _ := utf8.DecodeLastRuneInString(raw)
		if lastR != '.' && lastR != '!' && lastR != '?' && lastR != '。' && lastR != '！' && lastR != '？' {
			continue
		}
		if strings.HasSuffix(raw, "..") || strings.HasSuffix(raw, "…") {
			continue
		}
		if lastR == '.' {
			clean := strings.TrimLeft(strings.ToLower(raw), "\"'“‘([{")
			if len(clean) <= 2 || isSentenceAbbreviation(clean) {
				continue
			}
		}
		hasFollowingSpeech := false
		for j := i + 1; j < len(cur); j++ {
			if cur[j].norm != "" {
				hasFollowingSpeech = true
				break
			}
		}
		if hasFollowingSpeech {
			sentAgree = i + 1
		}
	}
	return sentAgree
}

func alignedAgreementCount(prevText string, prev []partialToken, curText string, cur []partialToken) int {
	if len(prev) == 0 || len(cur) == 0 {
		return 0
	}
	tokEq := func(pi, ci int) bool {
		if prev[pi].norm != "" && cur[ci].norm != "" {
			return prev[pi].norm == cur[ci].norm
		}
		return prevText[prev[pi].start:prev[pi].end] == curText[cur[ci].start:cur[ci].end]
	}

	limit := min(len(prev), len(cur))
	common := 0
	for common < limit && tokEq(common, common) {
		common++
	}

	bestAnchor := 0
	for pi := 0; pi+1 < len(prev); pi++ {
		if prev[pi].norm == "" && prev[pi+1].norm == "" {
			continue
		}
		lo := max(0, pi-6)
		hi := min(len(cur)-2, pi+6)
		for ci := lo; ci <= hi; ci++ {
			if tokEq(pi, ci) && tokEq(pi+1, ci+1) {
				k := 2
				for pi+k < len(prev) && ci+k < len(cur) && tokEq(pi+k, ci+k) {
					k++
				}
				if endCI := ci + k; endCI > bestAnchor {
					bestAnchor = endCI
				}
			}
		}
	}

	// Full-range trigram resync handles larger window slides (e.g. 12s ring buffer shifts)
	// where matching phrases shift by more than 6 tokens.
	if len(prev) >= 3 && len(cur) >= 3 {
		for pi := 0; pi+2 < len(prev); pi++ {
			nonEmpty := 0
			for d := range 3 {
				if prev[pi+d].norm != "" {
					nonEmpty++
				}
			}
			if nonEmpty < 2 {
				continue
			}
			for ci := 0; ci+2 < len(cur); ci++ {
				if tokEq(pi, ci) && tokEq(pi+1, ci+1) && tokEq(pi+2, ci+2) {
					k := 3
					for pi+k < len(prev) && ci+k < len(cur) && tokEq(pi+k, ci+k) {
						k++
					}
					if endCI := ci + k; endCI > bestAnchor {
						bestAnchor = endCI
					}
				}
			}
		}
	}

	aligned := max(common, bestAnchor)
	if aligned >= len(cur) && len(cur) > 0 {
		aligned = len(cur) - 1
	}
	return aligned
}

func (p *partialStabilizer) IsStubRegression(text string) bool {
	if len(p.prevTokens) < 4 {
		return false
	}
	cur := tokenizeForStabilize(text)
	return len(cur) <= 2 && len(cur)*3 <= len(p.prevTokens)
}

func (p *partialStabilizer) Split(text string) (confirmed, provisional string) {
	cur := tokenizeForStabilize(text)
	if len(cur) == 0 {
		return "", text
	}

	sentAgree := lastCompletedSentenceTokenIdx(text, cur)
	aligned := alignedAgreementCount(p.prevText, p.prevTokens, text, cur)
	agree := max(sentAgree, aligned)
	if p.lockedCount > agree {
		agree = min(p.lockedCount, len(cur))
	}

	p.lockedCount = agree
	p.prevTokens = cur
	p.prevText = text

	if agree <= 0 {
		return "", text
	}
	if agree >= len(cur) {
		return text, ""
	}
	splitIdx := cur[agree].start
	return text[:splitIdx], text[splitIdx:]
}

func (s *Session) voiceSubtitleWorker(uttCh <-chan sttUtterance, refineCh <-chan sttRefineJob, partialCh <-chan []float32, stopCh <-chan struct{}) {
	var (
		activeUttID   string
		activeGen     uint64
		lastPartialAt time.Time
		stab          partialStabilizer
	)

	handleFinal := func(utt sttUtterance) {
		// Finalized VAD segment always supersedes any queued interim snapshot.
		select {
		case <-partialCh:
		default:
		}
		if len(utt.samples) > 0 && !s.IsPanicked() {
			if s.sttUttGen.Load() != activeGen {
				activeUttID = ""
			}
			s.processUtteranceSamplesAt(utt.samples, activeUttID, utt.capturedAt)
		}
		activeUttID = ""
		lastPartialAt = time.Time{}
		stab.Reset()
	}

	for {
		// 1. Strictly prioritize finalized segments over refinement and partials.
		select {
		case <-stopCh:
			return
		case utt := <-uttCh:
			handleFinal(utt)
			continue
		default:
		}

		// 2. Run quiet refinement jobs only when no finalized utterance is waiting.
		select {
		case <-stopCh:
			return
		case utt := <-uttCh:
			handleFinal(utt)
			continue
		case job := <-refineCh:
			s.processSTTRefineJob(job, uttCh, stopCh)
			continue
		default:
		}

		// 3. Idle wait across all channels.
		select {
		case <-stopCh:
			return
		case utt := <-uttCh:
			handleFinal(utt)
		case job := <-refineCh:
			s.processSTTRefineJob(job, uttCh, stopCh)
		case samples := <-partialCh:
			if len(samples) == 0 || s.IsPanicked() || s.IsVoiceSubtitlesPaused() {
				continue
			}
			cfg := s.Config()
			if cfg == nil || !cfg.EffectiveVoiceSubtitlesEnabled() || !cfg.VoiceSubtitles.EffectiveLivePartials() {
				continue
			}
			vs := cfg.VoiceSubtitles
			config.NormalizeVoiceSubtitlesConfig(&vs)

			minWait := time.Duration(vs.PartialIntervalMs) * time.Millisecond
			if lastMs := s.sttLastDecodeMs.Load(); lastMs > 0 {
				if adaptive := 2 * time.Duration(lastMs) * time.Millisecond; adaptive > minWait {
					minWait = adaptive
				}
			}
			if !lastPartialAt.IsZero() && time.Since(lastPartialAt) < minWait {
				continue
			}

			curGen := s.sttUttGen.Load()
			if activeUttID == "" || activeGen != curGen {
				activeUttID = fmt.Sprintf("sub-%d-%d", time.Now().UTC().UnixNano(), s.sttSeq.Add(1))
				activeGen = curGen
				stab.Reset()
			}
			lastPartialAt = time.Now()
			s.processPartialSamples(samples, activeUttID, activeGen, uttCh, &stab)
		}
	}
}

// PlayWakeWordChime synthesizes and plays the ascending wake-word activation beep
// on the active audio player unless Emergency Panic Mute is active.
func (s *Session) PlayWakeWordChime() error {
	if s.IsPanicked() {
		return nil
	}
	s.mu.RLock()
	player := s.player
	s.mu.RUnlock()
	if player == nil {
		return nil
	}
	samples := audio.SynthesizeEarcon(audio.EarconWakeWord, audio.AlertSampleRate)
	return player.Play(samples, audio.AlertSampleRate)
}

func (s *Session) processPartialSamples(samples []float32, uttID string, gen uint64, uttCh <-chan sttUtterance, stab *partialStabilizer) {
	cfg := s.Config()
	if cfg == nil || !cfg.EffectiveVoiceDetectionEnabled() || !cfg.EffectiveVoiceSubtitlesEnabled() || !cfg.VoiceSubtitles.EffectiveLivePartials() || s.IsVoiceSubtitlesPaused() {
		return
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	s.sttMu.Lock()
	eng := s.sttEngine
	s.sttMu.Unlock()
	if eng == nil {
		return
	}

	s.sttTranscribing.Store(true)
	s.notifySTTStatus("")

	prompt, glossary := s.buildSTTPrompt(cfg, false)
	tr, err := stt.TranscribeWithOptions(eng, samples, stt.DefaultSampleRate, vs.SpokenLanguages, stt.TranscribeOptions{Prompt: prompt})
	s.sttTranscribing.Store(false)
	if err != nil {
		s.notifySTTStatus("")
		return
	}
	if tr.Latency > 0 {
		s.sttLastDecodeMs.Store(tr.Latency.Milliseconds())
	}

	trimmed := strings.TrimSpace(tr.Text)
	if trimmed == "" || stt.IsPromptEcho(trimmed, glossary) || s.IsPanicked() || s.IsVoiceSubtitlesPaused() || s.sttUttGen.Load() != gen || len(uttCh) > 0 {
		s.notifySTTStatus("")
		return
	}
	aliases := stt.EffectiveVocabularyAliases(vs.VocabularyTerms, vs.VocabularyAliases)
	aliased := stt.ApplyVocabularyAliases(trimmed, aliases)
	if aliased != trimmed && stt.IsPromptEcho(aliased, glossary) {
		s.notifySTTStatus("")
		return
	}
	trimmed = aliased
	if stab != nil && stab.IsStubRegression(trimmed) {
		s.notifySTTStatus("")
		return
	}

	var confirmed, provisional string
	if stab != nil {
		confirmed, provisional = stab.Split(trimmed)
	} else {
		provisional = trimmed
	}
	if vs.EffectivePartialMode() == config.SubtitlePartialModeConfirmed && strings.TrimSpace(confirmed) == "" {
		s.notifySTTStatus("")
		return
	}

	lang := tr.DetectedLang
	if strings.TrimSpace(lang) == "" && len(vs.SpokenLanguages) > 0 {
		lang = vs.SpokenLanguages[0]
	}
	normLang := translate.NormalizeLangCode(lang)
	if normLang == "" {
		normLang = "en"
	}

	ev := ws.SubtitleEvent{
		Kind:         "subtitle",
		ID:           uttID,
		IsPartial:    true,
		Timestamp:    time.Now().UTC(),
		SourceLang:   normLang,
		OriginalText: trimmed,
		Lines: []ws.SubtitleLine{
			{
				Lang:            normLang,
				Label:           translate.LanguageBadge(normLang),
				Text:            trimmed,
				ConfirmedText:   confirmed,
				ProvisionalText: provisional,
				IsOriginal:      true,
			},
		},
	}

	s.sttMu.Lock()
	evCopy := ev
	evCopy.Lines = slices.Clone(ev.Lines)
	s.latestSubtitle = &evCopy
	subFn := s.onVoiceSubtitle
	s.sttMu.Unlock()

	if s.wsServer != nil {
		s.wsServer.BroadcastSubtitleEvent(ev)
	}
	if subFn != nil {
		subFn(ev)
	}
	s.notifySTTStatus("")
}

func (s *Session) finalizeOrClearOrphanedPartial(uttID string) {
	if strings.TrimSpace(uttID) == "" {
		return
	}
	s.sttMu.Lock()
	var origText, srcLang string
	isMatch := s.latestSubtitle != nil && s.latestSubtitle.IsPartial && s.latestSubtitle.ID == uttID
	if isMatch {
		origText = strings.TrimSpace(s.latestSubtitle.OriginalText)
		srcLang = s.latestSubtitle.SourceLang
	}
	s.sttMu.Unlock()
	if !isMatch {
		return
	}

	cfg := s.Config()
	if origText != "" && cfg != nil && cfg.EffectiveVoiceSubtitlesEnabled() && !s.IsVoiceSubtitlesPaused() && !s.IsPanicked() {
		if _, err := s.processVoiceSubtitleTextWithID(context.Background(), origText, srcLang, uttID); err == nil {
			return
		}
	}

	s.sttMu.Lock()
	var subFn func(ws.SubtitleEvent)
	var cleared bool
	if s.latestSubtitle != nil && s.latestSubtitle.IsPartial && s.latestSubtitle.ID == uttID {
		s.latestSubtitle = nil
		subFn = s.onVoiceSubtitle
		cleared = true
	}
	s.sttMu.Unlock()
	if cleared {
		clearEv := ws.SubtitleEvent{
			Kind:      "clear",
			Timestamp: time.Now().UTC(),
		}
		if s.wsServer != nil {
			s.wsServer.BroadcastSubtitleEvent(clearEv)
		}
		if subFn != nil {
			subFn(clearEv)
		}
	}
}

func (s *Session) processUtteranceSamplesWithID(samples []float32, uttID string) {
	s.processUtteranceSamplesAt(samples, uttID, s.nowSTT())
}

func (s *Session) processUtteranceSamplesAt(samples []float32, uttID string, capturedAt time.Time) {
	cfg := s.Config()
	if cfg == nil || !cfg.EffectiveVoiceDetectionEnabled() {
		return
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	s.sttMu.Lock()
	eng := s.sttEngine
	hasCustomClock := s.sttNowFunc != nil
	s.sttMu.Unlock()
	if eng == nil {
		return
	}

	s.sttTranscribing.Store(true)
	s.notifySTTStatus("")
	micMuted := s.IsMicMuted()

	prompt, glossary := s.buildSTTPrompt(cfg, true)
	tr, err := stt.TranscribeWithOptions(eng, samples, stt.DefaultSampleRate, vs.SpokenLanguages, stt.TranscribeOptions{Prompt: prompt})
	if err != nil {
		s.finalizeOrClearOrphanedPartial(uttID)
		s.sttTranscribing.Store(false)
		s.notifySTTStatus("Transcription error: " + err.Error())
		return
	}
	if tr.Latency > 0 {
		s.sttLastDecodeMs.Store(tr.Latency.Milliseconds())
	}
	trimmedText := strings.TrimSpace(tr.Text)
	aliases := stt.EffectiveVocabularyAliases(vs.VocabularyTerms, vs.VocabularyAliases)
	aliasedText := trimmedText
	if trimmedText != "" {
		aliasedText = stt.ApplyVocabularyAliases(trimmedText, aliases)
	}
	if trimmedText == "" || stt.IsPromptEcho(trimmedText, glossary) || (aliasedText != trimmedText && stt.IsPromptEcho(aliasedText, glossary)) || s.IsPanicked() {
		if !s.IsPanicked() {
			s.clearRecentSTTSpeech()
			s.finalizeOrClearOrphanedPartial(uttID)
		}
		s.sttTranscribing.Store(false)
		s.notifySTTStatus("")
		return
	}
	tr.Text = aliasedText
	s.recordRecentSTTSpeech(tr.Text, s.nowSTT())

	if capturedAt.IsZero() {
		capturedAt = s.nowSTT()
	}
	var eval bot.VoiceTranscriptEvent
	if s.botEngine != nil && cfg.EffectiveVoiceCommandsEnabled() {
		eval = s.botEngine.OnVoiceTranscript(tr.Text)
		if hasCustomClock {
			eval.Timestamp = s.nowSTT()
		}
	} else {
		eval = bot.VoiceTranscriptEvent{
			Timestamp:  s.nowSTT(),
			RawText:    strings.TrimSpace(tr.Text),
			Normalized: bot.NormalizeVoiceText(tr.Text),
			Note:       "Voice commands off — transcript only",
		}
	}
	eval.DetectedLang = tr.DetectedLang
	if tr.Latency > 0 {
		eval.DecodeMs = tr.Latency.Milliseconds()
	}
	log.Printf("[STT] Heard (%s, %dms, %d chars) — %s", tr.DetectedLang, eval.DecodeMs, utf8.RuneCountInString(eval.RawText), eval.Note)
	s.recordAndNotifyVoiceTranscript(eval)

	sttTS := eval.Timestamp.UTC()
	if sttTS.IsZero() {
		sttTS = capturedAt.UTC()
	}
	sttEventID := fmt.Sprintf("stt-%d-%d", sttTS.UnixNano(), s.sttSeq.Add(1))
	sessionID := s.ActiveSessionID()
	allowSTTPersist := s.IsStreamLive() || cfg.Logging.LogSTTWhenOffline
	firedNames := collectFiredVoiceCommands(eval)
	if !micMuted && allowSTTPersist && s.pluginMgr != nil {
		if rawText := strings.TrimSpace(eval.RawText); rawText != "" && (eval.WakeState != "armed" || len(firedNames) > 0) {
			s.pluginMgr.DispatchVoiceTranscript(&pluginv1.VoiceTranscriptEvent{
				Id:              sttEventID,
				Text:            rawText,
				NormalizedText:  eval.Normalized,
				DetectedLang:    translate.NormalizeLangCode(eval.DetectedLang),
				DecodeMs:        eval.DecodeMs,
				TimestampUnixMs: sttTS.UnixMilli(),
				StreamSessionId: sessionID,
				WakeState:       eval.WakeState,
				FiredCommands:   firedNames,
			})
		}
	}

	if cfg.VoiceDetection.EffectiveWakeSoundEnabled() {
		wakeFired := false
		if eval.WakeState == "same_utterance" {
			for _, m := range eval.Matches {
				if m.Fired {
					wakeFired = true
					break
				}
			}
		}
		if eval.WakeState == "armed" || wakeFired {
			go func() {
				_ = s.PlayWakeWordChime()
			}()
		}
	}

	if !cfg.EffectiveVoiceSubtitlesEnabled() || s.IsVoiceSubtitlesPaused() {
		s.recordSTTEventLog(cfg, eval, ws.SubtitleEvent{}, micMuted, sttEventID, sessionID, samples, tr.AudioDuration, capturedAt, vs.SpokenLanguages, false)
		s.sttTranscribing.Store(false)
		s.notifySTTStatus("")
		return
	}

	subEv, trErr := s.processVoiceSubtitleTextWithID(context.Background(), tr.Text, tr.DetectedLang, uttID)
	s.recordSTTEventLog(cfg, eval, subEv, micMuted, sttEventID, sessionID, samples, tr.AudioDuration, capturedAt, vs.SpokenLanguages, true)
	s.sttTranscribing.Store(false)
	if trErr != nil {
		s.notifySTTStatus("Subtitle translation warning: " + trErr.Error())
	} else {
		s.notifySTTStatus("")
	}
}

func collectFiredVoiceCommands(eval bot.VoiceTranscriptEvent) []string {
	var firedNames []string
	for _, m := range eval.Matches {
		if !m.Fired {
			continue
		}
		name := strings.TrimSpace(m.CommandName)
		if name == "" {
			name = strings.TrimSpace(m.Phrase)
		}
		if name != "" {
			firedNames = append(firedNames, name)
		}
	}
	return firedNames
}

func (s *Session) recordSTTEventLog(
	cfg *config.Config,
	eval bot.VoiceTranscriptEvent,
	subEv ws.SubtitleEvent,
	micMuted bool,
	eventID string,
	sessionID int64,
	samples []float32,
	audioDur time.Duration,
	capturedAt time.Time,
	spokenLangs []string,
	hasTranslation bool,
) {
	rawText := strings.TrimSpace(eval.RawText)
	if cfg == nil || !cfg.Logging.Enabled || !cfg.Logging.EffectiveLogSTT() || rawText == "" {
		return
	}
	if micMuted {
		return
	}
	if !s.IsStreamLive() && !cfg.Logging.LogSTTWhenOffline {
		return
	}
	elog := s.EventLogger()
	if elog == nil || !elog.IsEnabled() {
		return
	}

	firedNames := collectFiredVoiceCommands(eval)
	if len(firedNames) == 0 && eval.WakeState == "armed" {
		return
	}

	ts := eval.Timestamp.UTC()
	if ts.IsZero() {
		ts = s.nowSTT().UTC()
	}
	if strings.TrimSpace(eventID) == "" {
		eventID = fmt.Sprintf("stt-%d-%d", ts.UnixNano(), s.sttSeq.Add(1))
	}

	c := s.ensureSTTLogCoalescer()
	c.Record(sttLogRecordParams{
		elog:           elog,
		eventID:        eventID,
		sessionID:      sessionID,
		eval:           eval,
		subEv:          subEv,
		samples:        samples,
		audioDur:       audioDur,
		capturedAt:     capturedAt,
		spokenLangs:    spokenLangs,
		hasTranslation: hasTranslation,
		firedNames:     firedNames,
	})
}

func (s *Session) processSTTRefineJob(job sttRefineJob, uttCh <-chan sttUtterance, stopCh <-chan struct{}) {
	isStopped := func() bool {
		if s.IsPanicked() || s.closed.Load() {
			return true
		}
		if stopCh != nil {
			select {
			case <-stopCh:
				return true
			default:
			}
		}
		return false
	}

	if len(job.samples) == 0 || job.entryID == "" || isStopped() {
		return
	}
	if len(uttCh) > 0 {
		s.enqueueSTTRefineJob(job)
		return
	}
	cfg := s.Config()
	if cfg == nil || !cfg.EffectiveVoiceDetectionEnabled() || !cfg.Logging.Enabled || !cfg.Logging.EffectiveLogSTT() {
		return
	}
	if s.sttLastDecodeMs.Load() > sttLogRefineMaxDecodeMs {
		return
	}
	elog := s.EventLogger()
	if elog == nil || !elog.IsEnabled() {
		return
	}
	c := s.ensureSTTLogCoalescer()
	if c.dbEpoch.Load() != job.dbEpoch {
		return
	}
	s.sttMu.Lock()
	eng := s.sttEngine
	s.sttMu.Unlock()
	if eng == nil {
		return
	}

	// Do NOT toggle sttTranscribing or overwrite sttLastDecodeMs so live partials and UI status stay unaffected.
	prompt, glossary := s.buildSTTPrompt(cfg, false)
	tr, err := stt.TranscribeWithOptions(eng, job.samples, stt.DefaultSampleRate, job.spokenLangs, stt.TranscribeOptions{Prompt: prompt})
	if err != nil || isStopped() {
		return
	}
	refinedText := strings.TrimSpace(tr.Text)
	if refinedText == "" || stt.IsPromptEcho(refinedText, glossary) {
		return
	}
	aliases := stt.EffectiveVocabularyAliases(cfg.VoiceSubtitles.VocabularyTerms, cfg.VoiceSubtitles.VocabularyAliases)
	aliasedRefined := stt.ApplyVocabularyAliases(refinedText, aliases)
	if aliasedRefined != refinedText && stt.IsPromptEcho(aliasedRefined, glossary) {
		return
	}
	refinedText = aliasedRefined

	fallbackRunes := utf8.RuneCountInString(strings.TrimSpace(job.fallbackRawText))
	refinedRunes := utf8.RuneCountInString(refinedText)
	if fallbackRunes >= 20 && refinedRunes*100 < fallbackRunes*35 {
		return
	}

	cfg = s.Config()
	if cfg == nil || !cfg.Logging.Enabled || !cfg.Logging.EffectiveLogSTT() {
		return
	}

	sourceLang := translate.NormalizeLangCode(tr.DetectedLang)
	if sourceLang == "" {
		sourceLang = job.fallbackLang
	}

	decodeMs := job.totalDecodeMs
	if tr.Latency > 0 {
		decodeMs = tr.Latency.Milliseconds()
	}
	detail := formatSTTOutcomeDetail(sourceLang, decodeMs, nil, job.fragmentCount, true)
	updatedAt := s.nowSTT().UTC()

	commitRefine := func(translatedText string) {
		if isStopped() {
			return
		}
		latestCfg := s.Config()
		if latestCfg == nil || !latestCfg.Logging.Enabled || !latestCfg.Logging.EffectiveLogSTT() {
			return
		}
		c := s.ensureSTTLogCoalescer()
		c.dbMu.Lock()
		defer c.dbMu.Unlock()
		if isStopped() || s.EventLogger() != elog || c.dbEpoch.Load() != job.dbEpoch {
			return
		}
		latestCfg = s.Config()
		if latestCfg == nil || !latestCfg.Logging.Enabled || !latestCfg.Logging.EffectiveLogSTT() {
			return
		}
		_ = elog.UpdateContent(context.Background(), job.entryID, eventlog.ContentUpdate{
			RawText:        refinedText,
			TranslatedText: translatedText,
			SourceLang:     sourceLang,
			OutcomeDetail:  detail,
			UpdatedAt:      updatedAt,
		})
	}

	if !job.hasTranslation {
		commitRefine(job.fallbackTranslatedText)
		return
	}

	// Offload potentially slow network/LLM re-translation so voiceSubtitleWorker immediately stays responsive to live speech.
	cfgSnap := cfg.Clone()
	s.sttWg.Go(func() {
		trCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if stopCh != nil {
			go func() {
				select {
				case <-stopCh:
					cancel()
				case <-trCtx.Done():
				}
			}()
		}

		translatedText := job.fallbackTranslatedText
		lines, trErr := s.translateSTTSubLines(trCtx, cfgSnap, refinedText, sourceLang)
		if isStopped() {
			return
		}
		if len(lines) > 0 {
			transLines := extractSTTTransLines(ws.SubtitleEvent{Lines: lines}, refinedText)
			if len(transLines) > 0 || trErr == nil {
				translatedText = formatSTTTransLines(transLines)
			}
		}
		commitRefine(translatedText)
	})
}

// CompactHistoricalSTTLogs coalesces fragmented historical STT rows in the event log
// (creating an automatic self-contained SQLite backup first when dryRun is false and rows change).
func (s *Session) CompactHistoricalSTTLogs(ctx context.Context, dryRun bool) (eventlog.STTCompactResult, error) {
	return s.CompactHistoricalSTTLogsUpTo(ctx, dryRun, 0)
}

// CompactHistoricalSTTLogsUpTo coalesces fragmented historical STT rows created at or before
// maxCreatedAtMs (> 0), sealing the live coalescer before mutating the database.
func (s *Session) CompactHistoricalSTTLogsUpTo(ctx context.Context, dryRun bool, maxCreatedAtMs int64) (eventlog.STTCompactResult, error) {
	elog := s.EventLogger()
	if elog == nil {
		return eventlog.STTCompactResult{}, errors.New("event log unavailable")
	}
	if dryRun {
		return elog.CompactHistoricalSTTUpTo(ctx, true, maxCreatedAtMs)
	}
	res, err := s.ensureSTTLogCoalescer().SealAndRun(func() (eventlog.STTCompactResult, error) {
		return elog.CompactHistoricalSTTUpTo(ctx, false, maxCreatedAtMs)
	})
	if err == nil && res.RowsRemoved > 0 && s.wsServer != nil {
		s.wsServer.BroadcastOverlayReload()
	}
	return res, err
}

// IsSTTLogsCompacted reports whether historical STT compaction has completed on the active event log database.
func (s *Session) IsSTTLogsCompacted(ctx context.Context) bool {
	elog := s.EventLogger()
	if elog == nil {
		return false
	}
	return elog.IsSTTCompacted(ctx)
}

// MarkSTTLogsCompacted records in the active event log database that historical STT compaction has completed.
func (s *Session) MarkSTTLogsCompacted(ctx context.Context) error {
	elog := s.EventLogger()
	if elog == nil {
		return errors.New("event log unavailable")
	}
	return elog.MarkSTTCompacted(ctx)
}

func (s *Session) translateSTTSubLines(ctx context.Context, cfg *config.Config, text string, detectedLang string) ([]ws.SubtitleLine, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, errors.New("subtitle text cannot be empty")
	}
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	// Skip translation completely when there is 1 spoken language and either 0 target languages
	// or 1 target language matching that spoken language.
	singleSpoken := len(vs.SpokenLanguages) == 1
	spokenNorm := ""
	if singleSpoken {
		spokenNorm = translate.NormalizeLangCode(vs.SpokenLanguages[0])
	}
	if singleSpoken && (len(vs.TargetLanguages) == 0 || (len(vs.TargetLanguages) == 1 && translate.NormalizeLangCode(vs.TargetLanguages[0]) == spokenNorm)) {
		langCode := spokenNorm
		if langCode == "" {
			langCode = translate.NormalizeLangCode(detectedLang)
		}
		if langCode == "" {
			langCode = "en"
		}
		return []ws.SubtitleLine{
			{
				Lang:          langCode,
				Label:         translate.LanguageBadge(langCode),
				Text:          trimmed,
				ConfirmedText: trimmed,
				IsOriginal:    true,
			},
		}, nil
	}

	chain := s.buildTranslationChain(cfg)
	trSvc := s.Translator()
	if trSvc == nil {
		return nil, errors.New("translation service unavailable")
	}

	items, err := trSvc.TranslateMulti(ctx, trimmed, detectedLang, vs.TargetLanguages, cfg.Translation.RoutingMode, chain)
	lines := make([]ws.SubtitleLine, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.Text) == "" {
			continue
		}
		lines = append(lines, ws.SubtitleLine{
			Lang:          it.Lang,
			Label:         it.LanguageBadge,
			Text:          it.Text,
			ConfirmedText: it.Text,
			IsOriginal:    it.IsOriginal,
		})
	}
	return lines, err
}

// ProcessVoiceSubtitleText translates a recognized (or test) phrase across all configured VoiceSubtitles.TargetLanguages,
// updates the active OBS subtitle snapshot, broadcasts to SSE /overlay/subtitles clients, and notifies UI listeners.
func (s *Session) ProcessVoiceSubtitleText(ctx context.Context, text string, detectedLang string) (ws.SubtitleEvent, error) {
	return s.processVoiceSubtitleTextWithID(ctx, text, detectedLang, "")
}

func (s *Session) processVoiceSubtitleTextWithID(ctx context.Context, text string, detectedLang string, uttID string) (ws.SubtitleEvent, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ws.SubtitleEvent{}, errors.New("subtitle text cannot be empty")
	}

	cfg := s.Config()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	lines, trErr := s.translateSTTSubLines(ctx, cfg, trimmed, detectedLang)
	log.Printf("[VoiceSubtitles] Source (%s, %d chars) -> %d target lines (err=%v)", detectedLang, utf8.RuneCountInString(trimmed), len(lines), trErr)
	if len(lines) == 0 {
		return ws.SubtitleEvent{}, trErr
	}

	if s.IsPanicked() {
		return ws.SubtitleEvent{}, nil
	}

	if strings.TrimSpace(uttID) == "" {
		uttID = fmt.Sprintf("sub-%d-%d", time.Now().UTC().UnixNano(), s.sttSeq.Add(1))
	}
	ev := ws.SubtitleEvent{
		Kind:         "subtitle",
		ID:           uttID,
		Timestamp:    time.Now().UTC(),
		SourceLang:   detectedLang,
		OriginalText: trimmed,
		Lines:        lines,
	}

	s.sttMu.Lock()
	evCopy := ev
	evCopy.Lines = slices.Clone(ev.Lines)
	s.latestSubtitle = &evCopy
	subFn := s.onVoiceSubtitle
	s.sttMu.Unlock()

	if s.wsServer != nil {
		s.wsServer.BroadcastSubtitleEvent(ev)
	}
	if subFn != nil {
		subFn(ev)
	}
	return ev, trErr
}

func (s *Session) recordRecentSTTChatter(name string) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "@"))
	if trimmed == "" {
		return
	}
	now := s.nowSTT()
	if now.IsZero() {
		now = time.Now()
	}

	s.sttChattersMu.Lock()
	filtered := make([]sttRecentChatter, 0, min(len(s.sttRecentChatters)+1, sttRecentChatterLimit))
	filtered = append(filtered, sttRecentChatter{name: trimmed, seenAt: now})
	for _, entry := range s.sttRecentChatters {
		if now.Sub(entry.seenAt) > sttRecentChatterTTL {
			continue
		}
		if strings.EqualFold(entry.name, trimmed) {
			continue
		}
		filtered = append(filtered, entry)
		if len(filtered) >= sttRecentChatterLimit {
			break
		}
	}
	s.sttRecentChatters = filtered
	s.sttChattersMu.Unlock()
}

func (s *Session) recentSTTChatterNames(now time.Time, limit int) []string {
	if limit <= 0 {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}

	s.sttChattersMu.Lock()
	defer s.sttChattersMu.Unlock()
	if len(s.sttRecentChatters) == 0 {
		return nil
	}
	kept := s.sttRecentChatters[:0]
	var out []string
	for _, entry := range s.sttRecentChatters {
		if now.Sub(entry.seenAt) > sttRecentChatterTTL {
			continue
		}
		kept = append(kept, entry)
		if len(out) < limit {
			out = append(out, entry.name)
		}
	}
	s.sttRecentChatters = kept
	return out
}

func (s *Session) recordRecentSTTSpeech(text string, at time.Time) {
	clean := stt.SanitizePrompt(text)
	if clean == "" {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	s.sttMu.Lock()
	s.sttRecentSpeechText = clean
	s.sttRecentSpeechAt = at
	s.sttMu.Unlock()
}

func (s *Session) clearRecentSTTSpeech() {
	s.sttMu.Lock()
	s.sttRecentSpeechText = ""
	s.sttRecentSpeechAt = time.Time{}
	s.sttMu.Unlock()
}

func extractAutoSeedVoicePhrases(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	addPhrase := func(raw string, capCount int) bool {
		clean := stt.SanitizePrompt(raw)
		if clean == "" {
			return false
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			return false
		}
		seen[key] = struct{}{}
		out = append(out, clean)
		return len(out) >= capCount
	}

	if wake := strings.TrimSpace(cfg.VoiceDetection.WakeWord); wake != "" {
		for _, alias := range phrase.SplitTopLevel(wake, ',') {
			for _, expanded := range phrase.Expand(alias) {
				if addPhrase(expanded, 6) {
					goto doneWake
				}
			}
		}
	}
doneWake:

	cmdStart := len(out)
	for _, vc := range cfg.Bot.VoiceCommands {
		if !vc.Enabled {
			continue
		}
		p := strings.TrimSpace(vc.Phrase)
		if p == "" {
			continue
		}
		for _, alias := range phrase.SplitTopLevel(p, ',') {
			for _, expanded := range phrase.Expand(alias) {
				if addPhrase(expanded, cmdStart+8) {
					return out
				}
			}
		}
	}
	return out
}

func (s *Session) buildSTTPrompt(cfg *config.Config, includeRollingTail bool) (string, []string) {
	if cfg == nil {
		return "", nil
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	var canonAliases []string
	if len(vs.VocabularyAliases) > 0 {
		canonAliases = make([]string, 0, len(vs.VocabularyAliases))
		for _, a := range vs.VocabularyAliases {
			if c := strings.TrimSpace(a.Canonical); c != "" {
				canonAliases = append(canonAliases, c)
			}
		}
	}

	var autoVoice []string
	if vs.EffectiveAutoSeedVoiceCommands() {
		autoVoice = extractAutoSeedVoicePhrases(cfg)
	}

	now := s.nowSTT()
	if now.IsZero() {
		now = time.Now()
	}

	var autoChatters []string
	if vs.EffectiveAutoSeedChatters() {
		autoChatters = s.recentSTTChatterNames(now, 12)
	}

	var recentSpeech string
	if includeRollingTail && vs.RollingPromptContext {
		s.sttMu.Lock()
		if s.sttRecentSpeechText != "" && !s.sttRecentSpeechAt.IsZero() && now.Sub(s.sttRecentSpeechAt) <= sttRollingSpeechTTL {
			recentSpeech = s.sttRecentSpeechText
		}
		s.sttMu.Unlock()
	}

	return stt.BuildPrompt(stt.PromptBuildInput{
		CustomTerms:          vs.VocabularyTerms,
		CanonicalAliases:     canonAliases,
		AutoSeedChatters:     autoChatters,
		AutoSeedVoicePhrases: autoVoice,
		RecentSpeech:         recentSpeech,
	})
}

// PreviewSTTPrompt returns the sanitized Whisper initial_prompt vocabulary string
// currently active for this session (excluding ephemeral rolling speech tail).
func (s *Session) PreviewSTTPrompt() string {
	if s == nil {
		return ""
	}
	prompt, _ := s.buildSTTPrompt(s.Config(), false)
	return prompt
}
