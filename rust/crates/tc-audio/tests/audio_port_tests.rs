//! TDD checklist & integration test suite porting all 34 Go `Test*` functions
//! from `pkg/audio` and `pkg/audio/hrtf` to Rust `tc-audio`.
//!
//! # Go Test* Inventory (34 total)
//!
//! ## pkg/audio/hrtf/kemar_test.go (4)
//! - [x] `TestKEMARDatasetHeaderAndCoverage` -> `kemar_dataset_header_and_coverage`
//! - [x] `TestKEMARSymmetryAndPolarity` -> `kemar_symmetry_and_polarity`
//! - [x] `TestKEMARSpeechBandUnityNormalization` -> `kemar_speech_band_unity_normalization`
//! - [x] `TestKEMAR360AndDiffuseFieldFlatness` -> `kemar_360_and_diffuse_field_flatness`
//!
//! ## pkg/audio/alert_test.go (4)
//! - [x] `TestDefaultChimeSamples` -> `default_chime_samples_valid`
//! - [x] `TestDecodeWAVBytesAndCache` -> `decode_wav_bytes_and_cache`
//! - [x] `TestDecodeMP3Bytes` -> `decode_mp3_bytes_valid`
//! - [x] `TestSynthesizeEarconWakeWord` -> `synthesize_earcon_wake_word`
//!
//! ## pkg/audio/capture_test.go (4)
//! - [x] `TestCaptureMonitorStopDoesNotHoldMutexDuringDeviceStop` -> `capture_monitor_stop_does_not_hold_mutex_during_device_stop`
//! - [x] `TestCaptureMonitorStartSwitchDoesNotHoldMutexDuringStop` -> `capture_monitor_start_switch_does_not_hold_mutex_during_stop`
//! - [x] `TestCaptureMonitorConcurrentProcessSamplesAndStop` -> `capture_monitor_concurrent_process_samples_and_stop`
//! - [x] `TestCaptureMonitorMuteSuppressesGateAndSamples` -> `capture_monitor_mute_suppresses_gate_and_samples`
//!
//! ## pkg/audio/earcon_test.go (1)
//! - [x] `TestBuiltinSoundPresetsCatalogAndSynthesis` -> `builtin_sound_presets_catalog_and_synthesis`
//!
//! ## pkg/audio/player_test.go (14)
//! - [x] `TestPlayerVolume` -> `player_volume`
//! - [x] `TestPlayerCallbackAndPanicStop` -> `player_callback_and_panic_stop`
//! - [x] `TestPlayerPauseResume` -> `player_pause_resume`
//! - [x] `TestPlayerSentenceBoundaryRewind` -> `player_sentence_boundary_rewind`
//! - [x] `TestDeviceFallbackNotification` -> `device_fallback_notification`
//! - [x] `TestPanMonoToStereoAndPlayWithOptions` -> `pan_mono_to_stereo_and_play_with_options`
//! - [x] `TestPlayerSpatialOptionsAndPlayStereo` -> `player_spatial_options_and_play_stereo`
//! - [x] `TestSynthesizeEarcon` -> `synthesize_earcon_all_kinds`
//! - [x] `TestCaptureMonitorRMSAndReleaseHysteresis` -> `capture_monitor_rms_and_release_hysteresis`
//! - [x] `TestFormatAndMatchDeviceID` -> `format_and_match_device_id`
//! - [x] `TestCaptureMonitorOnSamplesClonesDMAFrames` -> `capture_monitor_on_samples_clones_dma_frames`
//! - [x] `TestPlayerStallAutoRecovery` -> `player_stall_auto_recovery`
//! - [x] `TestPlayerStallFlushesOnReinitErrorAndRepeatedStall` -> `player_stall_flushes_on_reinit_error_and_repeated_stall`
//! - [x] `TestPlayerUnexpectedStopCallbackAndPausedNoFalseStall` -> `player_unexpected_stop_callback_and_paused_no_false_stall`
//!
//! ## pkg/audio/spatial_test.go (7)
//! - [x] `TestSpatializeLeftRightEnergyAndITD` -> `spatialize_left_right_energy_and_itd`
//! - [x] `TestSpatializeDistanceAndRoomAmbience` -> `spatialize_distance_and_room_ambience`
//! - [x] `TestSpatialProcessorStreamingContinuity` -> `spatial_processor_streaming_continuity`
//! - [x] `TestSpatializeResampledRatesAndPeakSafety` -> `spatialize_resampled_rates_and_peak_safety`
//! - [x] `TestSpatialRoomAmbienceSliderDynamicRange` -> `spatial_room_ambience_slider_dynamic_range`
//! - [x] `TestSpatialDryDistanceCues` -> `spatial_dry_distance_cues`
//! - [x] `TestSpatialSampleRateBounds` -> `spatial_sample_rate_bounds`

use std::collections::HashSet;
use std::f64::consts::PI;
use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::mpsc;
use std::sync::Arc;
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use parking_lot::Mutex;
use tc_audio::alert::{
    decode_mp3_bytes, decode_wav_bytes, default_chime_samples, default_translation_chime_samples,
    load_alert_sound_file, AlertSoundCache, ALERT_SAMPLE_RATE,
};
use tc_audio::capture::{compute_rms_dbfs, CaptureMonitor, MIN_CAPTURE_DBFS};
use tc_audio::device::{
    format_device_id, match_device_id, match_hex_device_id_strings, DeviceEnumerator, DeviceId,
    MockDeviceEnumerator, NullDeviceEnumerator, DEVICE_ID_LEN,
};
use tc_audio::earcon::{
    builtin_sound_presets, is_valid_sound_preset, sound_preset_label, synthesize_earcon,
    synthesize_sound_preset, EarconKind,
};
use tc_audio::hrtf;
use tc_audio::player::{
    create_pcm_ring, DuckablePlayer, PlayOptions, Player, SoftwarePlayer, StereoPlayer,
};
use tc_audio::spatial::{
    normalize_spatial_sample_rate, pan_mono_to_stereo, prepare_spatial_pcm,
    spatialize_mono_to_stereo, SpatialOptions, SpatialPosition, SpatialProcessor,
};
use tc_audio::AudioError;

// ---------------------------------------------------------------------------
// Helpers matching Go test helpers
// ---------------------------------------------------------------------------

fn ir_energy(ir: &[f32]) -> f64 {
    ir.iter().map(|&v| (v as f64) * (v as f64)).sum()
}

fn ir_peak_index(ir: &[f32]) -> usize {
    let mut best_idx = 0;
    let mut best_abs = 0.0_f64;
    for (i, &v) in ir.iter().enumerate() {
        let a = (v as f64).abs();
        if a > best_abs {
            best_abs = a;
            best_idx = i;
        }
    }
    best_idx
}

fn speech_band_rms(left: &[f32], right: &[f32], sr: i32) -> f64 {
    const STEPS: usize = 64;
    let mut sum_sq = 0.0_f64;
    for i in 0..STEPS {
        let f = 300.0 + (3000.0 - 300.0) * (i as f64) / ((STEPS - 1) as f64);
        let omega = 2.0 * PI * f / (sr as f64);
        let (mut re_l, mut im_l, mut re_r, mut im_r) = (0.0_f64, 0.0_f64, 0.0_f64, 0.0_f64);
        for n in 0..left.len() {
            let ang = omega * (n as f64);
            let (s, c) = ang.sin_cos();
            re_l += (left[n] as f64) * c;
            im_l -= (left[n] as f64) * s;
            re_r += (right[n] as f64) * c;
            im_r -= (right[n] as f64) * s;
        }
        sum_sq += 0.5 * (re_l * re_l + im_l * im_l + re_r * re_r + im_r * im_r);
    }
    (sum_sq / (STEPS as f64)).sqrt()
}

fn test_speech_signal(sample_rate: i32, num_samples: usize) -> Vec<f32> {
    let mut out = vec![0.0_f32; num_samples];
    for (i, slot) in out.iter_mut().enumerate() {
        let t = (i as f64) / (sample_rate as f64);
        let env = if i < 120 {
            (i as f64) / 120.0
        } else if i > num_samples.saturating_sub(120) {
            ((num_samples - i) as f64) / 120.0
        } else {
            1.0
        };
        let sig = 0.25 * (2.0 * PI * 220.0 * t).sin()
            + 0.22 * (2.0 * PI * 440.0 * t).sin()
            + 0.18 * (2.0 * PI * 880.0 * t).sin()
            + 0.12 * (2.0 * PI * 1650.0 * t).sin()
            + 0.08 * (2.0 * PI * 2400.0 * t).sin();
        *slot = (sig * env) as f32;
    }
    out
}

fn stereo_channel_rms(interleaved: &[f32]) -> (f64, f64) {
    let frames = interleaved.len() / 2;
    if frames == 0 {
        return (0.0, 0.0);
    }
    let mut sum_l = 0.0_f64;
    let mut sum_r = 0.0_f64;
    for i in 0..frames {
        let l = interleaved[i * 2] as f64;
        let r = interleaved[i * 2 + 1] as f64;
        sum_l += l * l;
        sum_r += r * r;
    }
    (
        (sum_l / frames as f64).sqrt(),
        (sum_r / frames as f64).sqrt(),
    )
}

fn stereo_energy(interleaved: &[f32]) -> f64 {
    interleaved.iter().map(|&s| (s as f64) * (s as f64)).sum()
}

fn estimate_itd_lag_samples(interleaved: &[f32], max_lag: isize) -> isize {
    let frames = (interleaved.len() / 2) as isize;
    let mut best_lag = 0;
    let mut best_corr = -1e30_f64;
    for lag in -max_lag..=max_lag {
        let mut corr = 0.0_f64;
        for i in 0..frames {
            let j = i + lag;
            if j < 0 || j >= frames {
                continue;
            }
            corr +=
                (interleaved[(i * 2 + 1) as usize] as f64) * (interleaved[(j * 2) as usize] as f64);
        }
        if corr > best_corr {
            best_corr = corr;
            best_lag = lag;
        }
    }
    best_lag
}

fn build_test_wav_mono_48k_16bit() -> Vec<u8> {
    const SRC_RATE: u32 = 48000;
    const FRAMES: usize = 4800; // 0.1s
    let data_size = (FRAMES * 2) as u32;
    let mut buf = Vec::with_capacity(44 + data_size as usize);

    buf.extend_from_slice(b"RIFF");
    buf.extend_from_slice(&(36 + data_size).to_le_bytes());
    buf.extend_from_slice(b"WAVE");
    buf.extend_from_slice(b"fmt ");
    buf.extend_from_slice(&16u32.to_le_bytes());
    buf.extend_from_slice(&1u16.to_le_bytes()); // PCM
    buf.extend_from_slice(&1u16.to_le_bytes()); // Mono
    buf.extend_from_slice(&SRC_RATE.to_le_bytes());
    buf.extend_from_slice(&(SRC_RATE * 2).to_le_bytes());
    buf.extend_from_slice(&2u16.to_le_bytes());
    buf.extend_from_slice(&16u16.to_le_bytes());
    buf.extend_from_slice(b"data");
    buf.extend_from_slice(&data_size.to_le_bytes());
    for i in 0..FRAMES {
        let val = (16000.0 * (2.0 * PI * 440.0 * (i as f64) / (SRC_RATE as f64)).sin()) as i16;
        buf.extend_from_slice(&val.to_le_bytes());
    }
    buf
}

// ---------------------------------------------------------------------------
// 1. hrtf/kemar_test.go (4 tests)
// ---------------------------------------------------------------------------

#[test]
fn kemar_dataset_header_and_coverage() {
    assert_eq!(hrtf::sample_rate(), 24000);
    assert_eq!(hrtf::tap_count(), 72);
    let summary = hrtf::dataset_summary();
    assert_eq!(summary.sample_rate, 24000);
    assert_eq!(summary.tap_count, 72);
    assert_eq!(summary.elevation_count, 8);
    assert_eq!(summary.min_elevation_deg, -30);
    assert_eq!(summary.max_elevation_deg, 40);
}

#[test]
fn kemar_symmetry_and_polarity() {
    let (l_center, r_center) = hrtf::interpolate(0.0, 0.0);
    assert_eq!(l_center.len(), 72);
    assert_eq!(r_center.len(), 72);
    for i in 0..l_center.len() {
        assert!(
            (l_center[i] - r_center[i]).abs() <= 1e-4,
            "expected symmetric center IR at tap {i}, got L={} R={}",
            l_center[i],
            r_center[i]
        );
    }

    let (l_pos, r_pos) = hrtf::interpolate(45.0, 10.0);
    let (l_neg, r_neg) = hrtf::interpolate(-45.0, 10.0);
    for i in 0..l_pos.len() {
        assert!(
            (l_pos[i] - r_neg[i]).abs() <= 1e-5 && (r_pos[i] - l_neg[i]).abs() <= 1e-5,
            "expected mirror symmetry at tap {i}"
        );
    }

    // Positive azimuth = RIGHT -> Right ear louder and arrives earlier.
    let (l_right, r_right) = hrtf::interpolate(60.0, 0.0);
    assert!(ir_energy(&r_right) > ir_energy(&l_right));
    assert!(ir_peak_index(&r_right) < ir_peak_index(&l_right));

    // Negative azimuth = LEFT -> Left ear louder and arrives earlier.
    let (l_left, r_left) = hrtf::interpolate(-60.0, 0.0);
    assert!(ir_energy(&l_left) > ir_energy(&r_left));
    assert!(ir_peak_index(&l_left) < ir_peak_index(&r_left));
}

#[test]
fn kemar_speech_band_unity_normalization() {
    let (l, r) = hrtf::interpolate(0.0, 0.0);
    let rms = speech_band_rms(&l, &r, hrtf::sample_rate());
    assert!(
        (0.84..=1.19).contains(&rms),
        "expected speech-band RMS within [0.84, 1.19], got {rms}"
    );

    let (li, ri) = hrtf::interpolate(-33.5, 12.5);
    assert!(ir_energy(&li) > 0.0 && ir_energy(&ri) > 0.0);
    for (i, (&lv, &rv)) in li.iter().zip(ri.iter()).enumerate() {
        assert!(
            lv.is_finite() && rv.is_finite(),
            "non-finite sample at tap {i}"
        );
    }
}

#[test]
fn kemar_360_and_diffuse_field_flatness() {
    let (l_rear_r, r_rear_r) = hrtf::interpolate(135.0, 0.0);
    let (l_rear_l, r_rear_l) = hrtf::interpolate(-135.0, 0.0);
    for i in 0..l_rear_r.len() {
        assert!((l_rear_r[i] - r_rear_l[i]).abs() <= 1e-5);
        assert!((r_rear_r[i] - l_rear_l[i]).abs() <= 1e-5);
    }
    let (_, r_front_r) = hrtf::interpolate(45.0, 0.0);
    let diff_sum: f64 = r_rear_r
        .iter()
        .zip(r_front_r.iter())
        .map(|(&a, &b)| {
            let d = (a - b) as f64;
            d * d
        })
        .sum();
    assert!(
        diff_sum >= 0.05,
        "expected rear (+135°) HRIR to differ from front (+45°), diff_sum={diff_sum}"
    );

    let freqs = [250.0, 500.0, 1000.0, 2000.0, 3000.0, 5000.0, 7500.0];
    let sr = hrtf::sample_rate() as f64;
    for f in freqs {
        let omega = 2.0 * PI * f / sr;
        let (mut power, mut count) = (0.0_f64, 0.0_f64);
        hrtf::for_each_ir(|ir| {
            let (mut re, mut im) = (0.0_f64, 0.0_f64);
            for (n, &h) in ir.iter().enumerate() {
                let ang = omega * (n as f64);
                let (s, c) = ang.sin_cos();
                re += (h as f64) * c;
                im -= (h as f64) * s;
            }
            power += re * re + im * im;
            count += 1.0;
        });
        let db = 20.0 * ((power / count).sqrt() + 1e-12).log10();
        assert!(
            (-3.0..=3.0).contains(&db),
            "diffuse-field response at {f:.0} Hz out of ±3 dB flatness: {db:+.2} dB"
        );
    }
}

// ---------------------------------------------------------------------------
// 2. alert_test.go (4 tests)
// ---------------------------------------------------------------------------

#[test]
fn default_chime_samples_valid() {
    let (samples, rate) = default_chime_samples();
    assert_eq!(rate, ALERT_SAMPLE_RATE);
    assert!(!samples.is_empty());

    let peak = samples.iter().map(|s| s.abs()).fold(0.0_f32, f32::max);
    assert!(
        peak > 0.05 && peak <= 1.0,
        "expected chime peak in (0.05, 1.0], got {peak}"
    );

    // Also sanity-check translation chime
    let (t_samples, t_rate) = default_translation_chime_samples();
    assert_eq!(t_rate, ALERT_SAMPLE_RATE);
    assert_eq!(t_samples.len(), 6000); // 60+60+90+40 = 250ms @ 24kHz
    let t_peak = t_samples.iter().map(|s| s.abs()).fold(0.0_f32, f32::max);
    assert!(t_peak > 0.05 && t_peak <= 1.0);
}

#[test]
fn decode_wav_bytes_and_cache() {
    let wav_bytes = build_test_wav_mono_48k_16bit();
    let (samples, rate) = decode_wav_bytes(&wav_bytes).expect("decode_wav_bytes failed");
    assert_eq!(rate, ALERT_SAMPLE_RATE);
    assert_eq!(samples.len(), 2400);

    let dir = tempfile::tempdir().expect("tempdir");
    let wav_path = dir.path().join("alert.wav");
    std::fs::write(&wav_path, &wav_bytes).expect("write wav");
    let wav_path_str = wav_path.to_str().unwrap();

    let cache = AlertSoundCache::new();
    let (s1, r1) = cache.resolve(wav_path_str).expect("resolve wav");
    assert_eq!(r1, ALERT_SAMPLE_RATE);
    assert_eq!(s1.len(), 2400);

    let (s2, _) = cache.resolve(wav_path_str).expect("second resolve wav");
    assert!(
        Arc::ptr_eq(&s1, &s2),
        "expected AlertSoundCache to return cached Arc when mtime unchanged"
    );

    let (chime, c_rate) = cache.resolve("").expect("resolve empty");
    assert_eq!(c_rate, ALERT_SAMPLE_RATE);
    assert!(!chime.is_empty());

    let (t_chime, tc_rate) = cache
        .resolve_translation_chime("")
        .expect("resolve empty translation");
    assert_eq!(tc_rate, ALERT_SAMPLE_RATE);
    assert!(!t_chime.is_empty());
}

#[test]
fn decode_mp3_bytes_valid() {
    // 4 valid MPEG-1 Layer 3 128kbps 44.1kHz Joint Stereo silent frames (417 bytes each).
    let mut frame = [0u8; 417];
    frame[0] = 0xFF;
    frame[1] = 0xFB;
    frame[2] = 0x90;
    frame[3] = 0x64;

    let mut mp3_data = Vec::with_capacity(417 * 4);
    for _ in 0..4 {
        mp3_data.extend_from_slice(&frame);
    }

    let (samples, rate) = decode_mp3_bytes(&mp3_data).expect("decode_mp3_bytes failed");
    assert_eq!(rate, ALERT_SAMPLE_RATE);
    assert!(!samples.is_empty());

    let dir = tempfile::tempdir().expect("tempdir");
    let mp3_path = dir.path().join("custom.mp3");
    std::fs::write(&mp3_path, &mp3_data).expect("write mp3");
    let (loaded, loaded_rate) = load_alert_sound_file(&mp3_path).expect("load_alert_sound_file");
    assert_eq!(loaded_rate, ALERT_SAMPLE_RATE);
    assert_eq!(loaded.len(), samples.len());
}

#[test]
fn synthesize_earcon_wake_word() {
    let samples = synthesize_earcon(EarconKind::WakeWord, ALERT_SAMPLE_RATE);
    assert!(!samples.is_empty());
    let peak = samples.iter().map(|s| s.abs()).fold(0.0_f32, f32::max);
    assert!(peak > 0.05 && peak <= 1.0);
}

// ---------------------------------------------------------------------------
// 3. capture_test.go (4 tests)
// ---------------------------------------------------------------------------

#[test]
fn capture_monitor_stop_does_not_hold_mutex_during_device_stop() {
    let m = Arc::new(CaptureMonitor::new(-35.0, Duration::from_millis(200)));
    let hook_ran = Arc::new(AtomicBool::new(false));

    let m_hook = Arc::clone(&m);
    let hook_ran_clone = Arc::clone(&hook_ran);
    m.set_stop_hook(move || {
        hook_ran_clone.store(true, Ordering::SeqCst);
        m_hook.process_samples(&[0.25, -0.25, 0.3, -0.3], SystemTime::now());
        m_hook.set_on_level_update(|_, _| {});
        assert!(
            !m_hook.is_running(),
            "expected is_running() to be false during teardown"
        );

        let (tx, rx) = mpsc::channel();
        let m_inner = Arc::clone(&m_hook);
        thread::spawn(move || {
            m_inner.process_samples(&[0.2, -0.2], SystemTime::now());
            let _ = tx.send(());
        });
        rx.recv_timeout(Duration::from_secs(1))
            .expect("process_samples deadlocked during Stop teardown");
    });

    m.start("mic-1").expect("start failed");
    m.process_samples(&[0.4, -0.4], SystemTime::now());

    let (tx, rx) = mpsc::channel();
    let m_stop = Arc::clone(&m);
    thread::spawn(move || {
        m_stop.stop();
        let _ = tx.send(());
    });
    rx.recv_timeout(Duration::from_secs(1))
        .expect("stop deadlocked");

    assert!(hook_ran.load(Ordering::SeqCst));
    assert!(!m.is_running());
    assert!(!m.is_active());
}

#[test]
fn capture_monitor_start_switch_does_not_hold_mutex_during_stop() {
    let m = Arc::new(CaptureMonitor::new(-35.0, Duration::from_millis(200)));
    m.start("dev-a").expect("initial start failed");

    let hook_ran = Arc::new(AtomicBool::new(false));
    let m_hook = Arc::clone(&m);
    let hook_ran_clone = Arc::clone(&hook_ran);
    m.set_stop_hook(move || {
        hook_ran_clone.store(true, Ordering::SeqCst);
        let (tx, rx) = mpsc::channel();
        let m_inner = Arc::clone(&m_hook);
        thread::spawn(move || {
            m_inner.process_samples(&[0.3, -0.3], SystemTime::now());
            let _ = tx.send(());
        });
        rx.recv_timeout(Duration::from_secs(1))
            .expect("process_samples deadlocked during start switch teardown");
    });

    let (tx, rx) = mpsc::channel();
    let m_sw = Arc::clone(&m);
    thread::spawn(move || {
        let _ = tx.send(m_sw.start("dev-b"));
    });
    rx.recv_timeout(Duration::from_secs(1))
        .expect("start switch deadlocked")
        .expect("switch start failed");

    assert!(hook_ran.load(Ordering::SeqCst));
    assert_eq!(m.device_id(), "dev-b");
    m.stop();
}

#[test]
fn capture_monitor_concurrent_process_samples_and_stop() {
    let m = Arc::new(CaptureMonitor::new(-40.0, Duration::from_millis(50)));
    m.set_on_active_change(|_| {});
    m.set_on_level_update(|_, _| {});
    m.set_on_samples(|_| {});
    m.set_stop_hook(|| {
        thread::sleep(Duration::from_millis(1));
    });

    let stop_workers = Arc::new(AtomicBool::new(false));
    let mut handles = Vec::new();
    for _ in 0..4 {
        let m_w = Arc::clone(&m);
        let stop_w = Arc::clone(&stop_workers);
        handles.push(thread::spawn(move || {
            let buf = [0.1_f32, -0.1, 0.2, -0.2];
            while !stop_w.load(Ordering::Relaxed) {
                m_w.process_samples(&buf, SystemTime::now());
            }
        }));
    }

    for _ in 0..10 {
        m.start("mic-stress").expect("start failed");
        m.stop();
    }

    stop_workers.store(true, Ordering::Relaxed);
    for h in handles {
        h.join().expect("worker panicked");
    }
}

#[test]
fn capture_monitor_mute_suppresses_gate_and_samples() {
    let m = CaptureMonitor::new(-35.0, Duration::from_millis(200));
    let active_events = Arc::new(Mutex::new(Vec::new()));
    let level_calls = Arc::new(AtomicI32::new(0));
    let sample_calls = Arc::new(AtomicI32::new(0));

    let ae = Arc::clone(&active_events);
    m.set_on_active_change(move |active| {
        ae.lock().push(active);
    });
    let lc = Arc::clone(&level_calls);
    m.set_on_level_update(move |_, _| {
        lc.fetch_add(1, Ordering::SeqCst);
    });
    let sc = Arc::clone(&sample_calls);
    m.set_on_samples(move |_| {
        sc.fetch_add(1, Ordering::SeqCst);
    });

    let t0 = SystemTime::now();
    let loud = [0.4_f32, -0.4, 0.4, -0.4];
    let (_, act) = m.process_samples(&loud, t0);
    assert!(act && m.is_active());

    m.set_muted(true);
    assert!(m.is_muted() && !m.is_active());
    assert_eq!(*active_events.lock(), vec![true, false]);

    let prev_levels = level_calls.load(Ordering::SeqCst);
    let prev_samples = sample_calls.load(Ordering::SeqCst);
    let (db, act) = m.process_samples(&loud, t0 + Duration::from_millis(50));
    assert_eq!(db, MIN_CAPTURE_DBFS);
    assert!(!act && !m.is_active());
    assert_eq!(level_calls.load(Ordering::SeqCst), prev_levels);
    assert!(sample_calls.load(Ordering::SeqCst) > prev_samples);

    m.set_muted(false);
    assert!(!m.is_muted());
    let (_, act) = m.process_samples(&loud, t0 + Duration::from_millis(100));
    assert!(act && m.is_active());
    assert!(sample_calls.load(Ordering::SeqCst) > prev_samples);
}

// ---------------------------------------------------------------------------
// 4. earcon_test.go (1 test)
// ---------------------------------------------------------------------------

#[test]
fn builtin_sound_presets_catalog_and_synthesis() {
    let presets = builtin_sound_presets();
    assert_eq!(presets.len(), 8);

    let mut seen = HashSet::new();
    for p in presets {
        assert!(!p.id.is_empty());
        assert!(!p.name.is_empty());
        assert!(!p.description.is_empty());
        assert!(seen.insert(p.id), "duplicate preset id {}", p.id);
        assert!(is_valid_sound_preset(p.id));
        assert_eq!(sound_preset_label(p.id), p.name);

        let samples = synthesize_sound_preset(p.id, 24000)
            .unwrap_or_else(|| panic!("preset {} should synthesize", p.id));
        assert!(!samples.is_empty());
        assert!(
            samples[0].abs() <= 1e-4,
            "preset {} should fade in smoothly",
            p.id
        );
        for (i, &s) in samples.iter().enumerate() {
            assert!(
                s.is_finite() && s.abs() <= 1.0,
                "preset {} sample {i} invalid: {s}",
                p.id
            );
        }
    }

    assert!(!is_valid_sound_preset("does_not_exist"));
    assert_eq!(sound_preset_label(" custom_tag "), "custom_tag");
    assert!(synthesize_sound_preset("does_not_exist", 24000).is_none());

    let def_samples = synthesize_sound_preset("soft_beep", 0).expect("default sr");
    assert!(!def_samples.is_empty());
}

// ---------------------------------------------------------------------------
// 5. player_test.go (14 tests)
// ---------------------------------------------------------------------------

#[test]
fn player_volume() {
    let p = SoftwarePlayer::new(24000);
    p.set_volume(0.5);
    assert_eq!(p.volume(), 0.5);

    p.set_volume(-0.2);
    assert_eq!(p.volume(), 0.0);

    p.set_volume(1.8);
    assert_eq!(p.volume(), 1.0);
}

#[test]
fn player_callback_and_panic_stop() {
    let p = SoftwarePlayer::new(24000);
    p.set_volume(0.5);

    let samples = vec![1.0_f32; 1000];
    p.play(&samples, 24000).expect("play failed");
    assert!(p.is_playing());

    let mut out = vec![0.0_f32; 100];
    p.render_frames(&mut out, 1);
    for (i, &s) in out.iter().enumerate() {
        assert_eq!(s, 0.5, "sample at {i}: expected 0.5, got {s}");
    }

    let start = Instant::now();
    p.stop();
    let latency = start.elapsed();
    assert!(
        latency <= Duration::from_millis(50),
        "stop exceeded 50ms: {latency:?}"
    );
    assert!(!p.is_playing());

    p.render_frames(&mut out, 1);
    for (i, &s) in out.iter().enumerate() {
        assert_eq!(s, 0.0, "sample at {i}: expected 0.0 after stop, got {s}");
    }
}

#[test]
fn player_pause_resume() {
    let p = SoftwarePlayer::new(24000);
    p.set_volume(1.0);

    let samples = vec![0.8_f32; 1000];
    p.play(&samples, 24000).expect("play failed");

    let mut out = vec![0.0_f32; 50 * 2];
    p.render_frames(&mut out, 2);
    assert_eq!(p.cursor(), 100);

    p.pause();
    assert!(p.is_paused());
    assert!(p.is_playing());

    p.render_frames(&mut out, 2);
    assert!(out.iter().all(|&s| s == 0.0));
    assert_eq!(p.cursor(), 100);

    p.resume();
    assert!(!p.is_paused());

    p.render_frames(&mut out, 2);
    assert!(out.iter().all(|&s| (0.79..=0.81).contains(&s)));
    assert_eq!(p.cursor(), 200);
}

#[test]
fn player_sentence_boundary_rewind() {
    let p = SoftwarePlayer::new(24000);
    p.set_volume(1.0);

    p.mark_sentence_boundary();
    p.play(&vec![0.1_f32; 100], 24000).expect("chunk1");
    p.mark_sentence_boundary();
    p.play(&vec![0.2_f32; 200], 24000).expect("chunk2");
    p.mark_sentence_boundary();
    p.play(&vec![0.3_f32; 300], 24000).expect("chunk3");

    assert_eq!(p.sentence_boundaries(), vec![0, 200, 600]);
    p.set_cursor_for_test(450);

    p.pause();
    assert!(p.is_paused());
    p.resume_from_sentence_start();
    assert!(!p.is_paused());
    assert_eq!(p.cursor(), 200);

    p.rewind_sentence();
    assert_eq!(p.cursor(), 0);

    let total = p.buffer_len();
    p.set_cursor_for_test(total);
    p.pause();
    p.resume_from_sentence_start();
    assert!(!p.is_playing());
    assert_eq!(p.cursor(), 0);
    assert_eq!(p.buffer_len(), 0);
}

#[test]
fn device_fallback_notification() {
    let p = SoftwarePlayer::new(24000);
    let (tx, rx) = mpsc::channel();
    p.set_fallback_listener(Some(Arc::new(move |reason| {
        let _ = tx.send(reason);
    })));
    p.notify_fallback("test fallback");
    let got = rx
        .recv_timeout(Duration::from_secs(1))
        .expect("fallback listener not notified");
    assert_eq!(got, "test fallback");
}

#[test]
fn pan_mono_to_stereo_and_play_with_options() {
    let mono = [1.0_f32, -0.5];

    let (lg, rg, stereo_center) = pan_mono_to_stereo(&mono, 1.0, 0.0);
    assert_eq!((lg, rg), (1.0, 1.0));
    assert_eq!(stereo_center, vec![1.0, 1.0, -0.5, -0.5]);

    let (l_left, r_left, _) = pan_mono_to_stereo(&mono, 1.0, -1.0);
    assert!(l_left > 1.4 && r_left <= 0.0001);

    let (l_right, r_right, _) = pan_mono_to_stereo(&mono, 1.0, 1.0);
    assert!(l_right <= 0.0001 && r_right > 1.4);

    let p = SoftwarePlayer::new(24000);
    p.set_volume(1.0);
    p.play_with_options(
        &[1.0, 1.0],
        24000,
        &PlayOptions {
            gain: 0.8,
            pan: -0.5,
            spatial: None,
        },
    )
    .expect("play_with_options failed");

    let mut out = vec![0.0_f32; 4];
    p.render_frames(&mut out, 2);
    assert!(out[0] > out[1]);
}

#[test]
fn player_spatial_options_and_play_stereo() {
    let mono = test_speech_signal(24000, 480);
    let p = SoftwarePlayer::new(24000);
    p.set_volume(1.0);

    p.play_with_options(
        &mono,
        24000,
        &PlayOptions {
            gain: 1.0,
            pan: 0.0,
            spatial: Some(SpatialOptions {
                position: SpatialPosition {
                    azimuth_deg: -55.0,
                    elevation_deg: 0.0,
                    distance_m: 1.3,
                },
                room_ambience: 0.0,
                gain: 0.0,
            }),
        },
    )
    .expect("play_with_options spatial");
    let (l_rms, r_rms) = stereo_channel_rms(&p.buffer_snapshot());
    assert!(l_rms > r_rms * 1.25);

    p.panic_stop();
    assert!(!p.is_playing());
    let stereo48 = spatialize_mono_to_stereo(
        &test_speech_signal(48000, 480),
        48000,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: 55.0,
                elevation_deg: 5.0,
                distance_m: 1.4,
            },
            room_ambience: 0.0,
            gain: 0.0,
        },
    );
    p.play_stereo(&stereo48, 48000)
        .expect("play_stereo while panicked");
    assert!(!p.is_playing());
    p.reset_panic();

    p.play_stereo(&stereo48, 48000).expect("play_stereo");
    let resampled_len = p.buffer_len();
    assert!(resampled_len > 0 && resampled_len < stereo48.len());

    let mut out = vec![0.0_f32; resampled_len];
    p.render_frames(&mut out, 2);
    let (l_rms, r_rms) = stereo_channel_rms(&out);
    assert!(r_rms > l_rms * 1.25);

    p.play_stereo(&[], 24000).expect("empty stereo no-op");
    let err = p.play_stereo(&[0.1, 0.2, 0.3], 24000).unwrap_err();
    assert!(matches!(err, AudioError::InvalidStereoLength(3)));

    // PanicStop + ResetPanic mid-preparation revokes in-flight play_with_options at commit.
    p.stop();
    let p = Arc::new(p);
    p.set_device_stopped(true);
    let p_hook = Arc::clone(&p);
    p.set_reinit_hook(Some(Arc::new(move || {
        p_hook.panic_stop();
        p_hook.reset_panic();
        Ok(())
    })));
    p.play_with_options(
        &mono,
        24000,
        &PlayOptions {
            gain: 1.0,
            pan: 0.0,
            spatial: None,
        },
    )
    .expect("play_with_options mid-panic");
    assert!(!p.is_playing());
    p.set_reinit_hook(None);
    p.set_device_stopped(false);
}

#[test]
fn synthesize_earcon_all_kinds() {
    for kind in [
        EarconKind::StreamOnline,
        EarconKind::StreamOffline,
        EarconKind::Mention,
    ] {
        let samples = synthesize_earcon(kind, 24000);
        assert!(!samples.is_empty());
        let max_abs = samples.iter().map(|s| s.abs()).fold(0.0_f32, f32::max);
        assert!(max_abs > 0.05 && max_abs <= 1.0);
    }
}

#[test]
fn capture_monitor_rms_and_release_hysteresis() {
    assert_eq!(compute_rms_dbfs(&vec![0.0_f32; 160]), MIN_CAPTURE_DBFS);

    let loud_samples = vec![0.5_f32; 160];
    let loud_db = compute_rms_dbfs(&loud_samples);
    assert!(
        (-6.5..=-5.5).contains(&loud_db),
        "expected ≈ -6.02 dBFS, got {loud_db}"
    );

    let mon = CaptureMonitor::new(-35.0, Duration::from_millis(600));
    let transitions = Arc::new(Mutex::new(Vec::new()));
    let tr = Arc::clone(&transitions);
    mon.set_on_active_change(move |active| {
        tr.lock().push(active);
    });

    let t0 = UNIX_EPOCH + Duration::from_secs(1_700_000_000);
    let quiet = vec![0.0_f32; 160];

    let (_, active) = mon.process_samples(&quiet, t0);
    assert!(!active && !mon.is_active());

    let (_, active) = mon.process_samples(&loud_samples, t0 + Duration::from_millis(20));
    assert!(active && mon.is_active());

    let (_, active) = mon.process_samples(&quiet, t0 + Duration::from_millis(320));
    assert!(active && mon.is_active());

    let (_, active) = mon.process_samples(&quiet, t0 + Duration::from_millis(670));
    assert!(!active && !mon.is_active());

    assert_eq!(*transitions.lock(), vec![true, false]);

    // Verify ducking attenuation in render_frames
    let p = SoftwarePlayer::new(24000);
    p.set_volume(1.0);
    p.set_duck_multiplier(0.20);
    assert!((p.duck_multiplier() - 0.20).abs() < 1e-6);
    p.play(&[1.0, 1.0, 1.0, 1.0], 24000).expect("play failed");
    let mut out = vec![0.0_f32; 4];
    p.render_frames(&mut out, 1);
    for (i, &s) in out.iter().enumerate() {
        assert!(
            (0.199..=0.201).contains(&s),
            "sample[{i}]: expected 0.20 ducked, got {s}"
        );
    }
}

#[test]
fn format_and_match_device_id() {
    let mut dev_a = DeviceId([0u8; DEVICE_ID_LEN]);
    let mut dev_b = DeviceId([0u8; DEVICE_ID_LEN]);
    let s_a = b"{0.0.0.00000000}.{11111111-2222-3333-4444-555555555555}";
    let s_b = b"{0.0.0.00000000}.{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}";
    dev_a.0[..s_a.len()].copy_from_slice(s_a);
    dev_b.0[..s_b.len()].copy_from_slice(s_b);

    let canonical_a = format_device_id(&dev_a);
    let full_hex_a = tc_audio::device::encode_hex(&dev_a.0);
    let legacy_double_hex_a = tc_audio::device::encode_hex(canonical_a.as_bytes());

    assert_ne!(canonical_a, legacy_double_hex_a);
    assert!(match_device_id(&dev_a, &canonical_a));
    assert!(!match_device_id(&dev_b, &canonical_a));
    assert!(match_device_id(&dev_a, &full_hex_a));
    assert!(match_device_id(&dev_a, &legacy_double_hex_a));
    assert!(!match_device_id(&dev_b, &legacy_double_hex_a));
    assert!(match_hex_device_id_strings(
        &canonical_a,
        &legacy_double_hex_a
    ));

    let mut dev_short = DeviceId([0u8; DEVICE_ID_LEN]);
    let mut dev_long = DeviceId([0u8; DEVICE_ID_LEN]);
    dev_short.0[0] = 0x01;
    dev_long.0[0] = 0x01;
    dev_long.0[1] = 0x02;
    assert!(!match_device_id(&dev_long, &format_device_id(&dev_short)));

    // Verify mock & null enumerators work cleanly without ALSA
    let null_enum = NullDeviceEnumerator;
    assert!(null_enum.playback_devices().unwrap().is_empty());
    assert!(null_enum.capture_devices().unwrap().is_empty());
    let mock_enum = MockDeviceEnumerator::new(
        vec![tc_audio::device::DeviceInfo {
            id: canonical_a.clone(),
            name: "Headphones".to_string(),
            is_default: true,
        }],
        vec![],
    );
    assert_eq!(mock_enum.playback_devices().unwrap().len(), 1);
}

#[test]
fn capture_monitor_on_samples_clones_dma_frames() {
    let mon = CaptureMonitor::new(-35.0, Duration::from_millis(500));
    let received: Arc<Mutex<Vec<Vec<f32>>>> = Arc::new(Mutex::new(Vec::new()));
    let r = Arc::clone(&received);
    mon.set_on_samples(move |samples| {
        r.lock().push(samples.to_vec());
    });

    let mut dma_buf = vec![0.25_f32, -0.5, 0.75, -0.25];
    mon.process_samples(&dma_buf, SystemTime::now());
    assert_eq!(received.lock().len(), 1);
    assert_eq!(received.lock()[0], vec![0.25, -0.5, 0.75, -0.25]);

    dma_buf[0] = 99.0;
    dma_buf[2] = -99.0;
    assert_eq!(received.lock()[0][0], 0.25);
    assert_eq!(received.lock()[0][2], 0.75);

    mon.process_samples(&[], SystemTime::now());
    assert_eq!(received.lock().len(), 1);
}

#[test]
fn player_stall_auto_recovery() {
    let cur_time = Arc::new(Mutex::new(UNIX_EPOCH + Duration::from_secs(1_700_000_000)));
    let clock_t = Arc::clone(&cur_time);
    let reinit_calls = Arc::new(AtomicI32::new(0));
    let (fb_tx, fb_rx) = mpsc::channel();

    let p = SoftwarePlayer::new(24000);
    p.set_stall_timeout(Duration::from_secs(2));
    p.set_clock(Some(Arc::new(move || *clock_t.lock())));
    let rc = Arc::clone(&reinit_calls);
    p.set_reinit_hook(Some(Arc::new(move || {
        rc.fetch_add(1, Ordering::SeqCst);
        Ok(())
    })));
    p.set_volume(1.0);
    p.set_fallback_listener(Some(Arc::new(move |reason| {
        let _ = fb_tx.send(reason);
    })));

    let samples = vec![0.5_f32; 100];
    p.play(&samples, 24000).expect("play");

    *cur_time.lock() += Duration::from_secs(1);
    assert!(p.is_playing());
    assert_eq!(reinit_calls.load(Ordering::SeqCst), 0);

    *cur_time.lock() += Duration::from_secs(2);
    assert!(p.is_playing());
    assert_eq!(reinit_calls.load(Ordering::SeqCst), 1);

    fb_rx
        .recv_timeout(Duration::from_secs(1))
        .expect("expected fallback notification");

    let mut out = vec![0.0_f32; samples.len() * 2];
    p.render_frames(&mut out, 2);
    assert!(!p.is_playing());
}

#[test]
fn player_stall_flushes_on_reinit_error_and_repeated_stall() {
    // Case 1: reinit error flushes stuck buffer
    {
        let cur_time = Arc::new(Mutex::new(UNIX_EPOCH + Duration::from_secs(1_700_000_000)));
        let ct = Arc::clone(&cur_time);
        let p = SoftwarePlayer::new(24000);
        p.set_stall_timeout(Duration::from_secs(2));
        p.set_clock(Some(Arc::new(move || *ct.lock())));
        p.set_reinit_hook(Some(Arc::new(|| {
            Err(AudioError::Device("simulated WASAPI open failure".into()))
        })));
        p.set_volume(1.0);
        p.play(&vec![0.0_f32; 100], 24000).expect("play");

        *cur_time.lock() += Duration::from_secs(3);
        assert!(!p.is_playing());
    }

    // Case 2: repeated stall after recovery flushes stuck buffer
    {
        let cur_time = Arc::new(Mutex::new(UNIX_EPOCH + Duration::from_secs(1_700_000_000)));
        let ct = Arc::clone(&cur_time);
        let reinit_calls = Arc::new(AtomicI32::new(0));
        let rc = Arc::clone(&reinit_calls);
        let p = SoftwarePlayer::new(24000);
        p.set_stall_timeout(Duration::from_secs(2));
        p.set_clock(Some(Arc::new(move || *ct.lock())));
        p.set_reinit_hook(Some(Arc::new(move || {
            rc.fetch_add(1, Ordering::SeqCst);
            Ok(())
        })));
        p.set_volume(1.0);
        p.play(&vec![0.0_f32; 100], 24000).expect("play");

        *cur_time.lock() += Duration::from_secs(3);
        assert!(p.is_playing());
        assert_eq!(reinit_calls.load(Ordering::SeqCst), 1);

        *cur_time.lock() += Duration::from_secs(3);
        assert!(!p.is_playing());
        assert_eq!(reinit_calls.load(Ordering::SeqCst), 1);
    }
}

#[test]
fn player_unexpected_stop_callback_and_paused_no_false_stall() {
    let cur_time = Arc::new(Mutex::new(UNIX_EPOCH + Duration::from_secs(1_700_000_000)));
    let ct = Arc::clone(&cur_time);
    let reinit_calls = Arc::new(AtomicI32::new(0));
    let rc = Arc::clone(&reinit_calls);
    let p = SoftwarePlayer::new(24000);
    p.set_stall_timeout(Duration::from_secs(2));
    p.set_clock(Some(Arc::new(move || *ct.lock())));
    p.set_reinit_hook(Some(Arc::new(move || {
        rc.fetch_add(1, Ordering::SeqCst);
        Ok(())
    })));
    p.set_volume(1.0);
    p.play(&vec![0.0_f32; 100], 24000).expect("play");

    p.pause();
    *cur_time.lock() += Duration::from_secs(60);
    assert!(p.is_playing());
    assert_eq!(reinit_calls.load(Ordering::SeqCst), 0);

    p.resume();
    assert!(p.is_playing());
    assert_eq!(reinit_calls.load(Ordering::SeqCst), 0);

    p.set_intentional_stop(true);
    p.handle_unexpected_stop();
    p.set_intentional_stop(false);
    assert!(!p.device_stopped());

    p.handle_unexpected_stop();
    assert!(p.device_stopped());
    assert!(p.is_playing());
    assert_eq!(reinit_calls.load(Ordering::SeqCst), 1);
    assert!(!p.device_stopped());
}

// ---------------------------------------------------------------------------
// 6. spatial_test.go (7 tests)
// ---------------------------------------------------------------------------

#[test]
fn spatialize_left_right_energy_and_itd() {
    let mono = test_speech_signal(24000, 2400);

    let left_out = spatialize_mono_to_stereo(
        &mono,
        24000,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: -60.0,
                elevation_deg: 0.0,
                distance_m: 2.0,
            },
            room_ambience: 0.0,
            gain: 1.0,
        },
    );
    let (l_rms, r_rms) = stereo_channel_rms(&left_out);
    assert!(l_rms > r_rms * 1.35);
    assert!(estimate_itd_lag_samples(&left_out, 24) < -2);

    let right_out = spatialize_mono_to_stereo(
        &mono,
        24000,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: 60.0,
                elevation_deg: 0.0,
                distance_m: 2.0,
            },
            room_ambience: 0.0,
            gain: 1.0,
        },
    );
    let (l_rms, r_rms) = stereo_channel_rms(&right_out);
    assert!(r_rms > l_rms * 1.35);
    assert!(estimate_itd_lag_samples(&right_out, 24) > 2);
}

#[test]
fn spatialize_distance_and_room_ambience() {
    let mono = test_speech_signal(24000, 2400);

    let near_out = spatialize_mono_to_stereo(
        &mono,
        24000,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: 15.0,
                elevation_deg: 0.0,
                distance_m: 1.8,
            },
            room_ambience: 0.50,
            gain: 0.0,
        },
    );
    let far_out = spatialize_mono_to_stereo(
        &mono,
        24000,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: 15.0,
                elevation_deg: 0.0,
                distance_m: 4.8,
            },
            room_ambience: 0.50,
            gain: 0.0,
        },
    );
    let (near_l, near_r) = stereo_channel_rms(&near_out[..mono.len() * 2]);
    let (far_l, far_r) = stereo_channel_rms(&far_out[..mono.len() * 2]);
    assert!(near_l + near_r > far_l + far_r);
    assert!(far_l + far_r >= 0.38 * (near_l + near_r));

    let (near_tl, near_tr) = stereo_channel_rms(&near_out[mono.len() * 2..]);
    let (far_tl, far_tr) = stereo_channel_rms(&far_out[mono.len() * 2..]);
    assert!((far_tl + far_tr) / (far_l + far_r) > (near_tl + near_tr) / (near_l + near_r));

    let mut dry_proc = SpatialProcessor::new(
        24000,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: -25.0,
                elevation_deg: 5.0,
                distance_m: 2.0,
            },
            room_ambience: 0.0,
            gain: 0.0,
        },
    );
    let _ = dry_proc.process(&mono);
    let dry_tail = dry_proc.flush();

    let mut wet_proc = SpatialProcessor::new(
        24000,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: -25.0,
                elevation_deg: 5.0,
                distance_m: 2.0,
            },
            room_ambience: 0.5,
            gain: 0.0,
        },
    );
    let _ = wet_proc.process(&mono);
    let wet_tail = wet_proc.flush();

    assert!(wet_tail.len() > dry_tail.len());
    let (wet_l, wet_r) = stereo_channel_rms(&wet_tail);
    assert!(wet_l + wet_r > 1e-4);
}

#[test]
fn spatial_processor_streaming_continuity() {
    let mono = test_speech_signal(24000, 2400);
    let opts = SpatialOptions {
        position: SpatialPosition {
            azimuth_deg: 35.0,
            elevation_deg: 8.0,
            distance_m: 1.7,
        },
        room_ambience: 0.4,
        gain: 1.0,
    };
    let one_shot = spatialize_mono_to_stereo(&mono, 24000, &opts);

    let mut proc = SpatialProcessor::new(24000, &opts);
    let mut streamed = Vec::with_capacity(one_shot.len());
    streamed.extend_from_slice(&proc.process(&mono[..700]));
    streamed.extend_from_slice(&proc.process(&mono[700..1600]));
    streamed.extend_from_slice(&proc.process(&mono[1600..]));
    streamed.extend_from_slice(&proc.flush());

    assert_eq!(streamed.len(), one_shot.len());
    for (i, (&s, &o)) in streamed.iter().zip(one_shot.iter()).enumerate() {
        assert!(
            (s - o).abs() <= 1e-4,
            "streaming mismatch at sample {i}: streamed={s} one_shot={o}"
        );
    }
}

#[test]
fn spatialize_resampled_rates_and_peak_safety() {
    for sr in [44100, 48000] {
        let mono = test_speech_signal(sr, (sr / 10) as usize);
        let out = spatialize_mono_to_stereo(
            &mono,
            sr,
            &SpatialOptions {
                position: SpatialPosition {
                    azimuth_deg: -40.0,
                    elevation_deg: 10.0,
                    distance_m: 1.5,
                },
                room_ambience: 0.35,
                gain: 1.0,
            },
        );
        assert!(out.len() > mono.len() * 2);
        let (l_rms, r_rms) = stereo_channel_rms(&out);
        assert!(l_rms > r_rms);
    }

    let loud: Vec<f32> = (0..1024)
        .map(|i| 1.5 * ((i as f64) * 0.2).sin() as f32)
        .collect();
    let out = spatialize_mono_to_stereo(
        &loud,
        24000,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: 20.0,
                elevation_deg: 0.0,
                distance_m: 0.8,
            },
            room_ambience: 1.0,
            gain: 2.0,
        },
    );
    for (i, &s) in out.iter().enumerate() {
        assert!(
            s.is_finite() && (-1.0..=1.0).contains(&s),
            "sample {i} invalid: {s}"
        );
    }
}

#[test]
fn spatial_room_ambience_slider_dynamic_range() {
    let mono = test_speech_signal(24000, 48 * 256);
    let pos = SpatialPosition {
        azimuth_deg: 25.0,
        elevation_deg: 0.0,
        distance_m: 2.5,
    };

    let mut dry_proc = SpatialProcessor::new(
        24000,
        &SpatialOptions {
            position: pos,
            room_ambience: 0.0,
            gain: 0.0,
        },
    );
    let dry_body = dry_proc.process(&mono);
    let dry_tail = dry_proc.flush();

    let mut subtle_proc = SpatialProcessor::new(
        24000,
        &SpatialOptions {
            position: pos,
            room_ambience: 0.25,
            gain: 0.0,
        },
    );
    let _ = subtle_proc.process(&mono);
    let subtle_tail = subtle_proc.flush();

    let mut lively_proc = SpatialProcessor::new(
        24000,
        &SpatialOptions {
            position: pos,
            room_ambience: 1.0,
            gain: 0.0,
        },
    );
    let _ = lively_proc.process(&mono);
    let lively_tail = lively_proc.flush();

    let dry_e = stereo_energy(&dry_tail);
    let sub_e = stereo_energy(&subtle_tail);
    let liv_e = stereo_energy(&lively_tail);

    assert!(sub_e > dry_e * 2.0);
    assert!(lively_tail.len() > subtle_tail.len());
    assert!(liv_e > sub_e * 4.0);

    let (body_l, body_r) = stereo_channel_rms(&dry_body);
    let (liv_l, liv_r) = stereo_channel_rms(&lively_tail);
    assert!(liv_l + liv_r < (body_l + body_r) * 0.65);

    let first = &lively_tail[..lively_tail.len().min(2400 * 2)];
    let last = &lively_tail[lively_tail.len().saturating_sub(2400 * 2)..];
    let (f_l, f_r) = stereo_channel_rms(first);
    let (l_l, l_r) = stereo_channel_rms(last);
    assert!(l_l + l_r < f_l + f_r);
    assert!(lively_tail
        .iter()
        .all(|s| s.is_finite() && (-1.0..=1.0).contains(s)));
}

#[test]
fn spatial_dry_distance_cues() {
    let sr = 24000;
    let n = 24 * 256;
    let high_sig: Vec<f32> = (0..n)
        .map(|i| {
            let t = (i as f64) / (sr as f64);
            (0.4 * (2.0 * PI * 5500.0 * t).sin()) as f32
        })
        .collect();

    let near_dry = spatialize_mono_to_stereo(
        &high_sig,
        sr,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: 0.0,
                elevation_deg: 0.0,
                distance_m: 1.0,
            },
            room_ambience: 0.0,
            gain: 0.0,
        },
    );
    let far_dry = spatialize_mono_to_stereo(
        &high_sig,
        sr,
        &SpatialOptions {
            position: SpatialPosition {
                azimuth_deg: 0.0,
                elevation_deg: 0.0,
                distance_m: 5.5,
            },
            room_ambience: 0.0,
            gain: 0.0,
        },
    );
    let (n_l, n_r) = stereo_channel_rms(&near_dry[..n * 2]);
    let (f_l, f_r) = stereo_channel_rms(&far_dry[..n * 2]);
    assert!(f_l + f_r < 0.45 * (n_l + n_r));
}

#[test]
fn spatial_sample_rate_bounds() {
    for invalid in [-1, 0, 100, 100_000_000] {
        assert_eq!(normalize_spatial_sample_rate(invalid), hrtf::sample_rate());
        let proc = SpatialProcessor::new(
            invalid,
            &SpatialOptions {
                position: SpatialPosition {
                    azimuth_deg: 25.0,
                    elevation_deg: 0.0,
                    distance_m: 2.5,
                },
                room_ambience: 0.0,
                gain: 1.0,
            },
        );
        assert_eq!(proc.sample_rate(), hrtf::sample_rate());
    }
    assert_eq!(normalize_spatial_sample_rate(48000), 48000);

    let raw = test_speech_signal(48000, 1920);
    let (out, sr) = prepare_spatial_pcm(&raw, 0).expect("sr=0");
    assert_eq!(sr, hrtf::sample_rate());
    assert_eq!(out.len(), raw.len());

    let (out, sr) = prepare_spatial_pcm(&raw, 48000).expect("sr=48000");
    assert_eq!(sr, 48000);
    assert_eq!(out.len(), raw.len());

    let hi = test_speech_signal(192000, 19200);
    let (out, sr) = prepare_spatial_pcm(&hi, 192000).expect("sr=192000");
    assert_eq!(sr, hrtf::sample_rate());
    assert_eq!(out.len(), 2400);

    for bogus in [10, 100_000_000] {
        assert!(prepare_spatial_pcm(&raw, bogus).is_err());
    }
    assert!(prepare_spatial_pcm(&[0.5], 192000).is_err());
}

// Extra Rust-specific smoke test for ringbuf helper (lock-free SPSC bridge)
#[test]
fn pcm_ring_buffer_lock_free_spsc() {
    use ringbuf::traits::{Consumer, Producer};
    let (mut prod, mut cons) = create_pcm_ring(8);
    assert_eq!(prod.push_slice(&[0.1, 0.2, 0.3, 0.4]), 4);
    let mut dst = [0.0_f32; 4];
    assert_eq!(cons.pop_slice(&mut dst), 4);
    assert_eq!(dst, [0.1, 0.2, 0.3, 0.4]);
}
