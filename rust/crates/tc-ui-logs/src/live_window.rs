//! Detached Live Log pop-out windows and saved preset editor state.
//!
//! Ported from Go `internal/ui/live_log_window.go`.

use egui::{Context, RichText, ScrollArea, Ui, ViewportBuilder, ViewportId};
use tc_config::LiveLogPreset;
use tc_eventlog::Entry;
use tc_ui_kit::{
    badge_pill_small, danger_button, empty_state, primary_button, section_card, subgroup_box,
    BadgeTone, COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE,
};

use crate::composer::{ChatComposerState, ChatTarget, ComposerSubmitRequest};
use crate::filter::{
    entry_matches_view_filter, row_height_for_density, LogDensity, LogEventKindFilter,
    LogFilterState, LogOutcomeFilter, LogPlatformFilter,
};
use crate::rows::render_log_row;
use crate::style::LogStyleSettings;

/// State for one detached multi-viewport Live Log window spawned by `tc-ui-shell`.
#[derive(Debug, Clone)]
pub struct LiveLogWindowState {
    pub id: String,
    pub preset: LiveLogPreset,
    pub filter: LogFilterState,
    pub style: LogStyleSettings,
    pub composer: ChatComposerState,
    pub open: bool,
    pub selected_entry_id: Option<String>,
    pub always_on_top: bool,
    pub width: f32,
    pub height: f32,
}

impl LiveLogWindowState {
    pub fn from_preset(preset: LiveLogPreset, style: LogStyleSettings) -> Self {
        let filter = filter_state_from_preset(&preset);
        let mut composer = ChatComposerState::new();
        composer.visible = preset.show_chat_input;
        composer.target = ChatTarget::from_key(&preset.platform);

        Self {
            id: if preset.id.trim().is_empty() {
                format!("live-log-{}", uuid::Uuid::new_v4())
            } else {
                preset.id.clone()
            },
            preset,
            filter,
            style,
            composer,
            open: true,
            selected_entry_id: None,
            always_on_top: false,
            width: 820.0,
            height: 520.0,
        }
    }

    pub fn viewport_id(&self) -> ViewportId {
        ViewportId::from_hash_of(format!("tc_live_log_win_{}", self.id))
    }

    pub fn viewport_builder(&self) -> ViewportBuilder {
        let mut b = ViewportBuilder::default()
            .with_title(format!("TownCrier — {}", self.preset.name))
            .with_inner_size([self.width, self.height])
            .with_min_inner_size([360.0, 260.0]);
        if self.always_on_top {
            b = b.with_always_on_top();
        }
        b
    }

    /// Re-applies preset filter settings while preserving live window style overrides.
    pub fn apply_preset(&mut self, preset: LiveLogPreset) {
        self.filter = filter_state_from_preset(&preset);
        self.composer.visible = preset.show_chat_input;
        self.composer.target = ChatTarget::from_key(&preset.platform);
        self.preset = preset;
    }

    /// Renders this live log window as a deferred egui viewport (for `tc-ui-shell`).
    pub fn show_viewport(
        &mut self,
        ctx: &Context,
        entries: &[Entry],
        latest_session_id: i64,
    ) -> Option<ComposerSubmitRequest> {
        if !self.open {
            return None;
        }
        let mut submitted = None;
        let vp_id = self.viewport_id();
        let builder = self.viewport_builder();
        let mut keep_open = self.open;

        ctx.show_viewport_immediate(vp_id, builder, |ui_ctx, _class| {
            if ui_ctx.input(|i| i.viewport().close_requested()) {
                keep_open = false;
            }
            egui::CentralPanel::default()
                .frame(egui::Frame::NONE.fill(self.style.bg_color32()))
                .show(ui_ctx, |ui| {
                    submitted = self.ui(ui, entries, latest_session_id);
                });
        });

        self.open = keep_open;
        submitted
    }

    /// Renders the detached live log content directly into `ui` (also used in headless tests).
    pub fn ui(
        &mut self,
        ui: &mut Ui,
        entries: &[Entry],
        latest_session_id: i64,
    ) -> Option<ComposerSubmitRequest> {
        let filtered: Vec<usize> = entries
            .iter()
            .enumerate()
            .filter(|(_, e)| entry_matches_view_filter(e, &self.filter, latest_session_id))
            .map(|(i, _)| i)
            .collect();

        ui.horizontal(|ui| {
            ui.label(
                RichText::new(&self.preset.name)
                    .strong()
                    .color(COLOR_CHROME_WHITE),
            );
            badge_pill_small(ui, &format!("{} rows", filtered.len()), BadgeTone::Sky);
            ui.checkbox(&mut self.filter.auto_scroll, "Auto-scroll");
            ui.checkbox(&mut self.always_on_top, "Pin");
            if ui.small_button("Close").clicked() {
                self.open = false;
            }
        });
        ui.separator();

        let composer_h = if self.composer.visible { 46.0 } else { 0.0 };
        let list_h = (ui.available_height() - composer_h).max(100.0);
        let row_h = row_height_for_density(self.filter.density, self.filter.font_scale);

        ui.allocate_ui(egui::vec2(ui.available_width(), list_h), |ui| {
            if filtered.is_empty() {
                empty_state(
                    ui,
                    "No matching events in this Live Log view",
                    "Adjust the preset filter or wait for incoming chat messages.",
                );
                return;
            }

            ScrollArea::vertical()
                .id_salt(("live_log_scroll", &self.id))
                .auto_shrink([false, false])
                .stick_to_bottom(self.filter.auto_scroll && self.filter.newest_at_bottom)
                .show_rows(ui, row_h, filtered.len(), |ui, row_range| {
                    for visible_idx in row_range {
                        let entry = &entries[filtered[visible_idx]];
                        let selected = self.selected_entry_id.as_deref() == Some(entry.id.as_str());
                        if render_log_row(
                            ui,
                            entry,
                            visible_idx,
                            row_h,
                            self.filter.density,
                            self.filter.font_scale,
                            selected,
                            false,
                            &self.style,
                        )
                        .clicked()
                        {
                            self.selected_entry_id = if selected {
                                None
                            } else {
                                Some(entry.id.clone())
                            };
                        }
                    }
                });
        });

        self.composer.ui(ui, &self.id)
    }
}

/// Converts a persisted `tc_config::LiveLogPreset` into an interactive [`LogFilterState`].
pub fn filter_state_from_preset(preset: &LiveLogPreset) -> LogFilterState {
    let selected_session_id = if preset.session_mode.trim().eq_ignore_ascii_case("all") {
        0
    } else {
        -1
    };

    let plat_trim = preset.platform.trim().to_ascii_lowercase();
    let platforms = if matches!(plat_trim.as_str(), "" | "all" | "all platforms") {
        LogPlatformFilter::default()
    } else {
        LogPlatformFilter::from_single_platform(&plat_trim)
    };

    let font_scale = if preset.chat_scale > 0 {
        (preset.chat_scale as f32 / 100.0).clamp(0.5, 3.0)
    } else {
        1.0
    };

    let newest_at_bottom = preset.scroll_direction.trim().eq_ignore_ascii_case("up")
        || preset.scroll_direction.trim().is_empty();

    LogFilterState {
        search_query: preset.text_query.clone(),
        user_query: preset.user_query.clone(),
        selected_session_id,
        platforms,
        kind: LogEventKindFilter::from_preset_str(&preset.event_type),
        outcome: LogOutcomeFilter::from_preset_str(&preset.outcome),
        hide_bots: preset.hide_bots,
        show_stt: preset.show_stt,
        show_summary: preset.show_summary,
        auto_scroll: true,
        newest_at_bottom,
        density: LogDensity::Comfortable,
        font_scale,
    }
}

/// Action returned from rendering the Live Log presets tab.
#[derive(Debug, Clone)]
pub enum PresetTabAction {
    OpenWindow(LiveLogPreset),
    SavePreset(LiveLogPreset),
    DeletePreset(String),
}

/// Editor draft for creating or editing a `LiveLogPreset`.
#[derive(Debug, Clone, Default)]
pub struct PresetEditorState {
    pub open: bool,
    pub draft: LiveLogPreset,
}

impl PresetEditorState {
    pub fn open_new(&mut self) {
        self.draft = LiveLogPreset {
            id: format!("live-log-{}", uuid::Uuid::new_v4()),
            name: "New Live Log".to_string(),
            session_mode: "latest".to_string(),
            hide_bots: true,
            show_summary: true,
            show_chat_input: false,
            show_stt: true,
            platform: "All Platforms".to_string(),
            event_type: "All Types".to_string(),
            outcome: "All Statuses".to_string(),
            chat_scale: 100,
            ..Default::default()
        };
        self.open = true;
    }

    pub fn open_edit(&mut self, preset: LiveLogPreset) {
        self.draft = preset;
        self.open = true;
    }

    pub fn ui(&mut self, ui: &mut Ui) -> Option<LiveLogPreset> {
        if !self.open {
            return None;
        }
        let mut saved = None;
        section_card(
            ui,
            "Edit Live Log Preset",
            "Configure filters and layout for this detached live feed window.",
            |ui| {
                ui.horizontal(|ui| {
                    ui.label("Name:");
                    ui.text_edit_singleline(&mut self.draft.name);
                });
                ui.horizontal(|ui| {
                    ui.label("Platform:");
                    egui::ComboBox::from_id_salt("preset_platform_combo")
                        .selected_text(&self.draft.platform)
                        .show_ui(ui, |ui| {
                            for p in ["All Platforms", "Twitch", "YouTube", "Kick", "TikTok"] {
                                ui.selectable_value(&mut self.draft.platform, p.to_string(), p);
                            }
                        });
                    ui.label("Session:");
                    egui::ComboBox::from_id_salt("preset_session_combo")
                        .selected_text(&self.draft.session_mode)
                        .show_ui(ui, |ui| {
                            ui.selectable_value(
                                &mut self.draft.session_mode,
                                "latest".to_string(),
                                "latest",
                            );
                            ui.selectable_value(
                                &mut self.draft.session_mode,
                                "all".to_string(),
                                "all",
                            );
                        });
                });
                ui.horizontal(|ui| {
                    ui.checkbox(&mut self.draft.hide_bots, "Hide Bots");
                    ui.checkbox(&mut self.draft.show_summary, "Show Summary");
                    ui.checkbox(&mut self.draft.show_chat_input, "Send Chat Bar");
                    ui.checkbox(&mut self.draft.show_stt, "Show STT");
                });
                ui.horizontal(|ui| {
                    let mut scale = if self.draft.chat_scale <= 0 {
                        100
                    } else {
                        self.draft.chat_scale
                    };
                    ui.label("Font Scale (%):");
                    if ui
                        .add(egui::Slider::new(&mut scale, 50..=250).suffix("%"))
                        .changed()
                    {
                        self.draft.chat_scale = scale;
                    }
                });
                ui.horizontal(|ui| {
                    if primary_button(ui, "Save Preset").clicked() {
                        if self.draft.name.trim().is_empty() {
                            self.draft.name = "Live Log".to_string();
                        }
                        saved = Some(self.draft.clone());
                        self.open = false;
                    }
                    if ui.button("Cancel").clicked() {
                        self.open = false;
                    }
                });
            },
        );
        saved
    }
}

/// Renders the Saved Live Log Views cards list.
pub fn render_live_log_presets_tab(
    ui: &mut Ui,
    presets: &[LiveLogPreset],
    editor: &mut PresetEditorState,
) -> Option<PresetTabAction> {
    let mut action = None;

    ui.horizontal(|ui| {
        ui.heading(RichText::new("Saved Live Log Views").color(COLOR_CHROME_WHITE));
        if primary_button(ui, "+ Add Live Log").clicked() {
            editor.open_new();
        }
    });
    ui.label(
        RichText::new(
            "Launch dedicated detached pop-out windows tailored for OBS docks or a second monitor.",
        )
        .size(12.0)
        .color(COLOR_DISABLED_SLATE),
    );
    ui.add_space(6.0);

    if let Some(saved) = editor.ui(ui) {
        action = Some(PresetTabAction::SavePreset(saved));
    }

    ScrollArea::vertical().show(ui, |ui| {
        for preset in presets {
            subgroup_box(ui, |ui| {
                ui.horizontal(|ui| {
                    ui.label(
                        RichText::new(&preset.name)
                            .strong()
                            .color(COLOR_CHROME_WHITE),
                    );
                    badge_pill_small(ui, &preset.session_mode, BadgeTone::Sky);
                    let plat = if preset.platform.is_empty() {
                        "All Platforms"
                    } else {
                        preset.platform.as_str()
                    };
                    badge_pill_small(ui, plat, BadgeTone::Slate);
                    if preset.hide_bots {
                        badge_pill_small(ui, "Hide Bots", BadgeTone::Emerald);
                    }
                    if preset.show_chat_input {
                        badge_pill_small(ui, "Send Chat", BadgeTone::Sky);
                    }
                    if preset.show_stt {
                        badge_pill_small(ui, "STT", BadgeTone::Purple);
                    }
                });
                ui.add_space(4.0);
                ui.horizontal(|ui| {
                    if primary_button(ui, "Open Window").clicked() {
                        action = Some(PresetTabAction::OpenWindow(preset.clone()));
                    }
                    if ui.button("Edit").clicked() {
                        editor.open_edit(preset.clone());
                    }
                    if danger_button(ui, "Delete", false).clicked() {
                        action = Some(PresetTabAction::DeletePreset(preset.id.clone()));
                    }
                });
            });
            ui.add_space(4.0);
        }
    });

    action
}
