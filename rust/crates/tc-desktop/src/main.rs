#![cfg_attr(
    all(target_os = "windows", not(debug_assertions)),
    windows_subsystem = "windows"
)]
#![deny(unsafe_code)]

//! Desktop binary entry point for TownCrier (`towncrier-rs`).

mod cli;
mod hotkeys;
mod tray;

use std::fs;
use std::path::Path;
use std::sync::Arc;
use std::time::Duration;

use cli::{resolve_lock_dir, resolve_runtime_paths, DemoTempDir, DesktopCli, ResolvedRuntimePaths};
use tc_app::{
    acquire_instance_lock, focus_existing_instance, legacy_instance_mutex_name, InstanceLockError,
    Session,
};
use tc_audio::{Player, SystemAudioCapture, SystemAudioPlayer, SystemDeviceEnumerator};
use tc_config::{
    Config, FileStore as ConfigFileStore, Locations, MemoryStore as ConfigMemoryStore,
    PlatformConfig, Store as ConfigStore,
};
use tc_eventlog::{
    default_db_path as default_eventlog_db_path, Backend as EventLogBackend,
    Manager as EventLogManager, RetentionPolicy, SqliteBackend,
};
use tc_queue::PlayerHandle;
use tc_secrets::{KeyringStore, MemoryStore as SecretsMemoryStore, SecretStore};
use tc_singleinstance::Guard as SingleInstanceGuard;
use tc_ui_kit::{
    apply_obsidian_theme, apply_ui_scale, normalize_window_size, MAIN_WINDOW_TITLE,
    MIN_WINDOW_HEIGHT, MIN_WINDOW_WIDTH,
};
use tc_ui_shell::{ShellOptions, TownCrierApp};

/// Embedded application icon PNG decoded for the desktop viewport.
pub const APP_ICON_PNG: &[u8] = include_bytes!("../../../../assets/icon.png");

const EVENT_LOG_PRUNE_INTERVAL: Duration = Duration::from_secs(15 * 60);

struct LogGuard;

impl Drop for LogGuard {
    fn drop(&mut self) {
        tc_logging::close();
    }
}

/// Decodes the embedded PNG icon into RGBA [`egui::IconData`].
pub fn load_app_icon() -> Option<egui::IconData> {
    decode_icon_png(APP_ICON_PNG)
}

fn decode_icon_png(bytes: &[u8]) -> Option<egui::IconData> {
    let img = image::load_from_memory(bytes).ok()?.into_rgba8();
    let (width, height) = img.dimensions();
    if width == 0 || height == 0 {
        return None;
    }
    Some(egui::IconData {
        rgba: img.into_raw(),
        width,
        height,
    })
}

/// Builds `eframe::NativeOptions` configured with TownCrier's Obsidian viewport defaults.
pub fn build_native_options(cfg: &Config, icon: Option<egui::IconData>) -> eframe::NativeOptions {
    let (width, height) = normalize_window_size(cfg.window_width, cfg.window_height);
    let mut viewport = egui::ViewportBuilder::default()
        .with_app_id("com.github.mrpoundsign.towncrier")
        .with_title(MAIN_WINDOW_TITLE)
        .with_inner_size([width, height])
        .with_min_inner_size([MIN_WINDOW_WIDTH, MIN_WINDOW_HEIGHT])
        .with_maximized(cfg.window_maximized);
    if let Some(icon_data) = icon {
        viewport = viewport.with_icon(Arc::new(icon_data));
    }
    eframe::NativeOptions {
        viewport,
        ..Default::default()
    }
}

fn init_config_store(
    paths: &ResolvedRuntimePaths,
) -> Result<(Arc<dyn ConfigStore>, Config, bool), String> {
    if paths.use_memory_config {
        let cfg = Config::default();
        let store: Arc<dyn ConfigStore> = Arc::new(ConfigMemoryStore::new(Some(cfg.clone())));
        return Ok((store, cfg, true));
    }

    let locations = match paths.config_dir.as_deref() {
        Some(dir) => Locations::custom(dir)
            .map_err(|e| format!("resolve custom config directory {}: {e}", dir.display()))?,
        None => Locations::production()
            .map_err(|e| format!("resolve production config directory: {e}"))?,
    };
    let store = Arc::new(
        ConfigFileStore::new(locations).map_err(|e| format!("initialize config store: {e}"))?,
    );
    let (cfg, loaded_ok) = match store.load() {
        Ok(c) => (c, true),
        Err(e) => {
            tc_logging::log_message(&format!(
                "Using default config (load error from {}: {e})",
                store.location()
            ));
            (Config::default(), false)
        }
    };
    Ok((store, cfg, loaded_ok))
}

fn init_secret_store(paths: &ResolvedRuntimePaths) -> Arc<dyn SecretStore> {
    if paths.use_memory_secrets {
        Arc::new(SecretsMemoryStore::new())
    } else {
        Arc::new(KeyringStore::new(""))
    }
}

fn apply_twitch_channel_override(
    cfg: &mut Config,
    store: &dyn ConfigStore,
    twitch_channel: Option<&str>,
) {
    let Some(channel) = twitch_channel.map(str::trim).filter(|s| !s.is_empty()) else {
        return;
    };
    let entry: &mut PlatformConfig = cfg.platforms.entry("twitch".to_string()).or_default();
    entry.account_name = channel.to_string();
    entry.enabled = true;
    if let Err(e) = store.save(cfg) {
        tc_logging::log_message(&format!(
            "Warning: failed to persist --twitch-channel {channel:?}: {e}"
        ));
    } else {
        tc_logging::log_message(&format!(
            "Configured Twitch channel from CLI flag: {channel}"
        ));
    }
}

fn init_event_logger(cfg: &Config, paths: &ResolvedRuntimePaths) -> Option<Arc<EventLogManager>> {
    let db_path = if paths.demo_mode {
        ":memory:".to_string()
    } else {
        let configured = cfg.logging.db_path.trim();
        if !configured.is_empty() {
            configured.to_string()
        } else if let Some(dir) = paths.config_dir.as_deref() {
            dir.join("logs")
                .join("events.db")
                .to_string_lossy()
                .into_owned()
        } else {
            match default_eventlog_db_path() {
                Ok(p) => p.to_string_lossy().into_owned(),
                Err(e) => {
                    tc_logging::log_message(&format!(
                        "Warning: failed to resolve default SQLite event log path: {e}"
                    ));
                    return None;
                }
            }
        }
    };

    let sql_store = match SqliteBackend::new(&db_path) {
        Ok(s) => s,
        Err(e) => {
            tc_logging::log_message(&format!(
                "Warning: failed to initialize SQLite event log store ({db_path}): {e}"
            ));
            return None;
        }
    };
    let actual_path = sql_store.path().to_string();
    let backend: Arc<dyn EventLogBackend> = Arc::new(sql_store);
    let policy = RetentionPolicy {
        chat_retention_days: cfg.logging.chat_retention_days,
        event_retention_days: cfg.logging.event_retention_days,
        ..Default::default()
    };
    let mgr = Arc::new(EventLogManager::new(policy, vec![backend]));
    mgr.set_enabled(cfg.logging.enabled);
    mgr.start_auto_prune(EVENT_LOG_PRUNE_INTERVAL);
    tc_logging::log_message(&format!("Event log initialized at {actual_path}"));
    Some(mgr)
}

fn ensure_dir_exists(dir: &Path) {
    if let Err(e) = fs::create_dir_all(dir) {
        eprintln!(
            "Warning: could not create config directory {}: {e}",
            dir.display()
        );
    }
}

fn main() -> std::process::ExitCode {
    let cli = match DesktopCli::parse_args(std::env::args_os()) {
        Ok(c) => c,
        Err(e) => {
            let _ = e.print();
            return if e.exit_code() == 0 {
                std::process::ExitCode::SUCCESS
            } else {
                std::process::ExitCode::FAILURE
            };
        }
    };

    match run(cli) {
        Ok(()) => std::process::ExitCode::SUCCESS,
        Err(err) => {
            eprintln!("TownCrier failed to start: {err}");
            std::process::ExitCode::FAILURE
        }
    }
}

fn run(cli: DesktopCli) -> Result<(), String> {
    let demo_temp_dir = if cli.demo {
        Some(DemoTempDir::create().map_err(|e| format!("create isolated demo temp dir: {e}"))?)
    } else {
        None
    };

    let paths = resolve_runtime_paths(&cli, demo_temp_dir.as_ref().map(|d| d.path()));
    if let Some(dir) = paths.config_dir.as_deref() {
        ensure_dir_exists(dir);
    }

    // Single-instance lock (skipped in --demo mode so demo runs alongside a live instance).
    let (inst_guard, _legacy_guard) = if paths.skip_instance_lock {
        (None, None)
    } else {
        let lock_dir = resolve_lock_dir(paths.config_dir.as_deref());
        let guard = Arc::new(
            SingleInstanceGuard::acquire(&lock_dir, cli.minimized)
                .map_err(|e| format!("acquire single-instance lock: {e}"))?,
        );
        if !guard.is_primary() {
            if cli.minimized {
                eprintln!("TownCrier is already running; exiting duplicate minimized launch.");
            } else if let Some(wake_err) = guard.wakeup_err() {
                eprintln!(
                    "Warning: TownCrier is already running for this profile, \
                     but signaling the existing instance failed ({wake_err}); exiting duplicate launch."
                );
            } else {
                eprintln!(
                    "TownCrier is already running; signaled existing instance and exiting duplicate launch."
                );
            }
            return Ok(());
        }

        let config_dir_str = paths
            .config_dir
            .as_deref()
            .map(|p| p.to_string_lossy().into_owned())
            .unwrap_or_default();
        let legacy_name = legacy_instance_mutex_name(&config_dir_str);
        let legacy = match acquire_instance_lock(&legacy_name) {
            Ok(g) => Some(g),
            Err(InstanceLockError::AlreadyRunning) => {
                let _ = guard.close();
                if !cli.minimized && paths.config_dir.is_none() && focus_existing_instance() {
                    eprintln!(
                        "TownCrier is already running; focused existing window and exiting duplicate instance."
                    );
                } else {
                    eprintln!("TownCrier is already running; exiting duplicate instance.");
                }
                return Ok(());
            }
            Err(e) => {
                eprintln!(
                    "Warning: could not acquire legacy compatibility lock \
                     (per-profile lock remains active): {e}"
                );
                None
            }
        };
        (Some(guard), legacy)
    };

    // Persistent rotating logging (routed into the isolated temp dir in --demo mode).
    let initialized_log_path =
        match tc_logging::init_with_mirror(paths.log_path.as_deref(), cli.log_cwd) {
            Ok(p) => {
                tc_logging::log_message(&format!(
                    "=== TownCrier Rust Started (Log: {}, Demo: {}) ===",
                    p.display(),
                    paths.demo_mode
                ));
                Some(p)
            }
            Err(e) => {
                eprintln!("Warning: failed to initialize persistent log file: {e}");
                None
            }
        };
    let _log_guard = LogGuard;

    if let Some(guard) = inst_guard.as_ref() {
        if let Some(wake_err) = guard.wakeup_err() {
            tc_logging::log_message(&format!(
                "Warning: single-instance wakeup listener unavailable \
                 (instance lock still active): {wake_err}"
            ));
        }
    }

    // Build multi-threaded Tokio runtime before constructing Session so Session adopts it.
    let rt = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .map_err(|e| format!("create tokio runtime: {e}"))?;
    let _rt_guard = rt.enter();
    let rt_handle = rt.handle().clone();

    if !paths.demo_mode {
        rt_handle.spawn_blocking(|| {
            let _ = tc_tts::detect_local_hardware();
        });
    }

    let (config_store, mut cfg, loaded_ok) = init_config_store(&paths)?;
    if loaded_ok {
        tc_logging::log_message(&format!(
            "Loaded configuration from {}",
            config_store.location()
        ));
    }
    apply_twitch_channel_override(
        &mut cfg,
        config_store.as_ref(),
        cli.twitch_channel.as_deref(),
    );

    let secret_store = init_secret_store(&paths);
    if paths.use_memory_secrets {
        tc_logging::log_message("Using in-memory secrets store (OS keyring untouched).");
    }

    let session = Arc::new(Session::new(
        Some(cfg.clone()),
        Some(secret_store),
        Some(config_store),
        Vec::new(),
    ));

    if let Some(event_logger) = init_event_logger(&cfg, &paths) {
        session.set_event_logger(Some(event_logger));
    }

    let mut active_capture: Option<Arc<SystemAudioCapture>> = None;
    if !paths.demo_mode {
        // 1. Real OS audio playback (WASAPI on Windows) + secondary output factory
        match SystemAudioPlayer::open(&cfg.audio.device_id, &cfg.audio.device_name) {
            Ok(player) => {
                if cfg.audio.volume > 0.0 {
                    player.set_volume(cfg.audio.volume);
                }
                tc_logging::log_message(&format!(
                    "Audio output initialized: {}",
                    player.opened_device_name()
                ));
                session.set_player(Some(PlayerHandle::from_stereo(Arc::clone(&player))));
                session.set_duckable_player(Some(player));
            }
            Err(e) => {
                tc_logging::log_message(&format!(
                    "Warning: failed to initialize audio output: {e}"
                ));
            }
        }
        session.set_extra_player_factory(Some(Arc::new(|device_id: &str| {
            SystemAudioPlayer::open(device_id, device_id)
                .map(PlayerHandle::from_stereo)
                .map_err(|e| e.to_string())
        })));

        // 2. Real OS microphone capture feeding CaptureMonitor (VAD/Mic Gate/Remote STT)
        match SystemAudioCapture::open(
            session.mic_monitor(),
            &cfg.audio.mic_device_id,
            &cfg.audio.mic_device_name,
        ) {
            Ok(capture) => {
                tc_logging::log_message(&format!(
                    "Microphone capture initialized: {}",
                    capture.opened_device_name()
                ));
                let cap_arc = Arc::new(capture);
                let cap_sw = Arc::clone(&cap_arc);
                session.set_mic_device_switcher(Some(Arc::new(move |id, name| {
                    cap_sw.switch_device(id, name).map_err(|e| e.to_string())
                })));
                active_capture = Some(cap_arc);
            }
            Err(e) => {
                tc_logging::log_message(&format!("Warning: microphone capture unavailable: {e}"));
            }
        }

        // 3. Remote processing worker or local neural TTS initialization
        if cfg.effective_remote_enabled() {
            tc_logging::log_message(&format!(
                "Initializing remote processing worker at {}...",
                cfg.remote.endpoint_url
            ));
            match rt.block_on(session.reconcile_remote_connection()) {
                Ok(connected) => {
                    let detail = session
                        .remote_client()
                        .map(|c| {
                            let (_, info, err) = c.status();
                            if connected {
                                format!(
                                    "connected (state={}, provider={})",
                                    info.state, info.provider
                                )
                            } else if !err.is_empty() {
                                format!("offline ({err})")
                            } else {
                                "connecting".to_string()
                            }
                        })
                        .unwrap_or_else(|| "disabled".to_string());
                    tc_logging::log_message(&format!("Remote processing ready: {detail}"));
                }
                Err(e) => {
                    tc_logging::log_message(&format!(
                        "Warning: remote processing init failed: {e}"
                    ));
                }
            }
        } else if cfg.tts.enabled {
            match session.initialize_local_tts_engine() {
                Ok(()) => tc_logging::log_message("Local TTS engine initialized."),
                Err(e) => tc_logging::log_message(&format!(
                    "Info: local TTS engine not loaded at startup: {e}"
                )),
            }
        }

        // 4. Start session subsystems (connectors, WS server, plugins, bot, STT, queue)
        if let Err(e) = session.start() {
            tc_logging::log_message(&format!("Warning: session.start() returned error: {e}"));
        } else {
            tc_logging::log_message("Application session started.");
        }

        let sess_detect = Arc::clone(&session);
        rt_handle.spawn(async move {
            let _ = tokio::time::timeout(Duration::from_secs(5), async move {
                sess_detect.detect_live_status().await;
            })
            .await;
        });
    }

    let initial_ui_scale = cfg.ui_scale.clone();
    let icon = load_app_icon();
    if icon.is_none() {
        tc_logging::log_message("Warning: failed to decode embedded assets/icon.png");
    }
    let native_options = build_native_options(&cfg, icon);

    let shell_options = ShellOptions {
        demo_mode: paths.demo_mode,
        start_minimized: cli.minimized || cfg.tray.start_minimized_to_tray,
        twitch_channel: cli.twitch_channel.clone(),
        config_dir: paths.config_dir.clone(),
        log_path: initialized_log_path.or_else(|| paths.log_path.clone()),
    };

    let session_for_app = Arc::clone(&session);
    let rt_for_app = rt_handle;
    let demo_mode_flag = paths.demo_mode;
    let check_updates_on_startup = cfg.update.check_on_startup;
    let inst_guard_for_app = inst_guard.clone();
    tc_logging::log_message("Entering eframe desktop event loop...");
    let run_res = eframe::run_native(
        MAIN_WINDOW_TITLE,
        native_options,
        Box::new(move |cc| {
            apply_obsidian_theme(&cc.egui_ctx);
            apply_ui_scale(&cc.egui_ctx, &initial_ui_scale);
            let mut app = TownCrierApp::new(cc, session_for_app, rt_for_app.clone(), shell_options);
            let bus = app.ui_bus();
            if let Some(guard) = inst_guard_for_app {
                let wake_bus = bus.clone();
                guard.set_on_show(move || {
                    wake_bus.send(tc_ui_kit::UiEvent::ShowWindow);
                });
            }
            if !demo_mode_flag {
                app.set_device_enumerator(Arc::new(SystemDeviceEnumerator));
                app.set_tray_controller(tray::create_platform_tray(APP_ICON_PNG));
                app.set_hotkey_registrar(hotkeys::create_platform_hotkey_registrar(bus.clone()));
                if check_updates_on_startup {
                    let upd_bus = bus;
                    rt_for_app.spawn(async move {
                        tokio::time::sleep(Duration::from_secs(2)).await;
                        if let Ok(Some((tag, body, url))) =
                            tc_ui_settings_core::check_latest_github_release().await
                        {
                            upd_bus.send(tc_ui_kit::UiEvent::UpdateAvailable { tag, body, url });
                        }
                    });
                }
            }
            Ok(Box::new(app))
        }),
    );

    tc_logging::log_message("Desktop event loop exited; closing session...");
    if let Some(cap) = active_capture.take() {
        cap.close();
    }
    session.close();
    if let Some(player) = session.player() {
        let _ = player.as_player().close();
    }
    if let Some(engine) = session.engine() {
        let _ = engine.as_engine().close();
    }
    if let Some(guard) = inst_guard {
        if let Err(e) = guard.close() {
            tc_logging::log_message(&format!("Warning: close single-instance guard: {e}"));
        }
    }

    run_res.map_err(|e| format!("eframe run_native error: {e}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn embedded_icon_decodes_to_non_empty_rgba() {
        let icon = load_app_icon().expect("embedded assets/icon.png should decode");
        assert!(icon.width > 0);
        assert!(icon.height > 0);
        assert_eq!(icon.rgba.len(), (icon.width * icon.height * 4) as usize);
    }

    #[test]
    fn build_native_options_sets_viewport_title_size_and_icon() {
        let cfg = Config {
            window_width: 0,
            window_height: 0,
            window_maximized: true,
            ..Default::default()
        };

        let icon = load_app_icon().expect("icon decode");
        let opts = build_native_options(&cfg, Some(icon));
        let (expected_w, expected_h) = normalize_window_size(0, 0);

        assert_eq!(opts.viewport.title.as_deref(), Some(MAIN_WINDOW_TITLE));
        assert_eq!(
            opts.viewport.app_id.as_deref(),
            Some("com.github.mrpoundsign.towncrier")
        );
        assert_eq!(
            opts.viewport.inner_size,
            Some(egui::vec2(expected_w, expected_h))
        );
        assert_eq!(
            opts.viewport.min_inner_size,
            Some(egui::vec2(MIN_WINDOW_WIDTH, MIN_WINDOW_HEIGHT))
        );
        assert_eq!(opts.viewport.maximized, Some(true));
        assert!(opts.viewport.icon.is_some());
    }

    #[test]
    fn build_native_options_clamps_too_small_window_size() {
        let cfg = Config {
            window_width: 300,
            window_height: 200,
            ..Default::default()
        };

        let opts = build_native_options(&cfg, None);
        assert_eq!(
            opts.viewport.inner_size,
            Some(egui::vec2(MIN_WINDOW_WIDTH, MIN_WINDOW_HEIGHT))
        );
        assert!(opts.viewport.icon.is_none());
    }

    #[test]
    fn apply_twitch_channel_override_persists_in_memory_store() {
        let mut cfg = Config::default();
        let store = ConfigMemoryStore::new(Some(cfg.clone()));

        apply_twitch_channel_override(&mut cfg, &store, Some("  test_streamer  "));

        let saved = store.load().expect("load saved config");
        let twitch = saved.platforms.get("twitch").expect("twitch config");
        assert!(twitch.enabled);
        assert_eq!(twitch.account_name, "test_streamer");
    }

    #[test]
    fn init_config_and_event_logger_in_demo_mode_never_touch_appdata() {
        let tmp = tempfile::tempdir().expect("tempdir");
        let cli =
            DesktopCli::parse_args_with_env(["towncrier-rs", "--demo"], None).expect("parse demo");
        let paths = resolve_runtime_paths(&cli, Some(tmp.path()));

        let (store, cfg, loaded_ok) = init_config_store(&paths).expect("init config store");
        assert!(loaded_ok);
        assert_eq!(store.location(), "memory");

        let logger = init_event_logger(&cfg, &paths).expect("init in-memory event logger");
        logger.close().expect("close event logger");
    }
}
