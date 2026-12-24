//! Speech Recognition & Voice Detection tab view.
//!
//! Covers master Voice Detection toggle, Whisper model & compute device selection,
//! spoken languages, vocabulary & alias dictionary editor, microphone input & gating
//! with live VU meter, wake word settings, voice command response voice/speed/pitch/output,
//! OBS mic mute sync, and a bounded live transcript feed.

use std::collections::VecDeque;
use std::path::PathBuf;
use std::sync::Arc;
use std::time::Duration;

use egui::{Align, CornerRadius, Frame, Layout, Margin, RichText, ScrollArea, Stroke, Ui};
use parking_lot::Mutex;
use tc_app::Session;
use tc_audio::{DeviceEnumerator, DeviceInfo, NullDeviceEnumerator};
use tc_bot::VoiceTranscriptEvent;
use tc_config::{
    clamp_pitch_semitones, normalize_mic_gate_mode, normalize_voice_detection_config,
    normalize_voice_subtitle_compute_device, normalize_voice_subtitle_model,
    normalize_voice_subtitles_config, Config, STTVocabularyAlias, DEFAULT_VOICE_SUBTITLE_MODEL,
    MIC_GATE_MODE_DUCK, MIC_GATE_MODE_OFF,
};
use tc_stt::{
    all_model_specs, default_stt_model_dir, download_model_with_context, ensure_vad_model,
    force_download_model_with_context, is_ggml_model_installed, is_model_installed,
    is_sherpa_model_installed, is_vad_installed, model_label_for_id, model_spec_by_id,
    spoken_language_name, DownloadProgressFunc, GpuDevice, GpuDeviceEnumerator,
    COMPUTE_DEVICE_AUTO, COMPUTE_DEVICE_CPU, COMPUTE_DEVICE_DGPU, COMPUTE_DEVICE_IGPU,
    MAX_PROMPT_BYTES,
};
use tc_translate::language_badge;
use tc_ui_kit::{
    badge_pill, badge_pill_small, callout_banner, empty_state, form_row, primary_button, row_card,
    section_card, section_card_with_header_right, subgroup_box, subsection_header, subtle_divider,
    toggle_switch, voice_picker, vu_meter, BadgeTone, TopNavRequest, UiContext, UiEvent,
    COLOR_CARD_BORDER, COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE, COLOR_INPUT_WELL,
    COLOR_PLACEHOLDER_GRAY, COLOR_SKY_SOFT, COLOR_SLATE_MUTED, COLOR_STATUS_GRAY,
    COLOR_SUCCESS_GREEN, COLOR_WARNING_AMBER,
};

use crate::helpers::{
    build_audio_output_options, build_spoken_language_options, compute_prompt_preview,
    effective_mic_duck_level, effective_mic_release_ms, effective_mic_threshold_db,
    format_active_stt_provider_badge, format_mic_gate_mode_option, format_silence_option,
    format_stt_threads_option, format_voice_response_summary, parse_silence_option,
    parse_stt_threads_option, parse_vocab_terms_input, persist_config_update,
    sorted_obs_input_names, MAX_TRANSCRIPT_ENTRIES, MIC_GATE_MODE_OPTIONS, SILENCE_MS_OPTIONS,
    WHISPER_THREAD_OPTIONS,
};

#[derive(Debug, Default)]
struct SttDownloadShared {
    active: bool,
    label: String,
    downloaded_bytes: i64,
    total_bytes: i64,
    status_text: String,
    done: bool,
    cancelled: bool,
    error: Option<String>,
}

/// Speech Recognition & Voice Detection settings view.
pub struct SpeechRecTabView {
    session: Arc<Session>,
    device_enumerator: Arc<dyn DeviceEnumerator>,
    gpu_enumerator: Option<GpuDeviceEnumerator>,
    stt_model_dir_override: Option<PathBuf>,

    // Enumerated device caches
    capture_devices: Vec<DeviceInfo>,
    gpu_devices: Vec<GpuDevice>,
    obs_input_options: Vec<String>,

    // Master & Whisper engine config state
    voice_detection_enabled: bool,
    model_family: String,
    compute_device: String,
    num_threads: i32,
    vad_threshold: f32,
    min_silence_ms: i32,

    // Spoken languages
    spoken_languages: Vec<String>,
    add_spoken_code: String,

    // Vocabulary & alias dictionary editor
    vocab_terms_text: String,
    auto_seed_chatters: bool,
    auto_seed_voice_commands: bool,
    rolling_prompt_context: bool,
    alias_spoken_input: String,
    alias_canonical_input: String,
    vocabulary_aliases: Vec<STTVocabularyAlias>,

    // Microphone input & gating
    mic_device_id: String,
    mic_device_name: String,
    mic_gate_mode: String,
    mic_threshold_db: f32,
    mic_duck_level: f32,
    mic_release_ms: i32,

    // Wake phrase settings
    wake_word: String,
    wake_window_sec: i32,
    wake_sound_enabled: bool,

    // Voice command response settings
    response_voice_id: String,
    response_speed: f32,
    response_pitch: f32,
    response_output_id: String,

    // OBS mute sync
    obs_mic_mute_sync_enabled: bool,
    obs_mic_mute_sync_input: String,

    // Remote STT status
    remote_connected: bool,
    remote_stt_available: bool,
    remote_stt_model: String,

    // Live telemetry
    mic_level_db: f32,
    mic_speaking: bool,
    stt_speaking: bool,
    stt_transcribing: bool,
    stt_error: String,
    transcript_feed: VecDeque<VoiceTranscriptEvent>,

    // Live STT/VAD download progress
    stt_download: Arc<Mutex<SttDownloadShared>>,
    stt_download_cancel: Option<tokio::sync::watch::Sender<bool>>,
}

impl SpeechRecTabView {
    pub fn new(session: Arc<Session>) -> Self {
        let recent = session.recent_voice_transcripts();
        let mut feed = VecDeque::with_capacity(MAX_TRANSCRIPT_ENTRIES);
        for ev in recent {
            if feed.len() >= MAX_TRANSCRIPT_ENTRIES {
                feed.pop_front();
            }
            feed.push_back(ev);
        }

        let mut view = Self {
            session,
            device_enumerator: Arc::new(NullDeviceEnumerator),
            gpu_enumerator: None,
            stt_model_dir_override: None,
            capture_devices: Vec::new(),
            gpu_devices: Vec::new(),
            obs_input_options: Vec::new(),
            voice_detection_enabled: false,
            model_family: DEFAULT_VOICE_SUBTITLE_MODEL.to_string(),
            compute_device: COMPUTE_DEVICE_AUTO.to_string(),
            num_threads: 0,
            vad_threshold: 0.50,
            min_silence_ms: 450,
            spoken_languages: vec!["en".to_string(), "tl".to_string()],
            add_spoken_code: "en".to_string(),
            vocab_terms_text: String::new(),
            auto_seed_chatters: true,
            auto_seed_voice_commands: true,
            rolling_prompt_context: false,
            alias_spoken_input: String::new(),
            alias_canonical_input: String::new(),
            vocabulary_aliases: Vec::new(),
            mic_device_id: String::new(),
            mic_device_name: String::new(),
            mic_gate_mode: MIC_GATE_MODE_OFF.to_string(),
            mic_threshold_db: -35.0,
            mic_duck_level: 0.20,
            mic_release_ms: 600,
            wake_word: String::new(),
            wake_window_sec: 6,
            wake_sound_enabled: true,
            response_voice_id: String::new(),
            response_speed: 1.0,
            response_pitch: 0.0,
            response_output_id: String::new(),
            obs_mic_mute_sync_enabled: false,
            obs_mic_mute_sync_input: String::new(),
            remote_connected: false,
            remote_stt_available: false,
            remote_stt_model: String::new(),
            mic_level_db: -60.0,
            mic_speaking: false,
            stt_speaking: false,
            stt_transcribing: false,
            stt_error: String::new(),
            transcript_feed: feed,
            stt_download: Arc::new(Mutex::new(SttDownloadShared::default())),
            stt_download_cancel: None,
        };
        view.sync_from_config();
        view
    }

    /// Injects a safe audio device enumerator (use `MockDeviceEnumerator` in tests).
    pub fn set_device_enumerator(&mut self, enumerator: Arc<dyn DeviceEnumerator>) {
        self.device_enumerator = enumerator;
        self.refresh_capture_devices();
    }

    /// Injects an explicit list of capture devices without querying OS audio APIs.
    pub fn set_capture_devices(&mut self, devices: Vec<DeviceInfo>) {
        self.capture_devices = devices;
    }

    /// Injects a Vulkan GPU enumerator (avoids spawning `towncrier-whisper` in tests).
    pub fn set_gpu_device_enumerator(&mut self, enumerator: Option<GpuDeviceEnumerator>) {
        self.gpu_enumerator = enumerator;
        self.refresh_gpu_devices();
    }

    /// Overrides the STT model directory checked for GGML/VAD installation status.
    pub fn set_stt_model_dir(&mut self, dir: impl Into<PathBuf>) {
        self.stt_model_dir_override = Some(dir.into());
    }

    /// Refreshes the cached microphone input list from the configured enumerator.
    pub fn refresh_capture_devices(&mut self) {
        if let Ok(devs) = self.device_enumerator.capture_devices() {
            self.capture_devices = devs;
        }
    }

    /// Refreshes the cached Vulkan GPU adapter list from the injected enumerator.
    pub fn refresh_gpu_devices(&mut self) {
        if let Some(ref f) = self.gpu_enumerator {
            if let Ok(devs) = f() {
                self.gpu_devices = devs;
            }
        }
    }

    /// Refreshes cached OBS input names from the currently connected OBS client snapshot.
    pub fn refresh_obs_inputs(&mut self) {
        if let Some(client) = self.session.obs_client() {
            if client.is_connected() {
                let snap = client.discovery_snapshot();
                self.obs_input_options = sorted_obs_input_names(&snap.inputs, true);
            }
        }
    }

    /// Returns the most recently received microphone signal level `(dbfs, speaking)`.
    pub fn mic_level(&self) -> (f32, bool) {
        (self.mic_level_db, self.mic_speaking)
    }

    /// Returns the most recently received STT state `(speaking, transcribing, err)`.
    pub fn stt_status(&self) -> (bool, bool, &str) {
        (self.stt_speaking, self.stt_transcribing, &self.stt_error)
    }

    /// Returns the bounded ring buffer of recent voice transcript events.
    pub fn transcript_feed(&self) -> &VecDeque<VoiceTranscriptEvent> {
        &self.transcript_feed
    }

    /// Clears the local live transcript feed ring buffer and session history.
    pub fn clear_transcript_feed(&mut self) {
        self.transcript_feed.clear();
        self.session.clear_recent_voice_transcripts();
    }

    /// Returns the current response voice pitch offset in semitones.
    pub fn response_pitch(&self) -> f32 {
        self.response_pitch
    }

    /// Returns the current response audio output ID (`""` = Global Default Output).
    pub fn response_output_id(&self) -> &str {
        &self.response_output_id
    }

    /// Synchronizes all editable fields from `Session::config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        let mut vs = cfg.voice_subtitles.clone();
        normalize_voice_subtitles_config(&mut vs);
        let mut vd = cfg.voice_detection.clone();
        normalize_voice_detection_config(&mut vd);

        let auto_seed_chatters = vs.effective_auto_seed_chatters();
        let auto_seed_voice_commands = vs.effective_auto_seed_voice_commands();
        self.voice_detection_enabled = cfg.effective_voice_detection_enabled();
        self.model_family = vs.model_family;
        self.compute_device = normalize_voice_subtitle_compute_device(&vs.compute_device);
        self.num_threads = vs.num_threads;
        self.vad_threshold = vs.vad_threshold;
        self.min_silence_ms = vs.min_silence_ms;
        self.spoken_languages = vs.spoken_languages;
        if !self.spoken_languages.is_empty()
            && !self
                .spoken_languages
                .iter()
                .any(|c| c == &self.add_spoken_code)
        {
            self.add_spoken_code = "en".to_string();
        }
        self.vocab_terms_text = vs.vocabulary_terms.join(", ");
        self.auto_seed_chatters = auto_seed_chatters;
        self.auto_seed_voice_commands = auto_seed_voice_commands;
        self.rolling_prompt_context = vs.rolling_prompt_context;
        self.vocabulary_aliases = vs.vocabulary_aliases;

        self.mic_device_id = cfg.audio.mic_device_id.clone();
        self.mic_device_name = cfg.audio.mic_device_name.clone();
        self.mic_gate_mode = normalize_mic_gate_mode(&cfg.audio.mic_gate_mode).to_string();
        self.mic_threshold_db = effective_mic_threshold_db(cfg.audio.mic_threshold_db);
        self.mic_duck_level = effective_mic_duck_level(cfg.audio.mic_duck_level);
        self.mic_release_ms = effective_mic_release_ms(cfg.audio.mic_release_ms);

        let wake_window_sec = vd.effective_wake_window_sec();
        let wake_sound_enabled = vd.effective_wake_sound_enabled();
        self.wake_word = vd.wake_word;
        self.wake_window_sec = wake_window_sec;
        self.wake_sound_enabled = wake_sound_enabled;
        self.response_voice_id = vd.response_voice_id;
        self.response_speed = if vd.response_speed <= 0.0 {
            1.0
        } else {
            vd.response_speed.clamp(0.5, 2.0)
        };
        self.response_pitch = clamp_pitch_semitones(vd.response_pitch);
        self.response_output_id = vd.response_output_id;

        self.obs_mic_mute_sync_enabled = cfg.effective_obs_mic_mute_sync_enabled();
        self.obs_mic_mute_sync_input = cfg.effective_obs_mic_mute_sync_input();
        self.refresh_obs_inputs();
    }

    /// Processes a live reactive [`UiEvent`] from `UiBus`.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::MicLevel { db, speaking } => {
                self.mic_level_db = db.clamp(-60.0, 0.0);
                self.mic_speaking = *speaking;
            }
            UiEvent::SttStatus {
                speaking,
                transcribing,
                err,
            } => {
                self.stt_speaking = *speaking;
                self.stt_transcribing = *transcribing;
                self.stt_error = err.trim().to_string();
            }
            UiEvent::VoiceTranscript(ev) => {
                if self.transcript_feed.len() >= MAX_TRANSCRIPT_ENTRIES {
                    self.transcript_feed.pop_front();
                }
                self.transcript_feed.push_back(ev.clone());
            }
            UiEvent::ConfigChanged => {
                self.sync_from_config();
            }
            UiEvent::RemoteStatus {
                connected, info, ..
            } => {
                self.remote_connected = *connected;
                self.remote_stt_available = info.capabilities.stt;
                self.remote_stt_model = info.stt_model.trim().to_string();
            }
            UiEvent::ObsStatus(_) => {
                self.refresh_obs_inputs();
            }
            _ => {}
        }
    }

    /// Computes the human-readable live STT status label and semantic badge tone.
    pub fn stt_status_indicator(&self) -> (String, BadgeTone) {
        if !self.stt_error.is_empty() {
            return (self.stt_error.clone(), BadgeTone::Rose);
        }
        let paused = self.session.is_voice_subtitles_paused();
        let obs_muted = self.session.is_obs_subtitles_muted();
        if self.stt_transcribing {
            let msg = if paused {
                "Transcribing • CC Paused"
            } else {
                "Transcribing & translating..."
            };
            return (msg.to_string(), BadgeTone::Amber);
        }
        if self.stt_speaking {
            let msg = if paused {
                "Voice Cmd Listening • CC Paused"
            } else {
                "Speaking detected..."
            };
            return (msg.to_string(), BadgeTone::Emerald);
        }
        if !self.voice_detection_enabled {
            return ("Voice Detection Disabled".to_string(), BadgeTone::Slate);
        }
        if paused {
            let msg = if obs_muted {
                "Subtitles Paused (OBS Muted)"
            } else {
                "Subtitles Paused (Bot)"
            };
            return (msg.to_string(), BadgeTone::Amber);
        }
        let dir = self.effective_stt_model_dir();
        if !dir.as_os_str().is_empty() && is_model_installed(&dir, &self.model_family) {
            let mut status = "Ready".to_string();
            let prov = format_active_stt_provider_badge(&self.session.active_stt_provider());
            if !prov.is_empty() {
                status.push_str(" • ");
                status.push_str(&prov);
            }
            let ms = self.session.last_stt_decode_ms();
            if ms > 0 {
                status.push_str(&format!(" • {ms} ms"));
            }
            return (status, BadgeTone::Emerald);
        }
        ("Model Not Installed".to_string(), BadgeTone::Slate)
    }

    /// Computes the human-readable live STT status label.
    pub fn stt_status_label(&self) -> String {
        self.stt_status_indicator().0
    }

    /// Computes the current OBS mic mute sync status description.
    pub fn obs_mute_status_text(&self) -> String {
        if !self.obs_mic_mute_sync_enabled {
            return "Disabled — TownCrier microphone follows manual mute only.".to_string();
        }
        if self.obs_mic_mute_sync_input.trim().is_empty() {
            return "Warning: Enabled — enter or select an OBS Audio Source above.".to_string();
        }
        let connected = self.session.obs_client().is_some_and(|c| c.is_connected());
        if !connected {
            return "OBS disconnected — defaulting to open mic (unless manually muted)."
                .to_string();
        }
        let input = self.obs_mic_mute_sync_input.trim();
        let mic_muted = self.session.is_mic_muted();
        let obs_muted = self.session.is_obs_mic_muted();
        match (mic_muted, obs_muted) {
            (true, true) => format!("TownCrier mic muted — following OBS \"{input}\""),
            (false, true) => format!("Manual unmute override active (OBS \"{input}\" is muted)"),
            (true, false) => format!("Manual mute active (OBS \"{input}\" is unmuted)"),
            (false, false) => format!("Following OBS \"{input}\" (unmuted)"),
        }
    }

    fn effective_stt_model_dir(&self) -> PathBuf {
        if let Some(ref ov) = self.stt_model_dir_override {
            return ov.clone();
        }
        let s = self.session.stt_model_dir();
        if !s.trim().is_empty() {
            return PathBuf::from(s);
        }
        PathBuf::new()
    }

    fn is_remote_stt_active(&self, cfg: &Config) -> bool {
        cfg.remote.enabled
            && cfg.remote.offload_stt
            && (!cfg.remote.endpoint_url.trim().is_empty() || self.remote_connected)
    }

    /// Renders the Speech Recognition & Voice Detection tab.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let cfg = self.session.config();
        let remote_stt = self.is_remote_stt_active(&cfg);

        ScrollArea::vertical()
            .id_salt("speech_rec_tab_scroll")
            .auto_shrink([false, false])
            .show(ui, |ui| {
                self.render_master_engine_card(ui, ctx, &cfg, remote_stt);
                ui.add_space(10.0);
                self.render_microphone_card(ui, ctx);
                ui.add_space(10.0);
                self.render_obs_mute_sync_card(ui, ctx);
                ui.add_space(10.0);
                self.render_wake_and_response_card(ui, ctx, &cfg);
                ui.add_space(10.0);
                self.render_languages_and_vocab_card(ui, ctx, &cfg);
                ui.add_space(10.0);
                self.render_transcript_feed_card(ui);
                ui.add_space(8.0);
            });
    }

    /// Starts an asynchronous download of `silero_vad.onnx` and reloads session STT config.
    fn start_vad_download(&mut self, target_dir: PathBuf, ctx: &mut UiContext) {
        {
            let mut st = self.stt_download.lock();
            if st.active {
                return;
            }
            st.active = true;
            st.label = "Silero VAD".into();
            st.downloaded_bytes = 0;
            st.total_bytes = 0;
            st.status_text = "Downloading Silero VAD...".into();
            st.done = false;
            st.cancelled = false;
            st.error = None;
        }
        let shared = Arc::clone(&self.stt_download);
        let session = Arc::clone(&self.session);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let res = ensure_vad_model(&target_dir).await;
            let mut st = shared.lock();
            match res {
                Ok(()) => {
                    st.done = true;
                    drop(st);
                    let _ = session.reload_config(&session.config());
                    bus.send(UiEvent::ConfigChanged);
                }
                Err(e) => {
                    st.error = Some(e.to_string());
                    st.done = true;
                }
            }
        });
    }

    /// Starts an asynchronous download of the selected Whisper GGML model + Silero VAD.
    fn start_stt_download(&mut self, target_dir: PathBuf, force: bool, ctx: &mut UiContext) {
        let family = self.model_family.clone();
        let label = model_spec_by_id(&family)
            .map(|s| s.display_name.to_string())
            .unwrap_or_else(|| family.clone());
        let (cancel_tx, cancel_rx) = tokio::sync::watch::channel(false);
        self.stt_download_cancel = Some(cancel_tx);
        {
            let mut st = self.stt_download.lock();
            st.active = true;
            st.label = label.clone();
            st.downloaded_bytes = 0;
            st.total_bytes = 0;
            st.status_text = format!("Connecting for {label}...");
            st.done = false;
            st.cancelled = false;
            st.error = None;
        }

        let shared = Arc::clone(&self.stt_download);
        let session = Arc::clone(&self.session);
        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let shared_prog = Arc::clone(&shared);
            let progress: DownloadProgressFunc = Arc::new(move |cur, total| {
                let mut st = shared_prog.lock();
                st.downloaded_bytes = cur.max(0);
                st.total_bytes = total.max(0);
                st.status_text = if total > 0 {
                    format!(
                        "{:.1} / {:.1} MB ({:.0}%)",
                        cur as f64 / (1024.0 * 1024.0),
                        total as f64 / (1024.0 * 1024.0),
                        (cur as f64 / total as f64 * 100.0).clamp(0.0, 100.0)
                    )
                } else {
                    format!("{:.1} MB", cur as f64 / (1024.0 * 1024.0))
                };
            });

            let res = if force {
                force_download_model_with_context(
                    Some(cancel_rx),
                    &target_dir,
                    &family,
                    Some(progress),
                )
                .await
            } else {
                download_model_with_context(Some(cancel_rx), &target_dir, &family, Some(progress))
                    .await
            };

            match res {
                Ok(()) => {
                    shared.lock().done = true;
                    let _ = session.reload_config(&session.config());
                    bus.send(UiEvent::ConfigChanged);
                }
                Err(tc_stt::SttError::Cancelled) => {
                    let mut st = shared.lock();
                    st.cancelled = true;
                    st.done = true;
                }
                Err(e) => {
                    let mut st = shared.lock();
                    st.error = Some(e.to_string());
                    st.done = true;
                }
            }
        });
    }

    fn render_master_engine_card(
        &mut self,
        ui: &mut Ui,
        ctx: &mut UiContext,
        cfg: &Config,
        remote_stt: bool,
    ) {
        let (status_text, status_tone) = self.stt_status_indicator();
        let session = Arc::clone(&self.session);

        section_card_with_header_right(
            ui,
            "Speech Recognition & Voice Detection",
            "100% local Silero VAD + Whisper engine shared by Subtitles and Bot Voice Commands",
            |ui| {
                badge_pill_small(ui, &status_text, status_tone);
            },
            |ui| {
                ui.horizontal(|ui| {
                    if toggle_switch(ui, &mut self.voice_detection_enabled).changed() {
                        let enabled = self.voice_detection_enabled;
                        persist_config_update(&session, ctx, |c| {
                            c.set_voice_detection_enabled(enabled);
                        });
                        ctx.set_status(if enabled {
                            "Voice Detection enabled."
                        } else {
                            "Voice Detection disabled (subtitles & voice commands paused)."
                        });
                    }
                    ui.label(
                        RichText::new(
                            "Enable Speech Recognition & Voice Detection (Master Switch)",
                        )
                        .strong()
                        .color(COLOR_CHROME_WHITE),
                    );
                    if remote_stt {
                        badge_pill_small(ui, "Remote", BadgeTone::Sky);
                    } else {
                        badge_pill_small(ui, "Local", BadgeTone::Emerald);
                    }
                });

                ui.add_space(6.0);
                subtle_divider(ui);
                ui.add_space(6.0);

                if remote_stt {
                    let host = cfg
                        .remote
                        .endpoint_url
                        .trim()
                        .trim_start_matches("http://")
                        .trim_start_matches("https://");
                    let host_lbl = if host.is_empty() {
                        "remote server"
                    } else {
                        host
                    };
                    let msg = if !self.remote_connected {
                        format!("Remote STT active ({host_lbl}) — waiting for server connection.")
                    } else if !self.remote_stt_available {
                        "Remote STT is unavailable on the connected worker.".to_string()
                    } else {
                        let m = if self.remote_stt_model.is_empty() {
                            "whisper_turbo"
                        } else {
                            &self.remote_stt_model
                        };
                        format!(
                            "Remote STT active ({host_lbl}): {} (managed by server).",
                            model_label_for_id(m)
                        )
                    };
                    callout_banner(ui, &msg, BadgeTone::Sky);
                    let vad_dir = self.effective_stt_model_dir();
                    let vad_target = if vad_dir.as_os_str().is_empty() {
                        default_stt_model_dir()
                    } else {
                        vad_dir
                    };
                    if !ctx.demo_mode && !cfg!(test) && !is_vad_installed(&vad_target) {
                        ui.add_space(4.0);
                        callout_banner(
                            ui,
                            "Silero VAD model is missing — download it (~2 MB) to enable voice activity detection with Remote STT.",
                            BadgeTone::Amber,
                        );
                        let dl_busy = self.stt_download.lock().active;
                        if ui
                            .add_enabled(!dl_busy, egui::Button::new("Download Silero VAD (~2 MB)"))
                            .clicked()
                        {
                            self.start_vad_download(vad_target, ctx);
                        }
                    }
                    ui.add_space(6.0);
                }

                let model_dir = self.effective_stt_model_dir();
                let ggml_installed = !model_dir.as_os_str().is_empty()
                    && is_ggml_model_installed(&model_dir, &self.model_family);
                let legacy_installed = !model_dir.as_os_str().is_empty()
                    && is_sherpa_model_installed(&model_dir, &self.model_family);

                subsection_header(ui, "Whisper Model & Compute");
                ui.add_space(4.0);

                form_row(ui, 175.0, "Whisper Model:", |ui| {
                    let selected_text = model_label_for_id(&self.model_family);
                    ui.add_enabled_ui(!remote_stt, |ui| {
                        egui::ComboBox::from_id_salt("stt_model_family_combo")
                            .selected_text(selected_text)
                            .width(380.0)
                            .show_ui(ui, |ui| {
                                for spec in all_model_specs() {
                                    if ui
                                        .selectable_value(
                                            &mut self.model_family,
                                            spec.id.to_string(),
                                            spec.label,
                                        )
                                        .changed()
                                    {
                                        let fam =
                                            normalize_voice_subtitle_model(&self.model_family)
                                                .to_string();
                                        self.model_family = fam.clone();
                                        persist_config_update(&session, ctx, |c| {
                                            c.voice_subtitles.model_family = fam.clone();
                                        });
                                        ctx.set_status(format!(
                                            "Offline STT model set to {}",
                                            model_label_for_id(&fam)
                                        ));
                                    }
                                }
                            });
                    });
                });

                if !remote_stt {
                    if let Some(spec) = model_spec_by_id(&self.model_family) {
                        if ggml_installed {
                            callout_banner(
                                ui,
                                &format!(
                                    "{} + Silero VAD installed (Vulkan GPU / iGPU / CPU ready, SHA-256 verified).",
                                    spec.display_name
                                ),
                                BadgeTone::Emerald,
                            );
                        } else if legacy_installed {
                            callout_banner(
                                ui,
                                &format!(
                                    "GPU / iGPU locked: Only legacy CPU-only weights are installed for {}. Upgrade (~{} MB) to unlock GPU/iGPU selection.",
                                    spec.display_name, spec.approx_size_mb
                                ),
                                BadgeTone::Amber,
                            );
                        } else {
                            callout_banner(
                                ui,
                                &format!(
                                    "Model not installed: GPU / iGPU selection is locked until {} (~{} MB) is downloaded.",
                                    spec.display_name, spec.approx_size_mb
                                ),
                                BadgeTone::Amber,
                            );
                        }
                    }

                    // Drain live STT download completion and render progress / action controls
                    let dl_snapshot = {
                        let mut st = self.stt_download.lock();
                        let finished = st
                            .done
                            .then(|| (st.cancelled, st.error.clone(), st.label.clone()));
                        if finished.is_some() {
                            st.active = false;
                            st.done = false;
                            st.cancelled = false;
                            st.error = None;
                        }
                        (
                            st.active,
                            st.label.clone(),
                            st.downloaded_bytes,
                            st.total_bytes,
                            st.status_text.clone(),
                            finished,
                        )
                    };
                    if let Some((cancelled, err, lbl)) = dl_snapshot.5 {
                        self.stt_download_cancel = None;
                        if cancelled {
                            ctx.toast_info("STT model download cancelled.");
                        } else if let Some(msg) = err {
                            ctx.toast_error(format!("{lbl} download failed: {msg}"));
                        } else {
                            ctx.toast_success(format!("{lbl} downloaded and verified!"));
                        }
                    }

                    if !ctx.demo_mode && !cfg!(test) {
                        ui.add_space(4.0);
                        if dl_snapshot.0 {
                            ui.ctx().request_repaint_after(Duration::from_millis(80));
                            let frac = if dl_snapshot.3 > 0 {
                                (dl_snapshot.2 as f32 / dl_snapshot.3 as f32).clamp(0.0, 1.0)
                            } else {
                                0.0
                            };
                            ui.horizontal(|ui| {
                                ui.add(
                                    egui::ProgressBar::new(frac)
                                        .desired_width(260.0)
                                        .animate(true),
                                );
                                ui.label(
                                    RichText::new(&dl_snapshot.4)
                                        .size(11.5)
                                        .color(COLOR_SLATE_MUTED),
                                );
                                if ui.small_button("Cancel").clicked() {
                                    if let Some(tx) = self.stt_download_cancel.as_ref() {
                                        let _ = tx.send(true);
                                    }
                                }
                            });
                        } else {
                            let target_dir = if model_dir.as_os_str().is_empty() {
                                default_stt_model_dir()
                            } else {
                                model_dir.clone()
                            };
                            ui.horizontal(|ui| {
                                if !ggml_installed {
                                    let btn_lbl = if legacy_installed {
                                        "Upgrade to GPU Model"
                                    } else {
                                        "Download Model"
                                    };
                                    if primary_button(ui, btn_lbl).clicked() {
                                        self.start_stt_download(target_dir.clone(), false, ctx);
                                    }
                                } else if ui.small_button("Re-download / Verify").clicked() {
                                    self.start_stt_download(target_dir.clone(), true, ctx);
                                }
                            });
                        }
                    }
                    ui.add_space(4.0);
                }

                form_row(ui, 175.0, "Compute Device:", |ui| {
                    let mut opts: Vec<(String, String)> = vec![
                        (
                            COMPUTE_DEVICE_AUTO.to_string(),
                            "Auto (Best Vulkan GPU / iGPU)".to_string(),
                        ),
                        (
                            COMPUTE_DEVICE_IGPU.to_string(),
                            "Integrated iGPU Only (Save Gaming GPU)".to_string(),
                        ),
                        (
                            COMPUTE_DEVICE_DGPU.to_string(),
                            "Discrete GPU Only (Fastest)".to_string(),
                        ),
                    ];
                    for dev in &self.gpu_devices {
                        let val = dev.config_value();
                        if !opts
                            .iter()
                            .any(|(existing, _)| existing.eq_ignore_ascii_case(&val))
                        {
                            opts.push((val, dev.ui_label()));
                        }
                    }
                    if self
                        .compute_device
                        .to_ascii_lowercase()
                        .starts_with("vulkan:")
                        && !opts
                            .iter()
                            .any(|(v, _)| v.eq_ignore_ascii_case(&self.compute_device))
                    {
                        let saved_name = self.compute_device["vulkan:".len()..].trim();
                        opts.push((
                            self.compute_device.clone(),
                            format!("{saved_name} (Saved GPU)"),
                        ));
                    }
                    opts.push((COMPUTE_DEVICE_CPU.to_string(), "CPU Only".to_string()));

                    let current_label = if remote_stt {
                        "Managed by Remote Server".to_string()
                    } else if !ggml_installed {
                        "CPU Only (Locked — Install GGML Model)".to_string()
                    } else {
                        opts.iter()
                            .find(|(v, _)| v.eq_ignore_ascii_case(&self.compute_device))
                            .map(|(_, l)| l.clone())
                            .unwrap_or_else(|| "Auto (Best Vulkan GPU / iGPU)".to_string())
                    };

                    let enabled = !remote_stt && ggml_installed;
                    ui.add_enabled_ui(enabled, |ui| {
                        egui::ComboBox::from_id_salt("stt_compute_device_combo")
                            .selected_text(current_label)
                            .width(300.0)
                            .show_ui(ui, |ui| {
                                for (val, label) in &opts {
                                    if ui
                                        .selectable_value(
                                            &mut self.compute_device,
                                            val.clone(),
                                            label,
                                        )
                                        .changed()
                                    {
                                        let dev_val = normalize_voice_subtitle_compute_device(val);
                                        self.compute_device = dev_val.clone();
                                        persist_config_update(&session, ctx, |c| {
                                            c.voice_subtitles.compute_device = dev_val.clone();
                                            c.voice_subtitles.use_gpu =
                                                dev_val != COMPUTE_DEVICE_CPU;
                                        });
                                        ctx.set_status(format!(
                                            "Whisper compute device set to {label}"
                                        ));
                                    }
                                }
                            });
                    });
                    if ui
                        .add_enabled(!remote_stt, egui::Button::new("Refresh"))
                        .clicked()
                    {
                        self.refresh_gpu_devices();
                        ctx.set_status("Refreshed Vulkan GPU / iGPU adapter list.");
                    }
                });

                form_row(ui, 175.0, "CPU Helper Threads:", |ui| {
                    let cur = format_stt_threads_option(self.num_threads);
                    egui::ComboBox::from_id_salt("stt_threads_combo")
                        .selected_text(cur)
                        .width(260.0)
                        .show_ui(ui, |ui| {
                            for opt in WHISPER_THREAD_OPTIONS {
                                let selected = cur == *opt;
                                if ui.selectable_label(selected, *opt).clicked() {
                                    let th = parse_stt_threads_option(opt);
                                    self.num_threads = th;
                                    persist_config_update(&session, ctx, |c| {
                                        c.voice_subtitles.num_threads = th;
                                    });
                                    ctx.set_status(format!(
                                        "Whisper CPU helper threads set to {opt}"
                                    ));
                                }
                            }
                        });
                });

                form_row(ui, 175.0, "Phrase End Pause:", |ui| {
                    let cur = format_silence_option(self.min_silence_ms);
                    egui::ComboBox::from_id_salt("stt_silence_combo")
                        .selected_text(cur)
                        .width(200.0)
                        .show_ui(ui, |ui| {
                            for opt in SILENCE_MS_OPTIONS {
                                if ui.selectable_label(cur == *opt, *opt).clicked() {
                                    let ms = parse_silence_option(opt);
                                    self.min_silence_ms = ms;
                                    persist_config_update(&session, ctx, |c| {
                                        c.voice_subtitles.min_silence_ms = ms;
                                    });
                                    ctx.set_status(format!("VAD phrase pause set to {ms} ms."));
                                }
                            }
                        });
                });

                form_row(ui, 175.0, "Silero VAD Sensitivity:", |ui| {
                    let resp = ui.add(
                        egui::Slider::new(&mut self.vad_threshold, 0.10..=0.95)
                            .step_by(0.05)
                            .fixed_decimals(2),
                    );
                    if resp.changed() || resp.drag_stopped() {
                        let v = self.vad_threshold;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_subtitles.vad_threshold = v;
                        });
                    }
                });

                ui.add_space(4.0);
                let sub_status = if cfg.effective_voice_subtitles_enabled() {
                    "On"
                } else if cfg.voice_subtitles.enabled && !self.voice_detection_enabled {
                    "Paused (Voice Detection Off)"
                } else {
                    "Off"
                };
                let active_cmds = cfg
                    .bot
                    .voice_commands
                    .iter()
                    .filter(|vc| {
                        vc.enabled
                            && !vc.phrase.trim().is_empty()
                            && !vc.action_id.trim().is_empty()
                    })
                    .count();
                ui.label(
                    RichText::new(format!(
                        "Active Voice Consumers: Voice Subtitles ({sub_status}) • Bot Voice Commands ({active_cmds} configured)"
                    ))
                    .size(12.0)
                    .color(COLOR_DISABLED_SLATE),
                );
            },
        );
    }

    fn render_microphone_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let session = Arc::clone(&self.session);
        let is_muted = session.is_mic_muted();
        let mic_speaking = self.mic_speaking;

        section_card_with_header_right(
            ui,
            "Microphone Input & Gating",
            "Select capture device, monitor live dBFS signal, and duck or pause TTS while speaking",
            |ui| {
                let (label, tone) = if is_muted {
                    ("Mic Muted", BadgeTone::Rose)
                } else if mic_speaking {
                    ("Speaking", BadgeTone::Emerald)
                } else {
                    ("Listening", BadgeTone::Sky)
                };
                badge_pill_small(ui, label, tone);
            },
            |ui| {
                form_row(ui, 175.0, "Microphone Device:", |ui| {
                    let selected_label = if self.mic_device_id.is_empty() {
                        "System Default Microphone".to_string()
                    } else if let Some(d) = self
                        .capture_devices
                        .iter()
                        .find(|d| d.id == self.mic_device_id)
                    {
                        if d.is_default {
                            format!("{} (Default)", d.name)
                        } else {
                            d.name.clone()
                        }
                    } else if !self.mic_device_name.is_empty() {
                        format!("{} (Saved)", self.mic_device_name)
                    } else {
                        self.mic_device_id.clone()
                    };

                    egui::ComboBox::from_id_salt("mic_input_device_combo")
                        .selected_text(selected_label)
                        .width(300.0)
                        .show_ui(ui, |ui| {
                            if ui
                                .selectable_label(
                                    self.mic_device_id.is_empty(),
                                    "System Default Microphone",
                                )
                                .clicked()
                            {
                                self.mic_device_id.clear();
                                self.mic_device_name.clear();
                                persist_config_update(&session, ctx, |c| {
                                    c.audio.mic_device_id.clear();
                                    c.audio.mic_device_name.clear();
                                });
                                ctx.set_status("Microphone set to System Default.");
                            }
                            for dev in &self.capture_devices {
                                let label = if dev.is_default {
                                    format!("{} (Default)", dev.name)
                                } else {
                                    dev.name.clone()
                                };
                                if ui
                                    .selectable_label(self.mic_device_id == dev.id, &label)
                                    .clicked()
                                {
                                    self.mic_device_id = dev.id.clone();
                                    self.mic_device_name = dev.name.clone();
                                    let id = dev.id.clone();
                                    let name = dev.name.clone();
                                    persist_config_update(&session, ctx, |c| {
                                        c.audio.mic_device_id = id.clone();
                                        c.audio.mic_device_name = name.clone();
                                    });
                                    ctx.set_status(format!("Microphone set to {}", dev.name));
                                }
                            }
                        });
                    if ui.button("Refresh").clicked() {
                        self.refresh_capture_devices();
                        ctx.set_status("Refreshed microphone input devices.");
                    }
                    let mute_btn_text = if is_muted { "Unmute Mic" } else { "Mute Mic" };
                    if ui.button(mute_btn_text).clicked() {
                        let now_muted = session.toggle_mic_muted();
                        ctx.set_status(if now_muted {
                            "TownCrier microphone muted."
                        } else {
                            "TownCrier microphone unmuted."
                        });
                    }
                });

                ui.add_space(4.0);
                form_row(ui, 175.0, "Live Signal Level:", |ui| {
                    ui.horizontal(|ui| {
                        ui.allocate_ui(egui::vec2(320.0, 18.0), |ui| {
                            vu_meter(
                                ui,
                                self.mic_level_db,
                                self.mic_threshold_db,
                                self.mic_speaking,
                            );
                        });
                        ui.label(
                            RichText::new(format!("{:.1} dBFS", self.mic_level_db))
                                .monospace()
                                .size(12.0)
                                .color(if self.mic_speaking {
                                    COLOR_SUCCESS_GREEN
                                } else {
                                    COLOR_SLATE_MUTED
                                }),
                        );
                    });
                });

                form_row(ui, 175.0, "VAD Threshold (dBFS):", |ui| {
                    let resp = ui.add(
                        egui::Slider::new(&mut self.mic_threshold_db, -60.0..=-5.0)
                            .step_by(0.5)
                            .suffix(" dB"),
                    );
                    if resp.changed() || resp.drag_stopped() {
                        let db = self.mic_threshold_db;
                        persist_config_update(&session, ctx, |c| {
                            c.audio.mic_threshold_db = db;
                        });
                    }
                });

                form_row(ui, 175.0, "Release Hold (ms):", |ui| {
                    let resp = ui.add(
                        egui::Slider::new(&mut self.mic_release_ms, 100..=3000)
                            .step_by(50.0)
                            .suffix(" ms"),
                    );
                    if resp.changed() || resp.drag_stopped() {
                        let ms = self.mic_release_ms;
                        persist_config_update(&session, ctx, |c| {
                            c.audio.mic_release_ms = ms;
                        });
                    }
                });

                form_row(ui, 175.0, "Mic-Gate Mode:", |ui| {
                    let cur_label = format_mic_gate_mode_option(&self.mic_gate_mode);
                    egui::ComboBox::from_id_salt("mic_gate_mode_combo")
                        .selected_text(cur_label)
                        .width(240.0)
                        .show_ui(ui, |ui| {
                            for (val, label) in MIC_GATE_MODE_OPTIONS {
                                if ui
                                    .selectable_label(self.mic_gate_mode == *val, *label)
                                    .clicked()
                                {
                                    self.mic_gate_mode = (*val).to_string();
                                    let mode = (*val).to_string();
                                    persist_config_update(&session, ctx, |c| {
                                        c.audio.mic_gate_mode = mode.clone();
                                    });
                                    ctx.set_status(format!("Mic-gate mode set to {label}."));
                                }
                            }
                        });
                });

                let duck_enabled = self.mic_gate_mode == MIC_GATE_MODE_DUCK;
                form_row(ui, 175.0, "Duck Attenuation:", |ui| {
                    ui.add_enabled_ui(duck_enabled, |ui| {
                        let resp = ui.add(
                            egui::Slider::new(&mut self.mic_duck_level, 0.0..=1.0)
                                .step_by(0.05)
                                .custom_formatter(|v, _| {
                                    format!("{}%", (v * 100.0).round() as i32)
                                }),
                        );
                        if resp.changed() || resp.drag_stopped() {
                            let lvl = self.mic_duck_level;
                            persist_config_update(&session, ctx, |c| {
                                c.audio.mic_duck_level = lvl;
                            });
                        }
                    });
                    if !duck_enabled {
                        ui.label(
                            RichText::new("(active in Duck mode)")
                                .size(11.5)
                                .color(COLOR_PLACEHOLDER_GRAY),
                        );
                    }
                });
            },
        );
    }

    fn render_obs_mute_sync_card(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let session = Arc::clone(&self.session);
        section_card(
            ui,
            "OBS Mic Mute Sync",
            "Mirror an OBS Studio audio input's mute state to suppress ducking and Live Subtitles while keeping wake commands active",
            |ui| {
                ui.horizontal(|ui| {
                    if toggle_switch(ui, &mut self.obs_mic_mute_sync_enabled).changed() {
                        let enabled = self.obs_mic_mute_sync_enabled;
                        let input = self.obs_mic_mute_sync_input.trim().to_string();
                        persist_config_update(&session, ctx, |c| {
                            c.audio.obs_mic_mute_sync_enabled = enabled;
                            if !input.is_empty() {
                                c.audio.obs_mic_mute_sync_input = input.clone();
                            }
                            c.voice_subtitles.obs_mute_sync_enabled = false;
                            c.voice_subtitles.obs_mute_sync_input.clear();
                        });
                        ctx.set_status(if enabled {
                            "OBS Mic Mute Sync enabled."
                        } else {
                            "OBS Mic Mute Sync disabled."
                        });
                    }
                    ui.label("Mute TownCrier microphone when OBS audio source is muted");
                });

                ui.add_space(4.0);
                form_row(ui, 175.0, "OBS Audio Input:", |ui| {
                    let resp = ui.add(
                        egui::TextEdit::singleline(&mut self.obs_mic_mute_sync_input)
                            .hint_text("e.g. Mic/Aux")
                            .desired_width(220.0),
                    );
                    let enter_pressed =
                        resp.lost_focus() && ui.input(|i| i.key_pressed(egui::Key::Enter));
                    if ui.button("Apply").clicked() || enter_pressed {
                        let clean = self.obs_mic_mute_sync_input.trim().to_string();
                        self.obs_mic_mute_sync_input = clean.clone();
                        persist_config_update(&session, ctx, |c| {
                            c.audio.obs_mic_mute_sync_input = clean.clone();
                            c.voice_subtitles.obs_mute_sync_input.clear();
                        });
                        ctx.set_status(if clean.is_empty() {
                            "OBS mute sync source cleared."
                        } else {
                            "OBS mute sync source saved."
                        });
                    }
                    if !self.obs_input_options.is_empty() {
                        egui::ComboBox::from_id_salt("obs_mute_input_picker")
                            .selected_text("Pick…")
                            .width(140.0)
                            .show_ui(ui, |ui| {
                                for name in self.obs_input_options.clone() {
                                    if ui
                                        .selectable_label(
                                            self.obs_mic_mute_sync_input == name,
                                            &name,
                                        )
                                        .clicked()
                                    {
                                        self.obs_mic_mute_sync_input = name.clone();
                                        persist_config_update(&session, ctx, |c| {
                                            c.audio.obs_mic_mute_sync_input = name.clone();
                                            c.voice_subtitles.obs_mute_sync_input.clear();
                                        });
                                    }
                                }
                            });
                    }
                    if ui.button("Refresh OBS").clicked() {
                        self.refresh_obs_inputs();
                        ctx.set_status("Refreshed OBS input list.");
                    }
                });

                ui.label(
                    RichText::new(self.obs_mute_status_text())
                        .size(12.0)
                        .color(COLOR_DISABLED_SLATE),
                );
            },
        );
    }

    fn render_wake_and_response_card(&mut self, ui: &mut Ui, ctx: &mut UiContext, cfg: &Config) {
        let session = Arc::clone(&self.session);
        let enabled_models = cfg.tts.effective_enabled_models();

        section_card(
            ui,
            "Wake Phrase & Voice Command Response",
            "Hands-free wake word, armed window, confirmation chime, and dedicated bot response voice/output",
            |ui| {
                subsection_header(ui, "Wake Phrase");
                ui.add_space(4.0);

                form_row(ui, 175.0, "Wake Phrase:", |ui| {
                    let resp = ui.add(
                        egui::TextEdit::singleline(&mut self.wake_word)
                            .hint_text("Optional (comma-separated, e.g. octothorpe, hey octo)")
                            .desired_width(280.0),
                    );
                    let enter_pressed =
                        resp.lost_focus() && ui.input(|i| i.key_pressed(egui::Key::Enter));
                    if ui.button("Apply").clicked() || enter_pressed {
                        let clean = self.wake_word.trim().to_string();
                        self.wake_word = clean.clone();
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.wake_word = clean.clone();
                            normalize_voice_detection_config(&mut c.voice_detection);
                        });
                        ctx.set_status(if clean.is_empty() {
                            "Wake phrase cleared (listening directly)."
                        } else {
                            "Wake phrase updated."
                        });
                    }
                    if ui.button("Clear").clicked() {
                        self.wake_word.clear();
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.wake_word.clear();
                        });
                        ctx.set_status("Wake phrase cleared.");
                    }
                });

                form_row(ui, 175.0, "Wake Window (sec):", |ui| {
                    let resp = ui.add(
                        egui::Slider::new(&mut self.wake_window_sec, 2..=30).suffix(" s"),
                    );
                    if resp.changed() || resp.drag_stopped() {
                        let sec = self.wake_window_sec.clamp(2, 30);
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.wake_window_sec = sec;
                            normalize_voice_detection_config(&mut c.voice_detection);
                        });
                    }
                });

                form_row(ui, 175.0, "Wake Chime:", |ui| {
                    if toggle_switch(ui, &mut self.wake_sound_enabled).changed() {
                        let on = self.wake_sound_enabled;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.set_wake_sound_enabled(on);
                        });
                        ctx.set_status(if on {
                            "Wake-phrase activation chime enabled."
                        } else {
                            "Wake-phrase activation chime disabled."
                        });
                    }
                    ui.label("Play beep when wake phrase arms");
                    if ui.button("Test Chime").clicked() {
                        let s = Arc::clone(&session);
                        ctx.spawn(async move {
                            let _ = s.play_wake_word_chime();
                        });
                    }
                });

                ui.add_space(6.0);
                subtle_divider(ui);
                ui.add_space(6.0);

                subsection_header(ui, "Voice Command Response Settings");
                ui.add_space(4.0);

                form_row(ui, 175.0, "Response Voice:", |ui| {
                    if voice_picker(
                        ui,
                        "vd_response_voice_picker",
                        &mut self.response_voice_id,
                        &enabled_models,
                        true,
                    ) {
                        let vid = self.response_voice_id.trim().to_string();
                        self.response_voice_id = vid.clone();
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.response_voice_id = vid.clone();
                            normalize_voice_detection_config(&mut c.voice_detection);
                        });
                        ctx.set_status(format!(
                            "Response voice set to {}",
                            format_voice_response_summary(
                                &self.response_voice_id,
                                self.response_speed,
                                self.response_pitch
                            )
                        ));
                    }
                    if ui.small_button("Default").clicked() {
                        self.response_voice_id.clear();
                        self.response_speed = 1.0;
                        self.response_pitch = 0.0;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.response_voice_id.clear();
                            c.voice_detection.response_speed = 0.0;
                            c.voice_detection.response_pitch = 0.0;
                        });
                        ctx.set_status("Response voice, speed, and pitch reset to default.");
                    }
                });

                form_row(ui, 175.0, "Response Speed:", |ui| {
                    let resp = ui.add(
                        egui::Slider::new(&mut self.response_speed, 0.5..=2.0)
                            .step_by(0.05)
                            .suffix("x"),
                    );
                    if resp.changed() || resp.drag_stopped() {
                        let speed = self.response_speed;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.response_speed = speed;
                            normalize_voice_detection_config(&mut c.voice_detection);
                        });
                    }
                    if ui.small_button("Reset").clicked() {
                        self.response_speed = 1.0;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.response_speed = 0.0;
                        });
                        ctx.set_status("Response speed reset to default (1.00x).");
                    }
                });

                form_row(ui, 175.0, "Response Pitch:", |ui| {
                    let resp = ui.add(
                        egui::Slider::new(
                            &mut self.response_pitch,
                            tc_config::MIN_PITCH_SEMITONES..=tc_config::MAX_PITCH_SEMITONES,
                        )
                        .step_by(0.5)
                        .suffix(" st"),
                    );
                    if resp.changed() || resp.drag_stopped() {
                        let pitch = clamp_pitch_semitones(self.response_pitch);
                        self.response_pitch = pitch;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.response_pitch = pitch;
                            normalize_voice_detection_config(&mut c.voice_detection);
                        });
                    }
                    if ui.small_button("Reset").clicked() {
                        self.response_pitch = 0.0;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_detection.response_pitch = 0.0;
                        });
                        ctx.set_status("Response pitch reset to 0.0 st.");
                    }
                });

                form_row(ui, 175.0, "Response Audio Output:", |ui| {
                    let options = build_audio_output_options(cfg, &self.response_output_id);
                    let current_label = options
                        .iter()
                        .find(|(id, _)| id.eq_ignore_ascii_case(&self.response_output_id))
                        .map(|(_, l)| l.clone())
                        .unwrap_or_else(|| "Global Default Output".to_string());
                    egui::ComboBox::from_id_salt("vd_response_output_combo")
                        .selected_text(current_label)
                        .width(260.0)
                        .show_ui(ui, |ui| {
                            for (id, label) in &options {
                                if ui
                                    .selectable_label(
                                        self.response_output_id.eq_ignore_ascii_case(id),
                                        label,
                                    )
                                    .clicked()
                                {
                                    self.response_output_id = id.clone();
                                    let out_id = id.clone();
                                    persist_config_update(&session, ctx, |c| {
                                        c.voice_detection.response_output_id = out_id.clone();
                                        normalize_voice_detection_config(&mut c.voice_detection);
                                    });
                                    ctx.set_status(format!("Response output set to {label}"));
                                }
                            }
                        });
                });

                let summary = format_voice_response_summary(
                    &self.response_voice_id,
                    self.response_speed,
                    self.response_pitch,
                );
                ui.label(
                    RichText::new(format!("Active Response Profile: {summary}"))
                        .size(12.0)
                        .color(COLOR_SKY_SOFT),
                );
            },
        );
    }

    fn render_languages_and_vocab_card(&mut self, ui: &mut Ui, ctx: &mut UiContext, cfg: &Config) {
        let session = Arc::clone(&self.session);
        let spoken_options = build_spoken_language_options();
        let mut open_subtitles_tab = false;

        section_card_with_header_right(
            ui,
            "Spoken Languages & Vocabulary Accuracy",
            "Languages Whisper listens for on microphone plus initial prompt terms and phonetic spelling aliases",
            |ui| {
                if ui.small_button("Subtitles Tab →").clicked() {
                    open_subtitles_tab = true;
                }
            },
            |ui| {
                subsection_header(ui, "Spoken Languages");
                ui.label(
                    RichText::new(
                        "1 language locks Whisper to it; 2+ enables per-phrase auto-detection.",
                    )
                    .size(12.0)
                    .color(COLOR_DISABLED_SLATE),
                );
                ui.add_space(4.0);

                form_row(ui, 175.0, "Add Spoken Language:", |ui| {
                    let cur_label = spoken_options
                        .iter()
                        .find(|(c, _)| c == &self.add_spoken_code)
                        .map(|(_, l)| l.as_str())
                        .unwrap_or("English (en)");
                    egui::ComboBox::from_id_salt("stt_add_spoken_lang_combo")
                        .selected_text(cur_label)
                        .width(240.0)
                        .show_ui(ui, |ui| {
                            for (code, label) in &spoken_options {
                                ui.selectable_value(&mut self.add_spoken_code, code.clone(), label);
                            }
                        });
                    if primary_button(ui, "Add").clicked() {
                        let code = self.add_spoken_code.clone();
                        if self.spoken_languages.iter().any(|c| c == &code) {
                            ctx.set_status(format!(
                                "{} is already in your Spoken Languages list.",
                                spoken_language_name(&code)
                            ));
                        } else {
                            self.spoken_languages.push(code.clone());
                            let list = self.spoken_languages.clone();
                            persist_config_update(&session, ctx, |c| {
                                c.voice_subtitles.spoken_languages = list.clone();
                                normalize_voice_subtitles_config(&mut c.voice_subtitles);
                            });
                            ctx.set_status(format!(
                                "Added spoken language: {}",
                                spoken_language_name(&code)
                            ));
                        }
                    }
                });

                let mut remove_lang: Option<String> = None;
                let can_remove = self.spoken_languages.len() > 1;
                ui.horizontal_wrapped(|ui| {
                    for code in &self.spoken_languages {
                        row_card(ui, |ui| {
                            ui.horizontal(|ui| {
                                badge_pill_small(ui, &language_badge(code), BadgeTone::Sky);
                                ui.label(
                                    RichText::new(spoken_language_name(code))
                                        .color(COLOR_CHROME_WHITE),
                                );
                                if ui
                                    .add_enabled(can_remove, egui::Button::new("✕").small())
                                    .clicked()
                                {
                                    remove_lang = Some(code.clone());
                                }
                            });
                        });
                    }
                });
                if let Some(code) = remove_lang {
                    self.spoken_languages.retain(|c| c != &code);
                    let list = self.spoken_languages.clone();
                    persist_config_update(&session, ctx, |c| {
                        c.voice_subtitles.spoken_languages = list.clone();
                        normalize_voice_subtitles_config(&mut c.voice_subtitles);
                    });
                    ctx.set_status(format!(
                        "Removed spoken language: {}",
                        spoken_language_name(&code)
                    ));
                }

                ui.add_space(6.0);
                subtle_divider(ui);
                ui.add_space(6.0);

                subsection_header(ui, "Whisper Vocabulary Bias (initial_prompt)");
                ui.label(
                    RichText::new(
                        "Hint Whisper toward channel names, usernames, acronyms, or game jargon (comma- or newline-separated).",
                    )
                    .size(12.0)
                    .color(COLOR_DISABLED_SLATE),
                );
                ui.add_space(4.0);

                ui.horizontal(|ui| {
                    ui.add(
                        egui::TextEdit::multiline(&mut self.vocab_terms_text)
                            .desired_rows(3)
                            .desired_width(480.0)
                            .hint_text("e.g. MrPoundsign, TownCrier, CrowdDJ, Proxmox, Bambuddy"),
                    );
                    ui.vertical(|ui| {
                        if primary_button(ui, "Apply").clicked() {
                            let parsed = parse_vocab_terms_input(&self.vocab_terms_text);
                            let mut saved_terms = Vec::new();
                            persist_config_update(&session, ctx, |c| {
                                c.voice_subtitles.vocabulary_terms = parsed;
                                normalize_voice_subtitles_config(&mut c.voice_subtitles);
                                saved_terms = c.voice_subtitles.vocabulary_terms.clone();
                            });
                            self.vocab_terms_text = saved_terms.join(", ");
                            ctx.set_status(format!(
                                "Saved {} Whisper vocabulary term(s).",
                                saved_terms.len()
                            ));
                        }
                        if ui.button("Clear").clicked() {
                            self.vocab_terms_text.clear();
                            persist_config_update(&session, ctx, |c| {
                                c.voice_subtitles.vocabulary_terms.clear();
                                normalize_voice_subtitles_config(&mut c.voice_subtitles);
                            });
                            ctx.set_status("Whisper custom vocabulary cleared.");
                        }
                    });
                });

                ui.horizontal_wrapped(|ui| {
                    if ui
                        .checkbox(
                            &mut self.auto_seed_chatters,
                            "Auto-include recent active chat usernames",
                        )
                        .changed()
                    {
                        let checked = self.auto_seed_chatters;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_subtitles.set_auto_seed_chatters(checked);
                            normalize_voice_subtitles_config(&mut c.voice_subtitles);
                        });
                    }
                    if ui
                        .checkbox(
                            &mut self.auto_seed_voice_commands,
                            "Auto-include wake phrases & bot voice commands",
                        )
                        .changed()
                    {
                        let checked = self.auto_seed_voice_commands;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_subtitles.set_auto_seed_voice_commands(checked);
                            normalize_voice_subtitles_config(&mut c.voice_subtitles);
                        });
                    }
                    if ui
                        .checkbox(
                            &mut self.rolling_prompt_context,
                            "Carry rolling speech context across short pauses",
                        )
                        .changed()
                    {
                        let checked = self.rolling_prompt_context;
                        persist_config_update(&session, ctx, |c| {
                            c.voice_subtitles.rolling_prompt_context = checked;
                            normalize_voice_subtitles_config(&mut c.voice_subtitles);
                        });
                    }
                });

                subgroup_box(ui, |ui| {
                    let preview = compute_prompt_preview(&session, cfg);
                    let text = if preview.is_empty() {
                        format!(
                            "Active prompt (0/{MAX_PROMPT_BYTES} bytes): None — add vocabulary terms or enable auto-seeding above."
                        )
                    } else {
                        format!(
                            "Active prompt ({}/{MAX_PROMPT_BYTES} bytes): {preview}",
                            preview.len()
                        )
                    };
                    ui.label(RichText::new(text).size(12.0).color(COLOR_SLATE_MUTED));
                });

                ui.add_space(6.0);
                subsection_header(ui, "Post-STT Spelling Corrections (Aliases)");
                ui.horizontal(|ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.alias_spoken_input)
                            .hint_text("Heard as (e.g. town cryer)")
                            .desired_width(200.0),
                    );
                    ui.label(RichText::new("→").strong().color(COLOR_SKY_SOFT));
                    let canon_resp = ui.add(
                        egui::TextEdit::singleline(&mut self.alias_canonical_input)
                            .hint_text("Correct to (e.g. TownCrier)")
                            .desired_width(200.0),
                    );
                    let submit =
                        canon_resp.lost_focus() && ui.input(|i| i.key_pressed(egui::Key::Enter));
                    if primary_button(ui, "Add Alias").clicked() || submit {
                        let spoken = self
                            .alias_spoken_input
                            .split_whitespace()
                            .collect::<Vec<_>>()
                            .join(" ");
                        let canon = self
                            .alias_canonical_input
                            .split_whitespace()
                            .collect::<Vec<_>>()
                            .join(" ");
                        if spoken.is_empty() || canon.is_empty() {
                            ctx.set_status(
                                "Enter both a heard phrase and its canonical spelling correction.",
                            );
                        } else {
                            let mut saved = Vec::new();
                            persist_config_update(&session, ctx, |c| {
                                normalize_voice_subtitles_config(&mut c.voice_subtitles);
                                if let Some(existing) = c
                                    .voice_subtitles
                                    .vocabulary_aliases
                                    .iter_mut()
                                    .find(|a| a.spoken.eq_ignore_ascii_case(&spoken))
                                {
                                    existing.canonical = canon.clone();
                                } else {
                                    c.voice_subtitles
                                        .vocabulary_aliases
                                        .push(STTVocabularyAlias {
                                            spoken: spoken.clone(),
                                            canonical: canon.clone(),
                                        });
                                }
                                normalize_voice_subtitles_config(&mut c.voice_subtitles);
                                saved = c.voice_subtitles.vocabulary_aliases.clone();
                            });
                            self.vocabulary_aliases = saved;
                            self.alias_spoken_input.clear();
                            self.alias_canonical_input.clear();
                            ctx.set_status(format!(
                                "Added spelling correction \"{spoken}\" → \"{canon}\"."
                            ));
                        }
                    }
                });

                let mut remove_alias: Option<String> = None;
                for alias in &self.vocabulary_aliases {
                    row_card(ui, |ui| {
                        ui.horizontal(|ui| {
                            ui.label(RichText::new(&alias.spoken).color(COLOR_SLATE_MUTED));
                            ui.label(RichText::new("→").strong().color(COLOR_SKY_SOFT));
                            ui.label(
                                RichText::new(&alias.canonical)
                                    .strong()
                                    .color(COLOR_CHROME_WHITE),
                            );
                            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                                if ui.small_button("Remove").clicked() {
                                    remove_alias = Some(alias.spoken.clone());
                                }
                            });
                        });
                    });
                }
                if let Some(spoken) = remove_alias {
                    let mut saved = Vec::new();
                    persist_config_update(&session, ctx, |c| {
                        normalize_voice_subtitles_config(&mut c.voice_subtitles);
                        c.voice_subtitles
                            .vocabulary_aliases
                            .retain(|a| !a.spoken.eq_ignore_ascii_case(&spoken));
                        saved = c.voice_subtitles.vocabulary_aliases.clone();
                    });
                    self.vocabulary_aliases = saved;
                    ctx.set_status(format!("Removed spelling correction \"{spoken}\"."));
                }
            },
        );
        if open_subtitles_tab {
            ctx.navigate(TopNavRequest::SettingsSection("Subtitles".to_string()));
        }
    }

    fn render_transcript_feed_card(&mut self, ui: &mut Ui) {
        let (status_text, status_tone) = self.stt_status_indicator();
        let mut clear_clicked = false;

        section_card_with_header_right(
            ui,
            "Live Transcript Feed",
            "Recent speech recognitions, wake-word states, and matched bot commands (bounded ring buffer)",
            |ui| {
                if ui.small_button("Clear").clicked() {
                    clear_clicked = true;
                }
                badge_pill(ui, &status_text, status_tone);
            },
            |ui| {
                if self.transcript_feed.is_empty() {
                    empty_state(
                        ui,
                        "Waiting for speech...",
                        "Speak into your microphone when Voice Detection is enabled to see live transcripts here.",
                    );
                } else {
                    Frame::NONE
                        .fill(COLOR_INPUT_WELL)
                        .stroke(Stroke::new(1.0, COLOR_CARD_BORDER))
                        .corner_radius(CornerRadius::same(8))
                        .inner_margin(Margin::symmetric(10, 8))
                        .show(ui, |ui| {
                            ScrollArea::vertical()
                                .id_salt("stt_transcript_feed_scroll")
                                .max_height(240.0)
                                .auto_shrink([false, true])
                                .show(ui, |ui| {
                                    for ev in self.transcript_feed.iter().rev() {
                                        row_card(ui, |ui| {
                                            ui.horizontal_wrapped(|ui| {
                                                ui.label(
                                                    RichText::new(
                                                        ev.timestamp.format("%H:%M:%S").to_string(),
                                                    )
                                                    .monospace()
                                                    .size(11.5)
                                                    .color(COLOR_PLACEHOLDER_GRAY),
                                                );
                                                if !ev.detected_lang.trim().is_empty() {
                                                    badge_pill_small(
                                                        ui,
                                                        &language_badge(&ev.detected_lang),
                                                        BadgeTone::Sky,
                                                    );
                                                }
                                                if !ev.wake_state.trim().is_empty() {
                                                    let tone = match ev.wake_state.as_str() {
                                                        "armed" | "same_utterance" => {
                                                            BadgeTone::Emerald
                                                        }
                                                        "armed_window" => BadgeTone::Sky,
                                                        "waiting" => BadgeTone::Amber,
                                                        _ => BadgeTone::Slate,
                                                    };
                                                    badge_pill_small(ui, &ev.wake_state, tone);
                                                }
                                                if ev.decode_ms > 0 {
                                                    ui.label(
                                                        RichText::new(format!("{} ms", ev.decode_ms))
                                                            .size(11.0)
                                                            .color(COLOR_STATUS_GRAY),
                                                    );
                                                }
                                            });
                                            ui.label(
                                                RichText::new(format!("\"{}\"", ev.raw_text))
                                                    .strong()
                                                    .color(COLOR_CHROME_WHITE),
                                            );
                                            if !ev.note.trim().is_empty() {
                                                ui.label(
                                                    RichText::new(&ev.note)
                                                        .size(11.5)
                                                        .color(COLOR_WARNING_AMBER),
                                                );
                                            }
                                            for m in &ev.matches {
                                                let lbl = if m.command_name.trim().is_empty() {
                                                    &m.phrase
                                                } else {
                                                    &m.command_name
                                                };
                                                let tone = if m.fired {
                                                    BadgeTone::Emerald
                                                } else {
                                                    BadgeTone::Slate
                                                };
                                                badge_pill_small(
                                                    ui,
                                                    &format!("Cmd: {lbl}"),
                                                    tone,
                                                );
                                            }
                                        });
                                        ui.add_space(4.0);
                                    }
                                });
                        });
                }
            },
        );

        if clear_clicked {
            self.clear_transcript_feed();
        }
    }
}
