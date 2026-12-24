//! Obsidian Slate card rendering helpers for `DashboardView`.

use egui::{Align, Layout, RichText, ScrollArea, Ui};
use tc_config::{normalize_tts_output_mode, MAX_PITCH_SEMITONES, MIN_PITCH_SEMITONES};
use tc_tts::voice_display_name;
use tc_ui_kit::{
    badge_pill, badge_pill_small, callout_banner, danger_button, empty_state, form_row,
    metric_tile, platform_color, platform_connection_badge, platform_display_name, primary_button,
    row_card, section_card, section_card_with_header_right, subgroup_box, toggle_switch,
    voice_picker, vu_meter, BadgeTone, TopNavRequest, UiContext, UiEvent, COLOR_CHROME_WHITE,
    COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
};

use crate::types::{
    format_pitch_label, format_tts_mode_status_summary, format_tts_output_mode_label,
    parse_tts_output_mode_label, tts_mode_status_tone, HeldMessageView, TTS_OUTPUT_MODE_OPTIONS,
};
use crate::DashboardView;

/// Top strip: clickable platform connection badges, live Microphone VU meter, and subsystem pills.
pub(crate) fn render_platform_and_health_strip(
    view: &mut DashboardView,
    ui: &mut Ui,
    ctx: &mut UiContext,
) {
    row_card(ui, |ui| {
        ui.horizontal_wrapped(|ui| {
            ui.label(
                RichText::new("Platforms")
                    .size(12.0)
                    .strong()
                    .color(COLOR_SLATE_MUTED),
            );
            for p in &view.platforms {
                let resp = platform_connection_badge(ui, &p.platform, &p.status, 1, &p.tooltip());
                if resp.clicked() {
                    ctx.navigate(TopNavRequest::SettingsSection(p.platform.clone()));
                }
            }

            ui.separator();

            // Subsystem status pills
            let (stt_label, stt_tone) = view.stt_status.label_and_tone();
            let stt_resp = badge_pill_small(ui, &stt_label, stt_tone);
            if !view.stt_status.err.is_empty() {
                stt_resp.on_hover_text(&view.stt_status.err);
            }

            let (obs_label, obs_tone) = view.obs_status.label_and_tone();
            let obs_resp = badge_pill_small(ui, &obs_label, obs_tone);
            let obs_tip = if !view.obs_status.last_error.is_empty() {
                format!(
                    "{} — {}",
                    view.obs_status.address, view.obs_status.last_error
                )
            } else if !view.obs_status.version.is_empty() {
                format!(
                    "OBS {} ({})",
                    view.obs_status.version, view.obs_status.address
                )
            } else {
                view.obs_status.state.clone()
            };
            obs_resp.on_hover_text(obs_tip);

            let (rem_label, rem_tone) = view.remote_status.label_and_tone();
            let rem_resp = badge_pill_small(ui, &rem_label, rem_tone);
            if !view.remote_status.err.is_empty() {
                rem_resp.on_hover_text(&view.remote_status.err);
            } else if !view.remote_status.version.is_empty() {
                rem_resp.on_hover_text(format!(
                    "Remote v{} ({})",
                    view.remote_status.version, view.remote_status.state
                ));
            }

            // Live Mic VU Meter aligned on remaining width
            ui.separator();
            let mic_badge = if view.mic_status.muted {
                ("MIC MUTED", BadgeTone::Rose)
            } else if view.mic_status.speaking {
                ("MIC LIVE", BadgeTone::Emerald)
            } else {
                ("MIC IDLE", BadgeTone::Slate)
            };
            badge_pill_small(ui, mic_badge.0, mic_badge.1);
            ui.label(
                RichText::new(format!("{:.0} dB", view.mic_status.db))
                    .size(11.5)
                    .color(COLOR_DISABLED_SLATE),
            );
            let meter_w = (ui.available_width() - 8.0).clamp(120.0, 260.0);
            ui.allocate_ui(egui::vec2(meter_w, 16.0), |ui| {
                vu_meter(
                    ui,
                    view.mic_status.db,
                    view.mic_status.threshold_db,
                    view.mic_status.speaking && !view.mic_status.muted,
                );
            });
        });
    });
}

/// Currently Speaking hero card mirroring Go `DashboardView.buildSpeakingCard`.
pub(crate) fn render_speaking_card(view: &DashboardView, ui: &mut Ui) {
    let q = view.session.queue();
    let current = q.current_item();
    let panicked = q.is_panicked() || view.session.is_panicked();
    let paused = q.is_paused();
    let mic_paused = q.is_mic_paused();

    let voice_pill = current.as_ref().map(|item| {
        let name = voice_display_name(&item.voice_id);
        format!("{name} • {:.2}x", item.speed)
    });

    section_card_with_header_right(
        ui,
        "Currently Speaking",
        "Active speech output",
        |ui| {
            if let Some(ref text) = voice_pill {
                if !panicked {
                    badge_pill(ui, text, BadgeTone::Sky);
                }
            }
        },
        |ui| {
            if !view.tts_enabled {
                callout_banner(ui, "TTS Disabled", BadgeTone::Slate);
                return;
            }
            if panicked {
                callout_banner(
                    ui,
                    "PANIC MUTE ACTIVE — All TTS Silenced (Click Unmute or press Esc to resume)",
                    BadgeTone::Rose,
                );
                return;
            }
            if let Some(item) = current {
                let speaker = item
                    .event
                    .as_ref()
                    .map(|e| {
                        if !e.display_name.trim().is_empty() {
                            e.display_name.as_str()
                        } else if !e.user_name.trim().is_empty() {
                            e.user_name.as_str()
                        } else {
                            "Unknown"
                        }
                    })
                    .unwrap_or("Unknown");
                let plat = item
                    .event
                    .as_ref()
                    .map(|e| e.platform.as_str())
                    .unwrap_or("");

                ui.horizontal(|ui| {
                    badge_pill_small(
                        ui,
                        if paused { "PAUSED" } else { "SPEAKING LIVE" },
                        if paused {
                            BadgeTone::Amber
                        } else {
                            BadgeTone::Emerald
                        },
                    );
                    if !plat.is_empty() {
                        badge_pill_small(ui, platform_display_name(plat), BadgeTone::Purple);
                    }
                    ui.label(
                        RichText::new(speaker)
                            .size(16.0)
                            .strong()
                            .color(COLOR_SKY_SOFT),
                    );
                });
                ui.add_space(4.0);
                row_card(ui, |ui| {
                    ui.label(
                        RichText::new(format!("\"{}\"", item.text))
                            .size(14.0)
                            .strong()
                            .color(COLOR_CHROME_WHITE),
                    );
                });
                ui.add_space(6.0);
                let out_desc = {
                    let dev = view.session.config().audio.device_name;
                    if dev.trim().is_empty() {
                        "Direct WASAPI Audio Output".to_string()
                    } else {
                        dev
                    }
                };
                subgroup_box(ui, |ui| {
                    ui.horizontal(|ui| {
                        badge_pill_small(ui, "OUTPUT", BadgeTone::Slate);
                        ui.label(
                            RichText::new(format!("{out_desc}  •  Low-latency Neural TTS Active"))
                                .size(12.0)
                                .color(COLOR_DISABLED_SLATE),
                        );
                    });
                });
            } else if paused {
                callout_banner(ui, "Speech Paused", BadgeTone::Amber);
            } else if mic_paused {
                callout_banner(ui, "Speech Paused (Mic Active)", BadgeTone::Amber);
            } else {
                callout_banner(ui, "Idle (No speech active)", BadgeTone::Slate);
            }
        },
    );
}

/// Queue & Playback Controls card mirroring Go `DashboardView.buildControlsCard` plus
/// Start/Stop Session, TTS Enabled toggle, Mode Cycle, and Panic Mute.
pub(crate) fn render_controls_card(view: &mut DashboardView, ui: &mut Ui, ctx: &mut UiContext) {
    let q = view.session.queue();
    let depth = q.depth();
    let paused = q.is_paused();
    let panicked = q.is_panicked() || view.session.is_panicked();
    let running = view.session.is_running();

    let queue_header = if view.tts_enabled {
        format!("Queue: {depth} pending items")
    } else {
        "TTS Disabled".to_string()
    };

    section_card_with_header_right(
        ui,
        "Queue & Playback Controls",
        "Manage live session, TTS output mode, and speech queue",
        |ui| {
            ui.label(
                RichText::new(&queue_header)
                    .size(12.0)
                    .strong()
                    .color(COLOR_DISABLED_SLATE),
            );
        },
        |ui| {
            // Session + TTS Enabled + KPI tiles row
            ui.horizontal_wrapped(|ui| {
                if running {
                    if ui.button("Stop Session").clicked() {
                        match view.session.stop() {
                            Ok(()) => ctx.toast_info("Session stopped"),
                            Err(e) => ctx.toast_error(format!("Stop failed: {e}")),
                        }
                    }
                    badge_pill_small(ui, "SESSION LIVE", BadgeTone::Emerald);
                } else {
                    if primary_button(ui, "Start Session").clicked() {
                        match view.session.start() {
                            Ok(()) => ctx.toast_success("Session started"),
                            Err(e) => ctx.toast_error(format!("Start failed: {e}")),
                        }
                    }
                    badge_pill_small(ui, "STOPPED", BadgeTone::Slate);
                }

                ui.separator();

                let mut tts_on = view.tts_enabled;
                ui.spacing_mut().item_spacing.x = 6.0;
                ui.label(
                    RichText::new("TTS Enabled")
                        .size(12.5)
                        .color(COLOR_SLATE_MUTED),
                );
                if toggle_switch(ui, &mut tts_on).changed() {
                    let _ = view.session.update_config(|c| c.tts.enabled = tts_on);
                    view.sync_tts_state(tts_on);
                    ctx.set_status(if tts_on {
                        "TTS enabled"
                    } else {
                        "TTS disabled"
                    });
                }

                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    metric_tile(
                        ui,
                        "QUEUE",
                        &depth.to_string(),
                        if depth > 5 {
                            BadgeTone::Amber
                        } else {
                            BadgeTone::Sky
                        },
                    );
                });
            });

            ui.add_space(6.0);

            // Output mode selector + Cycle button + Live AFK status pill
            let cur_mode = normalize_tts_output_mode(&view.tts_mode).to_string();
            let timeout_sec = {
                let t = view.session.config().tts.idle_timeout_seconds;
                if t > 0 {
                    t
                } else {
                    tc_config::DEFAULT_IDLE_TIMEOUT_SECONDS
                }
            };
            let mode_tone =
                tts_mode_status_tone(&cur_mode, view.tts_speaking_active, view.user_idle);
            let mode_summary = format_tts_mode_status_summary(
                &cur_mode,
                view.tts_speaking_active,
                view.user_idle,
                timeout_sec,
            );

            ui.add_enabled_ui(view.tts_enabled, |ui| {
                ui.horizontal_wrapped(|ui| {
                    ui.label(
                        RichText::new("TTS Mode:")
                            .size(12.5)
                            .color(COLOR_SLATE_MUTED),
                    );
                    let mut selected_label = format_tts_output_mode_label(&cur_mode).to_string();
                    let prev_label = selected_label.clone();
                    egui::ComboBox::from_id_salt("dashboard_tts_mode_select")
                        .selected_text(&selected_label)
                        .width(210.0)
                        .show_ui(ui, |ui| {
                            for &opt in TTS_OUTPUT_MODE_OPTIONS {
                                ui.selectable_value(&mut selected_label, opt.to_string(), opt);
                            }
                        });
                    if selected_label != prev_label {
                        let next_mode = parse_tts_output_mode_label(&selected_label);
                        view.set_tts_output_mode(next_mode);
                        ctx.set_status(format!(
                            "TTS mode set to {}",
                            format_tts_output_mode_label(next_mode)
                        ));
                    }

                    if ui.button("Cycle Mode").clicked() {
                        let next = view.cycle_tts_output_mode();
                        ctx.set_status(format!(
                            "TTS mode cycled to {}",
                            format_tts_output_mode_label(next)
                        ));
                    }

                    badge_pill_small(ui, &mode_summary, mode_tone);
                });

                ui.add_space(6.0);

                // Playback buttons (header PANIC MUTE stays the single unambiguous emergency control)
                ui.horizontal_wrapped(|ui| {
                    let pause_label = if panicked {
                        "Unmute & Resume"
                    } else if paused {
                        "Resume Speech"
                    } else {
                        "Pause Speech"
                    };
                    let pause_clicked = if panicked || (running && paused) {
                        primary_button(ui, pause_label).clicked()
                    } else {
                        ui.add_enabled(running, egui::Button::new(pause_label))
                            .clicked()
                    };
                    if pause_clicked {
                        if paused || panicked {
                            view.session.clear_panic();
                            q.resume();
                        } else {
                            q.pause();
                        }
                        view.sync_queue_state(q.is_paused(), q.is_panicked());
                    }

                    if ui
                        .add_enabled(running || depth > 0, egui::Button::new("Skip Current"))
                        .clicked()
                    {
                        q.skip();
                        ctx.set_status("Skipped current speech item");
                    }

                    if ui
                        .add_enabled(depth > 0, egui::Button::new("Clear Queue"))
                        .clicked()
                    {
                        q.clear();
                        ctx.set_status("Cleared pending speech queue");
                    }

                    if panicked && danger_button(ui, "UNMUTE (Panic Active)", true).clicked() {
                        let now_panicked = view.session.toggle_panic();
                        view.sync_queue_state(q.is_paused(), now_panicked);
                        ctx.toast_info("Panic mute cleared");
                    }
                });
            });

            ui.add_space(6.0);
            subgroup_box(ui, |ui| {
                ui.horizontal(|ui| {
                    badge_pill_small(ui, "NEXT UP", BadgeTone::Slate);
                    ui.label(
                        RichText::new(view.next_up_summary(depth, paused, panicked))
                            .size(12.0)
                            .color(COLOR_DISABLED_SLATE),
                    );
                });
            });
        },
    );
}

/// Quick Speak composer card with message box, searchable voice picker, speed, and pitch sliders.
pub(crate) fn render_quick_speak_card(view: &mut DashboardView, ui: &mut Ui, ctx: &mut UiContext) {
    let enabled_models = view.session.config().tts.effective_enabled_models();

    section_card(
        ui,
        "Quick Speak",
        "Test voices or speak a custom announcement immediately",
        |ui| {
            let text_resp = ui.add(
                egui::TextEdit::multiline(&mut view.quick_speak.text)
                    .hint_text("Type a message to speak aloud...")
                    .desired_rows(1)
                    .desired_width(f32::INFINITY),
            );
            let ctrl_enter = text_resp.has_focus()
                && ui.input(|i| i.modifiers.ctrl && i.key_pressed(egui::Key::Enter));

            ui.add_space(6.0);

            form_row(ui, 62.0, "Voice:", |ui| {
                voice_picker(
                    ui,
                    "dashboard_quick_speak_voice",
                    &mut view.quick_speak.voice_id,
                    &enabled_models,
                    false,
                );
            });

            form_row(ui, 62.0, "Speed:", |ui| {
                ui.add(
                    egui::Slider::new(&mut view.quick_speak.speed, 0.5..=2.0)
                        .step_by(0.05)
                        .suffix("x"),
                );
                if ui.small_button("Reset").clicked() {
                    view.quick_speak.speed = 1.0;
                }
            });

            form_row(ui, 62.0, "Pitch:", |ui| {
                let mut p = view.quick_speak.pitch;
                let changed = ui
                    .add(
                        egui::Slider::new(&mut p, MIN_PITCH_SEMITONES..=MAX_PITCH_SEMITONES)
                            .step_by(0.5)
                            .suffix(" st"),
                    )
                    .changed();
                if changed {
                    view.set_quick_speak_pitch(p);
                }
                if ui.small_button("Reset").clicked() {
                    view.quick_speak.pitch = 0.0;
                }
                ui.label(
                    RichText::new(format_pitch_label(view.quick_speak.pitch))
                        .size(11.5)
                        .color(COLOR_DISABLED_SLATE),
                );
            });

            ui.add_space(4.0);
            ui.horizontal(|ui| {
                if primary_button(ui, "Speak").clicked() || ctrl_enter {
                    match view.quick_speak_submit() {
                        Ok(summary) => {
                            ctx.toast_success(summary.clone());
                            ctx.set_status(summary);
                        }
                        Err(err) => {
                            ctx.toast_warn(err.clone());
                            ctx.set_status(err);
                        }
                    }
                }
                if ui.button("Clear").clicked() {
                    view.quick_speak.text.clear();
                }
            });
        },
    );
}

/// Quick-Assign Viewer Voice & Pitch card mirroring Go `showQuickAssignDialog`.
pub(crate) fn render_quick_assign_card(view: &mut DashboardView, ui: &mut Ui, ctx: &mut UiContext) {
    let cfg = view.session.config();
    let enabled_models = cfg.tts.effective_enabled_models();
    let base_pitch = cfg.effective_chat_pitch(&view.quick_assign.platform);
    let viewer_keys: Vec<(String, String)> = cfg
        .viewers
        .iter()
        .map(|(k, v)| {
            let label = if !v.nickname.trim().is_empty() {
                format!("{} ({k})", v.nickname)
            } else {
                k.clone()
            };
            (k.clone(), label)
        })
        .collect();

    section_card(
        ui,
        "Quick-Assign Viewer Voice & Pitch",
        "Override voice, speed, pitch, or ignore status for any chatter",
        |ui| {
            form_row(ui, 78.0, "Platform:", |ui| {
                egui::ComboBox::from_id_salt("dashboard_qa_platform")
                    .selected_text(platform_display_name(&view.quick_assign.platform))
                    .width(130.0)
                    .show_ui(ui, |ui| {
                        for p in ["twitch", "youtube", "kick", "tiktok"] {
                            ui.selectable_value(
                                &mut view.quick_assign.platform,
                                p.to_string(),
                                platform_display_name(p),
                            );
                        }
                    });
                ui.add(
                    egui::TextEdit::singleline(&mut view.quick_assign.username)
                        .hint_text("Username / ID")
                        .desired_width(160.0),
                );
            });

            if !viewer_keys.is_empty() {
                form_row(ui, 78.0, "Link Profile:", |ui| {
                    let selected_text = if view.quick_assign.link_profile_key.is_empty() {
                        "(New / Standalone Profile)".to_string()
                    } else {
                        viewer_keys
                            .iter()
                            .find(|(k, _)| k == &view.quick_assign.link_profile_key)
                            .map(|(_, l)| l.clone())
                            .unwrap_or_else(|| view.quick_assign.link_profile_key.clone())
                    };
                    egui::ComboBox::from_id_salt("dashboard_qa_link")
                        .selected_text(selected_text)
                        .width(240.0)
                        .show_ui(ui, |ui| {
                            ui.selectable_value(
                                &mut view.quick_assign.link_profile_key,
                                String::new(),
                                "(New / Standalone Profile)",
                            );
                            for (k, lbl) in &viewer_keys {
                                if ui
                                    .selectable_value(
                                        &mut view.quick_assign.link_profile_key,
                                        k.clone(),
                                        lbl,
                                    )
                                    .clicked()
                                {
                                    view.load_quick_assign_profile(k);
                                }
                            }
                        });
                });
            }

            form_row(ui, 78.0, "Voice:", |ui| {
                voice_picker(
                    ui,
                    "dashboard_qa_voice",
                    &mut view.quick_assign.voice_id,
                    &enabled_models,
                    false,
                );
            });

            form_row(ui, 78.0, "Speed:", |ui| {
                ui.add(
                    egui::Slider::new(&mut view.quick_assign.speed, 0.5..=2.0)
                        .step_by(0.05)
                        .suffix("x"),
                );
                if ui.small_button("Reset").clicked() {
                    view.quick_assign.speed = 1.0;
                }
            });

            form_row(ui, 78.0, "Pitch:", |ui| {
                let mut p = view.quick_assign.pitch;
                let changed = ui
                    .add(
                        egui::Slider::new(&mut p, MIN_PITCH_SEMITONES..=MAX_PITCH_SEMITONES)
                            .step_by(0.5)
                            .suffix(" st"),
                    )
                    .changed();
                if changed {
                    view.set_quick_assign_pitch(p);
                }
                if ui.small_button("Reset").clicked() {
                    view.quick_assign.pitch = 0.0;
                }
                ui.label(
                    RichText::new(format!("base {}", format_pitch_label(base_pitch)))
                        .size(11.0)
                        .color(COLOR_DISABLED_SLATE),
                );
            });

            ui.horizontal(|ui| {
                ui.checkbox(
                    &mut view.quick_assign.ignored,
                    "Ignore this chatter (silent)",
                );
            });

            ui.add_space(4.0);
            ui.horizontal(|ui| {
                if primary_button(ui, "Save Assignment").clicked() {
                    match view.quick_assign_save() {
                        Ok(msg) => {
                            ctx.toast_success(msg.clone());
                            ctx.set_status(msg);
                        }
                        Err(err) => {
                            ctx.toast_warn(err.clone());
                            ctx.set_status(err);
                        }
                    }
                }
                if ui.button("Open Viewers").clicked() {
                    ctx.navigate(TopNavRequest::Viewers);
                }
            });
        },
    );
}

/// Held AutoMod Messages quick Approve/Deny strip.
pub(crate) fn render_held_messages_strip(
    view: &mut DashboardView,
    ui: &mut Ui,
    ctx: &mut UiContext,
) {
    let held = view.held_messages_for_display();
    if held.is_empty() {
        return;
    }

    let count = held.len();
    section_card_with_header_right(
        ui,
        "Held AutoMod Messages",
        "Review and approve or deny messages held by moderation",
        |ui| {
            badge_pill(ui, &format!("{count} held"), BadgeTone::Amber);
        },
        |ui| {
            for item in held {
                render_held_row(view, ui, ctx, &item);
                ui.add_space(4.0);
            }
        },
    );
}

fn render_held_row(
    view: &mut DashboardView,
    ui: &mut Ui,
    ctx: &mut UiContext,
    item: &HeldMessageView,
) {
    row_card(ui, |ui| {
        ui.horizontal(|ui| {
            badge_pill_small(ui, "HELD", BadgeTone::Amber);
            ui.label(
                RichText::new(&item.user_display)
                    .strong()
                    .color(COLOR_SKY_SOFT),
            );
            if !item.reason.is_empty() {
                badge_pill_small(ui, &item.reason, BadgeTone::Slate);
            }
            ui.label(RichText::new(&item.text).color(COLOR_CHROME_WHITE));

            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                if danger_button(ui, "Deny", false).clicked() {
                    resolve_held(view, ctx, &item.message_id, "DENY", item.is_demo);
                }
                if primary_button(ui, "Approve").clicked() {
                    resolve_held(view, ctx, &item.message_id, "ALLOW", item.is_demo);
                }
            });
        });
    });
}

fn resolve_held(
    view: &mut DashboardView,
    ctx: &mut UiContext,
    msg_id: &str,
    action: &str,
    is_demo: bool,
) {
    if is_demo {
        view.demo_held.retain(|h| h.message_id != msg_id);
        let verb = if action == "ALLOW" {
            "approved"
        } else {
            "denied"
        };
        ctx.toast_info(format!("Demo held message {verb}"));
        return;
    }
    let session = view.session.clone();
    let id = msg_id.to_string();
    let act = action.to_string();
    let bus = ctx.bus.clone();
    ctx.spawn(async move {
        match session.resolve_held_message(&id, &act).await {
            Ok(()) => {
                let verb = if act == "ALLOW" { "Approved" } else { "Denied" };
                bus.send(UiEvent::HeldChanged);
                bus.send(UiEvent::StatusMessage(format!("{verb} held message {id}")));
            }
            Err(err) => {
                bus.send(UiEvent::StatusMessage(format!(
                    "Failed to resolve held message {id}: {err}"
                )));
            }
        }
    });
}

/// Recent Chat Activity feed card with bounded ring buffer, colored platform tags,
/// click-to-assign usernames, and quick click to open full Logs.
pub(crate) fn render_activity_card(view: &mut DashboardView, ui: &mut Ui, ctx: &mut UiContext) {
    let total = view.activities.len();
    let mut assign_target: Option<(String, String)> = None;
    let mut clear_requested = false;

    section_card_with_header_right(
        ui,
        "Live Activity Feed",
        "Recent chatter messages & alerts  •  Click username to quick-assign voice",
        |ui| {
            if ui.button("Open Logs").clicked() {
                ctx.navigate(TopNavRequest::Logs);
            }
            if total > 0 && ui.small_button("Clear Feed").clicked() {
                clear_requested = true;
            }
            badge_pill_small(
                ui,
                &format!("{total}/{}", crate::types::MAX_ACTIVITIES),
                BadgeTone::Slate,
            );
        },
        |ui| {
            if view.activities.is_empty() {
                empty_state(
                    ui,
                    "No recent activity yet",
                    "Messages from Twitch, YouTube, Kick, TikTok, or Quick Speak will appear here.",
                );
                return;
            }

            ScrollArea::vertical()
                .id_salt("dashboard_activity_scroll")
                .max_height(265.0)
                .stick_to_bottom(true)
                .show(ui, |ui| {
                    for entry in view.activities.iter().rev() {
                        row_card(ui, |ui| {
                            ui.horizontal_wrapped(|ui| {
                                let ts = entry.timestamp.format("%H:%M:%S").to_string();
                                ui.label(
                                    RichText::new(ts)
                                        .monospace()
                                        .size(11.0)
                                        .color(COLOR_DISABLED_SLATE),
                                );

                                // Colored platform tag
                                let p_col = platform_color(&entry.platform);
                                let p_lbl = platform_display_name(&entry.platform);
                                ui.label(
                                    RichText::new(format!("[{p_lbl}]"))
                                        .size(11.5)
                                        .strong()
                                        .color(p_col),
                                );

                                // Clickable username to prefill Quick-Assign
                                let uname = entry.effective_display_name().to_string();
                                if ui
                                    .add(
                                        egui::Label::new(
                                            RichText::new(format!("{uname}:"))
                                                .strong()
                                                .color(COLOR_SKY_SOFT),
                                        )
                                        .sense(egui::Sense::click()),
                                    )
                                    .on_hover_text("Click to quick-assign voice & pitch")
                                    .clicked()
                                {
                                    assign_target = Some((
                                        entry.platform.clone(),
                                        if entry.user_name.is_empty() {
                                            entry.display_name.clone()
                                        } else {
                                            entry.user_name.clone()
                                        },
                                    ));
                                }

                                ui.label(
                                    RichText::new(&entry.text)
                                        .size(13.0)
                                        .color(COLOR_CHROME_WHITE),
                                );

                                if !entry.voice.is_empty() {
                                    ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                                        if !entry.outcome.is_empty() {
                                            badge_pill_small(
                                                ui,
                                                &entry.outcome,
                                                outcome_tone(&entry.outcome),
                                            );
                                        }
                                        badge_pill_small(ui, &entry.voice, BadgeTone::Sky);
                                    });
                                }
                            });

                            if !entry.translated_text.trim().is_empty() {
                                ui.label(
                                    RichText::new(format!(
                                        "  ↳ [{}] {}",
                                        if entry.source_lang.is_empty() {
                                            "translated"
                                        } else {
                                            &entry.source_lang
                                        },
                                        entry.translated_text
                                    ))
                                    .size(11.5)
                                    .italics()
                                    .color(COLOR_DISABLED_SLATE),
                                );
                            }
                        });
                        ui.add_space(4.0);
                    }
                });
        },
    );

    if clear_requested {
        view.clear_activities();
    }
    if let Some((platform, username)) = assign_target {
        view.prefill_quick_assign(&platform, &username);
        ctx.set_status(format!(
            "Loaded {username} ({}) into Quick-Assign",
            platform_display_name(&platform)
        ));
    }
}

fn outcome_tone(outcome: &str) -> BadgeTone {
    let lower = outcome.to_ascii_lowercase();
    if lower.contains("drop") || lower.contains("ignor") || lower.contains("block") {
        BadgeTone::Slate
    } else if lower.contains("held") {
        BadgeTone::Amber
    } else if lower.contains("error") || lower.contains("fail") {
        BadgeTone::Rose
    } else {
        BadgeTone::Emerald
    }
}
