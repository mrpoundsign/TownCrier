//! Complex FFT wrapper powered by `rustfft`, matching Go `fftRadix2` semantics.

use std::sync::Arc;

use rustfft::num_complex::Complex32;
use rustfft::{Fft, FftPlanner};

/// Builds a reusable forward/inverse FFT plan pair for the given transform size.
pub(crate) fn make_fft_pair(size: usize) -> (Arc<dyn Fft<f32>>, Arc<dyn Fft<f32>>) {
    let mut planner = FftPlanner::<f32>::new();
    (
        planner.plan_fft_forward(size),
        planner.plan_fft_inverse(size),
    )
}

/// Performs an in-place complex FFT (or normalized inverse FFT when `inverse` is true).
///
/// Inverse transforms are normalized by `1.0 / buf.len()` to match Go `fftRadix2`.
pub fn fft_radix2(buf: &mut [Complex32], inverse: bool) {
    let n = buf.len();
    if n <= 1 {
        return;
    }

    let mut planner = FftPlanner::<f32>::new();
    if inverse {
        let fft = planner.plan_fft_inverse(n);
        fft.process(buf);
        let inv_n = (1.0_f64 / (n as f64)) as f32;
        for c in buf.iter_mut() {
            c.re *= inv_n;
            c.im *= inv_n;
        }
    } else {
        let fft = planner.plan_fft_forward(n);
        fft.process(buf);
    }
}
