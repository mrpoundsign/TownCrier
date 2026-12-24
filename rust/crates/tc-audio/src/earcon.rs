//! Synthesized spatial earcons and built-in notification sound presets.

use std::f64::consts::PI;

/// Specifies a synthesized spatial audio cue for stream state transitions or mentions.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum EarconKind {
    /// Warm ascending two-tone chime played when a watched channel goes live.
    StreamOnline,
    /// Soft descending two-tone chime played when a watched channel goes offline.
    StreamOffline,
    /// Crisp double-tap ping played when a message @mentions or replies to the listener.
    Mention,
    /// Crisp ascending two-pip activation chime played when a voice command wake word activates.
    WakeWord,
}

impl EarconKind {
    /// Returns the wire string identifier matching Go `EarconKind`.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::StreamOnline => "stream_online",
            Self::StreamOffline => "stream_offline",
            Self::Mention => "mention",
            Self::WakeWord => "wake_word",
        }
    }
}

/// Describes a built-in synthesized notification beep or chime preset.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct SoundPresetInfo {
    pub id: &'static str,
    pub name: &'static str,
    pub description: &'static str,
}

const BUILTIN_SOUND_PRESETS: &[SoundPresetInfo] = &[
    SoundPresetInfo {
        id: "soft_beep",
        name: "Soft Beep",
        description: "Single warm 660 Hz tone (130 ms)",
    },
    SoundPresetInfo {
        id: "double_beep",
        name: "Double Beep (Reminder)",
        description: "Two crisp 880 Hz reminder pips",
    },
    SoundPresetInfo {
        id: "gentle_chime",
        name: "Gentle Chime (2-Note)",
        description: "Warm ascending C5 → G5 bell chime",
    },
    SoundPresetInfo {
        id: "triple_chime",
        name: "Triple Chime (3-Note)",
        description: "Bright C5 → E5 → G5 triad chime",
    },
    SoundPresetInfo {
        id: "soft_bell",
        name: "Soft Glass Bell",
        description: "Resonant A5 bell tone with smooth fade",
    },
    SoundPresetInfo {
        id: "descending_alert",
        name: "Descending Cue (2-Note)",
        description: "Calm G5 → D5 descending chime",
    },
    SoundPresetInfo {
        id: "sonar_ping",
        name: "Subtle Sonar Ping",
        description: "Clean 520 Hz sonar ping (280 ms fade)",
    },
    SoundPresetInfo {
        id: "woodblock_tap",
        name: "Woodblock Double-Tap",
        description: "Two crisp percussive taps (920 Hz → 1180 Hz)",
    },
];

/// Returns the catalog of built-in synthesized notification chimes and beeps.
pub fn builtin_sound_presets() -> &'static [SoundPresetInfo] {
    BUILTIN_SOUND_PRESETS
}

/// Reports whether `preset_id` identifies a supported built-in sound preset.
pub fn is_valid_sound_preset(preset_id: &str) -> bool {
    let clean = preset_id.trim().to_ascii_lowercase();
    BUILTIN_SOUND_PRESETS.iter().any(|p| p.id == clean)
}

/// Returns the human-readable name for `preset_id`, falling back to trimmed `preset_id`.
pub fn sound_preset_label(preset_id: &str) -> String {
    let clean = preset_id.trim().to_ascii_lowercase();
    for p in BUILTIN_SOUND_PRESETS {
        if p.id == clean {
            return p.name.to_string();
        }
    }
    preset_id.trim().to_string()
}

struct ToneSegment {
    freq_hz: f64,
    duration_ms: i32,
    gain: f64,
    harm2_gain: f64,
    harm3_gain: f64,
    decay_rate: f64,
}

impl ToneSegment {
    const fn simple(freq_hz: f64, duration_ms: i32, gain: f64) -> Self {
        Self {
            freq_hz,
            duration_ms,
            gain,
            harm2_gain: 0.0,
            harm3_gain: 0.0,
            decay_rate: 0.0,
        }
    }
}

fn synthesize_tone_segments(segments: &[ToneSegment], mut sample_rate: i32) -> Vec<f32> {
    if sample_rate <= 0 {
        sample_rate = 24000;
    }

    let total_samples: usize = segments
        .iter()
        .map(|seg| ((sample_rate as i64 * seg.duration_ms as i64) / 1000).max(0) as usize)
        .sum();
    let mut out = Vec::with_capacity(total_samples);

    let base_attack = (((sample_rate as i64) * 6) / 1000).max(1) as usize;

    for seg in segments {
        let n = ((sample_rate as i64 * seg.duration_ms as i64) / 1000) as isize;
        if n <= 0 {
            continue;
        }
        let n = n as usize;
        if seg.freq_hz <= 0.0 || seg.gain <= 0.0 {
            out.resize(out.len() + n, 0.0);
            continue;
        }

        let attack_samples = base_attack.min((n / 4).max(1));
        let decay = if seg.decay_rate <= 0.0 {
            3.2
        } else {
            seg.decay_rate
        };
        let h2 = if seg.harm2_gain == 0.0 {
            0.15
        } else {
            seg.harm2_gain
        };
        let h3 = seg.harm3_gain;
        let fund_weight = (0.5_f64).max(1.0 - h2 - h3);

        for i in 0..n {
            let t = (i as f64) / (sample_rate as f64);
            let env = if i < attack_samples {
                (i as f64) / (attack_samples as f64)
            } else {
                let progress = ((i - attack_samples) as f64) / ((n - attack_samples).max(1) as f64);
                (-decay * progress).exp()
            };
            let mut wave = fund_weight * (2.0 * PI * seg.freq_hz * t).sin()
                + h2 * (4.0 * PI * seg.freq_hz * t).sin();
            if h3 > 0.0 {
                wave += h3 * (6.0 * PI * seg.freq_hz * t).sin();
            }
            let s = (wave * env * seg.gain).clamp(-1.0, 1.0);
            out.push(s as f32);
        }
    }
    out
}

/// Generates mono float32 PCM samples for one of `builtin_sound_presets()` at `sample_rate`.
/// Returns `None` when `preset_id` is unknown.
pub fn synthesize_sound_preset(preset_id: &str, sample_rate: i32) -> Option<Vec<f32>> {
    let segs: &[ToneSegment] = match preset_id.trim().to_ascii_lowercase().as_str() {
        "soft_beep" => &[ToneSegment {
            freq_hz: 660.0,
            duration_ms: 130,
            gain: 0.28,
            harm2_gain: 0.0,
            harm3_gain: 0.0,
            decay_rate: 3.8,
        }],
        "double_beep" => &[
            ToneSegment {
                freq_hz: 880.0,
                duration_ms: 70,
                gain: 0.28,
                harm2_gain: 0.0,
                harm3_gain: 0.0,
                decay_rate: 3.5,
            },
            ToneSegment::simple(0.0, 55, 0.0),
            ToneSegment {
                freq_hz: 880.0,
                duration_ms: 85,
                gain: 0.28,
                harm2_gain: 0.0,
                harm3_gain: 0.0,
                decay_rate: 3.5,
            },
        ],
        "gentle_chime" => &[
            ToneSegment {
                freq_hz: 523.25,
                duration_ms: 110,
                gain: 0.26,
                harm2_gain: 0.0,
                harm3_gain: 0.0,
                decay_rate: 3.0,
            },
            ToneSegment {
                freq_hz: 783.99,
                duration_ms: 200,
                gain: 0.26,
                harm2_gain: 0.0,
                harm3_gain: 0.0,
                decay_rate: 3.0,
            },
        ],
        "triple_chime" => &[
            ToneSegment {
                freq_hz: 523.25,
                duration_ms: 85,
                gain: 0.25,
                harm2_gain: 0.0,
                harm3_gain: 0.0,
                decay_rate: 3.0,
            },
            ToneSegment {
                freq_hz: 659.25,
                duration_ms: 85,
                gain: 0.25,
                harm2_gain: 0.0,
                harm3_gain: 0.0,
                decay_rate: 3.0,
            },
            ToneSegment {
                freq_hz: 783.99,
                duration_ms: 210,
                gain: 0.25,
                harm2_gain: 0.0,
                harm3_gain: 0.0,
                decay_rate: 3.0,
            },
        ],
        "soft_bell" => &[ToneSegment {
            freq_hz: 880.0,
            duration_ms: 340,
            gain: 0.28,
            harm2_gain: 0.20,
            harm3_gain: 0.08,
            decay_rate: 4.2,
        }],
        "descending_alert" => &[
            ToneSegment {
                freq_hz: 783.99,
                duration_ms: 100,
                gain: 0.25,
                harm2_gain: 0.0,
                harm3_gain: 0.0,
                decay_rate: 3.2,
            },
            ToneSegment {
                freq_hz: 587.33,
                duration_ms: 190,
                gain: 0.25,
                harm2_gain: 0.0,
                harm3_gain: 0.0,
                decay_rate: 3.2,
            },
        ],
        "sonar_ping" => &[ToneSegment {
            freq_hz: 520.0,
            duration_ms: 280,
            gain: 0.28,
            harm2_gain: 0.05,
            harm3_gain: 0.0,
            decay_rate: 4.5,
        }],
        "woodblock_tap" => &[
            ToneSegment {
                freq_hz: 920.0,
                duration_ms: 35,
                gain: 0.34,
                harm2_gain: 0.10,
                harm3_gain: 0.0,
                decay_rate: 7.5,
            },
            ToneSegment::simple(0.0, 45, 0.0),
            ToneSegment {
                freq_hz: 1180.0,
                duration_ms: 45,
                gain: 0.34,
                harm2_gain: 0.10,
                harm3_gain: 0.0,
                decay_rate: 7.5,
            },
        ],
        _ => return None,
    };
    Some(synthesize_tone_segments(segs, sample_rate))
}

/// Generates mono float32 PCM samples for the requested `EarconKind` at `sample_rate`
/// (defaults to `24000` Hz when `<= 0`).
pub fn synthesize_earcon(kind: EarconKind, sample_rate: i32) -> Vec<f32> {
    let segs: &[ToneSegment] = match kind {
        EarconKind::StreamOnline => &[
            ToneSegment::simple(523.25, 90, 0.25),
            ToneSegment::simple(783.99, 140, 0.28),
        ],
        EarconKind::StreamOffline => &[
            ToneSegment::simple(783.99, 90, 0.22),
            ToneSegment::simple(523.25, 140, 0.20),
        ],
        EarconKind::Mention => &[
            ToneSegment::simple(659.25, 65, 0.30),
            ToneSegment::simple(0.0, 30, 0.0),
            ToneSegment::simple(880.00, 110, 0.32),
        ],
        EarconKind::WakeWord => &[
            ToneSegment::simple(1174.66, 55, 0.24),
            ToneSegment::simple(0.0, 20, 0.0),
            ToneSegment::simple(1760.00, 95, 0.24),
        ],
    };
    synthesize_tone_segments(segs, sample_rate)
}
