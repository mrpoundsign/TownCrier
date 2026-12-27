package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type managedAudioOutput struct {
	deviceID string
	player   audio.Player
}

// SetExtraPlayerFactory overrides the player constructor for named secondary audio outputs (for tests).
func (s *Session) SetExtraPlayerFactory(fn func(deviceID string) (audio.Player, error)) {
	s.extraOutputsMu.Lock()
	defer s.extraOutputsMu.Unlock()
	s.extraPlayerFactory = fn
}

// ResolveOutputPlayer returns the audio.Player for outputID (empty = primary Audio Output).
// Named secondary outputs are opened lazily on first use and fail closed if unavailable.
func (s *Session) ResolveOutputPlayer(outputID string) (audio.Player, error) {
	return s.resolveOutputPlayer(outputID)
}

func (s *Session) resolveOutputPlayer(outputID string) (audio.Player, error) {
	clean := strings.TrimSpace(outputID)
	if clean == "" {
		return s.Player(), nil
	}
	if s.closed.Load() {
		return nil, errors.New("session is closed")
	}
	cfg := s.ConfigSnapshot()
	if cfg == nil {
		return nil, fmt.Errorf("audio output %q unavailable", clean)
	}
	def, ok := cfg.Audio.FindAudioOutput(clean)
	if !ok {
		return nil, fmt.Errorf("audio output %q not found", clean)
	}

	var stalePlayer audio.Player
	s.extraOutputsMu.Lock()
	if s.closed.Load() {
		s.extraOutputsMu.Unlock()
		return nil, errors.New("session is closed")
	}
	if existing := s.extraPlayers[def.ID]; existing != nil {
		if existing.deviceID == def.DeviceID && existing.player != nil {
			existing.player.SetVolume(def.Volume)
			p := existing.player
			s.extraOutputsMu.Unlock()
			return p, nil
		}
		stalePlayer = existing.player
		delete(s.extraPlayers, def.ID)
	}
	factory := s.extraPlayerFactory
	s.extraOutputsMu.Unlock()

	if stalePlayer != nil {
		if q := s.Queue(); q != nil {
			q.UntrackPreviewPlayer(stalePlayer)
		}
		_ = stalePlayer.Close()
	}

	if factory == nil {
		factory = func(deviceID string) (audio.Player, error) {
			return audio.NewStrictPlayer(deviceID)
		}
	}
	p, err := factory(def.DeviceID)
	if err != nil {
		return nil, fmt.Errorf("open audio output %q: %w", def.Name, err)
	}
	if p == nil {
		return nil, fmt.Errorf("audio output %q opened nil player", def.Name)
	}
	p.SetVolume(def.Volume)

	var discardPlayer audio.Player
	s.extraOutputsMu.Lock()
	if s.closed.Load() {
		s.extraOutputsMu.Unlock()
		_ = p.Close()
		return nil, errors.New("session is closed")
	}
	if s.extraPlayers == nil {
		s.extraPlayers = make(map[string]*managedAudioOutput)
	}
	if raced := s.extraPlayers[def.ID]; raced != nil {
		if raced.deviceID == def.DeviceID && raced.player != nil {
			raced.player.SetVolume(def.Volume)
			discardPlayer = p
			p = raced.player
		} else {
			discardPlayer = raced.player
			s.extraPlayers[def.ID] = &managedAudioOutput{
				deviceID: def.DeviceID,
				player:   p,
			}
		}
	} else {
		s.extraPlayers[def.ID] = &managedAudioOutput{
			deviceID: def.DeviceID,
			player:   p,
		}
	}
	needsPanic := s.extraOutputsPanicked
	s.extraOutputsMu.Unlock()

	if needsPanic {
		p.PanicStop()
		s.extraOutputsMu.Lock()
		cleared := !s.extraOutputsPanicked
		s.extraOutputsMu.Unlock()
		if cleared {
			p.ResetPanic()
		}
	}

	if discardPlayer != nil {
		if q := s.Queue(); q != nil {
			q.UntrackPreviewPlayer(discardPlayer)
		}
		_ = discardPlayer.Close()
	}
	return p, nil
}

// SyncAudioOutputs reconciles open named secondary players with the latest AudioConfig.Outputs.
// Removed outputs or outputs whose target hardware device changed are closed safely outside locks.
func (s *Session) SyncAudioOutputs(cfg *config.Config) {
	byID := make(map[string]config.AudioOutputDef)
	if cfg != nil {
		for _, out := range cfg.Audio.Outputs {
			byID[out.ID] = out
		}
	}

	var toClose []audio.Player
	s.extraOutputsMu.Lock()
	for id, entry := range s.extraPlayers {
		def, exists := byID[id]
		if !exists || entry == nil || entry.player == nil || entry.deviceID != def.DeviceID {
			if entry != nil && entry.player != nil {
				toClose = append(toClose, entry.player)
			}
			delete(s.extraPlayers, id)
			continue
		}
		entry.player.SetVolume(def.Volume)
	}
	s.extraOutputsMu.Unlock()

	for _, p := range toClose {
		if q := s.Queue(); q != nil {
			q.UntrackPreviewPlayer(p)
		}
		_ = p.Close()
	}
}

func (s *Session) extraPlayersSnapshotLocked() []audio.Player {
	if len(s.extraPlayers) == 0 {
		return nil
	}
	out := make([]audio.Player, 0, len(s.extraPlayers))
	for _, entry := range s.extraPlayers {
		if entry != nil && entry.player != nil {
			out = append(out, entry.player)
		}
	}
	return out
}

func (s *Session) panicExtraAudioOutputs() {
	s.extraOutputsMu.Lock()
	s.extraOutputsPanicked = true
	players := s.extraPlayersSnapshotLocked()
	s.extraOutputsMu.Unlock()

	for _, p := range players {
		p.PanicStop()
	}
}

func (s *Session) resetPanicExtraAudioOutputs() {
	s.extraOutputsMu.Lock()
	s.extraOutputsPanicked = false
	players := s.extraPlayersSnapshotLocked()
	s.extraOutputsMu.Unlock()

	for _, p := range players {
		p.ResetPanic()
	}
}

func (s *Session) closeExtraAudioOutputs() {
	s.extraOutputsMu.Lock()
	var toClose []audio.Player
	for id, entry := range s.extraPlayers {
		if entry != nil && entry.player != nil {
			toClose = append(toClose, entry.player)
		}
		delete(s.extraPlayers, id)
	}
	s.extraOutputsMu.Unlock()

	for _, p := range toClose {
		if q := s.Queue(); q != nil {
			q.UntrackPreviewPlayer(p)
		}
		_ = p.Close()
	}
}

// PlaySoundWithOptions synthesizes a built-in alert/beep preset or decodes a .wav/.mp3 file,
// scales volume, and routes playback to outputID (empty = primary Audio Output).
func (s *Session) PlaySoundWithOptions(ctx context.Context, outputID, presetID, path string, volume float32, finishBeforeContinuing bool) (float64, error) {
	if s.IsPanicked() {
		return 0, nil
	}
	startEpoch := s.panicEpoch()
	cleanPreset := strings.TrimSpace(presetID)
	cleanPath := strings.TrimSpace(path)

	var (
		samples []float32
		rate    int
		err     error
	)
	switch {
	case cleanPreset != "":
		var ok bool
		samples, ok = audio.SynthesizeSoundPreset(cleanPreset, audio.AlertSampleRate)
		if !ok {
			return 0, fmt.Errorf("unknown built-in sound preset %q", cleanPreset)
		}
		rate = audio.AlertSampleRate
	case cleanPath != "":
		samples, rate, err = audio.LoadAlertSoundFile(cleanPath)
		if err != nil {
			return 0, err
		}
	default:
		return 0, errors.New("either sound preset or file path must be specified")
	}

	var durationSec float64
	if rate > 0 {
		durationSec = float64(len(samples)) / float64(rate)
	}
	gain := volume
	if gain <= 0 {
		gain = 1.0
	}
	if gain > 2.0 {
		gain = 2.0
	}

	cleanOut := strings.TrimSpace(outputID)
	player, err := s.resolveOutputPlayer(cleanOut)
	if err != nil {
		return 0, err
	}
	if player == nil {
		if cleanOut != "" {
			return 0, fmt.Errorf("audio output %q unavailable", cleanOut)
		}
		return durationSec, nil
	}
	if s.IsPanicked() || s.panicEpoch() != startEpoch {
		return 0, nil
	}
	if err := player.PlayWithOptions(samples, rate, audio.PlayOptions{Gain: gain, Pan: 0}); err != nil {
		return 0, err
	}
	if finishBeforeContinuing && durationSec > 0 {
		waitDur := time.Duration(min(durationSec, 300.0) * float64(time.Second))
		if waitDur > 0 {
			timer := time.NewTimer(waitDur)
			defer timer.Stop()
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
		}
	}
	return durationSec, nil
}

// TestAudioOutput plays a short test chime on a configured audio output ID (empty = primary output).
func (s *Session) TestAudioOutput(outputID string) error {
	_, err := s.PlaySoundWithOptions(context.Background(), outputID, "gentle_chime", "", 1.0, false)
	return err
}

var (
	// ErrSpatialSweepInterrupted is returned when Emergency Panic Mute interrupts a 3D sweep test.
	ErrSpatialSweepInterrupted = errors.New("3D spatial sweep interrupted by Emergency Panic Mute")
	// ErrSpatialSweepPaused is returned when speech is paused on the primary player before or during a 3D sweep test.
	ErrSpatialSweepPaused = errors.New("resume speech before running the 3D spatial sweep")
)

// TestSpatialAudioSweep plays sequential spatialized cues (Front Left -> Center -> Back Row Right -> Front Right)
// using the configured stage width and room ambience on the primary audio player.
func (s *Session) TestSpatialAudioSweep(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.IsPanicked() {
		return ErrSpatialSweepInterrupted
	}
	player := s.Player()
	if player == nil {
		return errors.New("audio player unavailable")
	}
	if player.IsPaused() {
		return ErrSpatialSweepPaused
	}

	stageWidth := config.DefaultSpatialStageWidthDeg
	baseDist := config.DefaultSpatialDistanceM
	ambience := config.DefaultSpatialRoomAmbience
	voice := "af_bella"
	var speed float32 = 1.0
	if cfg := s.ConfigSnapshot(); cfg != nil {
		spatial := config.NormalizeSpatialAudioConfig(cfg.Audio.SpatialAudio)
		stageWidth = spatial.StageWidthDeg
		baseDist = spatial.DistanceM
		ambience = spatial.RoomAmbience
		if v := strings.TrimSpace(cfg.GlobalChatRules.DefaultVoice); v != "" {
			voice = v
		}
		if cfg.GlobalChatRules.DefaultSpeed > 0 {
			speed = cfg.GlobalChatRules.DefaultSpeed
		}
	}

	frontRowDist := min(max(baseDist*0.70, float32(0.9)), float32(6.0))
	backRowDist := min(max(baseDist*1.50, float32(1.4)), float32(7.5))

	cues := []struct {
		text string
		pos  audio.SpatialPosition
	}{
		{
			text: "Front row, on your left.",
			pos:  audio.SpatialPosition{AzimuthDeg: -stageWidth * 0.85, ElevationDeg: -4.0, DistanceM: frontRowDist},
		},
		{
			text: "Center stage, right ahead.",
			pos:  audio.SpatialPosition{AzimuthDeg: 0.0, ElevationDeg: 0.0, DistanceM: baseDist},
		},
		{
			text: "Further back, on your right.",
			pos:  audio.SpatialPosition{AzimuthDeg: stageWidth * 0.70, ElevationDeg: 14.0, DistanceM: backRowDist},
		},
		{
			text: "Front row, on your right.",
			pos:  audio.SpatialPosition{AzimuthDeg: stageWidth * 0.85, ElevationDeg: -4.0, DistanceM: frontRowDist},
		},
	}

	if s.IsPanicked() {
		return ErrSpatialSweepInterrupted
	}
	startEpoch := s.panicEpoch()

	eng := s.Engine()
	for i, cue := range cues {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.IsPanicked() || s.panicEpoch() != startEpoch {
			return ErrSpatialSweepInterrupted
		}
		if player.IsPaused() {
			return ErrSpatialSweepPaused
		}

		var samples []float32
		sr := 24000
		if eng != nil {
			if synthSamples, synthSR, err := eng.Synthesize(cue.text, voice, speed); err == nil && len(synthSamples) > 0 {
				if prepSamples, prepSR, prepErr := audio.PrepareSpatialPCM(synthSamples, synthSR); prepErr == nil {
					samples = prepSamples
					sr = prepSR
				}
			}
		}
		if len(samples) == 0 {
			samples = synthesizeSpatialTestTone(sr)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.IsPanicked() || s.panicEpoch() != startEpoch {
			return ErrSpatialSweepInterrupted
		}
		if player.IsPaused() {
			return ErrSpatialSweepPaused
		}

		if err := player.PlayWithOptions(samples, sr, audio.PlayOptions{
			Gain: 1.0,
			Spatial: &audio.SpatialOptions{
				Position:     cue.pos,
				RoomAmbience: ambience,
				Gain:         1.0,
			},
		}); err != nil {
			return err
		}

		if s.IsPanicked() || s.panicEpoch() != startEpoch {
			return ErrSpatialSweepInterrupted
		}
		if err := waitPlayerSweepCue(ctx, s, player, startEpoch); err != nil {
			return err
		}
		if i < len(cues)-1 {
			pauseTimer := time.NewTimer(120 * time.Millisecond)
			select {
			case <-ctx.Done():
				pauseTimer.Stop()
				return ctx.Err()
			case <-pauseTimer.C:
			}
		}
	}
	return nil
}

func waitPlayerSweepCue(ctx context.Context, s *Session, player audio.Player, startEpoch uint64) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for player.IsPlaying() {
		if s.IsPanicked() || s.panicEpoch() != startEpoch {
			return ErrSpatialSweepInterrupted
		}
		if player.IsPaused() {
			return ErrSpatialSweepPaused
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	if s.IsPanicked() || s.panicEpoch() != startEpoch {
		return ErrSpatialSweepInterrupted
	}
	return ctx.Err()
}

func synthesizeSpatialTestTone(sampleRate int) []float32 {
	if sampleRate <= 0 {
		sampleRate = 24000
	}
	n := sampleRate * 35 / 100 // 350ms
	out := make([]float32, n)
	fade := max(1, sampleRate/50) // 20ms fade in/out
	for i := range n {
		t := float64(i) / float64(sampleRate)
		env := 1.0
		if i < fade {
			env = float64(i) / float64(fade)
		} else if i >= n-fade {
			env = float64(n-1-i) / float64(fade)
		}
		// Rich vocal-band harmonic stack so HRTF head-shadow and pinna notches are clearly audible.
		sig := 0.22*math.Sin(2*math.Pi*220*t) +
			0.20*math.Sin(2*math.Pi*440*t) +
			0.16*math.Sin(2*math.Pi*880*t) +
			0.12*math.Sin(2*math.Pi*1450*t) +
			0.09*math.Sin(2*math.Pi*2400*t) +
			0.06*math.Sin(2*math.Pi*3600*t)
		out[i] = float32(sig * env * 0.7)
	}
	return out
}
