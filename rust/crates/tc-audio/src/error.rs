use thiserror::Error;

/// Errors produced by `tc-audio` decoding, spatialization, device, and playback APIs.
#[derive(Debug, Error)]
pub enum AudioError {
    #[error("audio device is closed")]
    DeviceClosed,

    #[error("play_stereo requires an even number of interleaved samples, got {0}")]
    InvalidStereoLength(usize),

    #[error("unsupported spatial sample rate {sample_rate} Hz (supported: {min}..{max} Hz)")]
    UnsupportedSampleRate {
        sample_rate: i32,
        min: i32,
        max: i32,
    },

    #[error("spatial PCM buffer too short ({len} samples at {sample_rate} Hz) to downsample to {target} Hz")]
    BufferTooShort {
        len: usize,
        sample_rate: i32,
        target: i32,
    },

    #[error("invalid wav: {0}")]
    InvalidWav(&'static str),

    #[error("unsupported wav audio format {0} (only PCM=1 and IEEE Float=3 supported)")]
    UnsupportedWavFormat(u16),

    #[error("unsupported wav bits per sample: {0}")]
    UnsupportedWavBitsPerSample(u16),

    #[error("unsupported wav encoding (format={format}, bits={bits})")]
    UnsupportedWavEncoding { format: u16, bits: u16 },

    #[error("mp3 decode error: {0}")]
    Mp3Decode(String),

    #[error("failed to read audio file '{path}': {source}")]
    Io {
        path: String,
        #[source]
        source: std::io::Error,
    },

    #[error("failed to decode embedded KEMAR dataset: {0}")]
    KemarDecode(String),

    #[error("audio device error: {0}")]
    Device(String),
}
