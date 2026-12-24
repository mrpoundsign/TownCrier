//! OS-native audio device enumeration, WASAPI playback, and microphone capture.
//!
//! Uses `cpal` on Windows (pure safe Rust, `#![forbid(unsafe_code)]`) and clean
//! headless fallbacks on non-Windows platforms so Linux/WSL builds and tests need
//! zero ALSA/PulseAudio system headers.

use crate::device::{DeviceEnumerator, DeviceInfo};
use crate::error::AudioError;

/// OS-native audio device enumerator backed by WASAPI (`cpal`) on Windows and empty lists
/// on non-Windows headless platforms.
#[derive(Debug, Default, Clone, Copy)]
pub struct SystemDeviceEnumerator;

#[cfg(target_os = "windows")]
impl DeviceEnumerator for SystemDeviceEnumerator {
    fn playback_devices(&self) -> Result<Vec<DeviceInfo>, AudioError> {
        use cpal::traits::{DeviceTrait, HostTrait};

        let host = cpal::default_host();
        let default_id = host
            .default_output_device()
            .and_then(|d| d.id().ok())
            .map(|id| id.to_string());
        let devices = host
            .output_devices()
            .map_err(|e| AudioError::Device(e.to_string()))?;

        let mut out = Vec::new();
        for dev in devices {
            let name = dev.to_string();
            let id = dev
                .id()
                .map(|i| i.to_string())
                .unwrap_or_else(|_| name.clone());
            let is_default = default_id.as_deref() == Some(id.as_str());
            out.push(DeviceInfo {
                id,
                name,
                is_default,
            });
        }
        Ok(out)
    }

    fn capture_devices(&self) -> Result<Vec<DeviceInfo>, AudioError> {
        use cpal::traits::{DeviceTrait, HostTrait};

        let host = cpal::default_host();
        let default_id = host
            .default_input_device()
            .and_then(|d| d.id().ok())
            .map(|id| id.to_string());
        let devices = host
            .input_devices()
            .map_err(|e| AudioError::Device(e.to_string()))?;

        let mut out = Vec::new();
        for dev in devices {
            let name = dev.to_string();
            let id = dev
                .id()
                .map(|i| i.to_string())
                .unwrap_or_else(|_| name.clone());
            let is_default = default_id.as_deref() == Some(id.as_str());
            out.push(DeviceInfo {
                id,
                name,
                is_default,
            });
        }
        Ok(out)
    }
}

#[cfg(not(target_os = "windows"))]
impl DeviceEnumerator for SystemDeviceEnumerator {
    fn playback_devices(&self) -> Result<Vec<DeviceInfo>, AudioError> {
        Ok(Vec::new())
    }

    fn capture_devices(&self) -> Result<Vec<DeviceInfo>, AudioError> {
        Ok(Vec::new())
    }
}

#[cfg(target_os = "windows")]
mod win_audio {
    use std::sync::mpsc;
    use std::sync::Arc;
    use std::thread::{self, JoinHandle};
    use std::time::SystemTime;

    use cpal::traits::{DeviceTrait, HostTrait, StreamTrait};
    use cpal::{SampleFormat, Stream, StreamConfig};
    use parking_lot::Mutex;

    use crate::capture::{CaptureMonitor, DEFAULT_CAPTURE_SAMPLE_RATE};
    use crate::error::AudioError;
    use crate::player::{
        DuckablePlayer, FallbackListener, PlayOptions, Player, SoftwarePlayer, StereoPlayer,
    };
    use crate::spatial::resample_pcm;

    enum OutputCmd {
        SwitchDevice {
            target_id: String,
            target_name: String,
            reply: mpsc::Sender<Result<String, AudioError>>,
        },
        Shutdown,
    }

    fn find_output_device(
        host: &cpal::Host,
        target_id: &str,
        target_name: &str,
    ) -> Option<cpal::Device> {
        let id_clean = target_id.trim();
        let name_clean = target_name.trim();
        if !id_clean.is_empty() || !name_clean.is_empty() {
            if let Ok(devs) = host.output_devices() {
                let mut name_match = None;
                for dev in devs {
                    let dev_name = dev.to_string();
                    let dev_id = dev.id().map(|i| i.to_string()).unwrap_or_default();
                    if !id_clean.is_empty() && dev_id.eq_ignore_ascii_case(id_clean) {
                        return Some(dev);
                    }
                    if name_match.is_none()
                        && ((!name_clean.is_empty() && dev_name.eq_ignore_ascii_case(name_clean))
                            || (!id_clean.is_empty() && dev_name.eq_ignore_ascii_case(id_clean)))
                    {
                        name_match = Some(dev);
                    }
                }
                if let Some(m) = name_match {
                    return Some(m);
                }
            }
        }
        host.default_output_device()
    }

    fn find_input_device(
        host: &cpal::Host,
        target_id: &str,
        target_name: &str,
    ) -> Option<cpal::Device> {
        let id_clean = target_id.trim();
        let name_clean = target_name.trim();
        if !id_clean.is_empty() || !name_clean.is_empty() {
            if let Ok(devs) = host.input_devices() {
                let mut name_match = None;
                for dev in devs {
                    let dev_name = dev.to_string();
                    let dev_id = dev.id().map(|i| i.to_string()).unwrap_or_default();
                    if !id_clean.is_empty() && dev_id.eq_ignore_ascii_case(id_clean) {
                        return Some(dev);
                    }
                    if name_match.is_none()
                        && ((!name_clean.is_empty() && dev_name.eq_ignore_ascii_case(name_clean))
                            || (!id_clean.is_empty() && dev_name.eq_ignore_ascii_case(id_clean)))
                    {
                        name_match = Some(dev);
                    }
                }
                if let Some(m) = name_match {
                    return Some(m);
                }
            }
        }
        host.default_input_device()
    }

    fn open_output_stream(
        inner: &Arc<SoftwarePlayer>,
        target_id: &str,
        target_name: &str,
    ) -> Result<(Stream, String), AudioError> {
        let host = cpal::default_host();
        let device = find_output_device(&host, target_id, target_name)
            .ok_or_else(|| AudioError::Device("no output audio device found".into()))?;
        let dev_name = device.to_string();
        let supported = device
            .default_output_config()
            .map_err(|e| AudioError::Device(e.to_string()))?;
        let sample_format = supported.sample_format();
        let cfg: StreamConfig = supported.into();
        let channels = cfg.channels as usize;
        inner.set_sample_rate(cfg.sample_rate);

        let err_inner = Arc::clone(inner);
        let err_fn = move |_err: cpal::Error| {
            err_inner.handle_unexpected_stop();
        };

        let stream = match sample_format {
            SampleFormat::F32 => {
                let p = Arc::clone(inner);
                device.build_output_stream(
                    cfg,
                    move |out: &mut [f32], _| {
                        p.render_frames(out, channels);
                    },
                    err_fn,
                    None,
                )
            }
            SampleFormat::I16 => {
                let p = Arc::clone(inner);
                let mut scratch = Vec::new();
                device.build_output_stream(
                    cfg,
                    move |out: &mut [i16], _| {
                        scratch.resize(out.len(), 0.0);
                        p.render_frames(&mut scratch, channels);
                        for (dst, &src) in out.iter_mut().zip(scratch.iter()) {
                            let s = src.clamp(-1.0, 1.0);
                            *dst = (s * i16::MAX as f32) as i16;
                        }
                    },
                    err_fn,
                    None,
                )
            }
            SampleFormat::U16 => {
                let p = Arc::clone(inner);
                let mut scratch = Vec::new();
                device.build_output_stream(
                    cfg,
                    move |out: &mut [u16], _| {
                        scratch.resize(out.len(), 0.0);
                        p.render_frames(&mut scratch, channels);
                        for (dst, &src) in out.iter_mut().zip(scratch.iter()) {
                            let s = src.clamp(-1.0, 1.0);
                            *dst = ((s * 0.5 + 0.5) * u16::MAX as f32) as u16;
                        }
                    },
                    err_fn,
                    None,
                )
            }
            other => {
                return Err(AudioError::Device(format!(
                    "unsupported output sample format: {other:?}"
                )));
            }
        }
        .map_err(|e| AudioError::Device(e.to_string()))?;

        stream
            .play()
            .map_err(|e| AudioError::Device(e.to_string()))?;
        Ok((stream, dev_name))
    }

    /// Real Windows WASAPI audio playback engine wrapping [`SoftwarePlayer`].
    ///
    /// Owns the `!Send` `cpal::Stream` on a dedicated `"tc-wasapi-audio"` OS thread.
    pub struct SystemAudioPlayer {
        inner: Arc<SoftwarePlayer>,
        cmd_tx: Mutex<Option<mpsc::Sender<OutputCmd>>>,
        thread: Mutex<Option<JoinHandle<()>>>,
        opened_name: Mutex<String>,
    }

    impl SystemAudioPlayer {
        /// Opens the requested playback device (matching by ID or friendly name),
        /// falling back to the system default output device when not found.
        pub fn open(device_id: &str, device_name: &str) -> Result<Arc<Self>, AudioError> {
            let inner = Arc::new(SoftwarePlayer::with_device(device_id, 48_000, false));
            let (cmd_tx, cmd_rx) = mpsc::channel::<OutputCmd>();
            let (init_tx, init_rx) = mpsc::channel::<Result<String, AudioError>>();
            let t_inner = Arc::clone(&inner);
            let t_id = device_id.to_string();
            let t_name = device_name.to_string();

            let handle = thread::Builder::new()
                .name("tc-wasapi-audio".into())
                .spawn(move || {
                    let mut active_stream = match open_output_stream(&t_inner, &t_id, &t_name) {
                        Ok((stream, name)) => {
                            let _ = init_tx.send(Ok(name));
                            Some(stream)
                        }
                        Err(err) => {
                            let _ = init_tx.send(Err(err));
                            return;
                        }
                    };

                    while let Ok(cmd) = cmd_rx.recv() {
                        match cmd {
                            OutputCmd::SwitchDevice {
                                target_id,
                                target_name,
                                reply,
                            } => {
                                t_inner.set_intentional_stop(true);
                                drop(active_stream.take());
                                t_inner.set_intentional_stop(false);
                                match open_output_stream(&t_inner, &target_id, &target_name) {
                                    Ok((stream, name)) => {
                                        active_stream = Some(stream);
                                        t_inner.set_device_stopped(false);
                                        let _ = reply.send(Ok(name));
                                    }
                                    Err(err) => {
                                        let _ = reply.send(Err(err));
                                    }
                                }
                            }
                            OutputCmd::Shutdown => {
                                t_inner.set_intentional_stop(true);
                                drop(active_stream.take());
                                break;
                            }
                        }
                    }
                })
                .map_err(|e| AudioError::Device(format!("spawn audio thread: {e}")))?;

            let opened = init_rx
                .recv()
                .map_err(|_| AudioError::Device("audio thread exited during startup".into()))??;

            Ok(Arc::new(Self {
                inner,
                cmd_tx: Mutex::new(Some(cmd_tx)),
                thread: Mutex::new(Some(handle)),
                opened_name: Mutex::new(opened),
            }))
        }

        /// Returns the friendly name of the currently opened output device.
        pub fn opened_device_name(&self) -> String {
            self.opened_name.lock().clone()
        }
    }

    impl Drop for SystemAudioPlayer {
        fn drop(&mut self) {
            if let Some(tx) = self.cmd_tx.lock().take() {
                let _ = tx.send(OutputCmd::Shutdown);
            }
            if let Some(h) = self.thread.lock().take() {
                let _ = h.join();
            }
        }
    }

    impl Player for SystemAudioPlayer {
        fn play(&self, samples: &[f32], sample_rate: i32) -> Result<(), AudioError> {
            self.inner.play(samples, sample_rate)
        }

        fn play_with_options(
            &self,
            samples: &[f32],
            sample_rate: i32,
            opts: &PlayOptions,
        ) -> Result<(), AudioError> {
            self.inner.play_with_options(samples, sample_rate, opts)
        }

        fn pause(&self) {
            self.inner.pause();
        }

        fn resume(&self) {
            self.inner.resume();
        }

        fn resume_from_sentence_start(&self) {
            self.inner.resume_from_sentence_start();
        }

        fn rewind_sentence(&self) {
            self.inner.rewind_sentence();
        }

        fn is_paused(&self) -> bool {
            self.inner.is_paused()
        }

        fn mark_sentence_boundary(&self) {
            self.inner.mark_sentence_boundary();
        }

        fn stop(&self) {
            self.inner.stop();
        }

        fn panic_stop(&self) {
            self.inner.panic_stop();
        }

        fn reset_panic(&self) {
            self.inner.reset_panic();
        }

        fn switch_device(&self, target_device_id_hex: &str) -> Result<(), AudioError> {
            let tx = self.cmd_tx.lock().clone().ok_or(AudioError::DeviceClosed)?;
            let (reply_tx, reply_rx) = mpsc::channel();
            tx.send(OutputCmd::SwitchDevice {
                target_id: target_device_id_hex.to_string(),
                target_name: target_device_id_hex.to_string(),
                reply: reply_tx,
            })
            .map_err(|_| AudioError::DeviceClosed)?;
            let new_name = reply_rx.recv().map_err(|_| AudioError::DeviceClosed)??;
            *self.opened_name.lock() = new_name;
            let _ = self.inner.switch_device(target_device_id_hex);
            Ok(())
        }

        fn set_volume(&self, vol: f32) {
            self.inner.set_volume(vol);
        }

        fn volume(&self) -> f32 {
            self.inner.volume()
        }

        fn is_playing(&self) -> bool {
            self.inner.is_playing()
        }

        fn close(&self) -> Result<(), AudioError> {
            if let Some(tx) = self.cmd_tx.lock().take() {
                let _ = tx.send(OutputCmd::Shutdown);
            }
            if let Some(h) = self.thread.lock().take() {
                let _ = h.join();
            }
            self.inner.close()
        }

        fn set_fallback_listener(&self, listener: Option<FallbackListener>) {
            self.inner.set_fallback_listener(listener);
        }
    }

    impl DuckablePlayer for SystemAudioPlayer {
        fn set_duck_multiplier(&self, mult: f32) {
            self.inner.set_duck_multiplier(mult);
        }

        fn duck_multiplier(&self) -> f32 {
            self.inner.duck_multiplier()
        }
    }

    impl StereoPlayer for SystemAudioPlayer {
        fn play_stereo(
            &self,
            interleaved_stereo: &[f32],
            sample_rate: i32,
        ) -> Result<(), AudioError> {
            self.inner.play_stereo(interleaved_stereo, sample_rate)
        }
    }

    enum CaptureCmd {
        SwitchDevice {
            target_id: String,
            target_name: String,
            reply: mpsc::Sender<Result<String, AudioError>>,
        },
        Shutdown,
    }

    fn mix_to_mono_and_feed(
        monitor: &CaptureMonitor,
        mono: &[f32],
        sample_rate: u32,
        scratch_resampled: &mut Vec<f32>,
    ) {
        if mono.is_empty() {
            return;
        }
        let samples = if sample_rate != DEFAULT_CAPTURE_SAMPLE_RATE && sample_rate > 0 {
            *scratch_resampled =
                resample_pcm(mono, sample_rate as i32, DEFAULT_CAPTURE_SAMPLE_RATE as i32);
            scratch_resampled.as_slice()
        } else {
            mono
        };
        monitor.process_samples(samples, SystemTime::now());
    }

    fn open_input_stream(
        monitor: &Arc<CaptureMonitor>,
        target_id: &str,
        target_name: &str,
    ) -> Result<(Stream, String), AudioError> {
        let host = cpal::default_host();
        let device = find_input_device(&host, target_id, target_name)
            .ok_or_else(|| AudioError::Device("no input audio device found".into()))?;
        let dev_name = device.to_string();
        let supported = device
            .default_input_config()
            .map_err(|e| AudioError::Device(e.to_string()))?;
        let sample_format = supported.sample_format();
        let cfg: StreamConfig = supported.into();
        let channels = cfg.channels.max(1) as usize;
        let sample_rate = cfg.sample_rate;

        let err_fn = |_err: cpal::Error| {};
        let stream = match sample_format {
            SampleFormat::F32 => {
                let mon = Arc::clone(monitor);
                let mut mono = Vec::new();
                let mut resampled = Vec::new();
                device.build_input_stream(
                    cfg,
                    move |data: &[f32], _| {
                        mono.clear();
                        let frames = data.len() / channels;
                        mono.reserve(frames);
                        for f in 0..frames {
                            let mut sum = 0.0_f32;
                            for c in 0..channels {
                                sum += data[f * channels + c];
                            }
                            mono.push(sum / channels as f32);
                        }
                        mix_to_mono_and_feed(&mon, &mono, sample_rate, &mut resampled);
                    },
                    err_fn,
                    None,
                )
            }
            SampleFormat::I16 => {
                let mon = Arc::clone(monitor);
                let mut mono = Vec::new();
                let mut resampled = Vec::new();
                device.build_input_stream(
                    cfg,
                    move |data: &[i16], _| {
                        mono.clear();
                        let frames = data.len() / channels;
                        mono.reserve(frames);
                        for f in 0..frames {
                            let mut sum = 0.0_f32;
                            for c in 0..channels {
                                sum += data[f * channels + c] as f32 / i16::MAX as f32;
                            }
                            mono.push(sum / channels as f32);
                        }
                        mix_to_mono_and_feed(&mon, &mono, sample_rate, &mut resampled);
                    },
                    err_fn,
                    None,
                )
            }
            SampleFormat::U16 => {
                let mon = Arc::clone(monitor);
                let mut mono = Vec::new();
                let mut resampled = Vec::new();
                device.build_input_stream(
                    cfg,
                    move |data: &[u16], _| {
                        mono.clear();
                        let frames = data.len() / channels;
                        mono.reserve(frames);
                        for f in 0..frames {
                            let mut sum = 0.0_f32;
                            for c in 0..channels {
                                sum +=
                                    (data[f * channels + c] as f32 / u16::MAX as f32) * 2.0 - 1.0;
                            }
                            mono.push(sum / channels as f32);
                        }
                        mix_to_mono_and_feed(&mon, &mono, sample_rate, &mut resampled);
                    },
                    err_fn,
                    None,
                )
            }
            other => {
                return Err(AudioError::Device(format!(
                    "unsupported input sample format: {other:?}"
                )));
            }
        }
        .map_err(|e| AudioError::Device(e.to_string()))?;

        stream
            .play()
            .map_err(|e| AudioError::Device(e.to_string()))?;
        Ok((stream, dev_name))
    }

    /// Real Windows WASAPI microphone capture bridge feeding a [`CaptureMonitor`] at 16 kHz mono.
    pub struct SystemAudioCapture {
        cmd_tx: Mutex<Option<mpsc::Sender<CaptureCmd>>>,
        thread: Mutex<Option<JoinHandle<()>>>,
        opened_name: Mutex<String>,
    }

    impl SystemAudioCapture {
        /// Opens the requested input device and streams mono 16 kHz audio into `monitor`.
        pub fn open(
            monitor: Arc<CaptureMonitor>,
            device_id: &str,
            device_name: &str,
        ) -> Result<Self, AudioError> {
            let (cmd_tx, cmd_rx) = mpsc::channel::<CaptureCmd>();
            let (init_tx, init_rx) = mpsc::channel::<Result<String, AudioError>>();
            let t_id = device_id.to_string();
            let t_name = device_name.to_string();

            let handle = thread::Builder::new()
                .name("tc-wasapi-capture".into())
                .spawn(move || {
                    let mut active_stream = match open_input_stream(&monitor, &t_id, &t_name) {
                        Ok((stream, name)) => {
                            let _ = init_tx.send(Ok(name));
                            Some(stream)
                        }
                        Err(err) => {
                            let _ = init_tx.send(Err(err));
                            return;
                        }
                    };

                    while let Ok(cmd) = cmd_rx.recv() {
                        match cmd {
                            CaptureCmd::SwitchDevice {
                                target_id,
                                target_name,
                                reply,
                            } => {
                                drop(active_stream.take());
                                match open_input_stream(&monitor, &target_id, &target_name) {
                                    Ok((stream, name)) => {
                                        active_stream = Some(stream);
                                        let _ = reply.send(Ok(name));
                                    }
                                    Err(err) => {
                                        let _ = reply.send(Err(err));
                                    }
                                }
                            }
                            CaptureCmd::Shutdown => {
                                drop(active_stream.take());
                                break;
                            }
                        }
                    }
                })
                .map_err(|e| AudioError::Device(format!("spawn capture thread: {e}")))?;

            let opened = init_rx
                .recv()
                .map_err(|_| AudioError::Device("capture thread exited during startup".into()))??;

            Ok(Self {
                cmd_tx: Mutex::new(Some(cmd_tx)),
                thread: Mutex::new(Some(handle)),
                opened_name: Mutex::new(opened),
            })
        }

        /// Returns the friendly name of the currently opened input device.
        pub fn opened_device_name(&self) -> String {
            self.opened_name.lock().clone()
        }

        /// Switches the active microphone capture device.
        pub fn switch_device(
            &self,
            device_id: &str,
            device_name: &str,
        ) -> Result<String, AudioError> {
            let tx = self.cmd_tx.lock().clone().ok_or(AudioError::DeviceClosed)?;
            let (reply_tx, reply_rx) = mpsc::channel();
            tx.send(CaptureCmd::SwitchDevice {
                target_id: device_id.to_string(),
                target_name: device_name.to_string(),
                reply: reply_tx,
            })
            .map_err(|_| AudioError::DeviceClosed)?;
            let name = reply_rx.recv().map_err(|_| AudioError::DeviceClosed)??;
            *self.opened_name.lock() = name.clone();
            Ok(name)
        }

        /// Stops capture and joins the background audio thread.
        pub fn close(&self) {
            if let Some(tx) = self.cmd_tx.lock().take() {
                let _ = tx.send(CaptureCmd::Shutdown);
            }
            if let Some(h) = self.thread.lock().take() {
                let _ = h.join();
            }
        }
    }

    impl Drop for SystemAudioCapture {
        fn drop(&mut self) {
            self.close();
        }
    }
}

#[cfg(not(target_os = "windows"))]
mod headless_audio {
    use std::sync::Arc;

    use crate::capture::CaptureMonitor;
    use crate::error::AudioError;
    use crate::player::{
        DuckablePlayer, FallbackListener, PlayOptions, Player, SoftwarePlayer, StereoPlayer,
    };

    /// Headless non-Windows wrapper over [`SoftwarePlayer`].
    pub struct SystemAudioPlayer {
        inner: Arc<SoftwarePlayer>,
    }

    impl SystemAudioPlayer {
        pub fn open(device_id: &str, _device_name: &str) -> Result<Arc<Self>, AudioError> {
            Ok(Arc::new(Self {
                inner: Arc::new(SoftwarePlayer::with_device(device_id, 48_000, false)),
            }))
        }

        pub fn opened_device_name(&self) -> String {
            "Headless Software Output".to_string()
        }
    }

    impl Player for SystemAudioPlayer {
        fn play(&self, samples: &[f32], sample_rate: i32) -> Result<(), AudioError> {
            self.inner.play(samples, sample_rate)
        }

        fn play_with_options(
            &self,
            samples: &[f32],
            sample_rate: i32,
            opts: &PlayOptions,
        ) -> Result<(), AudioError> {
            self.inner.play_with_options(samples, sample_rate, opts)
        }

        fn pause(&self) {
            self.inner.pause();
        }

        fn resume(&self) {
            self.inner.resume();
        }

        fn resume_from_sentence_start(&self) {
            self.inner.resume_from_sentence_start();
        }

        fn rewind_sentence(&self) {
            self.inner.rewind_sentence();
        }

        fn is_paused(&self) -> bool {
            self.inner.is_paused()
        }

        fn mark_sentence_boundary(&self) {
            self.inner.mark_sentence_boundary();
        }

        fn stop(&self) {
            self.inner.stop();
        }

        fn panic_stop(&self) {
            self.inner.panic_stop();
        }

        fn reset_panic(&self) {
            self.inner.reset_panic();
        }

        fn switch_device(&self, target_device_id_hex: &str) -> Result<(), AudioError> {
            self.inner.switch_device(target_device_id_hex)
        }

        fn set_volume(&self, vol: f32) {
            self.inner.set_volume(vol);
        }

        fn volume(&self) -> f32 {
            self.inner.volume()
        }

        fn is_playing(&self) -> bool {
            self.inner.is_playing()
        }

        fn close(&self) -> Result<(), AudioError> {
            self.inner.close()
        }

        fn set_fallback_listener(&self, listener: Option<FallbackListener>) {
            self.inner.set_fallback_listener(listener);
        }
    }

    impl DuckablePlayer for SystemAudioPlayer {
        fn set_duck_multiplier(&self, mult: f32) {
            self.inner.set_duck_multiplier(mult);
        }

        fn duck_multiplier(&self) -> f32 {
            self.inner.duck_multiplier()
        }
    }

    impl StereoPlayer for SystemAudioPlayer {
        fn play_stereo(
            &self,
            interleaved_stereo: &[f32],
            sample_rate: i32,
        ) -> Result<(), AudioError> {
            self.inner.play_stereo(interleaved_stereo, sample_rate)
        }
    }

    /// Headless non-Windows microphone capture stub.
    pub struct SystemAudioCapture;

    impl SystemAudioCapture {
        pub fn open(
            _monitor: Arc<CaptureMonitor>,
            _device_id: &str,
            _device_name: &str,
        ) -> Result<Self, AudioError> {
            Ok(Self)
        }

        pub fn opened_device_name(&self) -> String {
            "Headless Capture".to_string()
        }

        pub fn switch_device(
            &self,
            _device_id: &str,
            _device_name: &str,
        ) -> Result<String, AudioError> {
            Ok(self.opened_device_name())
        }

        pub fn close(&self) {}
    }
}

#[cfg(target_os = "windows")]
pub use win_audio::{SystemAudioCapture, SystemAudioPlayer};

#[cfg(not(target_os = "windows"))]
pub use headless_audio::{SystemAudioCapture, SystemAudioPlayer};
