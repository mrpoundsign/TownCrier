//! Signature Obsidian Slate header bar, dynamic plugin nav strip, status bar, and Perf HUD.
//!
//! Mirrors Go `internal/ui/main_window.go` header/status bar structure and pill formatting.

use egui::{
    Align, Align2, Color32, CornerRadius, FontId, Frame, Layout, Margin, RichText, Sense, Slider,
    Stroke, Ui, Vec2,
};
use tc_remote::{
    InfoResponse as RemoteInfoResponse, MODEL_STATUS_DOWNLOADING, MODEL_STATUS_ERROR,
    MODEL_STATUS_LOADING, MODEL_STATUS_QUEUED, MODEL_STATUS_UPDATING, STATE_LOADING,
    STATE_UPDATING,
};
use tc_ui_dashboard::format_tts_output_mode_label;
use tc_ui_kit::{
    badge_pill_small, danger_button, paint_svg_icon, platform_connection_badge, status_dot_color,
    status_dot_svg_icon, svg_icon_tinted, BadgeTone, SvgIcon, COLOR_BUTTON_SURFACE,
    COLOR_CARD_HEADER_SEP, COLOR_CHROME_WHITE, COLOR_FOOTER_SURFACE, COLOR_OBSIDIAN_SLATE,
    COLOR_SKY_BLUE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED, COLOR_WARNING_AMBER,
};
use tc_ui_settings::SettingsSection;

use crate::{MainTab, TownCrierApp, MAX_INLINE_PLUGIN_TABS};

/// Formats the connected remote worker pill into `(dot_status, label)`.
pub fn format_connected_remote_pill(info: &RemoteInfoResponse) -> (&'static str, String) {
    let mut first_err: Option<(&str, &str)> = None;
    for m in info.models.values() {
        let name = if m.display_name.trim().is_empty() {
            m.id.as_str()
        } else {
            m.display_name.as_str()
        };
        match m.status.as_str() {
            MODEL_STATUS_DOWNLOADING => {
                return (
                    "yellow",
                    format!("LAN: Downloading {name} ({}%)", m.progress_pct),
                );
            }
            MODEL_STATUS_UPDATING => {
                return (
                    "yellow",
                    format!("LAN: Updating {name} ({}%)", m.progress_pct),
                );
            }
            MODEL_STATUS_LOADING | MODEL_STATUS_QUEUED => {
                return ("yellow", format!("LAN: Loading {name}..."));
            }
            MODEL_STATUS_ERROR if first_err.is_none() => {
                first_err = Some((name, m.id.as_str()));
            }
            _ => {}
        }
    }
    if let Some((name, _)) = first_err {
        return ("red", format!("LAN: {name} Error"));
    }
    if info.state == STATE_UPDATING {
        return ("yellow", "LAN: Updating models...".to_string());
    }
    if info.state == STATE_LOADING {
        return ("yellow", "LAN: Loading models...".to_string());
    }
    if let Some(gpu) = &info.gpu {
        let raw_name = gpu.name.trim();
        if !raw_name.is_empty() {
            let short = raw_name
                .strip_prefix("NVIDIA GeForce ")
                .unwrap_or(raw_name)
                .trim();
            if gpu.vram_total_mb > 0 {
                return (
                    "green",
                    format!(
                        "LAN: {short} ({:.1}/{:.1} GB)",
                        gpu.vram_used_mb as f64 / 1024.0,
                        gpu.vram_total_mb as f64 / 1024.0
                    ),
                );
            }
            return ("green", format!("LAN: {short}"));
        }
    }
    ("green", "LAN: Ready".to_string())
}

/// Computes `(dot_color_key, label)` for the header/footer remote worker pill.
pub fn resolve_remote_pill(app: &TownCrierApp) -> Option<(&'static str, String)> {
    let rc = app.session.remote_config();
    if !app.options.demo_mode && (!rc.enabled || rc.endpoint_url.trim().is_empty()) {
        return None;
    }

    if !app.remote_connected {
        let err_lower = app.remote_last_err.to_ascii_lowercase();
        let res = if err_lower.contains("unauthorized") {
            ("red", "LAN: Auth Failed".to_string())
        } else if err_lower.trim() == "connecting" {
            ("yellow", "LAN: Connecting...".to_string())
        } else if rc.fallback_to_local {
            ("yellow", "LAN: Offline (Local Fallback)".to_string())
        } else {
            ("red", "LAN: Offline".to_string())
        };
        return Some(res);
    }

    Some(format_connected_remote_pill(&app.remote_info))
}

/// Renders the signature Obsidian Slate top header bar.
pub fn render_header_bar(app: &mut TownCrierApp, ui: &mut Ui) {
    let cfg = app.session.config();
    let tts_enabled = cfg.tts.enabled;
    let logging_enabled = cfg.logging.enabled;
    let bot_enabled = cfg.bot.enabled;
    let active_tab = app.active_tab;
    let active_plugin_key = app.active_plugin_view_key.clone();

    let mut next_tab: Option<MainTab> = None;
    let mut next_settings_section: Option<SettingsSection> = None;
    let mut next_plugin_key: Option<String> = None;
    let mut toggle_panic = false;
    let mut toggle_mic = false;
    let mut open_update_modal = false;
    let mut new_volume: Option<f32> = None;

    ui.horizontal(|ui| {
        ui.spacing_mut().item_spacing.x = 6.0;

        // Brand glyph + wordmark
        let (glyph_rect, _) = ui.allocate_exact_size(Vec2::splat(26.0), Sense::hover());
        ui.painter()
            .rect_filled(glyph_rect, CornerRadius::same(6), COLOR_SKY_BLUE);
        ui.painter().text(
            glyph_rect.center(),
            Align2::CENTER_CENTER,
            "TC",
            FontId::proportional(13.0),
            COLOR_OBSIDIAN_SLATE,
        );
        ui.label(
            RichText::new("TownCrier")
                .size(15.0)
                .strong()
                .color(COLOR_CHROME_WHITE),
        );

        header_divider(ui);

        // Top-level navigation buttons (Ctrl+1..5)
        let nav_items: [(MainTab, &str, SvgIcon, bool, &str); 5] = [
            (
                MainTab::Dashboard,
                "Dashboard",
                SvgIcon::TabDashboard,
                true,
                "Dashboard (Ctrl+1)",
            ),
            (
                MainTab::Viewers,
                "Viewers",
                SvgIcon::TabViewers,
                true,
                "Viewers (Ctrl+2)",
            ),
            (
                MainTab::Logs,
                "Logs",
                SvgIcon::TabLogs,
                logging_enabled || app.options.demo_mode,
                "Logs (Ctrl+3)",
            ),
            (
                MainTab::Bot,
                "Bot",
                SvgIcon::TabBot,
                bot_enabled || app.options.demo_mode,
                "Bot Studio (Ctrl+4)",
            ),
            (
                MainTab::Settings,
                "Settings",
                SvgIcon::TabSettings,
                true,
                "Settings (Ctrl+5, Ctrl+K Search)",
            ),
        ];

        for (tab, label, icon, visible, tip) in nav_items {
            if !visible {
                continue;
            }
            let selected = active_plugin_key.is_none() && active_tab == tab;
            if nav_button(ui, label, Some(icon), selected)
                .on_hover_text(tip)
                .clicked()
            {
                next_tab = Some(tab);
            }
        }

        // Dynamic plugin main tabs (up to MAX_INLINE_PLUGIN_TABS inline + overflow menu)
        if !app.plugin_tabs_order.is_empty() {
            let inline_count = app.plugin_tabs_order.len().min(MAX_INLINE_PLUGIN_TABS);
            for idx in 0..inline_count {
                let key = app.plugin_tabs_order[idx].clone();
                if let Some(tab) = app.plugin_tabs.get(&key) {
                    let selected = active_plugin_key.as_deref() == Some(key.as_str());
                    if nav_button(ui, &tab.title, Some(SvgIcon::TabPlugins), selected).clicked() {
                        next_plugin_key = Some(key);
                    }
                }
            }
            if app.plugin_tabs_order.len() > MAX_INLINE_PLUGIN_TABS {
                let overflow_keys: Vec<(String, String)> = app.plugin_tabs_order
                    [MAX_INLINE_PLUGIN_TABS..]
                    .iter()
                    .filter_map(|k| app.plugin_tabs.get(k).map(|t| (k.clone(), t.title.clone())))
                    .collect();
                ui.menu_button("Plugins v", |ui| {
                    for (k, title) in overflow_keys {
                        let sel = active_plugin_key.as_deref() == Some(k.as_str());
                        if ui.selectable_label(sel, title).clicked() {
                            next_plugin_key = Some(k);
                            ui.close();
                        }
                    }
                });
            }
        }

        header_divider(ui);

        // Clickable platform status badges navigating directly to Settings -> Platform
        let platforms = [
            ("twitch", SettingsSection::Twitch),
            ("youtube", SettingsSection::YouTube),
            ("kick", SettingsSection::Kick),
            ("tiktok", SettingsSection::TikTok),
        ];
        for (plat, section) in platforms {
            let p_cfg = cfg.platforms.get(plat);
            let visible =
                app.options.demo_mode || p_cfg.is_none_or(|c| c.ever_enabled || c.enabled);
            if !visible {
                continue;
            }
            let (dot, tip) = app.resolve_platform_status(plat);
            let stream_count = if plat == "youtube" && dot == "green" {
                app.session.youtube_connector().active_streams().len()
            } else {
                0
            };
            if platform_connection_badge(ui, plat, dot, stream_count, &tip).clicked() {
                next_tab = Some(MainTab::Settings);
                next_settings_section = Some(section);
            }
        }

        // Right-aligned header action strip
        ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
            ui.spacing_mut().item_spacing.x = 6.0;

            // Prominent pulsing PANIC MUTE button
            if tts_enabled || app.options.demo_mode {
                let panicked = app.session.is_panicked() || app.session.queue().is_panicked();
                let hk = app.current_panic_hotkey();
                let label = if panicked {
                    format!("PANIC MUTED ({hk})")
                } else {
                    format!("PANIC MUTE ({hk})")
                };
                if panicked {
                    let t = ui.input(|i| i.time);
                    let pulse = ((t * 5.0).sin() * 0.5 + 0.5) as f32;
                    let fill = Color32::from_rgb(0xB9, 0x1C, 0x1C)
                        .lerp_to_gamma(Color32::from_rgb(0xF5, 0x9E, 0x0B), pulse * 0.45);
                    if ui
                        .add(
                            egui::Button::new(
                                RichText::new(&label).strong().color(COLOR_OBSIDIAN_SLATE),
                            )
                            .fill(fill)
                            .stroke(Stroke::new(1.5, Color32::from_rgb(0xFC, 0xD3, 0x4D)))
                            .corner_radius(CornerRadius::same(6)),
                        )
                        .on_hover_text(format!("Click or press Esc / {hk} to unmute speech"))
                        .clicked()
                    {
                        toggle_panic = true;
                    }
                    ui.ctx().request_repaint();
                } else if danger_button(ui, &label, false)
                    .on_hover_text(format!(
                        "Halt speech & clear queue immediately (Esc / {hk})"
                    ))
                    .clicked()
                {
                    toggle_panic = true;
                }
            }

            // Debounced Master Volume slider
            if tts_enabled || app.options.demo_mode {
                let mut vol_pct = (app.volume_draft * 100.0).round();
                let slider_resp = ui.add(
                    Slider::new(&mut vol_pct, 0.0..=100.0)
                        .show_value(false)
                        .trailing_fill(true),
                );
                if slider_resp.changed() {
                    new_volume = Some((vol_pct / 100.0).clamp(0.0, 1.0));
                }
                ui.label(
                    RichText::new(format!("Vol: {}%", vol_pct as i32))
                        .size(11.5)
                        .strong()
                        .color(COLOR_SLATE_MUTED),
                );
            }

            // Mic Mute quick toggle
            let mic_muted = app.session.is_mic_muted();
            let mic_override = app.session.is_mic_manual_override();
            let (mic_label, mic_icon, mic_fill, mic_fg) = if mic_muted {
                (
                    "Mic Muted",
                    SvgIcon::IconVolumeSlash,
                    Color32::from_rgb(0x33, 0x22, 0x0A),
                    COLOR_WARNING_AMBER,
                )
            } else if mic_override {
                (
                    "Mic (OVR)",
                    SvgIcon::IconMic,
                    Color32::from_rgb(0x0C, 0x2D, 0x48),
                    COLOR_SKY_SOFT,
                )
            } else {
                (
                    "Mic",
                    SvgIcon::IconMic,
                    COLOR_BUTTON_SURFACE,
                    COLOR_CHROME_WHITE,
                )
            };
            if icon_pill_button(
                ui,
                mic_label,
                mic_icon,
                None,
                mic_fill,
                COLOR_CARD_HEADER_SEP,
                mic_fg,
                11.5,
            )
            .on_hover_text("Toggle microphone mute across TownCrier")
            .clicked()
            {
                toggle_mic = true;
            }

            // Update Available pill
            if let Some(upd) = &app.pending_update {
                let txt = format!("⬆ Update {}", upd.tag);
                if ui
                    .add(
                        egui::Button::new(
                            RichText::new(txt)
                                .size(11.5)
                                .strong()
                                .color(COLOR_OBSIDIAN_SLATE),
                        )
                        .fill(COLOR_SKY_BLUE)
                        .corner_radius(CornerRadius::same(12)),
                    )
                    .on_hover_text("A new version of TownCrier is available")
                    .clicked()
                {
                    open_update_modal = true;
                }
            }

            // Untrusted Plugin amber warning pill
            let untrusted_count = app.untrusted_plugin_count();
            if app.settings.has_untrusted_plugins() || untrusted_count > 0 {
                let lbl = if untrusted_count <= 1 {
                    "⚠ Plugin Approval".to_string()
                } else {
                    format!("⚠ {untrusted_count} Plugins Awaiting Approval")
                };
                if ui
                    .add(
                        egui::Button::new(
                            RichText::new(lbl)
                                .size(11.0)
                                .strong()
                                .color(Color32::from_rgb(0xFC, 0xD3, 0x4D)),
                        )
                        .fill(Color32::from_rgb(0x33, 0x22, 0x0A))
                        .stroke(Stroke::new(1.0, Color32::from_rgb(0xD9, 0x77, 0x06)))
                        .corner_radius(CornerRadius::same(12)),
                    )
                    .on_hover_text("Review untrusted native plugins in Settings → Plugins")
                    .clicked()
                {
                    next_tab = Some(MainTab::Settings);
                    next_settings_section = Some(SettingsSection::Plugins);
                }
            }

            // Remote Worker pill
            if let Some((dot_key, label)) = resolve_remote_pill(app) {
                let dot_color = status_dot_color(dot_key);
                let dot_icon = status_dot_svg_icon(dot_key);
                let resp = remote_pill_button(ui, &label, dot_icon, dot_color)
                    .on_hover_text("Open Remote Processing settings");
                if resp.clicked() {
                    next_tab = Some(MainTab::Settings);
                    next_settings_section = Some(SettingsSection::RemoteProcessing);
                }
            }
        });
    });

    if let Some(vol) = new_volume {
        app.set_volume_debounced(vol);
    }
    if toggle_panic {
        app.toggle_panic();
    }
    if toggle_mic {
        let muted = app.session.toggle_mic_muted();
        if muted {
            app.ui_ctx.set_status("Microphone muted across TownCrier.");
        } else if app.session.is_mic_manual_override() {
            app.ui_ctx
                .set_status("Microphone unmuted (manual override while OBS source is muted).");
        } else {
            app.ui_ctx
                .set_status("Microphone unmuted across TownCrier.");
        }
    }
    if open_update_modal {
        app.open_pending_update_dialog();
    }
    if let Some(key) = next_plugin_key {
        app.select_plugin_view(&key);
    } else if let Some(tab) = next_tab {
        app.select_tab(tab);
        if let Some(sec) = next_settings_section {
            app.settings.select_section(sec);
        }
    }
}

/// Renders the bottom status bar with live message, TTS mode pill, queue depth, stream live indicator, and opt-in Perf HUD.
pub fn render_status_bar(app: &mut TownCrierApp, ui: &mut Ui) {
    let q_depth = app.session.queue().depth();
    let panicked = app.session.is_panicked() || app.session.queue().is_panicked();
    let tts_mode = app.session.tts_output_mode();
    let stream_live = app.session.is_stream_live() || app.options.demo_mode;
    let avg_ms = app.avg_frame_ms();
    let fps = app.rolling_fps();

    ui.horizontal(|ui| {
        ui.spacing_mut().item_spacing.x = 8.0;

        // Live status indicator dot
        let dot_color = if panicked {
            tc_ui_kit::COLOR_DANGER_RED
        } else {
            tc_ui_kit::COLOR_SUCCESS_GREEN
        };
        let (dot_rect, _) = ui.allocate_exact_size(Vec2::splat(10.0), Sense::hover());
        ui.painter()
            .circle_filled(dot_rect.center(), 4.0, dot_color);

        // Status message
        ui.add(
            egui::Label::new(
                RichText::new(&app.ui_ctx.status_message)
                    .size(12.0)
                    .color(COLOR_SLATE_MUTED),
            )
            .truncate(),
        );

        ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
            ui.spacing_mut().item_spacing.x = 6.0;

            // Opt-in Perf HUD toggle
            let hud_text = if app.perf_hud_visible {
                format!("Perf: {avg_ms:.2} ms · {fps:.0} FPS")
            } else {
                "Perf HUD".to_string()
            };
            if ui
                .selectable_label(app.perf_hud_visible, RichText::new(hud_text).size(11.0))
                .on_hover_text("Toggle frame-time & rolling FPS telemetry")
                .clicked()
            {
                app.perf_hud_visible = !app.perf_hud_visible;
            }

            // Stream Live indicator
            if stream_live {
                badge_pill_small(ui, "● LIVE", BadgeTone::Rose);
            } else {
                badge_pill_small(ui, "Offline", BadgeTone::Slate);
            }

            // Queue depth pill
            let q_tone = if q_depth > 5 {
                BadgeTone::Amber
            } else if q_depth > 0 {
                BadgeTone::Sky
            } else {
                BadgeTone::Slate
            };
            badge_pill_small(ui, &format!("Queue: {q_depth}"), q_tone);

            // TTS Mode pill
            let mode_label = format_tts_output_mode_label(tts_mode);
            let mode_tone = if panicked {
                BadgeTone::Rose
            } else if tts_mode == tc_config::TTS_MODE_ALWAYS_OFF {
                BadgeTone::Slate
            } else {
                BadgeTone::Emerald
            };
            badge_pill_small(ui, &format!("TTS: {mode_label}"), mode_tone);

            if app.options.demo_mode {
                badge_pill_small(ui, "DEMO", BadgeTone::Purple);
            }
        });
    });
}

fn nav_button(ui: &mut Ui, label: &str, icon: Option<SvgIcon>, selected: bool) -> egui::Response {
    let (fill, border, fg) = if selected {
        (COLOR_SKY_BLUE, COLOR_SKY_SOFT, COLOR_OBSIDIAN_SLATE)
    } else {
        (
            COLOR_BUTTON_SURFACE,
            COLOR_CARD_HEADER_SEP,
            COLOR_CHROME_WHITE,
        )
    };
    let font = FontId::proportional(12.5);
    let galley = ui.painter().layout_no_wrap(label.to_string(), font, fg);
    let icon_w = if icon.is_some() { 14.0 + 5.0 } else { 0.0 };
    let pad_x = 10.0;
    let height = 26.0;
    let desired = Vec2::new(pad_x * 2.0 + icon_w + galley.size().x, height);
    let (rect, resp) = ui.allocate_exact_size(desired, Sense::click());
    if ui.is_rect_visible(rect) {
        let bg = if resp.hovered() && !selected {
            tc_ui_kit::COLOR_HOVER_SURFACE
        } else {
            fill
        };
        ui.painter().rect(
            rect,
            CornerRadius::same(6),
            bg,
            Stroke::new(
                1.0,
                if resp.hovered() {
                    COLOR_SKY_BLUE
                } else {
                    border
                },
            ),
            egui::StrokeKind::Inside,
        );
        let mut x = rect.left() + pad_x;
        if let Some(ic) = icon {
            let ic_rect = egui::Rect::from_center_size(
                egui::pos2(x + 7.0, rect.center().y),
                Vec2::splat(14.0),
            );
            paint_svg_icon(
                ui.painter(),
                ui.ctx(),
                ic,
                ic_rect,
                if ic.is_monochrome() {
                    fg
                } else {
                    Color32::WHITE
                },
            );
            x += 19.0;
        }
        ui.painter().galley(
            egui::pos2(x, rect.center().y - galley.size().y * 0.5),
            galley,
            fg,
        );
    }
    resp.widget_info(|| egui::WidgetInfo::selected(egui::Role::Button, true, selected, label));
    resp
}

#[allow(clippy::too_many_arguments)]
fn icon_pill_button(
    ui: &mut Ui,
    label: &str,
    icon: SvgIcon,
    trailing_dot: Option<SvgIcon>,
    fill: Color32,
    border: Color32,
    fg: Color32,
    font_size: f32,
) -> egui::Response {
    let font = FontId::proportional(font_size);
    let galley = ui.painter().layout_no_wrap(label.to_string(), font, fg);
    let pad_x = 9.0;
    let lead_w = 13.0 + 4.0;
    let trail_w = if trailing_dot.is_some() {
        10.0 + 4.0
    } else {
        0.0
    };
    let desired = Vec2::new(pad_x * 2.0 + lead_w + galley.size().x + trail_w, 24.0);
    let (rect, resp) = ui.allocate_exact_size(desired, Sense::click());
    if ui.is_rect_visible(rect) {
        let bg = if resp.hovered() {
            tc_ui_kit::COLOR_HOVER_SURFACE
        } else {
            fill
        };
        ui.painter().rect(
            rect,
            CornerRadius::same(6),
            bg,
            Stroke::new(1.0, border),
            egui::StrokeKind::Inside,
        );
        let mut x = rect.left() + pad_x;
        let ic_rect =
            egui::Rect::from_center_size(egui::pos2(x + 6.5, rect.center().y), Vec2::splat(13.0));
        paint_svg_icon(
            ui.painter(),
            ui.ctx(),
            icon,
            ic_rect,
            if icon.is_monochrome() {
                fg
            } else {
                Color32::WHITE
            },
        );
        x += lead_w;
        ui.painter().galley(
            egui::pos2(x, rect.center().y - galley.size().y * 0.5),
            galley.clone(),
            fg,
        );
        if let Some(dot) = trailing_dot {
            let dot_rect = egui::Rect::from_center_size(
                egui::pos2(x + galley.size().x + 9.0, rect.center().y),
                Vec2::splat(9.0),
            );
            paint_svg_icon(ui.painter(), ui.ctx(), dot, dot_rect, Color32::WHITE);
        }
    }
    let _ = svg_icon_tinted;
    resp.widget_info(|| egui::WidgetInfo::labeled(egui::Role::Button, true, label));
    resp
}

fn remote_pill_button(
    ui: &mut Ui,
    label: &str,
    dot_icon: SvgIcon,
    border: Color32,
) -> egui::Response {
    let fg = COLOR_CHROME_WHITE;
    let font = FontId::proportional(11.0);
    let galley = ui.painter().layout_no_wrap(label.to_string(), font, fg);
    let pad_x = 9.0;
    let lead_w = 14.0 + 5.0;
    let trail_w = 9.0 + 5.0;
    let desired = Vec2::new(pad_x * 2.0 + lead_w + galley.size().x + trail_w, 24.0);
    let (rect, resp) = ui.allocate_exact_size(desired, Sense::click());
    if ui.is_rect_visible(rect) {
        let bg = if resp.hovered() {
            tc_ui_kit::COLOR_HOVER_SURFACE
        } else {
            COLOR_FOOTER_SURFACE
        };
        ui.painter().rect(
            rect,
            CornerRadius::same(12),
            bg,
            Stroke::new(1.0, border),
            egui::StrokeKind::Inside,
        );
        let mut x = rect.left() + pad_x;
        let ic_rect =
            egui::Rect::from_center_size(egui::pos2(x + 7.0, rect.center().y), Vec2::splat(14.0));
        paint_svg_icon(
            ui.painter(),
            ui.ctx(),
            SvgIcon::OriginRemote,
            ic_rect,
            Color32::WHITE,
        );
        x += lead_w;
        ui.painter().galley(
            egui::pos2(x, rect.center().y - galley.size().y * 0.5),
            galley.clone(),
            fg,
        );
        let dot_rect = egui::Rect::from_center_size(
            egui::pos2(x + galley.size().x + 9.5, rect.center().y),
            Vec2::splat(9.0),
        );
        paint_svg_icon(ui.painter(), ui.ctx(), dot_icon, dot_rect, Color32::WHITE);
    }
    resp.widget_info(|| egui::WidgetInfo::labeled(egui::Role::Button, true, label));
    resp
}

fn header_divider(ui: &mut Ui) {
    let (rect, _) = ui.allocate_exact_size(Vec2::new(1.0, 20.0), Sense::hover());
    ui.painter()
        .rect_filled(rect, CornerRadius::ZERO, COLOR_CARD_HEADER_SEP);
}

/// Renders the transient toast notification stack overlaid at bottom-right.
pub fn render_toast_overlay(app: &mut TownCrierApp, ui: &Ui) {
    if app.ui_ctx.toasts.is_empty() {
        return;
    }
    let toasts = app.ui_ctx.toasts.clone();
    egui::Area::new(egui::Id::unique("tc_shell_toast_stack"))
        .anchor(Align2::RIGHT_BOTTOM, Vec2::new(-16.0, -40.0))
        .order(egui::Order::Foreground)
        .show(ui.ctx(), |ui| {
            ui.set_max_width(360.0);
            for toast in toasts.iter().rev() {
                let tone = match toast.kind {
                    tc_ui_kit::ToastKind::Info => BadgeTone::Sky,
                    tc_ui_kit::ToastKind::Success => BadgeTone::Emerald,
                    tc_ui_kit::ToastKind::Warning => BadgeTone::Amber,
                    tc_ui_kit::ToastKind::Error => BadgeTone::Rose,
                };
                let (bg, border, fg) = tone.colors();
                Frame::NONE
                    .fill(bg)
                    .stroke(Stroke::new(1.0, border))
                    .corner_radius(CornerRadius::same(8))
                    .inner_margin(Margin::symmetric(12, 8))
                    .show(ui, |ui| {
                        ui.label(RichText::new(&toast.message).size(12.0).color(fg));
                    });
                ui.add_space(4.0);
            }
        });
}
