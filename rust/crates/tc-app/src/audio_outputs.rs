//! Named secondary audio output lifecycle, fail-closed playback routing,
//! sound preset/file playback, and 3D HRTF spatial audio sweep test.
//!
//! Ported from Go `internal/app/audio_outputs.go`.

use std::collections::HashMap;
use std::f64::consts::PI;
use std::sync::atomic::Ordering;
use std::time::Duration;

use tc_audio::{
    load_alert_sound_file, prepare_spatial_pcm, synthesize_sound_preset, PlayOptions,
    SpatialOptions, SpatialPosition, ALERT_SAMPLE_RATE,
};
use tc_config::{normalize_spatial_audio_config, AudioOutputDef, Config};
use tc_queue::PlayerHandle;

use crate::session::{ExtraPlayerFactoryFn, Session};

/// Error message returned when Emergency Panic Mute interrupts a 3D sweep test.
pub const ERR_SPATIAL_SWEEP_INTERRUPTED: &str =
    "3D spatial sweep interrupted by Emergency Panic Mute";
/// Error message returned when speech is paused on the primary player before or during a 3D sweep test.
pub const ERR_SPATIAL_SWEEP_PAUSED: &str = "resume speech before running the 3D spatial sweep";

pub(crate) struct ManagedAudioOutput {
    pub device_id: String,
    pub player: PlayerHandle,
}

impl Session {
    /// Overrides the player constructor for named secondary audio outputs (for tests).
    pub fn set_extra_player_factory(&self, f: Option<ExtraPlayerFactoryFn>) {
        self.inner.extra_outputs.lock().factory = f;
    }

    pub(crate) fn resolve_output_player(&self, output_id: &str) -> Result<PlayerHandle, String> {
        let clean = output_id.trim();
        if clean.is_empty() {
            return self
                .player()
                .ok_or_else(|| "primary audio player unavailable".to_string());
        }
        if self.is_closed() {
            return Err("session is closed".to_string());
        }
        let cfg = self.config_snapshot();
        let def = cfg
            .audio
            .find_audio_output(clean)
            .ok_or_else(|| format!("audio output {clean:?} not found"))?;

        let (stale_player, factory) = {
            let mut ex = self.inner.extra_outputs.lock();
            if self.is_closed() {
                return Err("session is closed".to_string());
            }
            let mut stale = None;
            if let Some(existing) = ex.players.get(&def.id) {
                if existing.device_id == def.device_id {
                    existing.player.as_player().set_volume(def.volume);
                    return Ok(existing.player.clone());
                }
                stale = ex.players.remove(&def.id).map(|m| m.player);
            }
            (stale, ex.factory.clone())
        };

        if let Some(p) = stale_player {
            let _ = p.as_player().close();
        }

        let factory = factory.ok_or_else(|| {
            format!(
                "open audio output {:?}: no strict audio player factory configured",
                def.name
            )
        })?;
        let new_player = factory(&def.device_id)
            .map_err(|e| format!("open audio output {:?}: {e}", def.name))?;
        new_player.as_player().set_volume(def.volume);

        let (result_player, discard_player) = {
            let mut ex = self.inner.extra_outputs.lock();
            if self.is_closed() {
                drop(ex);
                let _ = new_player.as_player().close();
                return Err("session is closed".to_string());
            }
            if let Some(raced) = ex.players.get(&def.id) {
                if raced.device_id == def.device_id {
                    raced.player.as_player().set_volume(def.volume);
                    (raced.player.clone(), Some(new_player))
                } else {
                    let old = ex.players.insert(
                        def.id.clone(),
                        ManagedAudioOutput {
                            device_id: def.device_id.clone(),
                            player: new_player.clone(),
                        },
                    );
                    (new_player, old.map(|m| m.player))
                }
            } else {
                ex.players.insert(
                    def.id.clone(),
                    ManagedAudioOutput {
                        device_id: def.device_id.clone(),
                        player: new_player.clone(),
                    },
                );
                (new_player, None)
            }
        };

        if let Some(p) = discard_player {
            let _ = p.as_player().close();
        }
        Ok(result_player)
    }

    /// Reconciles open named secondary players with the latest `AudioConfig.outputs`.
    pub fn sync_audio_outputs(&self, cfg: &Config) {
        let by_id: HashMap<&str, &AudioOutputDef> = cfg
            .audio
            .outputs
            .iter()
            .map(|o| (o.id.as_str(), o))
            .collect();

        let mut to_close = Vec::new();
        {
            let mut ex = self.inner.extra_outputs.lock();
            let keys: Vec<String> = ex.players.keys().cloned().collect();
            for id in keys {
                match by_id.get(id.as_str()) {
                    Some(def) => {
                        let same_dev = ex
                            .players
                            .get(&id)
                            .is_some_and(|e| e.device_id == def.device_id);
                        if same_dev {
                            if let Some(entry) = ex.players.get(&id) {
                                entry.player.as_player().set_volume(def.volume);
                            }
                        } else if let Some(entry) = ex.players.remove(&id) {
                            to_close.push(entry.player);
                        }
                    }
                    None => {
                        if let Some(entry) = ex.players.remove(&id) {
                            to_close.push(entry.player);
                        }
                    }
                }
            }
        }
        for p in to_close {
            let _ = p.as_player().close();
        }
    }

    fn extra_players_snapshot(&self) -> Vec<PlayerHandle> {
        self.inner
            .extra_outputs
            .lock()
            .players
            .values()
            .map(|e| e.player.clone())
            .collect()
    }

    pub(crate) fn panic_extra_audio_outputs(&self) {
        for p in self.extra_players_snapshot() {
            p.as_player().panic_stop();
        }
    }

    pub(crate) fn reset_panic_extra_audio_outputs(&self) {
        for p in self.extra_players_snapshot() {
            p.as_player().reset_panic();
        }
    }

    pub(crate) fn close_extra_audio_outputs(&self) {
        let to_close: Vec<PlayerHandle> = {
            let mut ex = self.inner.extra_outputs.lock();
            ex.players.drain().map(|(_, m)| m.player).collect()
        };
        for p in to_close {
            let _ = p.as_player().close();
        }
    }

    /// Synthesizes a built-in alert/beep preset or decodes a `.wav`/`.mp3` file,
    /// scales volume, and routes playback to `output_id` (empty = primary Audio Output).
    pub async fn play_sound_with_options(
        &self,
        output_id: &str,
        preset_id: &str,
        path: &str,
        volume: f32,
        finish_before_continuing: bool,
    ) -> Result<f64, String> {
        if self.is_panicked() {
            return Ok(0.0);
        }
        let clean_preset = preset_id.trim();
        let clean_path = path.trim();

        let (samples, rate) = if !clean_preset.is_empty() {
            let s = synthesize_sound_preset(clean_preset, ALERT_SAMPLE_RATE)
                .ok_or_else(|| format!("unknown built-in sound preset {clean_preset:?}"))?;
            (s, ALERT_SAMPLE_RATE)
        } else if !clean_path.is_empty() {
            load_alert_sound_file(clean_path).map_err(|e| e.to_string())?
        } else {
            return Err("either sound preset or file path must be specified".to_string());
        };

        let duration_sec = if rate > 0 {
            samples.len() as f64 / rate as f64
        } else {
            0.0
        };
        let gain = if volume <= 0.0 { 1.0 } else { volume.min(2.0) };

        let clean_out = output_id.trim();
        let player = if clean_out.is_empty() {
            match self.player() {
                Some(p) => p,
                None => return Ok(duration_sec),
            }
        } else {
            self.resolve_output_player(clean_out)?
        };

        player
            .as_player()
            .play_with_options(
                &samples,
                rate,
                &PlayOptions {
                    gain,
                    pan: 0.0,
                    spatial: None,
                },
            )
            .map_err(|e| e.to_string())?;

        if finish_before_continuing && duration_sec > 0.0 {
            let wait_dur = Duration::from_secs_f64(duration_sec.min(300.0));
            if !wait_dur.is_zero() {
                tokio::time::sleep(wait_dur).await;
            }
        }
        Ok(duration_sec)
    }

    /// Plays a short test chime on a configured audio output ID (empty = primary output).
    pub async fn test_audio_output(&self, output_id: &str) -> Result<(), String> {
        self.play_sound_with_options(output_id, "gentle_chime", "", 1.0, false)
            .await
            .map(|_| ())
    }

    /// Plays sequential spatialized cues (Front Left -> Center -> Back Row Right -> Front Right)
    /// using the configured stage width and room ambience on the primary audio player.
    pub async fn test_spatial_audio_sweep(&self) -> Result<(), String> {
        if self.is_panicked() {
            return Err(ERR_SPATIAL_SWEEP_INTERRUPTED.to_string());
        }
        let player = self
            .player()
            .ok_or_else(|| "audio player unavailable".to_string())?;
        if player.as_player().is_paused() {
            return Err(ERR_SPATIAL_SWEEP_PAUSED.to_string());
        }

        let mut voice = "af_bella".to_string();
        let mut speed = 1.0f32;

        let cfg = self.config_snapshot();
        let spatial = normalize_spatial_audio_config(cfg.audio.spatial_audio.clone());
        let stage_width = spatial.stage_width_deg;
        let base_dist = spatial.distance_m;
        let ambience = spatial.room_ambience;
        if !cfg.global_chat_rules.default_voice.trim().is_empty() {
            voice = cfg.global_chat_rules.default_voice.trim().to_string();
        }
        if cfg.global_chat_rules.default_speed > 0.0 {
            speed = cfg.global_chat_rules.default_speed;
        }
        drop(cfg);

        let front_row_dist = (base_dist * 0.70).clamp(0.9, 6.0);
        let back_row_dist = (base_dist * 1.50).clamp(1.4, 7.5);

        let cues = [
            (
                "Front row, on your left.",
                SpatialPosition {
                    azimuth_deg: -stage_width * 0.85,
                    elevation_deg: -4.0,
                    distance_m: front_row_dist,
                },
            ),
            (
                "Center stage, right ahead.",
                SpatialPosition {
                    azimuth_deg: 0.0,
                    elevation_deg: 0.0,
                    distance_m: base_dist,
                },
            ),
            (
                "Further back, on your right.",
                SpatialPosition {
                    azimuth_deg: stage_width * 0.70,
                    elevation_deg: 14.0,
                    distance_m: back_row_dist,
                },
            ),
            (
                "Front row, on your right.",
                SpatialPosition {
                    azimuth_deg: stage_width * 0.85,
                    elevation_deg: -4.0,
                    distance_m: front_row_dist,
                },
            ),
        ];

        if self.is_panicked() {
            return Err(ERR_SPATIAL_SWEEP_INTERRUPTED.to_string());
        }
        let start_epoch = self.panic_epoch();
        let eng = self.engine();

        for (i, (text, pos)) in cues.iter().enumerate() {
            if self.is_panicked() || self.panic_epoch() != start_epoch {
                return Err(ERR_SPATIAL_SWEEP_INTERRUPTED.to_string());
            }
            if player.as_player().is_paused() {
                return Err(ERR_SPATIAL_SWEEP_PAUSED.to_string());
            }

            let mut samples = Vec::new();
            let mut sr = 24_000u32;
            if let Some(ref eh) = eng {
                if let Ok((synth_samples, synth_sr)) =
                    eh.as_engine().synthesize(text, &voice, speed)
                {
                    if !synth_samples.is_empty() {
                        if let Ok((prep_s, prep_sr)) =
                            prepare_spatial_pcm(&synth_samples, synth_sr as i32)
                        {
                            samples = prep_s.into_owned();
                            sr = prep_sr as u32;
                        }
                    }
                }
            }
            if samples.is_empty() {
                samples = synthesize_spatial_test_tone(sr as i32);
            }

            if self.is_panicked() || self.panic_epoch() != start_epoch {
                return Err(ERR_SPATIAL_SWEEP_INTERRUPTED.to_string());
            }
            if player.as_player().is_paused() {
                return Err(ERR_SPATIAL_SWEEP_PAUSED.to_string());
            }

            player
                .as_player()
                .play_with_options(
                    &samples,
                    sr as i32,
                    &PlayOptions {
                        gain: 1.0,
                        pan: 0.0,
                        spatial: Some(SpatialOptions {
                            position: *pos,
                            room_ambience: ambience,
                            gain: 1.0,
                        }),
                    },
                )
                .map_err(|e| e.to_string())?;

            if self.is_panicked() || self.panic_epoch() != start_epoch {
                return Err(ERR_SPATIAL_SWEEP_INTERRUPTED.to_string());
            }
            self.wait_player_sweep_cue(&player, start_epoch).await?;
            if i + 1 < cues.len() {
                tokio::time::sleep(Duration::from_millis(120)).await;
            }
        }
        let _ = self.inner.closed.load(Ordering::SeqCst);
        Ok(())
    }

    async fn wait_player_sweep_cue(
        &self,
        player: &PlayerHandle,
        start_epoch: u64,
    ) -> Result<(), String> {
        while player.as_player().is_playing() {
            if self.is_panicked() || self.panic_epoch() != start_epoch {
                return Err(ERR_SPATIAL_SWEEP_INTERRUPTED.to_string());
            }
            if player.as_player().is_paused() {
                return Err(ERR_SPATIAL_SWEEP_PAUSED.to_string());
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        if self.is_panicked() || self.panic_epoch() != start_epoch {
            return Err(ERR_SPATIAL_SWEEP_INTERRUPTED.to_string());
        }
        Ok(())
    }
}

pub(crate) fn synthesize_spatial_test_tone(sample_rate: i32) -> Vec<f32> {
    let sr = if sample_rate <= 0 {
        24_000
    } else {
        sample_rate
    };
    let n = (sr as usize) * 35 / 100; // 350ms
    let fade = (sr as usize / 50).max(1); // 20ms fade in/out
    let mut out = Vec::with_capacity(n);
    for i in 0..n {
        let t = i as f64 / sr as f64;
        let env = if i < fade {
            i as f64 / fade as f64
        } else if i >= n - fade {
            (n - 1 - i) as f64 / fade as f64
        } else {
            1.0
        };
        let sig = 0.22 * (2.0 * PI * 220.0 * t).sin()
            + 0.20 * (2.0 * PI * 440.0 * t).sin()
            + 0.16 * (2.0 * PI * 880.0 * t).sin()
            + 0.12 * (2.0 * PI * 1450.0 * t).sin()
            + 0.09 * (2.0 * PI * 2400.0 * t).sin()
            + 0.06 * (2.0 * PI * 3600.0 * t).sin();
        out.push((sig * env * 0.7) as f32);
    }
    out
}
