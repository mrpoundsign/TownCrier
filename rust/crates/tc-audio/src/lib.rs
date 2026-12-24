#![forbid(unsafe_code)]

//! Pure-Rust audio DSP, HRTF binaural spatialization, alert/earcon synthesis,
//! audio device identification, microphone VAD gate monitoring, and headless
//! software playback engine ported from Go `pkg/audio` and `pkg/audio/hrtf`.

pub mod alert;
pub mod capture;
pub mod device;
pub mod earcon;
pub mod error;
pub mod fft;
pub mod hrtf;
pub mod pitch;
pub mod player;
pub mod spatial;
pub mod system;

pub use alert::{
    decode_mp3_bytes, decode_wav_bytes, default_chime_samples, default_translation_chime_samples,
    load_alert_sound_file, AlertSoundCache, ALERT_SAMPLE_RATE,
};
pub use capture::{
    compute_rms_dbfs, CaptureMonitor, DEFAULT_CAPTURE_SAMPLE_RATE, MIN_CAPTURE_DBFS,
};
pub use device::{
    format_device_id, match_device_id, match_hex_device_id_strings, DeviceEnumerator, DeviceId,
    DeviceInfo, MockDeviceEnumerator, NullDeviceEnumerator, DEVICE_ID_LEN,
};
pub use earcon::{
    builtin_sound_presets, is_valid_sound_preset, sound_preset_label, synthesize_earcon,
    synthesize_sound_preset, EarconKind, SoundPresetInfo,
};
pub use error::AudioError;
pub use fft::fft_radix2;
pub use pitch::{
    clamp_pitch_semitones, pitch_ratio_from_semitones, shift_pitch_semitones, MAX_PITCH_SEMITONES,
    MIN_PITCH_SEMITONES,
};
pub use player::{
    create_pcm_ring, DuckablePlayer, FallbackListener, PcmConsumer, PcmProducer, PlayOptions,
    Player, SoftwarePlayer, StereoPlayer, DEFAULT_PLAYBACK_STALL_TIMEOUT,
};
pub use spatial::{
    normalize_spatial_sample_rate, pan_mono_to_stereo, prepare_spatial_pcm, resample_pcm,
    resample_stereo_pcm, spatialize_mono_to_stereo, SpatialOptions, SpatialPosition,
    SpatialProcessor, MAX_RESAMPLE_SPATIAL_SAMPLE_RATE, MAX_SPATIAL_SAMPLE_RATE,
    MIN_SPATIAL_SAMPLE_RATE,
};
pub use system::{SystemAudioCapture, SystemAudioPlayer, SystemDeviceEnumerator};
