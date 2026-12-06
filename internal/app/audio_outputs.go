package app

import (
	"context"
	"errors"
	"fmt"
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

func (s *Session) resolveOutputPlayer(outputID string) (audio.Player, error) {
	clean := strings.TrimSpace(outputID)
	if clean == "" {
		return s.Player(), nil
	}
	if s.closed.Load() {
		return nil, errors.New("session is closed")
	}
	cfg := s.Config()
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
	s.extraOutputsMu.Unlock()

	if discardPlayer != nil {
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
		_ = p.Close()
	}
}

func (s *Session) extraPlayersSnapshot() []audio.Player {
	s.extraOutputsMu.Lock()
	defer s.extraOutputsMu.Unlock()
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
	for _, p := range s.extraPlayersSnapshot() {
		p.PanicStop()
	}
}

func (s *Session) resetPanicExtraAudioOutputs() {
	for _, p := range s.extraPlayersSnapshot() {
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
		_ = p.Close()
	}
}

// PlaySoundWithOptions synthesizes a built-in alert/beep preset or decodes a .wav/.mp3 file,
// scales volume, and routes playback to outputID (empty = primary Audio Output).
func (s *Session) PlaySoundWithOptions(ctx context.Context, outputID, presetID, path string, volume float32, finishBeforeContinuing bool) (float64, error) {
	if s.IsPanicked() {
		return 0, nil
	}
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
