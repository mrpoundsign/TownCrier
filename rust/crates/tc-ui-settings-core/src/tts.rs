//! TTS settings sub-view and blocking [`ModelDownloadModal`].
//!
//! Includes TTS output mode, hardware preset & VRAM/RAM impact bar, model packs,
//! compute mode, global default voice, speed & universal pitch controls (`-12..+12` st),
//! custom voice blends (`VoiceBlenderState`), queue catchup/staleness, and test synthesis.

use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use egui::{RichText, Ui};
use parking_lot::Mutex;
use tc_app::Session;
use tc_config::{
    clamp_pitch_semitones, CustomVoiceBlend, DEFAULT_IDLE_TIMEOUT_SECONDS, MAX_PITCH_SEMITONES,
    MIN_PITCH_SEMITONES, TTS_MODE_ALWAYS_OFF, TTS_MODE_ALWAYS_ON, TTS_MODE_AUTO_IDLE,
};
use tc_tts::{
    all_model_families, cached_local_hardware, default_model_dir, detect_local_hardware,
    download_kokoro_model_for_mode_with_cancel, download_model_family_with_cancel,
    estimate_hardware_impact_for_mode, is_kokoro_installed_for_mode, is_model_family_installed,
    model_spec_by_id, normalize_compute_mode, preset_by_id, set_custom_voice_blends, LocalHardware,
    COMPUTE_MODE_CPU_FAST, COMPUTE_MODE_CPU_LOW_RAM, COMPUTE_MODE_GPU, HARDWARE_PRESETS,
    MODEL_KOKORO, MODEL_KOKORO_INTL, PRESET_CUSTOM,
};
use tc_ui_kit::{
    badge_pill, callout_banner, form_row, primary_button, row_card, section_card,
    section_card_with_header_right, stacked_impact_bar, subgroup_box, subsection_header,
    subtle_divider, voice_picker, BadgeTone, ImpactSegment, UiContext, UiEvent, VoiceBlenderState,
    COLOR_DANGER_RED, COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
};

use crate::common::apply_config_update;

#[derive(Debug, Default)]
struct DownloadSharedState {
    current_step: usize,
    total_steps: usize,
    model_name: String,
    size_mb: i32,
    downloaded_bytes: i64,
    total_bytes: i64,
    status_text: String,
    done: bool,
    error: Option<String>,
    cancelled: bool,
    succeeded_count: usize,
}

/// Interactive modal state for downloading voice model packs.
#[derive(Clone)]
pub struct ModelDownloadModal {
    open: bool,
    current_step: usize,
    total_steps: usize,
    model_name: String,
    size_mb: i32,
    downloaded_bytes: i64,
    total_bytes: i64,
    status_text: String,
    cancelling: bool,
    cancel_flag: Arc<AtomicBool>,
    shared: Arc<Mutex<DownloadSharedState>>,
}

impl Default for ModelDownloadModal {
    fn default() -> Self {
        Self::new()
    }
}

impl ModelDownloadModal {
    pub fn new() -> Self {
        Self {
            open: false,
            current_step: 1,
            total_steps: 1,
            model_name: String::new(),
            size_mb: 0,
            downloaded_bytes: 0,
            total_bytes: 0,
            status_text: "Starting download...".into(),
            cancelling: false,
            cancel_flag: Arc::new(AtomicBool::new(false)),
            shared: Arc::new(Mutex::new(DownloadSharedState::default())),
        }
    }

    /// Opens the modal for downloading a model pack.
    pub fn open(&mut self, model_name: impl Into<String>, size_mb: i32, total_steps: usize) {
        let name = model_name.into();
        let steps = total_steps.max(1);
        self.open = true;
        self.current_step = 1;
        self.total_steps = steps;
        self.model_name = name.clone();
        self.size_mb = size_mb;
        self.downloaded_bytes = 0;
        self.total_bytes = 0;
        self.status_text = "Connecting to server...".into();
        self.cancelling = false;
        self.cancel_flag = Arc::new(AtomicBool::new(false));
        self.shared = Arc::new(Mutex::new(DownloadSharedState {
            current_step: 1,
            total_steps: steps,
            model_name: name,
            size_mb,
            status_text: "Connecting to server...".into(),
            ..Default::default()
        }));
    }

    /// Updates the current model step and resets progress.
    pub fn set_step(
        &mut self,
        step: usize,
        total_steps: usize,
        model_name: impl Into<String>,
        size_mb: i32,
    ) {
        if !self.open || self.cancelling {
            return;
        }
        self.current_step = step.max(1);
        self.total_steps = total_steps.max(1);
        self.model_name = model_name.into();
        self.size_mb = size_mb;
        self.downloaded_bytes = 0;
        self.total_bytes = 0;
        self.status_text = "Connecting to server...".into();
        let mut st = self.shared.lock();
        st.current_step = self.current_step;
        st.total_steps = self.total_steps;
        st.model_name = self.model_name.clone();
        st.size_mb = self.size_mb;
        st.downloaded_bytes = 0;
        st.total_bytes = 0;
        st.status_text = self.status_text.clone();
    }

    /// Updates downloaded / total byte counters.
    pub fn update_progress(&mut self, current: i64, total: i64) {
        if !self.open || self.cancelling {
            return;
        }
        self.downloaded_bytes = current.max(0);
        self.total_bytes = total.max(0);
        if total > 0 {
            let ratio = (current as f64 / total as f64).clamp(0.0, 1.0);
            let cur_mb = current as f64 / (1024.0 * 1024.0);
            let tot_mb = total as f64 / (1024.0 * 1024.0);
            self.status_text = format!("{cur_mb:.1} / {tot_mb:.1} MB ({:.0}%)", ratio * 100.0);
        } else {
            let cur_mb = current as f64 / (1024.0 * 1024.0);
            self.status_text = format!("{cur_mb:.1} MB downloaded");
        }
        let mut st = self.shared.lock();
        st.downloaded_bytes = self.downloaded_bytes;
        st.total_bytes = self.total_bytes;
        st.status_text = self.status_text.clone();
    }

    /// Requests cancellation of the active download.
    pub fn request_cancel(&mut self) {
        if !self.open || self.cancelling {
            return;
        }
        self.cancelling = true;
        self.cancel_flag.store(true, Ordering::SeqCst);
        self.status_text = "Cancelling download and cleaning up temporary files...".into();
    }

    /// Closes and resets the modal.
    pub fn dismiss(&mut self) {
        self.open = false;
        self.cancelling = false;
    }

    pub fn is_open(&self) -> bool {
        self.open
    }

    pub fn is_cancelling(&self) -> bool {
        self.cancelling
    }

    pub fn progress_fraction(&self) -> f32 {
        if self.total_bytes > 0 {
            (self.downloaded_bytes as f32 / self.total_bytes as f32).clamp(0.0, 1.0)
        } else {
            0.0
        }
    }

    pub fn cancel_flag(&self) -> Arc<AtomicBool> {
        Arc::clone(&self.cancel_flag)
    }

    /// Syncs background download progress into modal fields and returns completion metadata if finished.
    fn sync_from_shared(&mut self) -> Option<(bool, Option<String>, usize)> {
        let st = self.shared.lock();
        if st.current_step > 0 {
            self.current_step = st.current_step;
        }
        if st.total_steps > 0 {
            self.total_steps = st.total_steps;
        }
        if !st.model_name.is_empty() {
            self.model_name = st.model_name.clone();
        }
        if st.size_mb > 0 {
            self.size_mb = st.size_mb;
        }
        self.downloaded_bytes = st.downloaded_bytes;
        self.total_bytes = st.total_bytes;
        if !st.status_text.is_empty() && !self.cancelling {
            self.status_text = st.status_text.clone();
        }
        st.done
            .then(|| (st.cancelled, st.error.clone(), st.succeeded_count))
    }

    /// Renders the modal window when open.
    pub fn ui(&mut self, ctx: &egui::Context) {
        self.ui_with_context(ctx, None);
    }

    /// Renders the modal window and emits completion toasts when a background download finishes.
    fn ui_with_context(&mut self, ctx: &egui::Context, mut ui_ctx: Option<&mut UiContext>) {
        if !self.open {
            return;
        }
        if let Some((cancelled, err, count)) = self.sync_from_shared() {
            self.dismiss();
            if let Some(uc) = ui_ctx.as_mut() {
                if cancelled {
                    uc.toast_info("Model download cancelled.");
                } else if let Some(msg) = err {
                    uc.toast_error(format!("Model download failed: {msg}"));
                } else {
                    uc.toast_success(format!(
                        "Downloaded {count} voice model pack(s) successfully!"
                    ));
                }
            }
            return;
        }
        ctx.request_repaint_after(Duration::from_millis(80));
        let step_text = if self.total_steps > 1 {
            if self.size_mb > 0 {
                format!(
                    "Model {} of {}: Downloading {} (~{} MB)...",
                    self.current_step, self.total_steps, self.model_name, self.size_mb
                )
            } else {
                format!(
                    "Model {} of {}: Downloading {}...",
                    self.current_step, self.total_steps, self.model_name
                )
            }
        } else if self.size_mb > 0 {
            format!("Downloading {} (~{} MB)...", self.model_name, self.size_mb)
        } else {
            format!("Downloading {}...", self.model_name)
        };

        egui::Window::new("Voice Model Downloader")
            .id(egui::Id::unique("tc_model_download_modal"))
            .collapsible(false)
            .resizable(false)
            .anchor(egui::Align2::CENTER_CENTER, egui::Vec2::ZERO)
            .default_width(440.0)
            .show(ctx, |ui| {
                ui.vertical_centered(|ui| {
                    ui.label(
                        RichText::new("Downloading Voice Model Files")
                            .size(15.5)
                            .strong(),
                    );
                    ui.add_space(6.0);
                    ui.label(RichText::new(step_text).color(COLOR_SLATE_MUTED));
                    ui.add_space(8.0);
                    ui.add(
                        egui::ProgressBar::new(self.progress_fraction())
                            .desired_width(380.0)
                            .animate(!self.cancelling),
                    );
                    ui.add_space(4.0);
                    ui.label(
                        RichText::new(&self.status_text)
                            .size(12.0)
                            .italics()
                            .color(COLOR_DISABLED_SLATE),
                    );
                    ui.add_space(6.0);
                    ui.label(
                        RichText::new(
                            "TownCrier settings and navigation are paused until downloads finish.",
                        )
                        .size(11.5)
                        .color(COLOR_DISABLED_SLATE),
                    );
                    ui.add_space(10.0);
                    if ui
                        .add_enabled(
                            !self.cancelling,
                            egui::Button::new(if self.cancelling {
                                "Cancelling download..."
                            } else {
                                "Cancel Download"
                            }),
                        )
                        .clicked()
                    {
                        self.request_cancel();
                    }
                    if self.cancelling && ui.small_button("Close").clicked() {
                        self.dismiss();
                    }
                });
            });
    }
}

/// TTS engine, hardware preset, voice/speed/pitch, blends, and queue settings view.
pub struct TtsSettingsView {
    session: Arc<Session>,
    // Output mode
    output_mode: String,
    idle_timeout_seconds: i32,
    // Hardware preset & models
    preset: String,
    enabled_models: Vec<String>,
    compute_mode: String,
    num_threads: i32,
    max_clause_words: i32,
    idle_unload_minutes: i32,
    // Global default voice, speed & universal pitch
    default_voice: String,
    default_speed: f32,
    default_pitch: f32,
    // Custom blends
    custom_blends: Vec<CustomVoiceBlend>,
    pub blender: VoiceBlenderState,
    show_blender: bool,
    // Queue catchup & staleness
    max_age_seconds: i32,
    catchup_threshold: i32,
    catchup_speed: f32,
    // Test synthesis
    preview_text: String,
    preview_status: Option<String>,
    // Model download modal
    pub download_modal: ModelDownloadModal,
    // Non-blocking hardware probe & model-install badge caches
    hw_state: Arc<Mutex<Option<LocalHardware>>>,
    hw_probe_started: bool,
    installed_badges: Arc<Mutex<HashMap<String, bool>>>,
    installed_badges_mode: Option<String>,
    installed_probe_in_flight: Arc<AtomicBool>,
}

impl TtsSettingsView {
    /// Creates a new [`TtsSettingsView`] initialized from `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            output_mode: TTS_MODE_ALWAYS_ON.into(),
            idle_timeout_seconds: DEFAULT_IDLE_TIMEOUT_SECONDS,
            preset: "fast_lean".into(),
            enabled_models: vec!["supertonic".into()],
            compute_mode: COMPUTE_MODE_CPU_LOW_RAM.into(),
            num_threads: 4,
            max_clause_words: 12,
            idle_unload_minutes: 0,
            default_voice: "supertonic:f1".into(),
            default_speed: 1.0,
            default_pitch: 0.0,
            custom_blends: Vec::new(),
            blender: VoiceBlenderState::default(),
            show_blender: false,
            max_age_seconds: 30,
            catchup_threshold: 5,
            catchup_speed: 1.3,
            preview_text: "Hello chat! TownCrier voice preview ready.".into(),
            preview_status: None,
            download_modal: ModelDownloadModal::new(),
            hw_state: Arc::new(Mutex::new(None)),
            hw_probe_started: false,
            installed_badges: Arc::new(Mutex::new(HashMap::new())),
            installed_badges_mode: None,
            installed_probe_in_flight: Arc::new(AtomicBool::new(false)),
        };
        view.sync_from_config();
        view
    }

    /// Returns the current global default pitch shift in semitones.
    pub fn default_pitch(&self) -> f32 {
        self.default_pitch
    }

    /// Sets the global default pitch shift (clamped to `-12.0..=12.0` st) and persists to session config.
    pub fn set_default_pitch(&mut self, semitones: f32, ctx: &mut UiContext) {
        let clamped = clamp_pitch_semitones(semitones);
        self.default_pitch = clamped;
        apply_config_update(&self.session, ctx, "default pitch", |c| {
            c.global_chat_rules.default_pitch = clamped;
        });
    }

    /// Reloads all widget state from `session.config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.output_mode = tc_config::normalize_tts_output_mode(&cfg.tts.output_mode).to_string();
        self.idle_timeout_seconds = if cfg.tts.idle_timeout_seconds <= 0 {
            DEFAULT_IDLE_TIMEOUT_SECONDS
        } else {
            cfg.tts.idle_timeout_seconds
        };
        self.preset = if cfg.tts.preset.trim().is_empty() {
            "fast_lean".into()
        } else {
            cfg.tts.preset.clone()
        };
        self.enabled_models = cfg.tts.effective_enabled_models();
        self.compute_mode =
            normalize_compute_mode(&cfg.tts.kokoro_compute_mode, cfg.tts.use_gpu).to_string();
        self.num_threads = cfg.tts.num_threads.clamp(1, 16);
        self.max_clause_words = cfg.tts.max_clause_words.clamp(4, 40);
        self.idle_unload_minutes = cfg.tts.idle_unload_minutes.clamp(0, 120);
        self.default_voice = cfg.global_chat_rules.default_voice.clone();
        self.default_speed = cfg.global_chat_rules.default_speed.clamp(0.5, 2.0);
        self.default_pitch = clamp_pitch_semitones(cfg.global_chat_rules.default_pitch);
        self.custom_blends = cfg.tts.custom_blends.clone();
        set_custom_voice_blends(&self.custom_blends);
        self.max_age_seconds = cfg.queue.max_age_seconds.clamp(5, 300);
        self.catchup_threshold = cfg.queue.catchup_threshold.clamp(1, 50);
        self.catchup_speed = cfg.queue.catchup_speed.clamp(1.0, 2.0);
        self.installed_badges_mode = None;
    }

    fn resolve_hardware_nonblocking(
        &mut self,
        egui_ctx: &egui::Context,
        ctx: &UiContext,
    ) -> (LocalHardware, bool) {
        if cfg!(test) || ctx.demo_mode {
            return (detect_local_hardware(), false);
        }
        if let Some(hw) = cached_local_hardware() {
            *self.hw_state.lock() = Some(hw.clone());
            return (hw, false);
        }
        if let Some(hw) = self.hw_state.lock().clone() {
            return (hw, false);
        }
        if !self.hw_probe_started {
            self.hw_probe_started = true;
            let hw_slot = Arc::clone(&self.hw_state);
            let repaint_ctx = egui_ctx.clone();
            ctx.rt.spawn_blocking(move || {
                let detected = detect_local_hardware();
                *hw_slot.lock() = Some(detected);
                repaint_ctx.request_repaint();
            });
        }
        let fallback = LocalHardware {
            cpu_threads: std::thread::available_parallelism()
                .map(|n| n.get() as i32)
                .unwrap_or(4)
                .max(1),
            gpu_provider: "cpu".to_string(),
            ..Default::default()
        };
        (fallback, true)
    }

    fn ensure_installed_badges_fresh(&mut self, egui_ctx: &egui::Context, ctx: &UiContext) {
        let show_install_badges = !cfg!(test) && !ctx.demo_mode;
        if !show_install_badges {
            return;
        }
        if self.installed_badges_mode.as_deref() == Some(self.compute_mode.as_str()) {
            return;
        }
        if self
            .installed_probe_in_flight
            .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
            .is_err()
        {
            return;
        }
        let mode = self.compute_mode.clone();
        self.installed_badges_mode = Some(mode.clone());
        let needs_fp32 = mode == COMPUTE_MODE_GPU;
        let badges = Arc::clone(&self.installed_badges);
        let in_flight = Arc::clone(&self.installed_probe_in_flight);
        let repaint_ctx = egui_ctx.clone();
        ctx.rt.spawn_blocking(move || {
            let dir = default_model_dir();
            let mut next = HashMap::new();
            for spec in all_model_families() {
                let is_inst = if spec.id == MODEL_KOKORO || spec.id == MODEL_KOKORO_INTL {
                    is_kokoro_installed_for_mode(&dir, needs_fp32)
                } else {
                    is_model_family_installed(&dir, spec.id, needs_fp32)
                };
                next.insert(spec.id.to_string(), is_inst);
            }
            *badges.lock() = next;
            in_flight.store(false, Ordering::SeqCst);
            repaint_ctx.request_repaint();
        });
    }

    /// Handles reactive UI events.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::ConfigChanged => self.sync_from_config(),
            UiEvent::TtsModeState { mode, .. } => {
                self.output_mode = tc_config::normalize_tts_output_mode(mode).to_string();
            }
            _ => {}
        }
    }

    /// Triggers the model download modal for currently enabled model packs.
    pub fn open_download_modal(&mut self) {
        let first_spec = self
            .enabled_models
            .first()
            .and_then(|id| tc_tts::model_spec_by_id(id));
        let (name, size_mb) = match first_spec {
            Some(s) => (s.short_name, s.download_size_mb),
            None => ("Supertonic INT8", 81),
        };
        self.download_modal
            .open(name, size_mb, self.enabled_models.len().max(1));
    }

    /// Downloads any missing selected TTS model packs asynchronously with live progress
    /// and reloads the local TTS engine upon completion.
    fn start_model_downloads(&mut self, ctx: &mut UiContext) {
        let model_dir = default_model_dir();
        let needs_fp32 = self.compute_mode == COMPUTE_MODE_GPU;
        let missing: Vec<String> = self
            .enabled_models
            .iter()
            .filter(|fam| {
                if fam.as_str() == MODEL_KOKORO || fam.as_str() == MODEL_KOKORO_INTL {
                    !is_kokoro_installed_for_mode(&model_dir, needs_fp32)
                } else {
                    !is_model_family_installed(&model_dir, fam, needs_fp32)
                }
            })
            .cloned()
            .collect();

        if missing.is_empty() {
            ctx.toast_success("All selected voice model packs are already installed.");
            return;
        }

        let first_spec = model_spec_by_id(&missing[0]);
        let (first_name, first_mb) = first_spec
            .map(|s| (s.short_name, s.download_size_mb))
            .unwrap_or(("Voice Model", 80));
        self.download_modal
            .open(first_name, first_mb, missing.len());

        let shared = Arc::clone(&self.download_modal.shared);
        let cancel = self.download_modal.cancel_flag();
        let session = Arc::clone(&self.session);
        let bus = ctx.bus.clone();
        let total_steps = missing.len();

        ctx.spawn(async move {
            let mut succeeded = 0usize;
            for (idx, fam) in missing.iter().enumerate() {
                if cancel.load(Ordering::SeqCst) {
                    let mut st = shared.lock();
                    st.cancelled = true;
                    st.done = true;
                    return;
                }
                let spec = model_spec_by_id(fam);
                let (name, size_mb) = spec
                    .map(|s| (s.short_name, s.download_size_mb))
                    .unwrap_or((fam.as_str(), 80));
                {
                    let mut st = shared.lock();
                    st.current_step = idx + 1;
                    st.total_steps = total_steps;
                    st.model_name = name.to_string();
                    st.size_mb = size_mb;
                    st.downloaded_bytes = 0;
                    st.total_bytes = 0;
                    st.status_text = format!("Downloading {name}...");
                }
                let shared_prog = Arc::clone(&shared);
                let progress_cb: tc_tts::DownloadProgressFunc = Arc::new(move |cur, total| {
                    let mut st = shared_prog.lock();
                    st.downloaded_bytes = cur.max(0);
                    st.total_bytes = total.max(0);
                    st.status_text = if total > 0 {
                        let ratio = (cur as f64 / total as f64).clamp(0.0, 1.0);
                        format!(
                            "{:.1} / {:.1} MB ({:.0}%)",
                            cur as f64 / (1024.0 * 1024.0),
                            total as f64 / (1024.0 * 1024.0),
                            ratio * 100.0
                        )
                    } else {
                        format!("{:.1} MB downloaded", cur as f64 / (1024.0 * 1024.0))
                    };
                });

                let dl_res = if fam == MODEL_KOKORO || fam == MODEL_KOKORO_INTL {
                    download_kokoro_model_for_mode_with_cancel(
                        &model_dir,
                        needs_fp32,
                        Arc::clone(&cancel),
                        Some(progress_cb),
                    )
                    .await
                } else {
                    download_model_family_with_cancel(
                        &model_dir,
                        fam,
                        needs_fp32,
                        Arc::clone(&cancel),
                        Some(progress_cb),
                    )
                    .await
                };

                match dl_res {
                    Ok(()) => succeeded += 1,
                    Err(tc_tts::TtsError::Canceled) => {
                        let mut st = shared.lock();
                        st.cancelled = true;
                        st.done = true;
                        return;
                    }
                    Err(e) => {
                        let mut st = shared.lock();
                        st.error = Some(e.to_string());
                        st.done = true;
                        return;
                    }
                }
            }

            {
                let mut st = shared.lock();
                st.status_text = "Reloading TTS engine...".into();
            }

            let cfg = session.config();
            if cfg.tts.enabled && !cfg.effective_remote_tts_enabled() {
                let sess_reload = Arc::clone(&session);
                let reload_res =
                    tokio::task::spawn_blocking(move || sess_reload.initialize_local_tts_engine())
                        .await;
                if let Ok(Err(err)) = reload_res {
                    bus.send(UiEvent::Toast {
                        kind: tc_ui_kit::ToastKind::Warning,
                        message: format!("Models downloaded, but TTS reload failed: {err}"),
                    });
                }
            } else if cfg.effective_remote_enabled() {
                let _ = session.reconcile_remote_connection().await;
            }

            {
                let mut st = shared.lock();
                st.succeeded_count = succeeded;
                st.done = true;
            }
            bus.send(UiEvent::ConfigChanged);
        });
    }

    /// Spawns a non-blocking local TTS engine reload when local packs/compute mode change.
    fn spawn_local_tts_reload(&self, ctx: &UiContext) {
        if cfg!(test) || ctx.demo_mode {
            return;
        }
        let cfg = self.session.config();
        if !cfg.tts.enabled || cfg.effective_remote_tts_enabled() {
            return;
        }
        let model_dir = default_model_dir();
        let needs_fp32 = cfg.tts.needs_kokoro_fp32();
        let any_installed = cfg
            .tts
            .effective_enabled_models()
            .iter()
            .any(|m| is_model_family_installed(&model_dir, m, needs_fp32));
        if !any_installed {
            return;
        }
        let session = Arc::clone(&self.session);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let res =
                tokio::task::spawn_blocking(move || session.initialize_local_tts_engine()).await;
            match res {
                Ok(Ok(())) => bus.send(UiEvent::StatusMessage(
                    "Local neural TTS engine reloaded.".into(),
                )),
                Ok(Err(err)) => bus.send(UiEvent::Toast {
                    kind: tc_ui_kit::ToastKind::Warning,
                    message: format!("Local TTS reload failed: {err}"),
                }),
                Err(_) => {}
            }
        });
    }

    /// Renders the TTS settings panel and active [`ModelDownloadModal`].
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let egui_ctx = ui.ctx().clone();
        let was_modal_open = self.download_modal.is_open();
        self.download_modal.ui_with_context(&egui_ctx, Some(ctx));
        if was_modal_open && !self.download_modal.is_open() {
            self.installed_badges_mode = None;
        }

        egui::ScrollArea::vertical()
            .id_salt("settings_tts_scroll")
            .show(ui, |ui| {
                // 0. Remote TTS mode banner (when Remote Processing is enabled)
                let rc = self.session.remote_config();
                if rc.enabled {
                    let host = rc
                        .endpoint_url
                        .trim()
                        .trim_start_matches("http://")
                        .trim_start_matches("https://");
                    let host_label = if host.is_empty() {
                        "unconfigured"
                    } else {
                        host
                    };
                    let (banner_msg, banner_tone) = if !rc.offload_tts {
                        (
                            "Running locally — Remote TTS offload is disabled in Remote Processing settings.".to_string(),
                            BadgeTone::Slate,
                        )
                    } else if let Some(cli) = self.session.remote_client() {
                        let (conn, info, _) = cli.status();
                        if conn {
                            let prov = if info.provider.trim().is_empty() {
                                "Ready"
                            } else {
                                info.provider.trim()
                            };
                            (
                                format!("Active: Remote TTS worker ({host_label}) — {prov}"),
                                BadgeTone::Sky,
                            )
                        } else if rc.fallback_to_local {
                            (
                                format!("Remote worker ({host_label}) is offline — using installed local fallback."),
                                BadgeTone::Amber,
                            )
                        } else {
                            (
                                format!("Remote worker ({host_label}) is offline (local fallback disabled)."),
                                BadgeTone::Rose,
                            )
                        }
                    } else if ctx.demo_mode {
                        (
                            format!("Active: Remote TTS worker ({host_label}) — CUDA (RTX 4080)"),
                            BadgeTone::Sky,
                        )
                    } else {
                        (
                            format!("Configured for Remote TTS ({host_label}) — connecting..."),
                            BadgeTone::Sky,
                        )
                    };
                    let mut jump_remote = false;
                    let (bg, border, fg) = banner_tone.colors();
                    egui::Frame::NONE
                        .fill(bg)
                        .stroke(egui::Stroke::new(1.0, border))
                        .corner_radius(egui::CornerRadius::same(7))
                        .inner_margin(egui::Margin::symmetric(12, 8))
                        .show(ui, |ui| {
                            ui.set_min_width(ui.available_width());
                            ui.horizontal(|ui| {
                                ui.label(RichText::new(&banner_msg).size(12.5).color(fg));
                                ui.with_layout(
                                    egui::Layout::right_to_left(egui::Align::Center),
                                    |ui| {
                                        if ui.small_button("Remote Settings").clicked() {
                                            jump_remote = true;
                                        }
                                    },
                                );
                            });
                        });
                    if jump_remote {
                        ctx.navigate(tc_ui_kit::TopNavRequest::SettingsSection("remote".into()));
                    }
                    ui.add_space(6.0);
                }

                // 1. TTS Output Mode
                let mode_tone = match self.output_mode.as_str() {
                    TTS_MODE_ALWAYS_ON => BadgeTone::Emerald,
                    TTS_MODE_AUTO_IDLE => BadgeTone::Amber,
                    _ => BadgeTone::Slate,
                };
                let mode_label = match self.output_mode.as_str() {
                    TTS_MODE_ALWAYS_ON => "Always On",
                    TTS_MODE_AUTO_IDLE => "Auto (Idle / AFK)",
                    _ => "Always Off",
                };
                section_card_with_header_right(
                    ui,
                    "TTS Output Mode",
                    "Control when TownCrier reads chat aloud",
                    |ui| {
                        badge_pill(ui, mode_label, mode_tone);
                    },
                    |ui| {
                        let mut mode_changed = false;
                        ui.horizontal(|ui| {
                            if ui
                                .selectable_label(
                                    self.output_mode == TTS_MODE_ALWAYS_ON,
                                    "Always On",
                                )
                                .clicked()
                            {
                                self.output_mode = TTS_MODE_ALWAYS_ON.into();
                                mode_changed = true;
                            }
                            if ui
                                .selectable_label(
                                    self.output_mode == TTS_MODE_AUTO_IDLE,
                                    "Auto (When Idle)",
                                )
                                .clicked()
                            {
                                self.output_mode = TTS_MODE_AUTO_IDLE.into();
                                mode_changed = true;
                            }
                            if ui
                                .selectable_label(
                                    self.output_mode == TTS_MODE_ALWAYS_OFF,
                                    "Always Off",
                                )
                                .clicked()
                            {
                                self.output_mode = TTS_MODE_ALWAYS_OFF.into();
                                mode_changed = true;
                            }
                        });
                        if mode_changed {
                            let mode = self.output_mode.clone();
                            apply_config_update(&self.session, ctx, "TTS output mode", |c| {
                                c.tts.output_mode = mode;
                            });
                        }
                        if self.output_mode == TTS_MODE_AUTO_IDLE {
                            ui.add_space(4.0);
                            form_row(ui, 180.0, "Idle Timeout (sec):", |ui| {
                                let resp = ui.add(
                                    egui::Slider::new(&mut self.idle_timeout_seconds, 5..=300)
                                        .suffix("s"),
                                );
                                if resp.changed() {
                                    let t = self.idle_timeout_seconds;
                                    apply_config_update(&self.session, ctx, "idle timeout", |c| {
                                        c.tts.idle_timeout_seconds = t;
                                    });
                                }
                            });
                        }
                    },
                );

                ui.add_space(10.0);

                // 2. Global Default Voice, Speed & Pitch
                section_card(
                    ui,
                    "Global Default Voice, Speed & Pitch",
                    "Fallback narrator voice, speaking rate, and universal pitch shift",
                    |ui| {
                        let mut changed = false;
                        form_row(ui, 180.0, "Default Voice:", |ui| {
                            if voice_picker(
                                ui,
                                "tts_global_default_voice",
                                &mut self.default_voice,
                                &self.enabled_models,
                                false,
                            ) {
                                changed = true;
                            }
                        });
                        form_row(ui, 180.0, "Speaking Speed:", |ui| {
                            let resp = ui.add(
                                egui::Slider::new(&mut self.default_speed, 0.5..=2.0)
                                    .step_by(0.05)
                                    .suffix("x"),
                            );
                            if resp.changed() {
                                changed = true;
                            }
                            if ui.small_button("Reset").clicked() {
                                self.default_speed = 1.0;
                                changed = true;
                            }
                        });
                        form_row(ui, 180.0, "Pitch Shift (st):", |ui| {
                            let resp = ui.add(
                                egui::Slider::new(
                                    &mut self.default_pitch,
                                    MIN_PITCH_SEMITONES..=MAX_PITCH_SEMITONES,
                                )
                                .step_by(0.5)
                                .suffix(" st"),
                            );
                            if resp.changed() {
                                self.default_pitch = clamp_pitch_semitones(self.default_pitch);
                                changed = true;
                            }
                            if ui.small_button("Reset Pitch").clicked() {
                                self.default_pitch = 0.0;
                                changed = true;
                            }
                        });
                        if changed {
                            let v = self.default_voice.clone();
                            let s = self.default_speed;
                            let p = clamp_pitch_semitones(self.default_pitch);
                            self.default_pitch = p;
                            apply_config_update(&self.session, ctx, "global voice", |c| {
                                c.global_chat_rules.default_voice = v;
                                c.global_chat_rules.default_speed = s;
                                c.global_chat_rules.default_pitch = p;
                            });
                        }

                        subtle_divider(ui);
                        ui.add_space(4.0);
                        ui.horizontal(|ui| {
                            ui.add(
                                egui::TextEdit::singleline(&mut self.preview_text)
                                    .hint_text("Enter sample text to preview...")
                                    .desired_width(320.0),
                            );
                            if primary_button(ui, "Test Synthesis").clicked() {
                                self.trigger_preview_synthesis(ctx);
                            }
                        });
                        if let Some(msg) = &self.preview_status {
                            ui.label(RichText::new(msg).size(12.0).color(COLOR_DISABLED_SLATE));
                        }
                    },
                );

                ui.add_space(10.0);

                // 3. Hardware Preset, Compute Mode & Model Packs
                let (hw, hw_detecting) = self.resolve_hardware_nonblocking(&egui_ctx, ctx);
                let impact = estimate_hardware_impact_for_mode(
                    &self.enabled_models,
                    &self.compute_mode,
                    self.num_threads,
                    hw,
                );
                section_card(
                    ui,
                    "Hardware Preset & Voice Model Packs",
                    "Balance voice naturalness, RAM/VRAM usage, and CPU latency",
                    |ui| {
                        let active_preset = preset_by_id(&self.preset);
                        let mut picked_preset: Option<String> = None;
                        form_row(ui, 180.0, "Hardware Preset:", |ui| {
                            egui::ComboBox::from_id_salt("tts_hardware_preset_combo")
                                .selected_text(active_preset.label)
                                .width(420.0)
                                .show_ui(ui, |ui| {
                                    for spec in HARDWARE_PRESETS {
                                        if ui
                                            .selectable_label(self.preset == spec.id, spec.label)
                                            .clicked()
                                        {
                                            picked_preset = Some(spec.id.to_string());
                                        }
                                    }
                                });
                        });
                        if let Some(pid) = picked_preset {
                            self.apply_preset(&pid, ctx);
                        }
                        ui.label(
                            RichText::new(active_preset.description)
                                .size(12.0)
                                .color(COLOR_DISABLED_SLATE),
                        );

                        ui.add_space(6.0);
                        form_row(ui, 180.0, "Kokoro Compute Mode:", |ui| {
                            let mut changed = false;
                            for (mode, label) in [
                                (COMPUTE_MODE_GPU, "Graphics Card (GPU)"),
                                (COMPUTE_MODE_CPU_FAST, "CPU (Faster)"),
                                (COMPUTE_MODE_CPU_LOW_RAM, "CPU (Low RAM)"),
                            ] {
                                if ui
                                    .selectable_label(self.compute_mode == mode, label)
                                    .clicked()
                                {
                                    self.compute_mode = mode.into();
                                    changed = true;
                                }
                            }
                            if changed {
                                let cm = self.compute_mode.clone();
                                let use_gpu = cm == COMPUTE_MODE_GPU;
                                apply_config_update(&self.session, ctx, "compute mode", |c| {
                                    c.tts.kokoro_compute_mode = cm;
                                    c.tts.use_gpu = use_gpu;
                                });
                                self.spawn_local_tts_reload(ctx);
                            }
                        });

                        ui.add_space(6.0);
                        subsection_header(ui, "Estimated RAM / VRAM Impact");
                        let ram_segs: Vec<ImpactSegment> = impact
                            .ram_segments
                            .iter()
                            .map(|s| ImpactSegment {
                                family_id: s.family_id.clone(),
                                label: s.label.clone(),
                                fraction: s.fraction as f32,
                                value_text: format!("{:.0} MB", s.value),
                            })
                            .collect();
                        stacked_impact_bar(ui, &ram_segs, &impact.ram_bar_text);
                        ui.label(
                            RichText::new(format!("RAM: {}", impact.ram_text))
                                .size(12.0)
                                .color(COLOR_SLATE_MUTED),
                        );
                        ui.label(
                            RichText::new(format!("GPU: {}", impact.gpu_text))
                                .size(12.0)
                                .color(COLOR_SLATE_MUTED),
                        );
                        ui.label(
                            RichText::new(format!(
                                "CPU: {}  •  {}",
                                impact.cpu_text, impact.latency_text
                            ))
                            .size(12.0)
                            .color(COLOR_DISABLED_SLATE),
                        );
                        if hw_detecting {
                            ui.label(
                                RichText::new("Detecting GPU & RAM…")
                                    .size(11.5)
                                    .italics()
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        }

                        if !impact.tradeoff_notice.is_empty() {
                            ui.add_space(4.0);
                            callout_banner(ui, &impact.tradeoff_notice, BadgeTone::Sky);
                        }

                        ui.add_space(8.0);
                        subsection_header(ui, "Enabled Model Packs");
                        let mut models_changed = false;
                        let show_install_badges = !cfg!(test) && !ctx.demo_mode;
                        self.ensure_installed_badges_fresh(&egui_ctx, ctx);
                        let badge_snapshot = if show_install_badges {
                            Some(self.installed_badges.lock().clone())
                        } else {
                            None
                        };
                        for spec in all_model_families() {
                            let mut enabled = self.enabled_models.iter().any(|m| m == spec.id);
                            let installed = badge_snapshot
                                .as_ref()
                                .and_then(|map| map.get(spec.id).copied());
                            row_card(ui, |ui| {
                                ui.horizontal(|ui| {
                                    if ui.checkbox(&mut enabled, "").changed() {
                                        if enabled {
                                            if !self.enabled_models.iter().any(|m| m == spec.id) {
                                                self.enabled_models.push(spec.id.to_string());
                                            }
                                        } else if self.enabled_models.len() > 1 {
                                            self.enabled_models.retain(|m| m != spec.id);
                                        }
                                        self.preset = PRESET_CUSTOM.into();
                                        models_changed = true;
                                    }
                                    ui.vertical(|ui| {
                                        ui.horizontal(|ui| {
                                            ui.label(RichText::new(spec.name).strong());
                                            if let Some(is_inst) = installed {
                                                tc_ui_kit::badge_pill_small(
                                                    ui,
                                                    if is_inst {
                                                        "Installed"
                                                    } else {
                                                        "Not Downloaded"
                                                    },
                                                    if is_inst {
                                                        BadgeTone::Emerald
                                                    } else {
                                                        BadgeTone::Amber
                                                    },
                                                );
                                            }
                                        });
                                        ui.label(
                                            RichText::new(spec.summary)
                                                .size(11.5)
                                                .color(COLOR_DISABLED_SLATE),
                                        );
                                    });
                                });
                            });
                        }
                        if models_changed {
                            let models = self.enabled_models.clone();
                            apply_config_update(&self.session, ctx, "enabled models", |c| {
                                c.tts.preset = PRESET_CUSTOM.into();
                                c.tts.enabled_models = models;
                            });
                            self.spawn_local_tts_reload(ctx);
                        }

                        ui.add_space(6.0);
                        ui.horizontal(|ui| {
                            if primary_button(ui, "Download Selected Models").clicked() {
                                if cfg!(test) || ctx.demo_mode {
                                    self.open_download_modal();
                                    ctx.toast_info("Opened voice model downloader");
                                } else {
                                    self.start_model_downloads(ctx);
                                }
                            }
                            ui.label(
                                RichText::new("Worker threads:")
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                            if ui
                                .add(egui::Slider::new(&mut self.num_threads, 1..=16))
                                .changed()
                            {
                                let nt = self.num_threads;
                                apply_config_update(&self.session, ctx, "TTS threads", |c| {
                                    c.tts.num_threads = nt;
                                });
                            }
                        });
                    },
                );

                ui.add_space(10.0);

                // 4. Custom Voice Blends
                let mut toggle_blender = false;
                let blender_btn_label = if self.show_blender {
                    "Hide Blender"
                } else {
                    "+ New Blend"
                };
                section_card_with_header_right(
                    ui,
                    "Custom Voice Blends",
                    "Mix two voices from the same model family with an optional baked pitch",
                    |ui| {
                        if ui.button(blender_btn_label).clicked() {
                            toggle_blender = true;
                        }
                    },
                    |ui| {
                        if self.show_blender {
                            subgroup_box(ui, |ui| {
                                if self.blender.ui(ui, &self.enabled_models) {
                                    match self.blender.build_blend() {
                                        Ok(blend) => {
                                            self.custom_blends.push(blend.clone());
                                            set_custom_voice_blends(&self.custom_blends);
                                            let blends = self.custom_blends.clone();
                                            apply_config_update(
                                                &self.session,
                                                ctx,
                                                "custom voice blends",
                                                |c| c.tts.custom_blends = blends,
                                            );
                                            self.blender.name.clear();
                                            self.show_blender = false;
                                            ctx.toast_success(format!(
                                                "Saved custom blend '{}'",
                                                blend.name
                                            ));
                                        }
                                        Err(err) => {
                                            ctx.toast_error(err);
                                        }
                                    }
                                }
                            });
                            ui.add_space(6.0);
                        }
                        if self.custom_blends.is_empty() {
                            ui.label(
                                RichText::new("No custom voice blends yet.")
                                    .size(12.5)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        } else {
                            let mut remove_idx = None;
                            for (i, b) in self.custom_blends.iter().enumerate() {
                                row_card(ui, |ui| {
                                    ui.horizontal(|ui| {
                                        ui.vertical(|ui| {
                                            ui.label(RichText::new(&b.name).strong());
                                            ui.label(
                                                RichText::new(format!(
                                                    "{} ({} {:.0}% / {} {:.0}%, pitch {:+.1} st)",
                                                    b.family,
                                                    b.voice_a,
                                                    (1.0 - b.weight_b) * 100.0,
                                                    b.voice_b,
                                                    b.weight_b * 100.0,
                                                    b.pitch
                                                ))
                                                .size(11.5)
                                                .color(COLOR_SKY_SOFT),
                                            );
                                        });
                                        ui.with_layout(
                                            egui::Layout::right_to_left(egui::Align::Center),
                                            |ui| {
                                                if ui
                                                    .small_button(
                                                        RichText::new("Delete")
                                                            .color(COLOR_DANGER_RED),
                                                    )
                                                    .clicked()
                                                {
                                                    remove_idx = Some(i);
                                                }
                                            },
                                        );
                                    });
                                });
                            }
                            if let Some(idx) = remove_idx {
                                self.custom_blends.remove(idx);
                                set_custom_voice_blends(&self.custom_blends);
                                let blends = self.custom_blends.clone();
                                apply_config_update(
                                    &self.session,
                                    ctx,
                                    "custom voice blends",
                                    |c| c.tts.custom_blends = blends,
                                );
                            }
                        }
                    },
                );
                if toggle_blender {
                    self.show_blender = !self.show_blender;
                }

                ui.add_space(10.0);

                // 5. Queue Staleness & Fast Catchup
                section_card(
                    ui,
                    "Queue Catchup & Staleness Protection",
                    "Drop stale chat messages during bursts and accelerate speech when busy",
                    |ui| {
                        let mut changed = false;
                        form_row(ui, 210.0, "Staleness TTL (sec):", |ui| {
                            if ui
                                .add(
                                    egui::Slider::new(&mut self.max_age_seconds, 5..=300)
                                        .suffix("s"),
                                )
                                .changed()
                            {
                                changed = true;
                            }
                        });
                        form_row(ui, 210.0, "Fast Catchup Threshold:", |ui| {
                            if ui
                                .add(
                                    egui::Slider::new(&mut self.catchup_threshold, 1..=50)
                                        .suffix(" msgs"),
                                )
                                .changed()
                            {
                                changed = true;
                            }
                        });
                        form_row(ui, 210.0, "Fast Catchup Speed:", |ui| {
                            if ui
                                .add(
                                    egui::Slider::new(&mut self.catchup_speed, 1.0..=2.0)
                                        .step_by(0.05)
                                        .suffix("x"),
                                )
                                .changed()
                            {
                                changed = true;
                            }
                        });
                        if changed {
                            let max_age = self.max_age_seconds;
                            let thresh = self.catchup_threshold;
                            let speed = self.catchup_speed;
                            apply_config_update(&self.session, ctx, "queue settings", |c| {
                                c.queue.max_age_seconds = max_age;
                                c.queue.catchup_threshold = thresh;
                                c.queue.catchup_speed = speed;
                            });
                        }
                    },
                );
            });
    }

    fn apply_preset(&mut self, preset_id: &str, ctx: &mut UiContext) {
        let spec = preset_by_id(preset_id);
        self.preset = spec.id.to_string();
        if spec.id != PRESET_CUSTOM {
            self.enabled_models = spec
                .enabled_models
                .iter()
                .map(|s| (*s).to_string())
                .collect();
            self.compute_mode = if spec.use_gpu {
                COMPUTE_MODE_GPU.into()
            } else {
                COMPUTE_MODE_CPU_LOW_RAM.into()
            };
            self.num_threads = spec.num_threads.max(1);
            self.max_clause_words = spec.max_clause_words.max(4);
            self.idle_unload_minutes = spec.idle_unload_minutes.max(0);
            if !spec.default_voice.is_empty() {
                self.default_voice = spec.default_voice.to_string();
            }
        }
        let p = self.preset.clone();
        let models = self.enabled_models.clone();
        let cm = self.compute_mode.clone();
        let use_gpu = cm == COMPUTE_MODE_GPU;
        let nt = self.num_threads;
        let mcw = self.max_clause_words;
        let ium = self.idle_unload_minutes;
        let dv = self.default_voice.clone();
        apply_config_update(&self.session, ctx, "hardware preset", |c| {
            c.tts.preset = p;
            c.tts.enabled_models = models;
            c.tts.kokoro_compute_mode = cm;
            c.tts.use_gpu = use_gpu;
            c.tts.num_threads = nt;
            c.tts.max_clause_words = mcw;
            c.tts.idle_unload_minutes = ium;
            c.global_chat_rules.default_voice = dv;
        });
        self.spawn_local_tts_reload(ctx);
    }

    fn trigger_preview_synthesis(&mut self, ctx: &mut UiContext) {
        let text = self.preview_text.trim().to_string();
        if text.is_empty() {
            self.preview_status = Some("Enter sample text first.".into());
            return;
        }
        if self.session.engine().is_none() {
            self.preview_status = Some(format!(
                "No local TTS engine loaded (voice={}, speed={:.2}x, pitch={:+.1} st).",
                self.default_voice, self.default_speed, self.default_pitch
            ));
            ctx.toast_info("Preview queued (no active TTS engine)");
            return;
        }
        let voice = self.default_voice.clone();
        let speed = self.default_speed;
        let pitch = self.default_pitch;
        let engine = self.session.engine();
        let player = self.session.player();
        let bus = ctx.bus.clone();
        self.preview_status = Some(format!(
            "Synthesizing preview with {voice} ({speed:.2}x, {pitch:+.1} st)..."
        ));
        ctx.spawn(async move {
            let Some(eng) = engine else {
                bus.send(UiEvent::Toast {
                    kind: tc_ui_kit::ToastKind::Warning,
                    message: "No active TTS engine available.".into(),
                });
                return;
            };
            let synth_res = tokio::task::spawn_blocking(move || {
                let (pcm, sample_rate) = eng.as_engine().synthesize(&text, &voice, speed)?;
                let eff_pitch =
                    tc_audio::clamp_pitch_semitones(pitch + tc_tts::custom_blend_pitch(&voice));
                let final_pcm = if eff_pitch != 0.0 {
                    tc_audio::shift_pitch_semitones(&pcm, sample_rate as i32, eff_pitch)
                } else {
                    pcm
                };
                Ok::<_, tc_tts::TtsError>((final_pcm, sample_rate))
            })
            .await;
            match synth_res {
                Ok(Ok((pcm, sample_rate))) => {
                    if let Some(pl) = player {
                        if let Err(err) = pl.as_player().play(&pcm, sample_rate as i32) {
                            bus.send(UiEvent::Toast {
                                kind: tc_ui_kit::ToastKind::Error,
                                message: format!("Audio playback failed: {err}"),
                            });
                        } else {
                            bus.send(UiEvent::StatusMessage(
                                "Playing TTS voice preview...".into(),
                            ));
                        }
                    } else {
                        bus.send(UiEvent::Toast {
                            kind: tc_ui_kit::ToastKind::Warning,
                            message: "Preview synthesized, but no audio output device is active."
                                .into(),
                        });
                    }
                }
                Ok(Err(err)) => {
                    bus.send(UiEvent::Toast {
                        kind: tc_ui_kit::ToastKind::Error,
                        message: format!("TTS preview synthesis failed: {err}"),
                    });
                }
                Err(err) => {
                    bus.send(UiEvent::Toast {
                        kind: tc_ui_kit::ToastKind::Error,
                        message: format!("TTS preview task panicked: {err}"),
                    });
                }
            }
        });
    }
}
