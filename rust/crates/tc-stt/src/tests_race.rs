//! Ported tests from Go `pkg/stt/race_test.go`.
//!
//! Go `Test*` inventory checklist (1 / 1):
//! - [x] TestSTTEngineCloseAndGPUCacheRace

use std::sync::Arc;
use std::time::Duration;

use crate::devices::{
    enumerate_gpu_devices, refresh_gpu_devices, set_gpu_device_enumerator, GpuDevice,
    COMPUTE_DEVICE_CPU,
};
use crate::engine::{Engine, DEFAULT_SAMPLE_RATE, MODEL_WHISPER_BASE};
use crate::error::SttError;
use crate::whisper_cpp::WhisperCppEngine;

#[tokio::test]
async fn test_stt_engine_close_and_gpu_cache_race() {
    let _guard = crate::devices::lock_gpu_test_override().await;
    set_gpu_device_enumerator(Some(Arc::new(|| {
        Ok(vec![GpuDevice {
            gpu_index: 0,
            vk_index: 0,
            name: "Mock GPU".to_string(),
            description: "Mock GPU".to_string(),
            device_type: "dgpu".to_string(),
            memory_free_mb: 0,
            memory_total_mb: 4096,
        }])
    })));

    let eng = Arc::new(WhisperCppEngine::new_for_test(
        MODEL_WHISPER_BASE,
        COMPUTE_DEVICE_CPU,
        "cpu",
        Duration::from_millis(20),
    ));

    let mut handles = Vec::new();
    for _ in 0..2 {
        let e = eng.clone();
        handles.push(tokio::spawn(async move {
            for _ in 0..20 {
                let _ = e.provider();
                let _ = enumerate_gpu_devices();
                let _ = refresh_gpu_devices();
            }
        }));
    }
    {
        let e = eng.clone();
        handles.push(tokio::spawn(async move {
            for _ in 0..15 {
                e.reset_idle_timer_if_open();
                tokio::time::sleep(Duration::from_millis(2)).await;
            }
        }));
    }
    {
        let e = eng.clone();
        handles.push(tokio::spawn(async move {
            tokio::time::sleep(Duration::from_millis(10)).await;
            let _ = e.close();
            let _ = e.close();
        }));
    }

    for h in handles {
        h.await.expect("task join");
    }

    let err = eng
        .transcribe(
            &vec![0.0f32; 1600],
            DEFAULT_SAMPLE_RATE,
            &["en".to_string()],
        )
        .await
        .expect_err("expected EngineClosed after Close");
    assert!(matches!(err, SttError::EngineClosed), "got {err:?}");

    set_gpu_device_enumerator(None);
}
