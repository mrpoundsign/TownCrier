package audio

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuiltinSoundPresetsCatalogAndSynthesis(t *testing.T) {
	presets := BuiltinSoundPresets()
	require.Len(t, presets, 8)

	seenIDs := make(map[string]bool, len(presets))
	for _, p := range presets {
		require.NotEmpty(t, p.ID)
		require.NotEmpty(t, p.Name)
		require.NotEmpty(t, p.Description)
		require.False(t, seenIDs[p.ID], "duplicate preset id %q", p.ID)
		seenIDs[p.ID] = true

		require.True(t, IsValidSoundPreset(p.ID))
		require.Equal(t, p.Name, SoundPresetLabel(p.ID))

		samples, ok := SynthesizeSoundPreset(p.ID, 24000)
		require.True(t, ok, "preset %q should synthesize", p.ID)
		require.NotEmpty(t, samples, "preset %q should emit samples", p.ID)
		require.InDelta(t, 0.0, float64(samples[0]), 1e-4, "preset %q should fade in smoothly without start click", p.ID)
		for i, s := range samples {
			require.False(t, math.IsNaN(float64(s)) || math.IsInf(float64(s), 0), "preset %q sample %d invalid", p.ID, i)
			require.LessOrEqual(t, math.Abs(float64(s)), 1.0, "preset %q sample %d out of range", p.ID, i)
		}
	}

	require.False(t, IsValidSoundPreset("does_not_exist"))
	require.Equal(t, "custom_tag", SoundPresetLabel(" custom_tag "))
	unknown, ok := SynthesizeSoundPreset("does_not_exist", 24000)
	require.False(t, ok)
	require.Nil(t, unknown)

	// Zero sampleRate defaults to 24000 Hz cleanly.
	defSamples, ok := SynthesizeSoundPreset("soft_beep", 0)
	require.True(t, ok)
	require.NotEmpty(t, defSamples)
}
