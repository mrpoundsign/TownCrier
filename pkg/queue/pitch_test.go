package queue

import (
	"math"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

type toneEngine struct {
	samples    []float32
	sampleRate int
	streaming  bool
}

func (e *toneEngine) Synthesize(_ string, _ string, _ float32) ([]float32, int, error) {
	cp := make([]float32, len(e.samples))
	copy(cp, e.samples)
	return cp, e.sampleRate, nil
}

func (e *toneEngine) Voices() []string { return []string{"af_bella"} }
func (e *toneEngine) NumSpeakers() int { return 1 }
func (e *toneEngine) Close() error     { return nil }

type streamingToneEngine struct {
	toneEngine
}

func (e *streamingToneEngine) SynthesizeStream(_ string, _ string, _ float32, onChunk tts.StreamCallback) error {
	cp := make([]float32, len(e.samples))
	copy(cp, e.samples)
	if onChunk != nil {
		onChunk(cp, e.sampleRate)
	}
	return nil
}

func makeTestTone(sr int, freqHz float64, durSec float64) []float32 {
	n := int(float64(sr) * durSec)
	out := make([]float32, n)
	for i := range n {
		out[i] = float32(0.5 * math.Sin(2.0*math.Pi*freqHz*float64(i)/float64(sr)))
	}
	return out
}

func TestQueueAppliesPitchAndCustomBlendPitch(t *testing.T) {
	t.Cleanup(func() { tts.SetCustomVoiceBlends(nil) })

	const sr = 24000
	baseTone := makeTestTone(sr, 180.0, 0.4)
	wantShifted := audio.ShiftPitchSemitones(baseTone, sr, 6.0)

	tts.SetCustomVoiceBlends([]config.CustomVoiceBlend{
		{
			ID:      "kokoro_blend:squeak",
			Name:    "Squeak",
			Family:  "kokoro",
			VoiceA:  "af_bella",
			VoiceB:  "af_sky",
			WeightB: 0.5,
			Pitch:   4.0,
		},
	})

	for _, mode := range []struct {
		name      string
		streaming bool
	}{
		{name: "non_streaming", streaming: false},
		{name: "streaming", streaming: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			player := &mockPlayer{}
			var eng tts.Engine
			if mode.streaming {
				eng = &streamingToneEngine{toneEngine{samples: baseTone, sampleRate: sr, streaming: true}}
			} else {
				eng = &toneEngine{samples: baseTone, sampleRate: sr}
			}

			cfg := config.DefaultConfig()
			q := NewQueue(player, eng, func() *config.Config { return cfg })
			defer q.Close()

			doneCh := make(chan struct{}, 2)
			q.SetOnItemFinished(func(_ *Item) { doneCh <- struct{}{} })

			// 1. Item.Pitch (+2.0) + CustomBlend.Pitch (+4.0) => effective +6.0 semitones
			if err := q.Enqueue(&Item{
				ID:      "pitched-1",
				Text:    "hello pitched",
				VoiceID: "kokoro_blend:squeak",
				Speed:   1.0,
				Pitch:   2.0,
			}); err != nil {
				t.Fatalf("Enqueue failed: %v", err)
			}
			select {
			case <-doneCh:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for pitched playback")
			}

			player.mu.Lock()
			got := append([]float32(nil), player.samples...)
			player.samples = player.samples[:0]
			player.mu.Unlock()

			if len(got) != len(wantShifted) {
				t.Fatalf("shifted sample count = %d, want %d", len(got), len(wantShifted))
			}
			var maxDiff float64
			for i := range got {
				if d := math.Abs(float64(got[i] - wantShifted[i])); d > maxDiff {
					maxDiff = d
				}
			}
			if maxDiff > 1e-5 {
				t.Errorf("queue pitch-shifted output diverged from audio.ShiftPitchSemitones(+6st): maxDiff=%v", maxDiff)
			}

			// 2. Neutral pitch (0 st on standard voice) passes through untouched.
			if err := q.Enqueue(&Item{
				ID:      "neutral-1",
				Text:    "hello neutral",
				VoiceID: "af_bella",
				Speed:   1.0,
				Pitch:   0,
			}); err != nil {
				t.Fatalf("Enqueue neutral failed: %v", err)
			}
			select {
			case <-doneCh:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for neutral playback")
			}

			player.mu.Lock()
			gotNeutral := append([]float32(nil), player.samples...)
			player.mu.Unlock()

			if len(gotNeutral) != len(baseTone) {
				t.Fatalf("neutral sample count = %d, want %d", len(gotNeutral), len(baseTone))
			}
			for i := range gotNeutral {
				if gotNeutral[i] != baseTone[i] {
					t.Fatalf("neutral sample[%d] = %v, want exact pass-through %v", i, gotNeutral[i], baseTone[i])
				}
			}
		})
	}
}
