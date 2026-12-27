package app

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

type fakeOutputPlayer struct {
	mu           sync.Mutex
	volumeBits   atomic.Uint32
	playCalls    int
	lastGain     float32
	lastSamples  int
	playedOpts   []audio.PlayOptions
	panicStopped atomic.Int32
	resetPanics  atomic.Int32
	closed       atomic.Bool
}

func newFakeOutputPlayer() *fakeOutputPlayer {
	p := &fakeOutputPlayer{}
	p.SetVolume(1.0)
	return p
}

func (f *fakeOutputPlayer) Play(samples []float32, sampleRate int) error {
	return f.PlayWithOptions(samples, sampleRate, audio.PlayOptions{Gain: 1.0})
}

func (f *fakeOutputPlayer) PlayWithOptions(samples []float32, _ int, opts audio.PlayOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.playCalls++
	f.lastGain = opts.Gain
	f.lastSamples = len(samples)
	f.playedOpts = append(f.playedOpts, opts)
	return nil
}

func (f *fakeOutputPlayer) Pause()                                    {}
func (f *fakeOutputPlayer) Resume()                                   {}
func (f *fakeOutputPlayer) ResumeFromSentenceStart()                  {}
func (f *fakeOutputPlayer) RewindSentence()                           {}
func (f *fakeOutputPlayer) IsPaused() bool                            { return false }
func (f *fakeOutputPlayer) MarkSentenceBoundary()                     {}
func (f *fakeOutputPlayer) Stop()                                     {}
func (f *fakeOutputPlayer) PanicStop()                                { f.panicStopped.Add(1) }
func (f *fakeOutputPlayer) ResetPanic()                               { f.resetPanics.Add(1) }
func (f *fakeOutputPlayer) SwitchDevice(string) error                 { return nil }
func (f *fakeOutputPlayer) SetVolume(v float32)                       { f.volumeBits.Store(uint32(v * 1000)) }
func (f *fakeOutputPlayer) Volume() float32                           { return float32(f.volumeBits.Load()) / 1000 }
func (f *fakeOutputPlayer) IsPlaying() bool                           { return false }
func (f *fakeOutputPlayer) Close() error                              { f.closed.Store(true); return nil }
func (f *fakeOutputPlayer) SetFallbackListener(func(reason string))   {}

type fakeTTSEngine struct{}

func (f *fakeTTSEngine) Synthesize(string, string, float32) ([]float32, int, error) {
	return []float32{0.1, -0.1, 0.2}, 24000, nil
}
func (f *fakeTTSEngine) Voices() []string { return []string{"af_bella"} }
func (f *fakeTTSEngine) NumSpeakers() int { return 1 }
func (f *fakeTTSEngine) Close() error     { return nil }

func TestSessionExtraAudioOutputsLifecycleFailClosedAndTTS(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = true
	cfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "hp", Name: "Headphones (Private)", DeviceID: "dev-hp-1", DeviceName: "GoXLR Headphones", Volume: 0.7},
	}

	sess := NewSession(cfg, nil, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	primary := newFakeOutputPlayer()
	sess.SetPlayer(primary)
	sess.SetEngine(&fakeTTSEngine{})

	var mu sync.Mutex
	opened := make(map[string][]*fakeOutputPlayer)
	var failDevice atomic.Bool
	sess.SetExtraPlayerFactory(func(deviceID string) (audio.Player, error) {
		if failDevice.Load() {
			return nil, errors.New("hardware disconnected")
		}
		p := newFakeOutputPlayer()
		mu.Lock()
		opened[deviceID] = append(opened[deviceID], p)
		mu.Unlock()
		return p, nil
	})

	// 1. Built-in beep routed to named output "hp" plays ONLY on headphones, never primary.
	dur, err := sess.PlaySoundWithOptions(context.Background(), "hp", "double_beep", "", 0.8, false)
	require.NoError(t, err)
	require.Greater(t, dur, 0.0)

	mu.Lock()
	hpPlayers := opened["dev-hp-1"]
	mu.Unlock()
	require.Len(t, hpPlayers, 1)
	require.Equal(t, 1, hpPlayers[0].playCalls)
	require.InDelta(t, 0.8, float64(hpPlayers[0].lastGain), 0.01)
	require.InDelta(t, 0.7, float64(hpPlayers[0].Volume()), 0.01)
	require.Equal(t, 0, primary.playCalls, "secondary output sound must not touch primary player")

	// 2. SpeakCustom with OutputID routes serialized TTS to secondary output via Queue.
	require.NoError(t, sess.SpeakCustom(ws.SpeakRequest{
		Text:     "Microphone is muted",
		OutputID: "hp",
	}))
	require.Eventually(t, func() bool {
		hpPlayers[0].mu.Lock()
		defer hpPlayers[0].mu.Unlock()
		return hpPlayers[0].playCalls == 2
	}, 2*time.Second, 15*time.Millisecond)
	require.Equal(t, 0, primary.playCalls, "secondary TTS must not leak onto primary player")

	// 3. Unknown output fails closed without leaking to primary.
	_, err = sess.PlaySoundWithOptions(context.Background(), "missing-out", "soft_beep", "", 1.0, false)
	require.Error(t, err)
	require.Equal(t, 0, primary.playCalls)

	// 4. Panic stops active extra outputs and ResetPanic restores them.
	sess.Panic()
	require.GreaterOrEqual(t, hpPlayers[0].panicStopped.Load(), int32(1))
	sess.ClearPanic()
	require.GreaterOrEqual(t, hpPlayers[0].resetPanics.Load(), int32(1))

	// 5. Updating target device closes stale extra player and fails closed if new device is unplugged.
	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.Audio.Outputs[0].DeviceID = "dev-hp-2"
	}))
	require.True(t, hpPlayers[0].closed.Load())

	failDevice.Store(true)
	_, err = sess.PlaySoundWithOptions(context.Background(), "hp", "soft_beep", "", 1.0, false)
	require.Error(t, err)
	require.Equal(t, 0, primary.playCalls)

	// 6. When device comes back, TestAudioOutput plays gentle chime cleanly; deleting closes player.
	failDevice.Store(false)
	require.NoError(t, sess.TestAudioOutput("hp"))
	mu.Lock()
	hpPlayers2 := opened["dev-hp-2"]
	mu.Unlock()
	require.Len(t, hpPlayers2, 1)
	require.Equal(t, 1, hpPlayers2[0].playCalls)

	require.NoError(t, sess.UpdateConfig(func(c *config.Config) {
		c.Audio.Outputs = nil
	}))
	require.True(t, hpPlayers2[0].closed.Load())
}

func TestSessionSpatialAudioSweepPlaysLeftCenterRight(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Audio.SpatialAudio.StageWidthDeg = 80
	cfg.Audio.SpatialAudio.DistanceM = 4.0
	cfg.Audio.SpatialAudio.RoomAmbience = 0.25

	sess := NewSession(cfg, nil, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	primary := newFakeOutputPlayer()
	sess.SetPlayer(primary)
	sess.SetEngine(&fakeTTSEngine{})

	require.NoError(t, sess.TestSpatialAudioSweep(context.Background()))

	primary.mu.Lock()
	opts := append([]audio.PlayOptions(nil), primary.playedOpts...)
	primary.mu.Unlock()

	require.Len(t, opts, 4)
	for i, o := range opts {
		require.NotNil(t, o.Spatial, "cue %d missing Spatial options", i)
		require.InDelta(t, 0.25, float64(o.Spatial.RoomAmbience), 0.001)
	}
	require.Less(t, opts[0].Spatial.Position.AzimuthDeg, float32(-50))
	require.InDelta(t, 2.80, float64(opts[0].Spatial.Position.DistanceM), 0.05)
	require.InDelta(t, 0.0, float64(opts[1].Spatial.Position.AzimuthDeg), 0.001)
	require.InDelta(t, 4.00, float64(opts[1].Spatial.Position.DistanceM), 0.05)
	require.Greater(t, opts[2].Spatial.Position.AzimuthDeg, float32(40))
	require.InDelta(t, 6.00, float64(opts[2].Spatial.Position.DistanceM), 0.05)
	require.Greater(t, opts[2].Spatial.Position.ElevationDeg, float32(10))
	require.Greater(t, opts[3].Spatial.Position.AzimuthDeg, float32(50))
	require.InDelta(t, 2.80, float64(opts[3].Spatial.Position.DistanceM), 0.05)
}

type panicTriggerEngine struct {
	fakeTTSEngine
	onSynth func(text string)
}

func (e *panicTriggerEngine) Synthesize(text, voice string, speed float32) ([]float32, int, error) {
	if e.onSynth != nil {
		e.onSynth(text)
	}
	return e.fakeTTSEngine.Synthesize(text, voice, speed)
}

type activeCuePlayer struct {
	*fakeOutputPlayer
	playing atomic.Bool
	paused  atomic.Bool
}

func (p *activeCuePlayer) IsPlaying() bool {
	return p.playing.Load()
}

func (p *activeCuePlayer) IsPaused() bool {
	return p.paused.Load()
}

func (p *activeCuePlayer) PanicStop() {
	p.playing.Store(false)
	p.fakeOutputPlayer.PanicStop()
}

type bogusRateEngine struct {
	fakeTTSEngine
	rate int
}

func (e *bogusRateEngine) Synthesize(string, string, float32) ([]float32, int, error) {
	return []float32{0.1, -0.1, 0.2}, e.rate, nil
}

func TestSessionSpatialAudioSweepRespectsPanicDuringSynthesis(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	sess := NewSession(cfg, nil, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	primary := newFakeOutputPlayer()
	sess.SetPlayer(primary)
	sess.SetEngine(&panicTriggerEngine{
		onSynth: func(string) {
			sess.Panic()
		},
	})

	require.ErrorIs(t, sess.TestSpatialAudioSweep(context.Background()), ErrSpatialSweepInterrupted)
	// Calling while already panicked also reports ErrSpatialSweepInterrupted.
	require.ErrorIs(t, sess.TestSpatialAudioSweep(context.Background()), ErrSpatialSweepInterrupted)
	primary.mu.Lock()
	calls := primary.playCalls
	primary.mu.Unlock()
	require.Equal(t, 0, calls)

	// Clear panic and verify Panic -> ClearPanic mid-synthesis still revokes the stale sweep.
	sess.ClearPanic()
	sess.SetEngine(&panicTriggerEngine{
		onSynth: func(string) {
			sess.Panic()
			sess.ClearPanic()
		},
	})
	require.ErrorIs(t, sess.TestSpatialAudioSweep(context.Background()), ErrSpatialSweepInterrupted)
	primary.mu.Lock()
	callsAfterClear := primary.playCalls
	primary.mu.Unlock()
	require.Equal(t, 0, callsAfterClear)

	// Verify waitPlayerSweepCue exits with ErrSpatialSweepInterrupted both when active and when
	// IsPlaying() has already become false after PanicStop().
	active := &activeCuePlayer{fakeOutputPlayer: newFakeOutputPlayer()}
	active.playing.Store(true)
	startEpoch := sess.panicEpoch()
	sess.Panic()
	sess.ClearPanic()
	require.ErrorIs(t, waitPlayerSweepCue(context.Background(), sess, active, startEpoch), ErrSpatialSweepInterrupted)
	require.Equal(t, int32(0), active.panicStopped.Load())

	active.playing.Store(false)
	require.ErrorIs(t, waitPlayerSweepCue(context.Background(), sess, active, startEpoch), ErrSpatialSweepInterrupted)

	// Verify absurd engine sample rates fall back cleanly to the 24 kHz built-in tone (8400 samples).
	tonePlayer := newFakeOutputPlayer()
	sess.SetPlayer(tonePlayer)
	sess.SetEngine(&bogusRateEngine{rate: 10})
	require.NoError(t, sess.TestSpatialAudioSweep(context.Background()))
	tonePlayer.mu.Lock()
	toneCalls := tonePlayer.playCalls
	toneLen := tonePlayer.lastSamples
	tonePlayer.mu.Unlock()
	require.Equal(t, 4, toneCalls)
	require.Equal(t, 8400, toneLen)
}

func TestSessionSpatialAudioSweepPausedCancelledAndQueueResumeResetsNamedOutputs(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Audio.Outputs = []config.AudioOutputDef{
		{ID: "hp", Name: "Headphones", DeviceID: "dev-hp-1", DeviceName: "Headphones", Volume: 0.8},
	}
	sess := NewSession(cfg, nil, config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	// 1. Paused primary player returns ErrSpatialSweepPaused without hanging.
	pausedPlayer := &activeCuePlayer{fakeOutputPlayer: newFakeOutputPlayer()}
	pausedPlayer.paused.Store(true)
	sess.SetPlayer(pausedPlayer)
	sess.SetEngine(&fakeTTSEngine{})
	require.ErrorIs(t, sess.TestSpatialAudioSweep(context.Background()), ErrSpatialSweepPaused)

	// 2. Cancelled context at the end of waitPlayerSweepCue propagates context.Canceled even if not playing.
	pausedPlayer.paused.Store(false)
	pausedPlayer.playing.Store(false)
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, waitPlayerSweepCue(cancelCtx, sess, pausedPlayer, sess.panicEpoch()), context.Canceled)

	// 3. Dashboard-style sess.Queue().Resume() resets cached named extra outputs after sess.Panic().
	named := newFakeOutputPlayer()
	sess.SetExtraPlayerFactory(func(string) (audio.Player, error) {
		return named, nil
	})
	require.NoError(t, sess.TestAudioOutput("hp"))
	sess.Panic()
	require.Equal(t, int32(1), named.panicStopped.Load())
	resetsBefore := named.resetPanics.Load()
	sess.Queue().Resume()
	require.Equal(t, resetsBefore+1, named.resetPanics.Load())
}

func TestSessionSecondaryOutputPanicDuringOpen(t *testing.T) {
	t.Parallel()
	t.Run("play_sound_with_options", func(t *testing.T) {
		t.Parallel()
		cfg := config.DefaultConfig()
		cfg.Audio.Outputs = []config.AudioOutputDef{
			{ID: "hp", Name: "Headphones", DeviceID: "dev-hp-race", DeviceName: "Headphones", Volume: 0.9},
		}
		sess := NewSession(cfg, nil, config.NewMemoryStore(cfg))
		defer func() { _ = sess.Close() }()

		primary := newFakeOutputPlayer()
		sess.SetPlayer(primary)

		opening := make(chan struct{})
		release := make(chan struct{})
		var opened *fakeOutputPlayer
		sess.SetExtraPlayerFactory(func(string) (audio.Player, error) {
			close(opening)
			<-release
			opened = newFakeOutputPlayer()
			return opened, nil
		})

		errCh := make(chan error, 1)
		go func() {
			_, err := sess.PlaySoundWithOptions(context.Background(), "hp", "gentle_chime", "", 1.0, false)
			errCh <- err
		}()

		select {
		case <-opening:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for secondary output open")
		}
		sess.Panic()
		close(release)

		select {
		case err := <-errCh:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for PlaySoundWithOptions")
		}

		require.NotNil(t, opened)
		require.GreaterOrEqual(t, opened.panicStopped.Load(), int32(1), "newly opened secondary output must be panicked immediately")
		opened.mu.Lock()
		plays := opened.playCalls
		opened.mu.Unlock()
		require.Equal(t, 0, plays, "panicked secondary output must not emit audio")

		sess.ClearPanic()
		require.GreaterOrEqual(t, opened.resetPanics.Load(), int32(1), "ClearPanic must reset newly opened secondary output")
	})

	t.Run("direct_resolve_output_player", func(t *testing.T) {
		t.Parallel()
		cfg := config.DefaultConfig()
		cfg.Audio.Outputs = []config.AudioOutputDef{
			{ID: "hp", Name: "Headphones", DeviceID: "dev-hp-race-2", DeviceName: "Headphones", Volume: 0.9},
		}
		sess := NewSession(cfg, nil, config.NewMemoryStore(cfg))
		defer func() { _ = sess.Close() }()

		opening := make(chan struct{})
		release := make(chan struct{})
		var opened *fakeOutputPlayer
		sess.SetExtraPlayerFactory(func(string) (audio.Player, error) {
			close(opening)
			<-release
			opened = newFakeOutputPlayer()
			return opened, nil
		})

		errCh := make(chan error, 1)
		go func() {
			_, err := sess.ResolveOutputPlayer("hp")
			errCh <- err
		}()

		select {
		case <-opening:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for secondary output open")
		}
		sess.Panic()
		close(release)

		select {
		case err := <-errCh:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for ResolveOutputPlayer")
		}

		require.NotNil(t, opened)
		require.GreaterOrEqual(t, opened.panicStopped.Load(), int32(1), "ResolveOutputPlayer must panic player registered while panicked")
	})
}
