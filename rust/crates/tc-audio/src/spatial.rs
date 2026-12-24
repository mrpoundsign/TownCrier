//! Binaural 3D spatialization (partitioned-FFT BRIR + 4-line Hadamard FDN),
//! constant-power stereo panning, and linear PCM resampling.

use std::borrow::Cow;
use std::f64::consts::PI;
use std::sync::Arc;

use rustfft::num_complex::Complex32;
use rustfft::Fft;

use crate::error::AudioError;
use crate::fft::make_fft_pair;
use crate::hrtf;

const DEFAULT_SPATIAL_DISTANCE_M: f32 = 2.5;
const MIN_SPATIAL_DISTANCE_M: f32 = 0.8;
const MAX_SPATIAL_DISTANCE_M: f32 = 8.0;
const SPEED_OF_SOUND_MPS: f64 = 343.0;
const MAX_REFLECTION_TAIL_SEC: f64 = 0.38;

/// Minimum accepted sample rate for spatial processing.
pub const MIN_SPATIAL_SAMPLE_RATE: i32 = 8000;
/// Maximum accepted sample rate for spatial processing.
pub const MAX_SPATIAL_SAMPLE_RATE: i32 = 96000;
/// Upper bound above which spatial PCM is rejected rather than resampled.
pub const MAX_RESAMPLE_SPATIAL_SAMPLE_RATE: i32 = 384000;

/// Bounds spatial sample rates to prevent excessive buffer allocation,
/// falling back to the embedded HRIR table sample rate (24 kHz) when out of range.
pub fn normalize_spatial_sample_rate(sample_rate: i32) -> i32 {
    if !(MIN_SPATIAL_SAMPLE_RATE..=MAX_SPATIAL_SAMPLE_RATE).contains(&sample_rate) {
        return hrtf::sample_rate();
    }
    sample_rate
}

/// Normalizes mono PCM sample rates for spatial processing without distorting playback pitch.
///
/// Unspecified rates (`<= 0`) default to the embedded 24 kHz HRIR rate, rates in
/// `[MIN_SPATIAL_SAMPLE_RATE, MAX_SPATIAL_SAMPLE_RATE]` pass through untouched, valid high-res
/// rates up to `MAX_RESAMPLE_SPATIAL_SAMPLE_RATE` are downsampled to 24 kHz, and absurd rates
/// return an error.
pub fn prepare_spatial_pcm(
    samples: &[f32],
    sample_rate: i32,
) -> Result<(Cow<'_, [f32]>, i32), AudioError> {
    if sample_rate <= 0 {
        return Ok((Cow::Borrowed(samples), hrtf::sample_rate()));
    }
    if (MIN_SPATIAL_SAMPLE_RATE..=MAX_SPATIAL_SAMPLE_RATE).contains(&sample_rate) {
        return Ok((Cow::Borrowed(samples), sample_rate));
    }
    if sample_rate > MAX_SPATIAL_SAMPLE_RATE && sample_rate <= MAX_RESAMPLE_SPATIAL_SAMPLE_RATE {
        let target = hrtf::sample_rate();
        if samples.is_empty() {
            return Ok((Cow::Borrowed(samples), target));
        }
        let out_len = ((samples.len() as f64) / ((sample_rate as f64) / (target as f64))) as isize;
        if out_len <= 0 {
            return Err(AudioError::BufferTooShort {
                len: samples.len(),
                sample_rate,
                target,
            });
        }
        return Ok((
            Cow::Owned(resample_pcm(samples, sample_rate, target)),
            target,
        ));
    }
    Err(AudioError::UnsupportedSampleRate {
        sample_rate,
        min: MIN_SPATIAL_SAMPLE_RATE,
        max: MAX_RESAMPLE_SPATIAL_SAMPLE_RATE,
    })
}

/// Converts mono float32 PCM samples from `src_rate` to `dst_rate` using linear interpolation.
pub fn resample_pcm(samples: &[f32], src_rate: i32, dst_rate: i32) -> Vec<f32> {
    if samples.is_empty() || src_rate <= 0 || dst_rate <= 0 || src_rate == dst_rate {
        return samples.to_vec();
    }
    let ratio = (src_rate as f64) / (dst_rate as f64);
    let out_len = ((samples.len() as f64) / ratio) as usize;
    if out_len == 0 {
        return samples.to_vec();
    }
    let mut out = Vec::with_capacity(out_len);
    let last_idx = samples.len() - 1;
    for i in 0..out_len {
        let src_pos = (i as f64) * ratio;
        let idx = src_pos as usize;
        if idx >= last_idx {
            out.push(samples[last_idx]);
            continue;
        }
        let frac = (src_pos - (idx as f64)) as f32;
        out.push(samples[idx] * (1.0 - frac) + samples[idx + 1] * frac);
    }
    out
}

/// Converts interleaved 2-channel stereo float32 PCM samples from `src_rate` to `dst_rate`.
pub fn resample_stereo_pcm(interleaved: &[f32], src_rate: i32, dst_rate: i32) -> Vec<f32> {
    let frames = interleaved.len() / 2;
    if frames == 0 || src_rate <= 0 || dst_rate <= 0 || src_rate == dst_rate {
        return interleaved.to_vec();
    }
    let ratio = (src_rate as f64) / (dst_rate as f64);
    let out_frames = ((frames as f64) / ratio) as usize;
    if out_frames == 0 {
        return interleaved.to_vec();
    }
    let mut out = Vec::with_capacity(out_frames * 2);
    let last_frame = frames - 1;
    for i in 0..out_frames {
        let src_pos = (i as f64) * ratio;
        let idx = src_pos as usize;
        if idx >= last_frame {
            out.push(interleaved[last_frame * 2]);
            out.push(interleaved[last_frame * 2 + 1]);
            continue;
        }
        let frac = (src_pos - (idx as f64)) as f32;
        let inv = 1.0 - frac;
        out.push(interleaved[idx * 2] * inv + interleaved[(idx + 1) * 2] * frac);
        out.push(interleaved[idx * 2 + 1] * inv + interleaved[(idx + 1) * 2 + 1] * frac);
    }
    out
}

/// Converts mono float32 PCM samples into interleaved 2-channel stereo `[L, R, L, R, ...]`
/// using constant-power stereo panning normalized so `pan == 0.0` yields `1.0 * gain` on both channels.
pub fn pan_mono_to_stereo(mono: &[f32], mut gain: f32, mut pan: f32) -> (f32, f32, Vec<f32>) {
    if gain <= 0.0 {
        gain = 1.0;
    } else if gain > 2.0 {
        gain = 2.0;
    }
    pan = clamp_f32(pan, -1.0, 1.0);

    let (left_gain, right_gain) = if pan == 0.0 {
        (gain, gain)
    } else {
        let angle = ((pan as f64) + 1.0) * (PI / 4.0);
        let scale = (std::f64::consts::SQRT_2 as f32) * gain;
        ((angle.cos() as f32) * scale, (angle.sin() as f32) * scale)
    };

    let mut stereo = Vec::with_capacity(mono.len() * 2);
    for &s in mono {
        stereo.push(s * left_gain);
        stereo.push(s * right_gain);
    }
    (left_gain, right_gain, stereo)
}

/// Describes a virtual sound source position in front of the listener.
#[derive(Debug, Clone, Copy, Default, PartialEq)]
pub struct SpatialPosition {
    /// `-180..=+180` (negative = left, 0 = center, positive = right).
    pub azimuth_deg: f32,
    /// `-30` (below) .. `0` (ear level) .. `+40` (above).
    pub elevation_deg: f32,
    /// Meters from listener (`<= 0` defaults to `2.5m`; clamped to `[0.8, 8.0]`).
    pub distance_m: f32,
}

/// Configures binaural 3D spatialization for mono audio.
#[derive(Debug, Clone, Copy, Default, PartialEq)]
pub struct SpatialOptions {
    pub position: SpatialPosition,
    /// `0.0` (dry DFE HRTF) .. `1.0` (full shoebox BRIR + diffuse FDN room tail).
    pub room_ambience: f32,
    /// Output multiplier (`<= 0` defaults to `1.0`; clamped to `[0.0, 2.0]`).
    pub gain: f32,
}

struct FdnDelayLine {
    buf: Vec<f32>,
    idx: usize,
    feedback: f32,
    lp_state: f32,
}

impl Default for FdnDelayLine {
    fn default() -> Self {
        Self {
            buf: Vec::new(),
            idx: 0,
            feedback: 0.0,
            lp_state: 0.0,
        }
    }
}

/// Stateful partitioned-FFT Binaural Room Impulse Response (BRIR) convolution processor
/// using diffuse-field-equalized MIT KEMAR HRIRs paired with a pre-delayed 4-line Hadamard FDN.
pub struct SpatialProcessor {
    sample_rate: i32,
    gain: f32,
    room_ambience: f32,
    hrir_taps: usize,
    brir_len: usize,
    part_size: usize,
    fft_size: usize,
    num_parts: usize,
    max_flush_count: usize,

    fft_fwd: Arc<dyn Fft<f32>>,
    fft_inv: Arc<dyn Fft<f32>>,
    fft_scratch: Vec<Complex32>,

    part_l: Vec<Vec<Complex32>>,
    part_r: Vec<Vec<Complex32>>,
    in_history: Vec<Vec<Complex32>>,
    hist_head: usize,
    fft_in: Vec<Complex32>,
    acc_l: Vec<Complex32>,
    acc_r: Vec<Complex32>,
    overlap_l: Vec<f32>,
    overlap_r: Vec<f32>,
    in_accum: Vec<f32>,

    pre_delay_ring: Vec<f32>,
    pre_delay_idx: usize,
    fdn_lp_in_alpha: f32,
    fdn_lp_in_state: f32,
    fdn_lp_alpha: f32,
    fdn_lines: [FdnDelayLine; 4],
    fdn_gain: f32,
    has_fdn: bool,
}

impl SpatialProcessor {
    /// Constructs a stateful binaural room spatializer for the given sample rate and options.
    pub fn new(sample_rate: i32, opts: &SpatialOptions) -> Self {
        let sample_rate = normalize_spatial_sample_rate(sample_rate);

        let az = clamp_f32(opts.position.azimuth_deg, -180.0, 180.0);
        let el = clamp_f32(opts.position.elevation_deg, -30.0, 40.0);
        let dist = if opts.position.distance_m <= 0.0 {
            DEFAULT_SPATIAL_DISTANCE_M
        } else {
            clamp_f32(
                opts.position.distance_m,
                MIN_SPATIAL_DISTANCE_M,
                MAX_SPATIAL_DISTANCE_M,
            )
        };

        let gain = if opts.gain <= 0.0 {
            1.0
        } else if opts.gain > 2.0 {
            2.0
        } else {
            opts.gain
        };

        let room_ambience = clamp_f32(opts.room_ambience, 0.0, 1.0);

        let part_size = if sample_rate > 32000 { 512 } else { 256 };
        let fft_size = part_size * 2;
        let num_parts = if room_ambience > 0.0 { 4 } else { 1 };
        let brir_len = num_parts * part_size;
        let max_flush_count =
            1.max((MAX_REFLECTION_TAIL_SEC * (sample_rate as f64)).round() as usize);

        let (fft_fwd, fft_inv) = make_fft_pair(fft_size);
        let scratch_len = fft_fwd
            .get_inplace_scratch_len()
            .max(fft_inv.get_inplace_scratch_len());

        let mut proc = Self {
            sample_rate,
            gain,
            room_ambience,
            hrir_taps: 0,
            brir_len,
            part_size,
            fft_size,
            num_parts,
            max_flush_count,
            fft_fwd,
            fft_inv,
            fft_scratch: vec![Complex32::new(0.0, 0.0); scratch_len],
            part_l: Vec::new(),
            part_r: Vec::new(),
            in_history: Vec::new(),
            hist_head: 0,
            fft_in: vec![Complex32::new(0.0, 0.0); fft_size],
            acc_l: vec![Complex32::new(0.0, 0.0); fft_size],
            acc_r: vec![Complex32::new(0.0, 0.0); fft_size],
            overlap_l: vec![0.0; part_size],
            overlap_r: vec![0.0; part_size],
            in_accum: Vec::with_capacity(part_size * 2),
            pre_delay_ring: Vec::new(),
            pre_delay_idx: 0,
            fdn_lp_in_alpha: 0.0,
            fdn_lp_in_state: 0.0,
            fdn_lp_alpha: 0.0,
            fdn_lines: [
                FdnDelayLine::default(),
                FdnDelayLine::default(),
                FdnDelayLine::default(),
                FdnDelayLine::default(),
            ],
            fdn_gain: 0.0,
            has_fdn: false,
        };

        proc.init_brir_partitions(az, el, dist, sample_rate, room_ambience);
        if room_ambience > 0.0 {
            proc.init_fdn(sample_rate, room_ambience);
        }
        proc
    }

    /// Returns the normalized sample rate (Hz) used by this processor.
    pub fn sample_rate(&self) -> i32 {
        self.sample_rate
    }

    fn get_resampled_hrir(&self, az_deg: f32, el_deg: f32) -> (Vec<f32>, Vec<f32>) {
        let (mut l_ir, mut r_ir) = hrtf::interpolate(az_deg, el_deg);
        let hrtf_rate = hrtf::sample_rate();
        if self.sample_rate != hrtf_rate {
            l_ir = resample_hrtf_taps(&l_ir, hrtf_rate, self.sample_rate);
            r_ir = resample_hrtf_taps(&r_ir, hrtf_rate, self.sample_rate);
        }
        (l_ir, r_ir)
    }

    fn init_brir_partitions(
        &mut self,
        az_deg: f32,
        el_deg: f32,
        dist_m: f32,
        sample_rate: i32,
        ambience: f32,
    ) {
        let mut brir_l = vec![0.0_f32; self.brir_len];
        let mut brir_r = vec![0.0_f32; self.brir_len];

        let (mut direct_l, mut direct_r) = self.get_resampled_hrir(az_deg, el_deg);
        self.hrir_taps = direct_l.len();
        let direct_gain = clamp_f32((1.4 / (dist_m as f64)).powf(0.55) as f32, 0.36, 1.08);
        if dist_m > 1.2 {
            let hp_depth = clamp_f64(((dist_m as f64) - 1.2) / (6.0 - 1.2), 0.0, 1.0) as f32;
            let fc_low = (240.0_f64).min(0.40 * (sample_rate as f64));
            let low_alpha = (1.0 - (-2.0 * PI * fc_low / (sample_rate as f64)).exp()) as f32;
            apply_distance_low_thinning(&mut direct_l, low_alpha, hp_depth);
            apply_distance_low_thinning(&mut direct_r, low_alpha, hp_depth);

            let t_air = clamp_f64(((dist_m as f64) - 1.2) / (6.5 - 1.2), 0.0, 1.0);
            let fc_air = clamp_f64(
                11000.0 - 7400.0 * t_air,
                3400.0,
                0.46 * (sample_rate as f64),
            );
            let air_alpha = (1.0 - (-2.0 * PI * fc_air / (sample_rate as f64)).exp()) as f32;
            apply_one_pole_lp_in_place(&mut direct_l, air_alpha);
            apply_one_pole_lp_in_place(&mut direct_r, air_alpha);
        }
        let max_direct = direct_l.len().min(self.brir_len);
        for k in 0..max_direct {
            brir_l[k] += direct_l[k] * direct_gain;
            brir_r[k] += direct_r[k] * direct_gain;
        }

        if ambience > 0.0 {
            const LISTENER_Z: f64 = 1.25;
            const ROOM_MIN_X: f64 = -4.0;
            const ROOM_MAX_X: f64 = 4.0;
            const ROOM_MIN_Y: f64 = -2.8;
            const ROOM_MAX_Y: f64 = 9.0;
            const ROOM_MIN_Z: f64 = 0.0;
            const ROOM_MAX_Z: f64 = 3.6;

            let az_rad = (az_deg as f64) * PI / 180.0;
            let el_rad = (el_deg as f64) * PI / 180.0;
            let d = dist_m as f64;
            let sx = clamp_f64(
                d * az_rad.sin() * el_rad.cos(),
                ROOM_MIN_X + 0.25,
                ROOM_MAX_X - 0.25,
            );
            let sy = clamp_f64(d * az_rad.cos() * el_rad.cos(), 0.25, ROOM_MAX_Y - 0.25);
            let sz = clamp_f64(
                LISTENER_Z + d * el_rad.sin(),
                ROOM_MIN_Z + 0.25,
                ROOM_MAX_Z - 0.25,
            );

            let images = [
                (2.0 * ROOM_MIN_X - sx, sy, sz, 0.42), // Left wall
                (2.0 * ROOM_MAX_X - sx, sy, sz, 0.42), // Right wall
                (sx, 2.0 * ROOM_MAX_Y - sy, sz, 0.42), // Front wall
                (sx, 2.0 * ROOM_MIN_Y - sy, sz, 0.42), // Back wall
                (sx, sy, 2.0 * ROOM_MIN_Z - sz, 0.30), // Floor
                (sx, sy, 2.0 * ROOM_MAX_Z - sz, 0.30), // Ceiling
            ];

            let min_delay = 1.max((0.006 * (sample_rate as f64)).round() as usize);
            let wall_fc = (4200.0_f64).min(0.44 * (sample_rate as f64));
            let wall_alpha = (1.0 - (-2.0 * PI * wall_fc / (sample_rate as f64)).exp()) as f32;

            for (ix, iy, iz, wall_coeff) in images {
                let dx = ix;
                let dy = iy;
                let dz = iz - LISTENER_Z;
                let d_refl = (dx * dx + dy * dy + dz * dz).sqrt();
                if d_refl <= d {
                    continue;
                }
                let raw_delay =
                    ((d_refl - d) / SPEED_OF_SOUND_MPS * (sample_rate as f64)).round() as usize;
                let delay = raw_delay.max(min_delay);
                if delay >= self.brir_len {
                    continue;
                }

                let refl_az = (dx.atan2(dy) * 180.0 / PI) as f32;
                let refl_el = (dz.atan2(dx.hypot(dy)) * 180.0 / PI) as f32;
                let (mut r_l, mut r_r) = self.get_resampled_hrir(refl_az, refl_el);
                apply_one_pole_lp_in_place(&mut r_l, wall_alpha);
                apply_one_pole_lp_in_place(&mut r_r, wall_alpha);

                let refl_gain =
                    (0.28_f64).min((ambience as f64) * wall_coeff * (2.2 / d_refl)) as f32;
                let max_k = r_l.len().min(self.brir_len - delay);
                for k in 0..max_k {
                    brir_l[delay + k] += r_l[k] * refl_gain;
                    brir_r[delay + k] += r_r[k] * refl_gain;
                }
            }
        }

        self.part_l = Vec::with_capacity(self.num_parts);
        self.part_r = Vec::with_capacity(self.num_parts);
        self.in_history = Vec::with_capacity(self.num_parts);
        for idx in 0..self.num_parts {
            let mut hl = vec![Complex32::new(0.0, 0.0); self.fft_size];
            let mut hr = vec![Complex32::new(0.0, 0.0); self.fft_size];
            let off = idx * self.part_size;
            for k in 0..self.part_size {
                hl[k] = Complex32::new(brir_l[off + k], 0.0);
                hr[k] = Complex32::new(brir_r[off + k], 0.0);
            }
            self.fft_fwd
                .process_with_scratch(&mut hl, &mut self.fft_scratch);
            self.fft_fwd
                .process_with_scratch(&mut hr, &mut self.fft_scratch);
            self.part_l.push(hl);
            self.part_r.push(hr);
            self.in_history
                .push(vec![Complex32::new(0.0, 0.0); self.fft_size]);
        }
    }

    fn init_fdn(&mut self, sample_rate: i32, ambience: f32) {
        let a = ambience as f64;
        let pre_delay_samples = 1.max((0.022 * (sample_rate as f64)).round() as usize);
        self.pre_delay_ring = vec![0.0; pre_delay_samples];

        let fc_in = (3600.0_f64).min(0.42 * (sample_rate as f64));
        self.fdn_lp_in_alpha = (1.0 - (-2.0 * PI * fc_in / (sample_rate as f64)).exp()) as f32;

        let base_24k = [557usize, 709, 883, 1091];
        let rt60 = 0.16 + 0.24 * a;
        let fc_fdn = (2600.0_f64).min(0.42 * (sample_rate as f64));
        self.fdn_lp_alpha = (1.0 - (-2.0 * PI * fc_fdn / (sample_rate as f64)).exp()) as f32;
        self.fdn_gain = (0.11 * a) as f32;

        for (i, base) in base_24k.into_iter().enumerate() {
            let length = 16.max(((base as f64) * (sample_rate as f64) / 24000.0).round() as usize);
            let delay_sec = (length as f64) / (sample_rate as f64);
            let fb = 10.0_f64.powf(-3.0 * delay_sec / rt60).min(0.90);
            self.fdn_lines[i] = FdnDelayLine {
                buf: vec![0.0; length],
                idx: 0,
                feedback: fb as f32,
                lp_state: 0.0,
            };
        }
        self.has_fdn = true;
    }

    /// Converts a chunk of mono float32 PCM samples into interleaved stereo `[L, R, L, R, ...]`
    /// while preserving partitioned-FFT overlap and FDN reverb state across streaming calls.
    pub fn process(&mut self, mono: &[f32]) -> Vec<f32> {
        if mono.is_empty() {
            return Vec::new();
        }
        self.in_accum.extend_from_slice(mono);
        let full_blocks = self.in_accum.len() / self.part_size;
        if full_blocks == 0 {
            return Vec::new();
        }
        let mut out = vec![0.0_f32; full_blocks * self.part_size * 2];
        for b in 0..full_blocks {
            let off = b * self.part_size;
            let block_len = self.part_size;
            let mut block = vec![0.0_f32; block_len];
            block.copy_from_slice(&self.in_accum[off..off + block_len]);
            self.process_block(&block, &mut out[off * 2..off * 2 + block_len * 2]);
        }
        let rem = self.in_accum.len() - full_blocks * self.part_size;
        if rem > 0 {
            self.in_accum.copy_within(full_blocks * self.part_size.., 0);
        }
        self.in_accum.truncate(rem);
        out
    }

    /// Drains any buffered input samples along with the BRIR and subtle FDN room tail
    /// as interleaved stereo PCM, applying a smooth 32 ms cosine fade-out at the end when wet.
    pub fn flush(&mut self) -> Vec<f32> {
        let mut tail_samples = self.hrir_taps.saturating_sub(1);
        if self.room_ambience > 0.0 {
            let wet_tail = ((0.12 + 0.22 * (self.room_ambience as f64)) * (self.sample_rate as f64))
                .round() as usize;
            tail_samples = tail_samples.max(self.brir_len.max(wet_tail));
        }
        tail_samples = tail_samples.min(self.max_flush_count);

        let want_frames = self.in_accum.len() + tail_samples;
        if want_frames == 0 {
            return Vec::new();
        }

        let mut padded_len = want_frames;
        let rem = padded_len % self.part_size;
        if rem != 0 {
            padded_len += self.part_size - rem;
        }
        let mut padded = vec![0.0_f32; padded_len];
        padded[..self.in_accum.len()].copy_from_slice(&self.in_accum);
        self.in_accum.clear();

        let num_blocks = padded.len() / self.part_size;
        let mut out = vec![0.0_f32; num_blocks * self.part_size * 2];
        for b in 0..num_blocks {
            let off = b * self.part_size;
            self.process_block(
                &padded[off..off + self.part_size],
                &mut out[off * 2..off * 2 + self.part_size * 2],
            );
        }
        out.truncate(want_frames * 2);

        if self.room_ambience > 0.0 && want_frames > 0 {
            let fade_frames = want_frames.min(1.max((self.sample_rate as usize) * 32 / 1000));
            let start = want_frames - fade_frames;
            for i in 0..fade_frames {
                let w = (0.5 * (1.0 + (PI * ((i + 1) as f64) / (fade_frames as f64)).cos())) as f32;
                let frame = start + i;
                out[frame * 2] *= w;
                out[frame * 2 + 1] *= w;
            }
        }
        out
    }

    fn process_block(&mut self, mono_block: &[f32], stereo_out: &mut [f32]) {
        for i in 0..self.part_size {
            self.fft_in[i] = Complex32::new(mono_block[i], 0.0);
        }
        for i in self.part_size..self.fft_size {
            self.fft_in[i] = Complex32::new(0.0, 0.0);
        }
        self.fft_fwd
            .process_with_scratch(&mut self.fft_in, &mut self.fft_scratch);
        self.in_history[self.hist_head].copy_from_slice(&self.fft_in);

        self.acc_l.fill(Complex32::new(0.0, 0.0));
        self.acc_r.fill(Complex32::new(0.0, 0.0));
        for part_idx in 0..self.num_parts {
            let mut hist_idx = self.hist_head as isize - part_idx as isize;
            if hist_idx < 0 {
                hist_idx += self.num_parts as isize;
            }
            let in_spec = &self.in_history[hist_idx as usize];
            let hl = &self.part_l[part_idx];
            let hr = &self.part_r[part_idx];
            for k in 0..self.fft_size {
                let s = in_spec[k];
                self.acc_l[k] += s * hl[k];
                self.acc_r[k] += s * hr[k];
            }
        }
        self.hist_head += 1;
        if self.hist_head >= self.num_parts {
            self.hist_head = 0;
        }

        self.fft_inv
            .process_with_scratch(&mut self.acc_l, &mut self.fft_scratch);
        self.fft_inv
            .process_with_scratch(&mut self.acc_r, &mut self.fft_scratch);
        let inv_n = (1.0_f64 / (self.fft_size as f64)) as f32;
        for k in 0..self.fft_size {
            self.acc_l[k].re *= inv_n;
            self.acc_r[k].re *= inv_n;
        }

        let pre_len = self.pre_delay_ring.len();
        for (i, &x) in mono_block.iter().enumerate().take(self.part_size) {
            let mut sum_l = self.acc_l[i].re + self.overlap_l[i];
            let mut sum_r = self.acc_r[i].re + self.overlap_r[i];
            self.overlap_l[i] = self.acc_l[self.part_size + i].re;
            self.overlap_r[i] = self.acc_r[self.part_size + i].re;

            if self.has_fdn {
                self.fdn_lp_in_state += self.fdn_lp_in_alpha * (x - self.fdn_lp_in_state);
                let mut delayed = self.fdn_lp_in_state;
                if pre_len > 0 {
                    delayed = self.pre_delay_ring[self.pre_delay_idx];
                    self.pre_delay_ring[self.pre_delay_idx] = self.fdn_lp_in_state;
                    self.pre_delay_idx += 1;
                    if self.pre_delay_idx >= pre_len {
                        self.pre_delay_idx = 0;
                    }
                }

                let mut d = [0.0_f32; 4];
                let mut v = [0.0_f32; 4];
                for k in 0..4 {
                    let line = &mut self.fdn_lines[k];
                    let dk = line.buf[line.idx];
                    d[k] = dk;
                    line.lp_state += self.fdn_lp_alpha * (dk - line.lp_state);
                    v[k] = line.lp_state * line.feedback;
                }

                sum_l += 0.5 * (d[0] - d[1] + d[2] - d[3]) * self.fdn_gain;
                sum_r += 0.5 * (d[0] + d[1] - d[2] - d[3]) * self.fdn_gain;

                let h = [
                    0.5 * (v[0] + v[1] + v[2] + v[3]),
                    0.5 * (v[0] - v[1] + v[2] - v[3]),
                    0.5 * (v[0] + v[1] - v[2] - v[3]),
                    0.5 * (v[0] - v[1] - v[2] + v[3]),
                ];
                let signs = [1.0_f32, -1.0, 1.0, -1.0];
                for k in 0..4 {
                    let line = &mut self.fdn_lines[k];
                    line.buf[line.idx] = signs[k] * delayed + h[k];
                    line.idx += 1;
                    if line.idx >= line.buf.len() {
                        line.idx = 0;
                    }
                }
            }

            stereo_out[i * 2] = soft_limit_sample(sum_l * self.gain);
            stereo_out[i * 2 + 1] = soft_limit_sample(sum_r * self.gain);
        }
    }
}

/// Processes a complete mono buffer into interleaved stereo PCM including its natural
/// BRIR and diffuse room-reflection tail.
pub fn spatialize_mono_to_stereo(
    mono: &[f32],
    sample_rate: i32,
    opts: &SpatialOptions,
) -> Vec<f32> {
    if mono.is_empty() {
        return Vec::new();
    }
    let mut proc = SpatialProcessor::new(sample_rate, opts);
    let mut body = proc.process(mono);
    let tail = proc.flush();
    if !tail.is_empty() {
        body.extend_from_slice(&tail);
    }
    body
}

fn apply_one_pole_lp_in_place(samples: &mut [f32], alpha: f32) {
    if alpha >= 1.0 || samples.is_empty() {
        return;
    }
    let mut state = 0.0_f32;
    for x in samples.iter_mut() {
        state += alpha * (*x - state);
        *x = state;
    }
}

fn apply_distance_low_thinning(samples: &mut [f32], alpha: f32, depth: f32) {
    if depth <= 0.0 || samples.is_empty() {
        return;
    }
    let mut low = 0.0_f32;
    let scale = 0.45 * depth;
    for x in samples.iter_mut() {
        low += alpha * (*x - low);
        *x -= scale * low;
    }
}

fn resample_hrtf_taps(ir: &[f32], src_rate: i32, dst_rate: i32) -> Vec<f32> {
    if ir.is_empty() || src_rate <= 0 || dst_rate <= 0 || src_rate == dst_rate {
        return ir.to_vec();
    }
    let mut resampled = resample_pcm(ir, src_rate, dst_rate);
    let scale = (src_rate as f32) / (dst_rate as f32);
    for v in resampled.iter_mut() {
        *v *= scale;
    }
    resampled
}

fn soft_limit_sample(x: f32) -> f32 {
    const KNEE: f32 = 0.95;
    const HEADROOM: f32 = 0.05;
    if x > KNEE {
        return KNEE + HEADROOM * ((((x - KNEE) / HEADROOM) as f64).tanh() as f32);
    }
    if x < -KNEE {
        return -KNEE - HEADROOM * ((((-x - KNEE) / HEADROOM) as f64).tanh() as f32);
    }
    x
}

fn clamp_f32(v: f32, lo: f32, hi: f32) -> f32 {
    v.clamp(lo, hi)
}

fn clamp_f64(v: f64, lo: f64, hi: f64) -> f64 {
    v.clamp(lo, hi)
}
