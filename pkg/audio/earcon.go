package audio

import (
	"math"
	"strings"
)

// EarconKind specifies a synthesized spatial audio cue for stream state transitions or mentions.
type EarconKind string

const (
	// EarconStreamOnline is a warm ascending two-tone chime played when a watched channel goes live.
	EarconStreamOnline EarconKind = "stream_online"
	// EarconStreamOffline is a soft descending two-tone chime played when a watched channel goes offline.
	EarconStreamOffline EarconKind = "stream_offline"
	// EarconMention is a crisp double-tap ping played when a message @mentions or replies to the listener.
	EarconMention EarconKind = "mention"
	// EarconWakeWord is a crisp ascending two-pip activation chime played when a voice command wake word activates.
	EarconWakeWord EarconKind = "wake_word"
)

// SoundPresetInfo describes a built-in synthesized notification beep or chime preset.
type SoundPresetInfo struct {
	ID          string
	Name        string
	Description string
}

var builtinSoundPresets = []SoundPresetInfo{
	{ID: "soft_beep", Name: "Soft Beep", Description: "Single warm 660 Hz tone (130 ms)"},
	{ID: "double_beep", Name: "Double Beep (Reminder)", Description: "Two crisp 880 Hz reminder pips"},
	{ID: "gentle_chime", Name: "Gentle Chime (2-Note)", Description: "Warm ascending C5 → G5 bell chime"},
	{ID: "triple_chime", Name: "Triple Chime (3-Note)", Description: "Bright C5 → E5 → G5 triad chime"},
	{ID: "soft_bell", Name: "Soft Glass Bell", Description: "Resonant A5 bell tone with smooth fade"},
	{ID: "descending_alert", Name: "Descending Cue (2-Note)", Description: "Calm G5 → D5 descending chime"},
	{ID: "sonar_ping", Name: "Subtle Sonar Ping", Description: "Clean 520 Hz sonar ping (280 ms fade)"},
	{ID: "woodblock_tap", Name: "Woodblock Double-Tap", Description: "Two crisp percussive taps (920 Hz → 1180 Hz)"},
}

// BuiltinSoundPresets returns the catalog of built-in synthesized notification chimes and beeps.
func BuiltinSoundPresets() []SoundPresetInfo {
	out := make([]SoundPresetInfo, len(builtinSoundPresets))
	copy(out, builtinSoundPresets)
	return out
}

// IsValidSoundPreset reports whether presetID identifies a supported built-in sound preset.
func IsValidSoundPreset(presetID string) bool {
	clean := strings.ToLower(strings.TrimSpace(presetID))
	for _, p := range builtinSoundPresets {
		if p.ID == clean {
			return true
		}
	}
	return false
}

// SoundPresetLabel returns the human-readable name for presetID, falling back to presetID itself.
func SoundPresetLabel(presetID string) string {
	clean := strings.ToLower(strings.TrimSpace(presetID))
	for _, p := range builtinSoundPresets {
		if p.ID == clean {
			return p.Name
		}
	}
	return strings.TrimSpace(presetID)
}

type toneSegment struct {
	freqHz     float64
	durationMs int
	gain       float64
	harm2Gain  float64
	harm3Gain  float64
	decayRate  float64
}

func synthesizeToneSegments(segments []toneSegment, sampleRate int) []float32 {
	if sampleRate <= 0 {
		sampleRate = 24000
	}

	var totalSamples int
	for _, seg := range segments {
		totalSamples += (sampleRate * seg.durationMs) / 1000
	}
	out := make([]float32, 0, totalSamples)

	baseAttack := max((sampleRate*6)/1000, 1)

	for _, seg := range segments {
		n := (sampleRate * seg.durationMs) / 1000
		if n <= 0 {
			continue
		}
		if seg.freqHz <= 0 || seg.gain <= 0 {
			out = append(out, make([]float32, n)...)
			continue
		}
		attackSamples := min(baseAttack, max(n/4, 1))
		decay := seg.decayRate
		if decay <= 0 {
			decay = 3.2
		}
		h2 := seg.harm2Gain
		if h2 == 0 {
			h2 = 0.15
		}
		h3 := seg.harm3Gain
		fundWeight := max(0.5, 1.0-h2-h3)

		for i := range n {
			t := float64(i) / float64(sampleRate)
			var env float64
			if i < attackSamples {
				env = float64(i) / float64(attackSamples)
			} else {
				progress := float64(i-attackSamples) / float64(max(n-attackSamples, 1))
				env = math.Exp(-decay * progress)
			}
			wave := fundWeight*math.Sin(2.0*math.Pi*seg.freqHz*t) + h2*math.Sin(4.0*math.Pi*seg.freqHz*t)
			if h3 > 0 {
				wave += h3 * math.Sin(6.0*math.Pi*seg.freqHz*t)
			}
			s := wave * env * seg.gain
			if s > 1.0 {
				s = 1.0
			} else if s < -1.0 {
				s = -1.0
			}
			out = append(out, float32(s))
		}
	}
	return out
}

// SynthesizeSoundPreset generates mono float32 PCM samples for one of BuiltinSoundPresets at sampleRate.
// Returns (nil, false) when presetID is unknown.
func SynthesizeSoundPreset(presetID string, sampleRate int) ([]float32, bool) {
	switch strings.ToLower(strings.TrimSpace(presetID)) {
	case "soft_beep":
		return synthesizeToneSegments([]toneSegment{
			{freqHz: 660.0, durationMs: 130, gain: 0.28, decayRate: 3.8},
		}, sampleRate), true
	case "double_beep":
		return synthesizeToneSegments([]toneSegment{
			{freqHz: 880.0, durationMs: 70, gain: 0.28, decayRate: 3.5},
			{freqHz: 0, durationMs: 55, gain: 0.0},
			{freqHz: 880.0, durationMs: 85, gain: 0.28, decayRate: 3.5},
		}, sampleRate), true
	case "gentle_chime":
		return synthesizeToneSegments([]toneSegment{
			{freqHz: 523.25, durationMs: 110, gain: 0.26, decayRate: 3.0},
			{freqHz: 783.99, durationMs: 200, gain: 0.26, decayRate: 3.0},
		}, sampleRate), true
	case "triple_chime":
		return synthesizeToneSegments([]toneSegment{
			{freqHz: 523.25, durationMs: 85, gain: 0.25, decayRate: 3.0},
			{freqHz: 659.25, durationMs: 85, gain: 0.25, decayRate: 3.0},
			{freqHz: 783.99, durationMs: 210, gain: 0.25, decayRate: 3.0},
		}, sampleRate), true
	case "soft_bell":
		return synthesizeToneSegments([]toneSegment{
			{freqHz: 880.0, durationMs: 340, gain: 0.28, harm2Gain: 0.20, harm3Gain: 0.08, decayRate: 4.2},
		}, sampleRate), true
	case "descending_alert":
		return synthesizeToneSegments([]toneSegment{
			{freqHz: 783.99, durationMs: 100, gain: 0.25, decayRate: 3.2},
			{freqHz: 587.33, durationMs: 190, gain: 0.25, decayRate: 3.2},
		}, sampleRate), true
	case "sonar_ping":
		return synthesizeToneSegments([]toneSegment{
			{freqHz: 520.0, durationMs: 280, gain: 0.28, harm2Gain: 0.05, decayRate: 4.5},
		}, sampleRate), true
	case "woodblock_tap":
		return synthesizeToneSegments([]toneSegment{
			{freqHz: 920.0, durationMs: 35, gain: 0.34, harm2Gain: 0.10, decayRate: 7.5},
			{freqHz: 0, durationMs: 45, gain: 0.0},
			{freqHz: 1180.0, durationMs: 45, gain: 0.34, harm2Gain: 0.10, decayRate: 7.5},
		}, sampleRate), true
	default:
		return nil, false
	}
}

// SynthesizeEarcon generates mono float32 PCM samples for the requested earcon kind at sampleRate (defaults to 24000 Hz).
func SynthesizeEarcon(kind EarconKind, sampleRate int) []float32 {
	var segments []toneSegment
	switch kind {
	case EarconStreamOnline:
		// C5 (523.25 Hz) -> G5 (783.99 Hz)
		segments = []toneSegment{
			{freqHz: 523.25, durationMs: 90, gain: 0.25},
			{freqHz: 783.99, durationMs: 140, gain: 0.28},
		}
	case EarconStreamOffline:
		// G5 (783.99 Hz) -> C5 (523.25 Hz)
		segments = []toneSegment{
			{freqHz: 783.99, durationMs: 90, gain: 0.22},
			{freqHz: 523.25, durationMs: 140, gain: 0.20},
		}
	case EarconMention:
		// E5 (659.25 Hz) -> gap -> A5 (880.0 Hz)
		segments = []toneSegment{
			{freqHz: 659.25, durationMs: 65, gain: 0.30},
			{freqHz: 0, durationMs: 30, gain: 0.0},
			{freqHz: 880.00, durationMs: 110, gain: 0.32},
		}
	case EarconWakeWord:
		// D6 (1174.66 Hz) -> gap -> A6 (1760.0 Hz)
		segments = []toneSegment{
			{freqHz: 1174.66, durationMs: 55, gain: 0.24},
			{freqHz: 0, durationMs: 20, gain: 0.0},
			{freqHz: 1760.00, durationMs: 95, gain: 0.24},
		}
	default:
		segments = []toneSegment{
			{freqHz: 659.25, durationMs: 90, gain: 0.25},
		}
	}

	return synthesizeToneSegments(segments, sampleRate)
}
