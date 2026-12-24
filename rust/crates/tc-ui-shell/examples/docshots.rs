#![forbid(unsafe_code)]

//! Deterministic headless screenshot generator for the TownCrier Rust desktop UI.
//!
//! Renders key application tabs and Settings screens offscreen via `egui_kittest` + `wgpu`
//! (works cleanly on Mesa Lavapipe Vulkan inside WSL with zero display server or `%APPDATA%`
//! access).

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use egui::vec2;
use egui_kittest::Harness;
use tc_app::Session;
use tc_audio::{DeviceInfo, MockDeviceEnumerator};
use tc_config::{Config, CustomVoiceBlend, MemoryStore as ConfigMemoryStore, Store as ConfigStore};
use tc_remote::{
    Capabilities, GpuInfo, InfoResponse as RemoteInfoResponse, ModelState, MODEL_KIND_STT,
    MODEL_KIND_TRANSLATE, MODEL_KIND_TTS, MODEL_STATUS_DOWNLOADING, MODEL_STATUS_READY,
    STATE_READY,
};
use tc_secrets::MemoryStore as SecretsMemoryStore;
use tc_ui_kit::{apply_obsidian_theme, UiBus};
use tc_ui_settings::SettingsSection;
use tc_ui_shell::{MainTab, ShellOptions, TownCrierApp};

fn build_demo_app(rt: tokio::runtime::Handle) -> TownCrierApp {
    let mut cfg = Config::default();
    cfg.tts.enabled = true;
    cfg.tts.custom_blends = vec![CustomVoiceBlend {
        id: "kokoro_blend:host_warm".into(),
        name: "Host Warm".into(),
        family: "kokoro".into(),
        voice_a: "af_bella".into(),
        voice_b: "am_michael".into(),
        weight_b: 0.35,
        ..Default::default()
    }];
    cfg.audio.device_id = "wasapi-obs-tts".into();
    cfg.audio.device_name = "CABLE Input (VB-Audio Virtual Cable)".into();
    cfg.audio.mic_device_id = "wasapi-sm7b".into();
    cfg.audio.mic_device_name = "Shure SM7B (Focusrite Scarlett 2i2)".into();
    cfg.audio.spatial_audio.enabled = true;
    cfg.audio.volume = 0.85;
    cfg.remote.enabled = true;
    cfg.remote.endpoint_url = "http://192.168.86.125:8770".into();
    cfg.remote.offload_tts = true;
    cfg.remote.offload_stt = true;
    cfg.remote.offload_translate = true;
    cfg.remote.fallback_to_local = true;
    cfg.remote.translate_model = "gemma4:12b".into();
    cfg.translation.enabled = true;
    cfg.bot.obs.enabled = true;
    cfg.bot.obs.host = "127.0.0.1".into();
    cfg.bot.obs.port = 4455;
    cfg.websocket.enabled = true;
    cfg.websocket.port = 8765;

    let cfg_store: Arc<dyn ConfigStore> = Arc::new(ConfigMemoryStore::new(Some(cfg.clone())));
    let secret_store = Arc::new(SecretsMemoryStore::new());
    let session = Arc::new(Session::new(
        Some(cfg),
        Some(secret_store),
        Some(cfg_store),
        Vec::new(),
    ));

    let bus = UiBus::new();
    let opts = ShellOptions {
        demo_mode: true,
        ..Default::default()
    };
    let mut app = TownCrierApp::new_headless(session, rt, bus, opts);

    // Inject realistic WASAPI devices without touching OS audio hardware
    let mock_devs = Arc::new(MockDeviceEnumerator::new(
        vec![
            DeviceInfo {
                id: "wasapi-obs-tts".into(),
                name: "CABLE Input (VB-Audio Virtual Cable)".into(),
                is_default: false,
            },
            DeviceInfo {
                id: "wasapi-headphones".into(),
                name: "Beyerdynamic DT 990 Pro (DAC)".into(),
                is_default: true,
            },
            DeviceInfo {
                id: "wasapi-speakers".into(),
                name: "Realtek Digital Output".into(),
                is_default: false,
            },
        ],
        vec![
            DeviceInfo {
                id: "wasapi-sm7b".into(),
                name: "Shure SM7B (Focusrite Scarlett 2i2)".into(),
                is_default: true,
            },
            DeviceInfo {
                id: "wasapi-headset".into(),
                name: "ModMic Wireless".into(),
                is_default: false,
            },
        ],
    ));
    app.set_device_enumerator(mock_devs);

    // Enrich remote worker telemetry so GPU VRAM bar + loaded models card render fully
    let mut models = BTreeMap::new();
    models.insert(
        "tts:kokoro".into(),
        ModelState {
            kind: MODEL_KIND_TTS.into(),
            id: "kokoro".into(),
            display_name: "Kokoro-82M FP32".into(),
            status: MODEL_STATUS_READY.into(),
            progress_pct: 100,
            loaded: true,
            provider: "CUDA".into(),
            ..Default::default()
        },
    );
    models.insert(
        "stt:whisper-turbo".into(),
        ModelState {
            kind: MODEL_KIND_STT.into(),
            id: "whisper-turbo".into(),
            display_name: "Whisper Large v3 Turbo".into(),
            status: MODEL_STATUS_READY.into(),
            progress_pct: 100,
            loaded: true,
            provider: "CUDA".into(),
            ..Default::default()
        },
    );
    models.insert(
        "translate:gemma4:12b".into(),
        ModelState {
            kind: MODEL_KIND_TRANSLATE.into(),
            id: "gemma4:12b".into(),
            display_name: "Ollama gemma4:12b".into(),
            status: MODEL_STATUS_READY.into(),
            progress_pct: 100,
            loaded: true,
            provider: "Ollama LAN".into(),
            ..Default::default()
        },
    );
    models.insert(
        "tts:supertonic".into(),
        ModelState {
            kind: MODEL_KIND_TTS.into(),
            id: "supertonic".into(),
            display_name: "Supertonic INT8".into(),
            status: MODEL_STATUS_DOWNLOADING.into(),
            progress_pct: 64,
            loaded: false,
            provider: "CPU/ONNX".into(),
            ..Default::default()
        },
    );

    app.set_remote_status(
        true,
        RemoteInfoResponse {
            state: STATE_READY.into(),
            version: "1.4.2".into(),
            provider: "CUDA (RTX 4080)".into(),
            capabilities: Capabilities {
                tts: true,
                stt: true,
                translate: true,
                llm: true,
            },
            gpu: Some(GpuInfo {
                name: "NVIDIA GeForce RTX 4080".into(),
                vram_used_mb: 6554,
                vram_total_mb: 16384,
            }),
            translate_model: "gemma4:12b".into(),
            active_clients: 2,
            models,
            ..Default::default()
        },
        String::new(),
    );

    // Clear initial toast so screenshots stay focused on layout chrome
    app.ui_ctx.toasts.clear();
    app
}

type ScreenSetup = (&'static str, Box<dyn FnOnce(&mut TownCrierApp)>);

fn capture_screen(
    out_dir: &Path,
    filename: &str,
    rt: &tokio::runtime::Handle,
    setup: impl FnOnce(&mut TownCrierApp),
) -> Result<(), String> {
    let mut app = build_demo_app(rt.clone());
    setup(&mut app);
    app.ui_ctx.toasts.clear();

    let mut harness = Harness::builder()
        .with_size(vec2(1360.0, 860.0))
        .with_pixels_per_point(1.0)
        .with_accessibility_check(false)
        .build_ui(|ui| {
            apply_obsidian_theme(ui.ctx());
            app.render_ui(ui);
        });

    for _ in 0..3 {
        harness.step();
    }

    let img = harness.render()?;
    let path = out_dir.join(filename);
    img.save(&path)
        .map_err(|e| format!("save {}: {e}", path.display()))?;
    println!(
        "Saved {} ({}x{})",
        path.display(),
        img.width(),
        img.height()
    );
    Ok(())
}

fn main() -> Result<(), String> {
    let out_dir = std::env::args()
        .nth(1)
        .map(PathBuf::from)
        .unwrap_or_else(|| std::env::temp_dir().join("towncrier-rust-docshots"));
    std::fs::create_dir_all(&out_dir)
        .map_err(|e| format!("create output dir {}: {e}", out_dir.display()))?;

    let rt = tokio::runtime::Builder::new_multi_thread()
        .worker_threads(2)
        .enable_all()
        .build()
        .map_err(|e| format!("tokio runtime: {e}"))?;
    let _rt_guard = rt.enter();
    let handle = rt.handle().clone();

    let screens: Vec<ScreenSetup> = vec![
        (
            "01_dashboard.png",
            Box::new(|app| app.select_tab(MainTab::Dashboard)),
        ),
        (
            "02_viewers.png",
            Box::new(|app| app.select_tab(MainTab::Viewers)),
        ),
        ("03_logs.png", Box::new(|app| app.select_tab(MainTab::Logs))),
        ("04_bot.png", Box::new(|app| app.select_tab(MainTab::Bot))),
        (
            "05_settings_remote.png",
            Box::new(|app| {
                app.select_tab(MainTab::Settings);
                app.settings
                    .select_section(SettingsSection::RemoteProcessing);
            }),
        ),
        (
            "06_settings_tts.png",
            Box::new(|app| {
                app.select_tab(MainTab::Settings);
                app.settings.select_section(SettingsSection::TextToSpeech);
            }),
        ),
        (
            "07_settings_audio.png",
            Box::new(|app| {
                app.select_tab(MainTab::Settings);
                app.settings.select_section(SettingsSection::AudioDevices);
            }),
        ),
        (
            "08_settings_plugins.png",
            Box::new(|app| {
                app.select_tab(MainTab::Settings);
                app.settings.select_section(SettingsSection::Plugins);
            }),
        ),
        (
            "09_settings_overlays.png",
            Box::new(|app| {
                app.select_tab(MainTab::Settings);
                app.settings.select_section(SettingsSection::ObsOverlays);
            }),
        ),
        (
            "10_settings_twitch.png",
            Box::new(|app| {
                app.select_tab(MainTab::Settings);
                app.settings.select_section(SettingsSection::Twitch);
            }),
        ),
    ];

    for (name, setup) in screens {
        capture_screen(&out_dir, name, &handle, setup)?;
    }

    Ok(())
}
