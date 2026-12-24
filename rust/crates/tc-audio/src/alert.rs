//! Alert chimes, WAV/MP3 decoding (via `symphonia` for MP3), and mtime-based file caching.

use std::f64::consts::PI;
use std::io::Cursor;
use std::path::{Path, PathBuf};
use std::sync::{Arc, OnceLock};
use std::time::SystemTime;

use parking_lot::Mutex;
use symphonia::core::audio::SampleBuffer;
use symphonia::core::codecs::{DecoderOptions, CODEC_TYPE_NULL};
use symphonia::core::errors::Error as SymphoniaError;
use symphonia::core::formats::FormatOptions;
use symphonia::core::io::MediaSourceStream;
use symphonia::core::meta::MetadataOptions;
use symphonia::core::probe::Hint;

use crate::error::AudioError;
use crate::spatial::resample_pcm;

/// Normalized sample rate (24 kHz) for alert audio buffers.
pub const ALERT_SAMPLE_RATE: i32 = 24000;

static DEFAULT_CHIME: OnceLock<Arc<[f32]>> = OnceLock::new();
static DEFAULT_TRANSLATION_CHIME: OnceLock<Arc<[f32]>> = OnceLock::new();

fn build_default_chime() -> Arc<[f32]> {
    const DURATION_SEC: f64 = 0.140;
    let total_samples = ((ALERT_SAMPLE_RATE as f64) * DURATION_SEC) as usize;
    let split_sample = ((ALERT_SAMPLE_RATE as f64) * 0.055) as usize;
    let attack_samples = (0.003 * (ALERT_SAMPLE_RATE as f64)) as usize;
    let mut buf = Vec::with_capacity(total_samples);

    for i in 0..total_samples {
        let (freq, local_idx, note_len) = if i < split_sample {
            (880.0_f64, i, split_sample)
        } else {
            (1174.66_f64, i - split_sample, total_samples - split_sample)
        };

        let t = (local_idx as f64) / (ALERT_SAMPLE_RATE as f64);
        let env = if local_idx < attack_samples {
            (local_idx as f64) / (attack_samples as f64)
        } else {
            1.0
        };
        let progress = (local_idx as f64) / (note_len as f64);
        let decay = (-4.2 * progress).exp();

        let fundamental = (2.0 * PI * freq * t).sin();
        let harmonic = 0.22 * (2.0 * PI * (freq * 2.0) * t).sin();
        let sample = 0.32 * env * decay * (fundamental + harmonic);
        buf.push(sample as f32);
    }
    Arc::from(buf)
}

fn build_default_translation_chime() -> Arc<[f32]> {
    let note1_samples = ((ALERT_SAMPLE_RATE as f64) * 0.060) as usize;
    let note2_samples = ((ALERT_SAMPLE_RATE as f64) * 0.060) as usize;
    let note3_samples = ((ALERT_SAMPLE_RATE as f64) * 0.090) as usize;
    let gap_samples = ((ALERT_SAMPLE_RATE as f64) * 0.040) as usize;
    let active_samples = note1_samples + note2_samples + note3_samples;
    let total_samples = active_samples + gap_samples;
    let attack_samples = (0.003 * (ALERT_SAMPLE_RATE as f64)) as usize;
    let mut buf = vec![0.0_f32; total_samples];

    for (i, slot) in buf.iter_mut().enumerate().take(active_samples) {
        let (freq, local_idx, note_len) = if i < note1_samples {
            (659.25_f64, i, note1_samples)
        } else if i < note1_samples + note2_samples {
            (880.00_f64, i - note1_samples, note2_samples)
        } else {
            (
                1108.73_f64,
                i - (note1_samples + note2_samples),
                note3_samples,
            )
        };

        let t = (local_idx as f64) / (ALERT_SAMPLE_RATE as f64);
        let env = if local_idx < attack_samples {
            (local_idx as f64) / (attack_samples as f64)
        } else {
            1.0
        };
        let progress = (local_idx as f64) / (note_len as f64);
        let decay = (-4.0 * progress).exp();

        let fundamental = (2.0 * PI * freq * t).sin();
        let harmonic = 0.22 * (2.0 * PI * (freq * 2.0) * t).sin();
        let sample = 0.30 * env * decay * (fundamental + harmonic);
        *slot = sample as f32;
    }
    Arc::from(buf)
}

/// Returns a pre-synthesized 24 kHz mono float32 two-tone harmonic chime
/// (A5 880 Hz -> D6 1174.66 Hz, ~140 ms total).
pub fn default_chime_samples() -> (&'static [f32], i32) {
    let arc = DEFAULT_CHIME.get_or_init(build_default_chime);
    (arc.as_ref(), ALERT_SAMPLE_RATE)
}

/// Returns a pre-synthesized 24 kHz mono float32 three-note ascending harmonic chime
/// (E5 659.25 Hz -> A5 880.00 Hz -> C#6 1108.73 Hz, 210 ms notes + 40 ms trailing gap).
pub fn default_translation_chime_samples() -> (&'static [f32], i32) {
    let arc = DEFAULT_TRANSLATION_CHIME.get_or_init(build_default_translation_chime);
    (arc.as_ref(), ALERT_SAMPLE_RATE)
}

struct CachedAlertSound {
    path: PathBuf,
    mod_time: SystemTime,
    samples: Arc<[f32]>,
    rate: i32,
}

/// Caches decoded custom alert audio files by path and modification time.
#[derive(Default)]
pub struct AlertSoundCache {
    inner: Mutex<Option<CachedAlertSound>>,
}

impl AlertSoundCache {
    /// Creates a new empty `AlertSoundCache`.
    pub fn new() -> Self {
        Self::default()
    }

    /// Returns the PCM samples and sample rate for `custom_path` (using the mtime cache),
    /// or returns the default chime when `custom_path` is empty.
    pub fn resolve(&self, custom_path: &str) -> Result<(Arc<[f32]>, i32), AudioError> {
        let trimmed = custom_path.trim();
        if trimmed.is_empty() {
            return Ok((
                Arc::clone(DEFAULT_CHIME.get_or_init(build_default_chime)),
                ALERT_SAMPLE_RATE,
            ));
        }

        let path = PathBuf::from(trimmed);
        let meta = std::fs::metadata(&path).map_err(|source| AudioError::Io {
            path: trimmed.to_string(),
            source,
        })?;
        let mod_time = meta.modified().map_err(|source| AudioError::Io {
            path: trimmed.to_string(),
            source,
        })?;

        {
            let guard = self.inner.lock();
            if let Some(cached) = guard.as_ref() {
                if cached.path == path && cached.mod_time == mod_time && !cached.samples.is_empty()
                {
                    return Ok((Arc::clone(&cached.samples), cached.rate));
                }
            }
        }

        let (decoded, rate) = load_alert_sound_file(&path)?;
        let samples: Arc<[f32]> = Arc::from(decoded);
        let mut guard = self.inner.lock();
        *guard = Some(CachedAlertSound {
            path,
            mod_time,
            samples: Arc::clone(&samples),
            rate,
        });
        Ok((samples, rate))
    }

    /// Returns the PCM samples and sample rate for `custom_path` (using the mtime cache),
    /// or returns the default 3-note ascending translation chime when `custom_path` is empty.
    pub fn resolve_translation_chime(
        &self,
        custom_path: &str,
    ) -> Result<(Arc<[f32]>, i32), AudioError> {
        let trimmed = custom_path.trim();
        if trimmed.is_empty() {
            return Ok((
                Arc::clone(DEFAULT_TRANSLATION_CHIME.get_or_init(build_default_translation_chime)),
                ALERT_SAMPLE_RATE,
            ));
        }
        self.resolve(trimmed)
    }
}

/// Decodes a `.wav` or `.mp3` file into 24 kHz mono float32 PCM samples.
pub fn load_alert_sound_file(path: impl AsRef<Path>) -> Result<(Vec<f32>, i32), AudioError> {
    let path = path.as_ref();
    let data = std::fs::read(path).map_err(|source| AudioError::Io {
        path: path.display().to_string(),
        source,
    })?;

    let ext = path
        .extension()
        .and_then(|e| e.to_str())
        .map(|s| s.to_ascii_lowercase())
        .unwrap_or_default();

    match ext.as_str() {
        "wav" | "wave" => decode_wav_bytes(&data),
        "mp3" => decode_mp3_bytes(&data),
        _ => {
            if data.len() >= 12 && &data[0..4] == b"RIFF" && &data[8..12] == b"WAVE" {
                decode_wav_bytes(&data)
            } else {
                decode_mp3_bytes(&data)
            }
        }
    }
}

/// Decodes MP3 audio bytes using `symphonia` into 24 kHz mono float32 PCM.
pub fn decode_mp3_bytes(data: &[u8]) -> Result<(Vec<f32>, i32), AudioError> {
    if data.is_empty() {
        return Err(AudioError::Mp3Decode("empty MP3 data".to_string()));
    }

    let cursor = Cursor::new(data.to_vec());
    let mss = MediaSourceStream::new(Box::new(cursor), Default::default());

    let mut hint = Hint::new();
    hint.with_extension("mp3");

    let probed = symphonia::default::get_probe()
        .format(
            &hint,
            mss,
            &FormatOptions::default(),
            &MetadataOptions::default(),
        )
        .map_err(|e| AudioError::Mp3Decode(format!("init mp3 decoder: {e}")))?;

    let mut format = probed.format;
    let track = format
        .tracks()
        .iter()
        .find(|t| t.codec_params.codec != CODEC_TYPE_NULL)
        .ok_or_else(|| AudioError::Mp3Decode("no supported audio track found".to_string()))?;

    let track_id = track.id;
    let mut src_rate = track.codec_params.sample_rate.unwrap_or(44100) as i32;
    let mut decoder = symphonia::default::get_codecs()
        .make(&track.codec_params, &DecoderOptions::default())
        .map_err(|e| AudioError::Mp3Decode(format!("create mp3 codec decoder: {e}")))?;

    let mut mono = Vec::new();
    let mut sample_buf: Option<SampleBuffer<f32>> = None;

    loop {
        let packet = match format.next_packet() {
            Ok(p) => p,
            Err(SymphoniaError::IoError(err))
                if err.kind() == std::io::ErrorKind::UnexpectedEof =>
            {
                break;
            }
            Err(SymphoniaError::ResetRequired) => break,
            Err(e) => {
                if !mono.is_empty() {
                    break;
                }
                return Err(AudioError::Mp3Decode(format!("read mp3 packet: {e}")));
            }
        };

        if packet.track_id() != track_id {
            continue;
        }

        match decoder.decode(&packet) {
            Ok(audio_buf) => {
                let spec = *audio_buf.spec();
                if spec.rate > 0 {
                    src_rate = spec.rate as i32;
                }
                let channels = spec.channels.count().max(1);
                let sbuf = sample_buf.get_or_insert_with(|| {
                    SampleBuffer::<f32>::new(audio_buf.capacity() as u64, spec)
                });
                if sbuf.capacity() < audio_buf.frames() * channels {
                    *sbuf = SampleBuffer::<f32>::new(audio_buf.capacity() as u64, spec);
                }
                sbuf.copy_interleaved_ref(audio_buf);
                let samples = sbuf.samples();
                let frames = samples.len() / channels;
                let inv_chan = 1.0_f32 / (channels as f32);
                mono.reserve(frames);
                for f in 0..frames {
                    let base = f * channels;
                    let mut sum = 0.0_f32;
                    for ch in 0..channels {
                        sum += samples[base + ch];
                    }
                    mono.push(sum * inv_chan);
                }
            }
            Err(SymphoniaError::DecodeError(_)) => continue,
            Err(SymphoniaError::IoError(_)) => break,
            Err(e) => {
                return Err(AudioError::Mp3Decode(format!("decode mp3 audio: {e}")));
            }
        }
    }

    if mono.is_empty() {
        return Err(AudioError::Mp3Decode(
            "mp3 file contained no audio samples".to_string(),
        ));
    }

    if src_rate != ALERT_SAMPLE_RATE {
        mono = resample_pcm(&mono, src_rate, ALERT_SAMPLE_RATE);
    }
    Ok((mono, ALERT_SAMPLE_RATE))
}

/// Decodes RIFF/WAVE PCM (8/16/24/32-bit int or 32-bit IEEE float) bytes into 24 kHz mono float32 PCM.
pub fn decode_wav_bytes(data: &[u8]) -> Result<(Vec<f32>, i32), AudioError> {
    if data.len() < 44 {
        return Err(AudioError::InvalidWav("wav file too short"));
    }
    if &data[0..4] != b"RIFF" || &data[8..12] != b"WAVE" {
        return Err(AudioError::InvalidWav("invalid RIFF/WAVE header"));
    }

    let mut audio_format = 0u16;
    let mut num_channels = 0u16;
    let mut sample_rate = 0u32;
    let mut bits_per_sample = 0u16;
    let mut have_fmt = false;
    let mut pcm_data: Option<&[u8]> = None;

    let mut offset = 12usize;
    while offset + 8 <= data.len() {
        let chunk_id = &data[offset..offset + 4];
        let chunk_size = u32::from_le_bytes([
            data[offset + 4],
            data[offset + 5],
            data[offset + 6],
            data[offset + 7],
        ]) as usize;
        offset += 8;

        if offset
            .checked_add(chunk_size)
            .is_none_or(|end| end > data.len())
        {
            if chunk_id == b"data" && offset < data.len() {
                pcm_data = Some(&data[offset..]);
            }
            break;
        }

        let chunk_bytes = &data[offset..offset + chunk_size];
        if chunk_id == b"fmt " {
            if chunk_bytes.len() < 16 {
                return Err(AudioError::InvalidWav("wav fmt chunk too short"));
            }
            audio_format = u16::from_le_bytes([chunk_bytes[0], chunk_bytes[1]]);
            num_channels = u16::from_le_bytes([chunk_bytes[2], chunk_bytes[3]]);
            sample_rate = u32::from_le_bytes([
                chunk_bytes[4],
                chunk_bytes[5],
                chunk_bytes[6],
                chunk_bytes[7],
            ]);
            bits_per_sample = u16::from_le_bytes([chunk_bytes[14], chunk_bytes[15]]);
            have_fmt = true;
        } else if chunk_id == b"data" {
            pcm_data = Some(chunk_bytes);
        }

        offset += chunk_size;
        if chunk_size % 2 == 1 && offset < data.len() {
            offset += 1;
        }
    }

    if !have_fmt {
        return Err(AudioError::InvalidWav("wav missing fmt chunk"));
    }
    let pcm_data = match pcm_data {
        Some(d) if !d.is_empty() => d,
        _ => return Err(AudioError::InvalidWav("wav missing data chunk")),
    };
    if num_channels == 0 || sample_rate == 0 {
        return Err(AudioError::InvalidWav(
            "wav has invalid channel count or sample rate",
        ));
    }
    if audio_format != 1 && audio_format != 3 {
        return Err(AudioError::UnsupportedWavFormat(audio_format));
    }

    let bytes_per_sample = (bits_per_sample as usize) / 8;
    if bytes_per_sample == 0 {
        return Err(AudioError::UnsupportedWavBitsPerSample(bits_per_sample));
    }
    let channels = num_channels as usize;
    let frame_size = bytes_per_sample * channels;
    let num_frames = pcm_data.len() / frame_size;
    if num_frames == 0 {
        return Err(AudioError::InvalidWav("wav contains 0 sample frames"));
    }

    let mut mono = Vec::with_capacity(num_frames);
    let inv_chan = 1.0_f32 / (channels as f32);

    for i in 0..num_frames {
        let frame_start = i * frame_size;
        let mut sum = 0.0_f32;
        for ch in 0..channels {
            let s_off = frame_start + ch * bytes_per_sample;
            let val = match (audio_format, bits_per_sample) {
                (3, 32) => f32::from_bits(u32::from_le_bytes([
                    pcm_data[s_off],
                    pcm_data[s_off + 1],
                    pcm_data[s_off + 2],
                    pcm_data[s_off + 3],
                ])),
                (1, 8) => ((pcm_data[s_off] as f32) - 128.0) / 128.0,
                (1, 16) => {
                    let v = i16::from_le_bytes([pcm_data[s_off], pcm_data[s_off + 1]]);
                    (v as f32) / 32768.0
                }
                (1, 24) => {
                    let b0 = pcm_data[s_off] as i32;
                    let b1 = (pcm_data[s_off + 1] as i32) << 8;
                    let b2 = ((pcm_data[s_off + 2] as i8) as i32) << 16;
                    ((b0 | b1 | b2) as f32) / 8388608.0
                }
                (1, 32) => {
                    let v = i32::from_le_bytes([
                        pcm_data[s_off],
                        pcm_data[s_off + 1],
                        pcm_data[s_off + 2],
                        pcm_data[s_off + 3],
                    ]);
                    ((v as f64) / 2147483648.0) as f32
                }
                _ => {
                    return Err(AudioError::UnsupportedWavEncoding {
                        format: audio_format,
                        bits: bits_per_sample,
                    });
                }
            };
            sum += val;
        }
        mono.push(sum * inv_chan);
    }

    if (sample_rate as i32) != ALERT_SAMPLE_RATE {
        mono = resample_pcm(&mono, sample_rate as i32, ALERT_SAMPLE_RATE);
    }
    Ok((mono, ALERT_SAMPLE_RATE))
}
