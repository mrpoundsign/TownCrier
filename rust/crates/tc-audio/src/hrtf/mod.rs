//! Embedded full-360° 24 kHz diffuse-field-equalized (DFE) MIT KEMAR HRIR table
//! and onset-aligned bilinear interpolation for binaural spatial audio synthesis.

use std::sync::OnceLock;

const KEMAR_24K_BIN: &[u8] = include_bytes!("kemar_24k.bin");

const KEMAR_MAGIC: &[u8; 4] = b"TCKH";
const KEMAR_MIN_AZ_DEG: f64 = -180.0;
const KEMAR_MAX_AZ_DEG: f64 = 180.0;
const KEMAR_MIN_ELEV_DEG: f64 = -30.0;
const KEMAR_MAX_ELEV_DEG: f64 = 40.0;

struct AzEntry {
    az_deg: i32,
    left: Vec<f32>,
    right: Vec<f32>,
}

struct ElevSlice {
    elev_deg: i32,
    entries: Vec<AzEntry>,
}

struct KemarDataset {
    sample_rate: i32,
    tap_count: usize,
    elevations: Vec<ElevSlice>,
}

/// Summary metadata for the embedded MIT KEMAR dataset.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct DatasetSummary {
    pub sample_rate: i32,
    pub tap_count: usize,
    pub elevation_count: usize,
    pub min_elevation_deg: i32,
    pub max_elevation_deg: i32,
}

static DATASET: OnceLock<Result<KemarDataset, String>> = OnceLock::new();

fn load_dataset() -> Result<&'static KemarDataset, &'static str> {
    DATASET
        .get_or_init(|| decode_dataset(KEMAR_24K_BIN))
        .as_ref()
        .map_err(String::as_str)
}

fn read_u16_le(raw: &[u8], pos: &mut usize, ctx: &str) -> Result<u16, String> {
    let end = pos
        .checked_add(2)
        .ok_or_else(|| format!("read {ctx}: overflow"))?;
    let slice = raw
        .get(*pos..end)
        .ok_or_else(|| format!("read {ctx}: unexpected EOF"))?;
    *pos = end;
    Ok(u16::from_le_bytes([slice[0], slice[1]]))
}

fn read_i16_le(raw: &[u8], pos: &mut usize, ctx: &str) -> Result<i16, String> {
    Ok(read_u16_le(raw, pos, ctx)? as i16)
}

fn read_u32_le(raw: &[u8], pos: &mut usize, ctx: &str) -> Result<u32, String> {
    let end = pos
        .checked_add(4)
        .ok_or_else(|| format!("read {ctx}: overflow"))?;
    let slice = raw
        .get(*pos..end)
        .ok_or_else(|| format!("read {ctx}: unexpected EOF"))?;
    *pos = end;
    Ok(u32::from_le_bytes([slice[0], slice[1], slice[2], slice[3]]))
}

fn read_f32_le(raw: &[u8], pos: &mut usize, ctx: &str) -> Result<f32, String> {
    Ok(f32::from_bits(read_u32_le(raw, pos, ctx)?))
}

fn decode_dataset(raw: &[u8]) -> Result<KemarDataset, String> {
    let mut pos = 0usize;
    let magic = raw
        .get(0..4)
        .ok_or_else(|| "read magic: unexpected EOF".to_string())?;
    pos += 4;
    if magic != KEMAR_MAGIC {
        return Err(format!(
            "unexpected KEMAR binary magic {:?}",
            String::from_utf8_lossy(magic)
        ));
    }

    let version = read_u16_le(raw, &mut pos, "version")?;
    if version != 1 {
        return Err(format!("unsupported KEMAR binary version {version}"));
    }
    let sample_rate = read_u32_le(raw, &mut pos, "sample rate")?;
    let tap_count = read_u16_le(raw, &mut pos, "tap count")?;
    let scale = read_f32_le(raw, &mut pos, "scale")?;
    let num_elev = read_u16_le(raw, &mut pos, "elevation count")?;
    if sample_rate == 0 || tap_count == 0 || num_elev == 0 {
        return Err(format!(
            "invalid KEMAR header (sr={sample_rate} taps={tap_count} elev={num_elev})"
        ));
    }

    let taps = tap_count as usize;
    let mut elevations = Vec::with_capacity(num_elev as usize);

    for i in 0..num_elev {
        let elev_deg = read_i16_le(raw, &mut pos, &format!("elevation {i}"))? as i32;
        let num_az = read_u16_le(raw, &mut pos, &format!("azimuth count at elev {elev_deg}"))?;
        let mut entries = Vec::with_capacity(num_az as usize);

        for j in 0..num_az {
            let az_deg = read_i16_le(
                raw,
                &mut pos,
                &format!("azimuth at elev {elev_deg} index {j}"),
            )? as i32;

            let mut left = Vec::with_capacity(taps);
            for _ in 0..taps {
                let q = read_i16_le(
                    raw,
                    &mut pos,
                    &format!("left IR at elev {elev_deg} az {az_deg}"),
                )?;
                left.push((q as f32) * scale);
            }

            let mut right = Vec::with_capacity(taps);
            for _ in 0..taps {
                let q = read_i16_le(
                    raw,
                    &mut pos,
                    &format!("right IR at elev {elev_deg} az {az_deg}"),
                )?;
                right.push((q as f32) * scale);
            }

            entries.push(AzEntry {
                az_deg,
                left,
                right,
            });
        }

        elevations.push(ElevSlice { elev_deg, entries });
    }

    Ok(KemarDataset {
        sample_rate: sample_rate as i32,
        tap_count: taps,
        elevations,
    })
}

/// Returns summary metadata for the embedded KEMAR HRIR dataset.
pub fn dataset_summary() -> DatasetSummary {
    let ds = load_dataset().expect("hrtf: failed to decode embedded KEMAR dataset");
    DatasetSummary {
        sample_rate: ds.sample_rate,
        tap_count: ds.tap_count,
        elevation_count: ds.elevations.len(),
        min_elevation_deg: ds.elevations.first().map_or(0, |e| e.elev_deg),
        max_elevation_deg: ds.elevations.last().map_or(0, |e| e.elev_deg),
    }
}

/// Iterates over every stored left and right HRIR in the embedded dataset.
pub fn for_each_ir(mut f: impl FnMut(&[f32])) {
    let ds = load_dataset().expect("hrtf: failed to decode embedded KEMAR dataset");
    for el in &ds.elevations {
        for e in &el.entries {
            f(&e.left);
            f(&e.right);
        }
    }
}

/// Returns the sample rate (in Hz) of the embedded KEMAR HRIR dataset.
pub fn sample_rate() -> i32 {
    match load_dataset() {
        Ok(ds) => ds.sample_rate,
        Err(_) => 24000,
    }
}

/// Returns the number of impulse-response taps per ear in the embedded dataset.
pub fn tap_count() -> usize {
    match load_dataset() {
        Ok(ds) => ds.tap_count,
        Err(_) => 72,
    }
}

/// Returns onset-aligned bilinearly interpolated Left and Right DFE HRIRs at `sample_rate()`
/// for the requested 3D position.
///
/// `azimuth_deg` wraps into `[-180, 180]` (negative = Left, 0 = Front, positive = Right, ±180 = Back).
/// `elevation_deg` is clamped to `[-30, 40]`.
pub fn interpolate(azimuth_deg: f32, elevation_deg: f32) -> (Vec<f32>, Vec<f32>) {
    let ds = load_dataset().unwrap_or_else(|e| {
        panic!("hrtf: failed to decode embedded KEMAR dataset: {e}");
    });

    let mut az = (azimuth_deg as f64) % 360.0;
    if az > KEMAR_MAX_AZ_DEG {
        az -= 360.0;
    } else if az < KEMAR_MIN_AZ_DEG {
        az += 360.0;
    }

    let el = (elevation_deg as f64).clamp(KEMAR_MIN_ELEV_DEG, KEMAR_MAX_ELEV_DEG);

    let mirror_left = if az < 0.0 {
        az = -az;
        true
    } else {
        false
    };

    let (el_lo, el_hi, el_t) = bracket_elevations(&ds.elevations, el);
    let (l_lo, r_lo) = interpolate_azimuth_pair(&el_lo.entries, az);
    let (left, right) = if el_lo.elev_deg == el_hi.elev_deg || el_t <= 0.0 {
        (l_lo, r_lo)
    } else {
        let (l_hi, r_hi) = interpolate_azimuth_pair(&el_hi.entries, az);
        (
            blend_aligned_ir(&l_lo, &l_hi, el_t),
            blend_aligned_ir(&r_lo, &r_hi, el_t),
        )
    };

    if mirror_left {
        (right, left)
    } else {
        (left, right)
    }
}

fn bracket_elevations(elevs: &[ElevSlice], el: f64) -> (&ElevSlice, &ElevSlice, f64) {
    let n = elevs.len();
    if el <= elevs[0].elev_deg as f64 {
        return (&elevs[0], &elevs[0], 0.0);
    }
    if el >= elevs[n - 1].elev_deg as f64 {
        return (&elevs[n - 1], &elevs[n - 1], 0.0);
    }
    let idx = elevs.partition_point(|e| (e.elev_deg as f64) < el);
    if idx < n && (elevs[idx].elev_deg as f64) == el {
        return (&elevs[idx], &elevs[idx], 0.0);
    }
    let lo = &elevs[idx - 1];
    let hi = &elevs[idx];
    let span = (hi.elev_deg - lo.elev_deg) as f64;
    if span <= 0.0 {
        return (lo, lo, 0.0);
    }
    (lo, hi, (el - lo.elev_deg as f64) / span)
}

fn interpolate_azimuth_pair(entries: &[AzEntry], az: f64) -> (Vec<f32>, Vec<f32>) {
    let n = entries.len();
    if n == 0 {
        return (Vec::new(), Vec::new());
    }
    if az <= entries[0].az_deg as f64 {
        return (entries[0].left.clone(), entries[0].right.clone());
    }
    if az >= entries[n - 1].az_deg as f64 {
        return (entries[n - 1].left.clone(), entries[n - 1].right.clone());
    }
    let idx = entries.partition_point(|e| (e.az_deg as f64) < az);
    if idx < n && (entries[idx].az_deg as f64) == az {
        return (entries[idx].left.clone(), entries[idx].right.clone());
    }
    let lo = &entries[idx - 1];
    let hi = &entries[idx];
    let span = (hi.az_deg - lo.az_deg) as f64;
    if span <= 0.0 {
        return (lo.left.clone(), lo.right.clone());
    }
    let t = (az - lo.az_deg as f64) / span;
    (
        blend_aligned_ir(&lo.left, &hi.left, t),
        blend_aligned_ir(&lo.right, &hi.right, t),
    )
}

fn blend_aligned_ir(a: &[f32], b: &[f32], t: f64) -> Vec<f32> {
    if a.len() != b.len() || a.is_empty() {
        return a.to_vec();
    }
    if t <= 0.0 {
        return a.to_vec();
    }
    if t >= 1.0 {
        return b.to_vec();
    }

    let onset_a = estimate_onset_index(a);
    let onset_b = estimate_onset_index(b);
    let shift_a = t * (onset_b - onset_a);
    let shift_b = -(1.0 - t) * (onset_b - onset_a);

    let mut out = Vec::with_capacity(a.len());
    let w_a = 1.0 - t;
    let w_b = t;
    for i in 0..a.len() {
        let s_a = sample_linear(a, (i as f64) - shift_a);
        let s_b = sample_linear(b, (i as f64) - shift_b);
        out.push((w_a * s_a + w_b * s_b) as f32);
    }
    out
}

fn estimate_onset_index(ir: &[f32]) -> f64 {
    if ir.is_empty() {
        return 0.0;
    }
    let mut peak_idx = 0usize;
    let mut peak_abs = 0.0_f32;
    for (i, &v) in ir.iter().enumerate() {
        let a = (v as f64).abs() as f32;
        if a > peak_abs {
            peak_abs = a;
            peak_idx = i;
        }
    }
    if peak_abs == 0.0 {
        return 0.0;
    }
    let lo = peak_idx.saturating_sub(1);
    let hi = (ir.len() - 1).min(peak_idx + 1);
    let mut weighted_sum = 0.0_f64;
    let mut weight_total = 0.0_f64;
    for (i, &v) in ir.iter().enumerate().take(hi + 1).skip(lo) {
        let e = (v as f64) * (v as f64);
        weighted_sum += (i as f64) * e;
        weight_total += e;
    }
    if weight_total <= 0.0 {
        return peak_idx as f64;
    }
    weighted_sum / weight_total
}

fn sample_linear(ir: &[f32], pos: f64) -> f64 {
    let last = (ir.len() - 1) as f64;
    if pos < 0.0 || pos >= last {
        if (-1.0..0.0).contains(&pos) {
            return (ir[0] as f64) * (1.0 + pos);
        }
        if pos >= last && pos < ir.len() as f64 {
            let frac = pos - last;
            return (ir[ir.len() - 1] as f64) * (1.0 - frac);
        }
        return 0.0;
    }
    let idx = pos as usize;
    let frac = pos - (idx as f64);
    (ir[idx] as f64) * (1.0 - frac) + (ir[idx + 1] as f64) * frac
}
