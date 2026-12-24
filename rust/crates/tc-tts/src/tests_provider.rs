//! Ported from Go `pkg/tts/provider_test.go`.
//!
//! Checklist of Go tests in `provider_test.go`:
//! - [x] `TestSelectKokoroModelAndProvider` -> `select_kokoro_model_and_provider`
//! - [x] `TestEstimateHardwareImpactForProvider` -> `estimate_hardware_impact_for_provider_test`
//! - [x] `TestEstimateHardwareImpactForHardwareAndProbe` -> `estimate_hardware_impact_for_hardware_and_probe`
//! - [x] `TestSelectKokoroModelAndProviderForModeAndEstimate` -> `select_kokoro_model_and_provider_for_mode_and_estimate`

use crate::{
    detect_local_hardware, estimate_hardware_impact_for_hardware,
    estimate_hardware_impact_for_mode, estimate_hardware_impact_for_provider,
    normalize_compute_mode, select_kokoro_model_and_provider_for_mode, set_local_hardware_probe,
    HardwareImpact, LocalHardware, COMPUTE_MODE_CPU_FAST, COMPUTE_MODE_CPU_LOW_RAM,
    COMPUTE_MODE_GPU, MODEL_KOKORO,
};

fn assert_no_jargon(imp: &HardwareImpact) {
    let combined = format!(
        "{} {} {} {} {} {}",
        imp.ram_text,
        imp.gpu_text,
        imp.gpu_bar_text,
        imp.cpu_text,
        imp.tradeoff_notice,
        imp.recommendation
    );
    for jargon in ["AVX2", "FP32", "INT8", "UTMOS"] {
        assert!(
            !combined.contains(jargon),
            "unexpected technical jargon {jargon:?} in impact output: {combined}"
        );
    }
}

#[test]
fn select_kokoro_model_and_provider() {
    let cases = [
        (
            "GPU with CUDA prefers FP32 and cuda",
            true,
            "cuda",
            true,
            true,
            true,
            "cuda",
        ),
        (
            "GPU with DirectML prefers FP32 and directml",
            true,
            "directml",
            true,
            true,
            true,
            "directml",
        ),
        (
            "Client GPU false forces CPU INT8 with CUDA runtime",
            false,
            "cuda",
            true,
            true,
            false,
            "cpu",
        ),
        (
            "Client GPU false forces CPU INT8 with DML runtime",
            false,
            "directml",
            true,
            true,
            false,
            "cpu",
        ),
        (
            "GPU enabled on CPU-only runtime prefers FP32 on cpu",
            true,
            "cpu",
            true,
            true,
            true,
            "cpu",
        ),
        (
            "GPU disabled on CPU runtime uses INT8 for lower RAM",
            false,
            "cpu",
            true,
            true,
            false,
            "cpu",
        ),
    ];
    for (name, use_gpu, gpu_prov, has_fp32, has_int8, want_fp32, want_prov) in cases {
        let mode = normalize_compute_mode("", use_gpu);
        let (got_fp32, got_prov) =
            select_kokoro_model_and_provider_for_mode(mode, gpu_prov, has_fp32, has_int8);
        assert_eq!((got_fp32, got_prov), (want_fp32, want_prov), "{name}");
    }
}

#[test]
fn estimate_hardware_impact_for_provider_test() {
    let dml = estimate_hardware_impact_for_provider(&[MODEL_KOKORO], true, 4, "directml");
    assert!(dml.vram_mb > 0 && dml.gpu_meter > 0.0 && dml.gpu_provider == "directml");

    let cuda = estimate_hardware_impact_for_provider(&[MODEL_KOKORO], true, 4, "cuda");
    assert!(cuda.vram_mb > 0 && cuda.gpu_meter > 0.0 && cuda.gpu_provider == "cuda");

    let cpu_fp32 = estimate_hardware_impact_for_provider(&[MODEL_KOKORO], true, 4, "cpu");
    assert!(cpu_fp32.vram_mb == 0 && cpu_fp32.gpu_meter == 0.0 && cpu_fp32.gpu_provider == "cpu");

    let cpu_int8 = estimate_hardware_impact_for_provider(&[MODEL_KOKORO], false, 4, "directml");
    assert!(cpu_int8.vram_mb == 0 && cpu_int8.gpu_meter == 0.0);
}

#[test]
fn estimate_hardware_impact_for_hardware_and_probe() {
    struct ProbeGuard;
    impl Drop for ProbeGuard {
        fn drop(&mut self) {
            set_local_hardware_probe(None);
        }
    }
    let _guard = ProbeGuard;

    set_local_hardware_probe(Some(Box::new(|| LocalHardware {
        total_ram_mb: 32768,
        cpu_threads: 16,
        gpu_name: "NVIDIA GeForce RTX 4070 Laptop GPU".to_string(),
        vram_total_mb: 8192,
        gpu_provider: "cpu".to_string(),
    })));
    let hw = detect_local_hardware();
    assert_eq!(hw.total_ram_mb, 32768);
    assert_eq!(hw.cpu_threads, 16);
    assert_eq!(hw.vram_total_mb, 8192);
    assert_eq!(hw.gpu_provider, "cpu");

    let cpu_only = estimate_hardware_impact_for_hardware(&[MODEL_KOKORO], true, 4, hw.clone());
    assert_no_jargon(&cpu_only);
    assert_eq!(cpu_only.vram_mb, 0);
    assert!(cpu_only.gpu_text.contains("0 MB of your 8 GB VRAM"));
    assert!(cpu_only.ram_text.contains("of your 32 GB RAM"));
    assert!(cpu_only.recommendation.contains("Choose CPU (Faster)"));

    let mut hw_gpu = hw.clone();
    hw_gpu.gpu_provider = "directml".to_string();
    let gpu_active =
        estimate_hardware_impact_for_hardware(&[MODEL_KOKORO], true, 4, hw_gpu.clone());
    assert_no_jargon(&gpu_active);
    assert!(gpu_active.vram_mb > 0 && gpu_active.gpu_text.contains("of your 8 GB VRAM"));
    assert!(gpu_active.recommendation.contains("Graphics Card (GPU)"));

    let mut hw_low_vram = hw_gpu;
    hw_low_vram.vram_total_mb = 4096;
    let low_vram = estimate_hardware_impact_for_hardware(&[MODEL_KOKORO], true, 4, hw_low_vram);
    assert_no_jargon(&low_vram);
    assert!(low_vram.recommendation.contains("Choose CPU (Faster)"));

    let mut hw_low_ram = hw;
    hw_low_ram.total_ram_mb = 8192;
    let low_ram = estimate_hardware_impact_for_hardware(&[MODEL_KOKORO], true, 4, hw_low_ram);
    assert_no_jargon(&low_ram);
    assert!(low_ram.recommendation.contains("Choose CPU (Low RAM)"));
}

#[test]
fn select_kokoro_model_and_provider_for_mode_and_estimate() {
    let cases = [
        (
            "gpu mode with cuda",
            COMPUTE_MODE_GPU,
            "cuda",
            true,
            true,
            true,
            "cuda",
        ),
        (
            "gpu mode with directml",
            COMPUTE_MODE_GPU,
            "directml",
            true,
            true,
            true,
            "directml",
        ),
        (
            "gpu mode on cpu-only runtime",
            COMPUTE_MODE_GPU,
            "cpu",
            true,
            true,
            true,
            "cpu",
        ),
        (
            "cpu_fast forces cpu (cuda)",
            COMPUTE_MODE_CPU_FAST,
            "cuda",
            true,
            true,
            true,
            "cpu",
        ),
        (
            "cpu_fast forces cpu (directml)",
            COMPUTE_MODE_CPU_FAST,
            "directml",
            true,
            true,
            true,
            "cpu",
        ),
        (
            "cpu_low_ram forces cpu int8 (cuda)",
            COMPUTE_MODE_CPU_LOW_RAM,
            "cuda",
            true,
            true,
            false,
            "cpu",
        ),
        (
            "cpu_low_ram forces cpu int8 (directml)",
            COMPUTE_MODE_CPU_LOW_RAM,
            "directml",
            true,
            true,
            false,
            "cpu",
        ),
    ];
    for (name, mode, gpu_prov, has_fp32, has_int8, want_fp32, want_prov) in cases {
        let (got_fp32, got_prov) =
            select_kokoro_model_and_provider_for_mode(mode, gpu_prov, has_fp32, has_int8);
        assert_eq!((got_fp32, got_prov), (want_fp32, want_prov), "{name}");
    }

    let hw = LocalHardware {
        total_ram_mb: 32768,
        cpu_threads: 16,
        gpu_name: "NVIDIA GeForce RTX 4070 Laptop GPU".to_string(),
        vram_total_mb: 8192,
        gpu_provider: "cuda".to_string(),
    };

    let gpu_imp =
        estimate_hardware_impact_for_mode(&[MODEL_KOKORO], COMPUTE_MODE_GPU, 4, hw.clone());
    assert_eq!(gpu_imp.vram_mb, 1300);
    assert_eq!(gpu_imp.active_ram_mb, 1600);
    assert!(gpu_imp.gpu_meter > 0.0);

    let cpu_fast_imp =
        estimate_hardware_impact_for_mode(&[MODEL_KOKORO], COMPUTE_MODE_CPU_FAST, 4, hw.clone());
    assert_eq!(cpu_fast_imp.vram_mb, 0);
    assert_eq!(cpu_fast_imp.active_ram_mb, 1300);
    assert_eq!(cpu_fast_imp.gpu_meter, 0.0);

    let cpu_low_imp =
        estimate_hardware_impact_for_mode(&[MODEL_KOKORO], COMPUTE_MODE_CPU_LOW_RAM, 4, hw);
    assert_eq!(cpu_low_imp.vram_mb, 0);
    assert_eq!(cpu_low_imp.active_ram_mb, 710);
    assert_eq!(cpu_low_imp.gpu_meter, 0.0);

    assert_no_jargon(&gpu_imp);
    assert_no_jargon(&cpu_fast_imp);
    assert_no_jargon(&cpu_low_imp);
}
