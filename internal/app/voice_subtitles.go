package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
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
	if testing.Testing() {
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

// IsOBSSubtitlesMuted reports whether Voice Subtitles (CC) are currently paused due to OBS mic mute sync.
func (s *Session) IsOBSSubtitlesMuted() bool {
	return s.obsSubtitlesMuted.Load()
}

// IsBotSubtitlesPaused reports whether Voice Subtitles (CC) were paused via a Bot Automation sub-action.
func (s *Session) IsBotSubtitlesPaused() bool {
	return s.botSubtitlesPaused.Load()
}

// IsVoiceSubtitlesPaused reports whether Voice Subtitles (CC) output is currently paused (by OBS mute sync or Bot action).
func (s *Session) IsVoiceSubtitlesPaused() bool {
	return s.obsSubtitlesMuted.Load() || s.botSubtitlesPaused.Load()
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
			s.onSubtitlesPausedTransition()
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
			s.onSubtitlesPausedTransition()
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

func (s *Session) onSubtitlesPausedTransition() {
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
	if !voiceCmdsActive {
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

func (s *Session) setOBSSubtitlesMuted(muted bool) {
	wasPaused := s.IsVoiceSubtitlesPaused()
	prev := s.obsSubtitlesMuted.Swap(muted)
	nowPaused := s.IsVoiceSubtitlesPaused()
	if !wasPaused && nowPaused {
		s.onSubtitlesPausedTransition()
		return
	}
	if prev != muted {
		s.notifySubtitlesPauseState()
	}
}

func (s *Session) syncOBSMuteSync(cfg *config.Config) {
	gen := s.obsMuteSyncGen.Add(1)
	if cfg == nil || !cfg.VoiceSubtitles.OBSMuteSyncEnabled {
		s.setOBSSubtitlesMuted(false)
		return
	}
	input := strings.TrimSpace(cfg.VoiceSubtitles.OBSMuteSyncInput)
	if input == "" {
		s.setOBSSubtitlesMuted(false)
		return
	}
	client := s.OBSClient()
	if client == nil || !client.IsConnected() {
		// Fail-open: default to open mic when OBS is disconnected.
		s.setOBSSubtitlesMuted(false)
		return
	}

	queryMute := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		muted, err := client.GetInputMute(ctx, input)
		if s.obsMuteSyncGen.Load() != gen {
			return
		}
		if err != nil {
			// Fail-open if source is missing or query fails.
			s.setOBSSubtitlesMuted(false)
			return
		}
		s.setOBSSubtitlesMuted(muted)
	}
	if testing.Testing() {
		queryMute()
	} else {
		go queryMute()
	}
}

func (s *Session) handleOBSStatusForVoiceSubtitles(st obs.ClientStatus) {
	if st.State == obs.StateConnected {
		s.syncOBSMuteSync(s.Config())
		return
	}
	s.obsMuteSyncGen.Add(1)
	s.setOBSSubtitlesMuted(false)
}

func (s *Session) handleOBSEventForVoiceSubtitles(ev obs.Event) {
	cfg := s.Config()
	if cfg == nil || !cfg.VoiceSubtitles.OBSMuteSyncEnabled {
		return
	}
	target := strings.TrimSpace(cfg.VoiceSubtitles.OBSMuteSyncInput)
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
		s.obsMuteSyncGen.Add(1)
		s.setOBSSubtitlesMuted(muted)
	case "InputNameChanged":
		oldName, _ := ev.Data["oldInputName"].(string)
		newName, _ := ev.Data["inputName"].(string)
		newName = strings.TrimSpace(newName)
		if newName != "" && strings.EqualFold(strings.TrimSpace(oldName), target) && !strings.EqualFold(target, newName) {
			go func(expectedOld, next string) {
				_ = s.UpdateConfig(func(c *config.Config) {
					if strings.EqualFold(strings.TrimSpace(c.VoiceSubtitles.OBSMuteSyncInput), expectedOld) {
						c.VoiceSubtitles.OBSMuteSyncInput = next
					}
				})
			}(target, newName)
		}
	case "InputRemoved":
		inputName, _ := ev.Data["inputName"].(string)
		if strings.EqualFold(strings.TrimSpace(inputName), target) {
			s.obsMuteSyncGen.Add(1)
			s.setOBSSubtitlesMuted(false)
		}
	}
}

// SnapshotOverlaySubtitles implements ws.SubtitlesOverlayProvider, returning layout preferences and the latest subtitle card.
func (s *Session) SnapshotOverlaySubtitles() ws.SubtitleOverlaySnapshot {
	cfg := s.Config()
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	s.sttMu.Lock()
	var latestCopy *ws.SubtitleEvent
	if s.latestSubtitle != nil {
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
		TargetLanguages: slices.Clone(vs.TargetLanguages),
		CustomCSS:       customCSS,
		Speaking:        s.sttSpeaking.Load() && !s.IsVoiceSubtitlesPaused(),
		Latest:          latestCopy,
	}
}

// GetSubtitlesOverlayStyle returns the persisted Voice Subtitles overlay CSS and style JSON.
func (s *Session) GetSubtitlesOverlayStyle() (customCSS, styleJSON string) {
	cfg := s.Config()
	if cfg == nil {
		return "", ""
	}
	return cfg.VoiceSubtitles.OverlayCustomCSS, cfg.VoiceSubtitles.OverlayStyleJSON
}

// SaveSubtitlesOverlayStyle persists updated Voice Subtitles overlay CSS and style JSON to config.
func (s *Session) SaveSubtitlesOverlayStyle(customCSS, styleJSON string) error {
	return s.UpdateConfig(func(c *config.Config) {
		c.VoiceSubtitles.OverlayCustomCSS = customCSS
		c.VoiceSubtitles.OverlayStyleJSON = styleJSON
	})
}

// ClearVoiceSubtitles resets active VAD buffers, discards queued utterances, and clears the OBS /overlay/subtitles card.
func (s *Session) ClearVoiceSubtitles() {
	s.sttUttGen.Add(1)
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
	if !testing.Testing() {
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
	hasCustomFactories := s.sttEngineFactory != nil || s.sttSegFactory != nil
	s.sttMu.Unlock()

	if !hasCustomFactories && !stt.IsModelInstalled(baseDir, vs.ModelFamily) {
		s.stopVoiceSubtitlesLocked(false)
		s.notifySTTStatus("Model not installed — click 'Download Model' to enable offline recognition.")
		return
	}

	wantEngineKey := fmt.Sprintf("%s|%s|%d|%s", vs.ModelFamily, baseDir, vs.NumThreads, vs.ComputeDevice)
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
		s.sttUttCh = make(chan []float32, 8)
		s.sttPartialCh = make(chan []float32, 1)
		s.sttStopCh = make(chan struct{})
		uttCh := s.sttUttCh
		partialCh := s.sttPartialCh
		stopCh := s.sttStopCh
		s.sttWg.Go(func() {
			s.voiceSubtitleWorker(uttCh, partialCh, stopCh)
		})
	}
	s.sttMu.Unlock()

	var newEng stt.Engine
	if needNewEngine {
		var err error
		if engFactory != nil {
			newEng, err = engFactory(vs.ModelFamily, baseDir, vs.NumThreads, vs.ComputeDevice != "cpu")
		} else {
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
	s.sttMu.Unlock()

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
	s.sttMu.Lock()
	stopCh := s.sttStopCh
	s.sttStopCh = nil
	s.sttUttCh = nil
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

	if stopCh != nil {
		close(stopCh)
		s.sttWg.Wait()
	}
	if seg != nil {
		_ = seg.Close()
	}
	if eng != nil {
		_ = eng.Close()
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
	select {
	case uttCh <- samples:
	default:
		// If transcription falls 8+ utterances behind, drop the oldest queued segment to stay near real-time.
		select {
		case <-uttCh:
		default:
		}
		select {
		case uttCh <- samples:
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

func (s *Session) voiceSubtitleWorker(uttCh <-chan []float32, partialCh <-chan []float32, stopCh <-chan struct{}) {
	var (
		activeUttID   string
		activeGen     uint64
		lastPartialAt time.Time
	)

	handleFinal := func(samples []float32) {
		// Finalized VAD segment always supersedes any queued interim snapshot.
		select {
		case <-partialCh:
		default:
		}
		if len(samples) > 0 && !s.IsPanicked() {
			if s.sttUttGen.Load() != activeGen {
				activeUttID = ""
			}
			s.processUtteranceSamplesWithID(samples, activeUttID)
		}
		activeUttID = ""
		lastPartialAt = time.Time{}
	}

	for {
		// Strictly prioritize finalized segments over pending interim snapshots.
		select {
		case <-stopCh:
			return
		case samples := <-uttCh:
			handleFinal(samples)
			continue
		default:
		}

		select {
		case <-stopCh:
			return
		case samples := <-uttCh:
			handleFinal(samples)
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
			}
			lastPartialAt = time.Now()
			s.processPartialSamples(samples, activeUttID, activeGen, uttCh)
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

func (s *Session) processPartialSamples(samples []float32, uttID string, gen uint64, uttCh <-chan []float32) {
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

	tr, err := eng.Transcribe(samples, stt.DefaultSampleRate, vs.SpokenLanguages)
	s.sttTranscribing.Store(false)
	if err != nil {
		s.notifySTTStatus("")
		return
	}
	if tr.Latency > 0 {
		s.sttLastDecodeMs.Store(tr.Latency.Milliseconds())
	}

	trimmed := strings.TrimSpace(tr.Text)
	if trimmed == "" || s.IsPanicked() || s.IsVoiceSubtitlesPaused() || s.sttUttGen.Load() != gen || len(uttCh) > 0 {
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
				Lang:       normLang,
				Label:      translate.LanguageBadge(normLang),
				Text:       trimmed,
				IsOriginal: true,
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

func (s *Session) processUtteranceSamples(samples []float32) {
	s.processUtteranceSamplesWithID(samples, "")
}

func (s *Session) processUtteranceSamplesWithID(samples []float32, uttID string) {
	cfg := s.Config()
	if cfg == nil || !cfg.EffectiveVoiceDetectionEnabled() {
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

	tr, err := eng.Transcribe(samples, stt.DefaultSampleRate, vs.SpokenLanguages)
	if err != nil {
		s.sttTranscribing.Store(false)
		s.notifySTTStatus("Transcription error: " + err.Error())
		return
	}
	if tr.Latency > 0 {
		s.sttLastDecodeMs.Store(tr.Latency.Milliseconds())
	}
	if strings.TrimSpace(tr.Text) == "" || s.IsPanicked() {
		s.sttTranscribing.Store(false)
		s.notifySTTStatus("")
		return
	}

	var eval bot.VoiceTranscriptEvent
	if s.botEngine != nil && cfg.EffectiveVoiceCommandsEnabled() {
		eval = s.botEngine.OnVoiceTranscript(tr.Text)
	} else {
		eval = bot.VoiceTranscriptEvent{
			Timestamp:  time.Now(),
			RawText:    strings.TrimSpace(tr.Text),
			Normalized: bot.NormalizeVoiceText(tr.Text),
			Note:       "Voice commands off — transcript only",
		}
	}
	eval.DetectedLang = tr.DetectedLang
	if tr.Latency > 0 {
		eval.DecodeMs = tr.Latency.Milliseconds()
	}
	log.Printf("[STT] Heard (%s, %dms): %q — %s", tr.DetectedLang, eval.DecodeMs, eval.RawText, eval.Note)
	s.recordAndNotifyVoiceTranscript(eval)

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
		s.sttTranscribing.Store(false)
		s.notifySTTStatus("")
		return
	}

	_, trErr := s.processVoiceSubtitleTextWithID(context.Background(), tr.Text, tr.DetectedLang, uttID)
	s.sttTranscribing.Store(false)
	if trErr != nil {
		s.notifySTTStatus("Subtitle translation warning: " + trErr.Error())
	} else {
		s.notifySTTStatus("")
	}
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
	vs := cfg.VoiceSubtitles
	config.NormalizeVoiceSubtitlesConfig(&vs)

	var (
		lines []ws.SubtitleLine
		trErr error
	)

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
		lines = []ws.SubtitleLine{
			{
				Lang:       langCode,
				Label:      translate.LanguageBadge(langCode),
				Text:       trimmed,
				IsOriginal: true,
			},
		}
	} else {
		chain := s.buildTranslationChain(cfg)
		trSvc := s.Translator()
		if trSvc == nil {
			return ws.SubtitleEvent{}, errors.New("translation service unavailable")
		}

		items, err := trSvc.TranslateMulti(ctx, trimmed, detectedLang, vs.TargetLanguages, cfg.Translation.RoutingMode, chain)
		trErr = err
		lines = make([]ws.SubtitleLine, 0, len(items))
		for _, it := range items {
			if strings.TrimSpace(it.Text) == "" {
				continue
			}
			lines = append(lines, ws.SubtitleLine{
				Lang:       it.Lang,
				Label:      it.LanguageBadge,
				Text:       it.Text,
				IsOriginal: it.IsOriginal,
			})
		}
	}
	log.Printf("[VoiceSubtitles] Source (%s): %q -> %d target lines (err=%v)", detectedLang, trimmed, len(lines), trErr)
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
