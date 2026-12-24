//! Pure-Rust speech pitch shifting using AMDF pitch-period detection,
//! raised-cosine overlap-add time-scale modification (Sonic/PICOLA style),
//! Butterworth anti-aliasing low-pass filtering, and Catmull-Rom cubic resampling.
//!
//! Ported from Go `pkg/audio/pitch.go`.

use std::f64::consts::{PI, SQRT_2};

/// Lowest supported speech pitch shift (-1 octave).
pub const MIN_PITCH_SEMITONES: f32 = -12.0;
/// Highest supported speech pitch shift (+1 octave).
pub const MAX_PITCH_SEMITONES: f32 = 12.0;

const PITCH_SNAP_ZERO_EPSILON: f32 = 0.05;
const SPEECH_MIN_PITCH_HZ: i32 = 65;
const SPEECH_MAX_PITCH_HZ: i32 = 400;

/// Clamps a pitch shift in semitones to `[-12.0, +12.0]`, sanitizing NaN/Inf to `0.0`
/// and snapping near-zero values (`< 0.05` st) to `0.0`.
pub fn clamp_pitch_semitones(semitones: f32) -> f32 {
    if semitones.is_nan() || semitones.is_infinite() {
        return 0.0;
    }
    if semitones < MIN_PITCH_SEMITONES {
        return MIN_PITCH_SEMITONES;
    }
    if semitones > MAX_PITCH_SEMITONES {
        return MAX_PITCH_SEMITONES;
    }
    if semitones > -PITCH_SNAP_ZERO_EPSILON && semitones < PITCH_SNAP_ZERO_EPSILON {
        return 0.0;
    }
    semitones
}

/// Converts a semitone offset into a frequency ratio (`2^(semitones / 12)`).
pub fn pitch_ratio_from_semitones(semitones: f32) -> f64 {
    let st = clamp_pitch_semitones(semitones);
    if st == 0.0 {
        return 1.0;
    }
    2.0_f64.powf(f64::from(st) / 12.0)
}

/// Shifts the pitch of mono `f32` PCM speech by `semitones` in `[-12.0, +12.0]`
/// while preserving playback duration.
///
/// When `semitones` is effectively `0.0`, returns a clone of `samples` untouched.
pub fn shift_pitch_semitones(samples: &[f32], sample_rate: i32, semitones: f32) -> Vec<f32> {
    let st = clamp_pitch_semitones(semitones);
    if samples.is_empty() || sample_rate <= 0 || st == 0.0 {
        return samples.to_vec();
    }

    let ratio = pitch_ratio_from_semitones(st);
    let mut stretched = time_scale_speech(samples, sample_rate, 1.0 / ratio);

    // When pitching up (resampling stride > 1), attenuate harmonics above the new Nyquist
    // before cubic decimation to prevent high-frequency aliasing hiss.
    if ratio > 1.02 {
        let cutoff_hz = 0.45 * f64::from(sample_rate) / ratio;
        apply_low_pass_biquad_in_place(&mut stretched, sample_rate, cutoff_hz);
    }

    resample_cubic(&stretched, ratio)
}

/// Modifies the duration of mono speech PCM by `speed` (`outputLen ≈ inputLen / speed`)
/// without changing its pitch, using AMDF pitch-period detection and raised-cosine overlap-add.
fn time_scale_speech(samples: &[f32], sample_rate: i32, speed: f64) -> Vec<f32> {
    let n = samples.len();
    if n == 0 || sample_rate <= 0 || speed <= 0.0 || (speed - 1.0).abs() < 1e-4 {
        return samples.to_vec();
    }

    let min_period = (sample_rate / SPEECH_MAX_PITCH_HZ).max(4) as usize;
    let max_period = (sample_rate / SPEECH_MIN_PITCH_HZ).max(min_period as i32 + 1) as usize;
    if n < 2 * max_period {
        return samples.to_vec();
    }

    let skip = (sample_rate / 4000).max(1) as usize;
    let est_cap = ((n as f64 / speed) as usize + max_period * 2).max(n);
    let mut out = Vec::with_capacity(est_cap);

    let mut pos = 0usize;
    let mut prev_period = 0usize;
    let mut frac_carry = 0.0_f64;

    if speed < 1.0 {
        // Time-stretch (insert one pitch period per cycle) so upspeed resampling preserves duration.
        while pos + 2 * max_period <= n {
            let p =
                find_speech_pitch_period(samples, pos, min_period, max_period, skip, prev_period);
            prev_period = p;

            let exact_consume = (p as f64) * speed / (1.0 - speed) + frac_carry;
            let consume = (exact_consume.floor() as usize).max(p);
            frac_carry = exact_consume - consume as f64;

            // 1. Copy first pitch period A = samples[pos .. pos+p]
            out.extend_from_slice(&samples[pos..pos + p]);
            // 2. Crossfade B -> A so boundaries stay C0/C1 continuous at both ends
            append_overlap_add(
                &mut out,
                &samples[pos + p..pos + 2 * p],
                &samples[pos..pos + p],
            );
            // 3. Copy remaining passthrough samples beyond p before the next splice
            if consume > p {
                let end = (pos + consume).min(n);
                out.extend_from_slice(&samples[pos + p..end]);
                if end >= n {
                    pos = n;
                    break;
                }
            }
            pos += consume;
        }
    } else {
        // Time-compress (skip one pitch period per cycle) so downspeed resampling preserves duration.
        while pos + 2 * max_period <= n {
            let p =
                find_speech_pitch_period(samples, pos, min_period, max_period, skip, prev_period);
            prev_period = p;

            let exact_out = (p as f64) / (speed - 1.0) + frac_carry;
            let out_step = (exact_out.floor() as usize).max(p);
            frac_carry = exact_out - out_step as f64;

            // 1. Crossfade A -> B, collapsing 2*p input samples into p output samples
            append_overlap_add(
                &mut out,
                &samples[pos..pos + p],
                &samples[pos + p..pos + 2 * p],
            );
            // 2. Copy remaining passthrough samples after the collapsed period
            let extra = out_step - p;
            if extra > 0 {
                let copy_start = pos + 2 * p;
                let copy_end = (copy_start + extra).min(n);
                if copy_end > copy_start {
                    out.extend_from_slice(&samples[copy_start..copy_end]);
                }
                if copy_end >= n {
                    pos = n;
                    break;
                }
            }
            pos += out_step + p;
        }
    }

    if pos < n {
        out.extend_from_slice(&samples[pos..]);
    }
    out
}

/// Estimates the local fundamental pitch period in `[min_period, max_period]` using
/// coarse-to-fine normalized AMDF with continuity bias.
fn find_speech_pitch_period(
    samples: &[f32],
    pos: usize,
    min_period: usize,
    max_period: usize,
    skip: usize,
    prev_period: usize,
) -> usize {
    // Fast silence guard: avoid erratic period jumps across pauses/breaths.
    let mut max_abs = 0.0_f32;
    let check_end = (pos + max_period).min(samples.len());
    let mut i = pos;
    while i < check_end {
        let v = samples[i].abs();
        if v > max_abs {
            max_abs = v;
        }
        i += skip;
    }
    if max_abs < 1e-4 {
        if prev_period >= min_period && prev_period <= max_period {
            return prev_period;
        }
        return (min_period + max_period) / 2;
    }

    let eval_amdf = |period: usize, step: usize| -> f64 {
        let mut sum = 0.0_f64;
        let mut count = 0usize;
        let mut j = 0usize;
        while j < period {
            sum += (f64::from(samples[pos + j]) - f64::from(samples[pos + period + j])).abs();
            count += 1;
            j += step;
        }
        if count == 0 {
            f64::INFINITY
        } else {
            sum / count as f64
        }
    };

    // Coarse scan across [min_period, max_period] stepping by skip.
    let mut best_period = min_period;
    let mut best_diff = f64::INFINITY;
    let mut p = min_period;
    while p <= max_period {
        let diff = eval_amdf(p, skip);
        if diff < best_diff {
            best_diff = diff;
            best_period = p;
        }
        p += skip;
    }

    // Fine scan around the coarse minimum.
    if skip > 1 {
        let fine_lo = best_period.saturating_sub(skip).max(min_period);
        let fine_hi = (best_period + skip).min(max_period);
        let fine_step = (skip / 2).max(1);
        best_diff = f64::INFINITY;
        for cand in fine_lo..=fine_hi {
            let diff = eval_amdf(cand, fine_step);
            if diff < best_diff {
                best_diff = diff;
                best_period = cand;
            }
        }
    }

    // Continuity bias (prevents octave doubling / sub-harmonic jumps on voiced vowels).
    if prev_period >= min_period && prev_period <= max_period {
        let prev_diff = eval_amdf(prev_period, (skip / 2).max(1));
        if prev_diff <= best_diff * 1.18 {
            return prev_period;
        }
    }
    best_period
}

/// Appends a raised-cosine crossfade from `a` (weight 1->0) to `b` (weight 0->1).
fn append_overlap_add(dst: &mut Vec<f32>, a: &[f32], b: &[f32]) {
    let n = a.len().min(b.len());
    if n == 0 {
        return;
    }
    let inv_n = PI / n as f64;
    for i in 0..n {
        let w_in = (0.5 * (1.0 - (i as f64 * inv_n).cos())) as f32;
        let w_out = 1.0 - w_in;
        dst.push(a[i] * w_out + b[i] * w_in);
    }
}

/// Applies a 2nd-order Butterworth low-pass filter in-place.
fn apply_low_pass_biquad_in_place(samples: &mut [f32], sample_rate: i32, cutoff_hz: f64) {
    if samples.is_empty() || sample_rate <= 0 {
        return;
    }
    let nyquist = 0.5 * f64::from(sample_rate);
    if cutoff_hz <= 0.0 || cutoff_hz >= nyquist * 0.96 {
        return;
    }

    let omega = 2.0 * PI * cutoff_hz / f64::from(sample_rate);
    let sin_w = omega.sin();
    let cos_w = omega.cos();
    let alpha = sin_w / SQRT_2; // Q = 1/sqrt(2) Butterworth

    let b0 = (1.0 - cos_w) * 0.5;
    let b1 = 1.0 - cos_w;
    let b2 = b0;
    let a0 = 1.0 + alpha;
    let a1 = -2.0 * cos_w;
    let a2 = 1.0 - alpha;

    let nb0 = b0 / a0;
    let nb1 = b1 / a0;
    let nb2 = b2 / a0;
    let na1 = a1 / a0;
    let na2 = a2 / a0;

    let (mut x1, mut x2, mut y1, mut y2) = (0.0_f64, 0.0_f64, 0.0_f64, 0.0_f64);
    for s in samples.iter_mut() {
        let mut x0 = f64::from(*s);
        if x0.is_nan() || x0.is_infinite() {
            x0 = 0.0;
        }
        let y0 = nb0 * x0 + nb1 * x1 + nb2 * x2 - na1 * y1 - na2 * y2;
        x2 = x1;
        x1 = x0;
        y2 = y1;
        y1 = y0;
        *s = y0 as f32;
    }
}

/// Resamples mono `f32` PCM by stepping through input at stride `ratio` using
/// Catmull-Rom cubic interpolation.
fn resample_cubic(samples: &[f32], ratio: f64) -> Vec<f32> {
    let n = samples.len();
    if n == 0 || ratio <= 0.0 || (ratio - 1.0).abs() < 1e-6 {
        return samples.to_vec();
    }
    let out_len = ((n as f64 / ratio).round() as usize).max(1);
    let mut out = Vec::with_capacity(out_len);
    let last = (n - 1) as isize;

    let at = |idx: isize| -> f64 {
        let raw = if idx < 0 {
            f64::from(samples[0])
        } else if idx > last {
            f64::from(samples[n - 1])
        } else {
            f64::from(samples[idx as usize])
        };
        if raw.is_nan() || raw.is_infinite() {
            0.0
        } else {
            raw
        }
    };

    for i in 0..out_len {
        let pos = i as f64 * ratio;
        let idx = pos as isize;
        let t = pos - idx as f64;

        let y0 = at(idx - 1);
        let y1 = at(idx);
        let y2 = at(idx + 1);
        let y3 = at(idx + 2);

        let a0 = -0.5 * y0 + 1.5 * y1 - 1.5 * y2 + 0.5 * y3;
        let a1 = y0 - 2.5 * y1 + 2.0 * y2 - 0.5 * y3;
        let a2 = -0.5 * y0 + 0.5 * y2;
        let a3 = y1;

        let v = ((a0 * t + a1) * t + a2) * t + a3;
        let v = if v.is_nan() || v.is_infinite() {
            0.0
        } else {
            v.clamp(-1.0, 1.0)
        };
        out.push(v as f32);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sine_wave(freq_hz: f64, sample_rate: i32, duration_sec: f64) -> Vec<f32> {
        let n = (f64::from(sample_rate) * duration_sec) as usize;
        (0..n)
            .map(|i| (0.5 * (2.0 * PI * freq_hz * i as f64 / f64::from(sample_rate)).sin()) as f32)
            .collect()
    }

    #[test]
    fn clamp_handles_bounds_nan_inf_and_epsilon() {
        assert_eq!(clamp_pitch_semitones(f32::NAN), 0.0);
        assert_eq!(clamp_pitch_semitones(f32::INFINITY), 0.0);
        assert_eq!(clamp_pitch_semitones(f32::NEG_INFINITY), 0.0);
        assert_eq!(clamp_pitch_semitones(-24.0), MIN_PITCH_SEMITONES);
        assert_eq!(clamp_pitch_semitones(24.0), MAX_PITCH_SEMITONES);
        assert_eq!(clamp_pitch_semitones(0.03), 0.0);
        assert_eq!(clamp_pitch_semitones(-0.04), 0.0);
        assert_eq!(clamp_pitch_semitones(4.5), 4.5);
    }

    #[test]
    fn zero_semitones_is_passthrough() {
        let src = sine_wave(220.0, 24_000, 0.2);
        let out = shift_pitch_semitones(&src, 24_000, 0.02);
        assert_eq!(out, src);
    }

    #[test]
    fn pitch_shift_preserves_duration_and_stays_finite() {
        let sr = 24_000;
        let src = sine_wave(180.0, sr, 0.5);
        for st in [-4.0_f32, 4.0_f32] {
            let out = shift_pitch_semitones(&src, sr, st);
            assert!(!out.is_empty());
            let ratio = out.len() as f64 / src.len() as f64;
            assert!(
                (0.85..=1.15).contains(&ratio),
                "st={st}: unexpected length ratio {ratio}"
            );
            assert!(out.iter().all(|s| s.is_finite() && s.abs() <= 1.0));
        }
    }
}
