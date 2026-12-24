//! Main [`ViewersTabView`] implementing search, filter pills, sorting, virtualized Obsidian
//! `row_card` list, Add/Edit modal dialog, and delete confirmation.

use std::collections::BTreeMap;
use std::sync::Arc;

use egui::{
    Align, Align2, Color32, CornerRadius, Frame, Id, Layout, Margin, RichText, Stroke, Ui, Vec2,
};
use tc_app::Session;
use tc_chat::resolve_effective_speed;
use tc_config::{clamp_pitch_semitones, Config, ViewerAccount, ViewerConfig};
use tc_ui_kit::{
    badge_pill_small, callout_banner, danger_button, empty_state, metric_tile, platform_color,
    platform_display_name, primary_button, row_card, section_card_with_header_right,
    subtle_divider, BadgeTone, UiContext, UiEvent, COLOR_CARD_BORDER, COLOR_CARD_SURFACE,
    COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_SLATE_MUTED,
};

use crate::editor::{platform_badge_tone, trigger_voice_preview, EditorAction, ViewerEditorState};
use crate::helpers::{
    clean_voice_display_name, compute_viewer_stats, effective_base_pitch, effective_base_speed,
    format_effective_pitch_hint, format_pitch_semitones, format_speed_summary,
    format_viewer_accounts_compact, format_viewer_accounts_title, has_custom_voice,
    primary_platform, primary_user_id, resolve_effective_pitch, sort_viewer_keys,
    viewer_matches_filter, viewer_matches_query, ViewerFilter, ViewerSort, ViewerStats,
};

/// Fixed row height used by `ScrollArea::show_rows` for virtualized viewer list rendering.
const VIEWER_ROW_HEIGHT: f32 = 76.0;

/// Viewers tab view providing chatter voice overrides, multi-platform account linking,
/// spoken nicknames, pitch/speed tuning, and ignore/allow moderation rules.
pub struct ViewersTabView {
    session: Arc<Session>,
    tts_enabled: bool,
    search_query: String,
    filter: ViewerFilter,
    sort: ViewerSort,
    cfg_snapshot: Config,
    filtered_keys: Vec<String>,
    stats: ViewerStats,
    enabled_models: Vec<String>,
    editor: ViewerEditorState,
    pending_delete: Option<(String, String)>,
}

impl ViewersTabView {
    /// Constructs a [`ViewersTabView`] synchronized with `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            tts_enabled: true,
            search_query: String::new(),
            filter: ViewerFilter::All,
            sort: ViewerSort::Name,
            cfg_snapshot: Config::default(),
            filtered_keys: Vec::new(),
            stats: ViewerStats::default(),
            enabled_models: Vec::new(),
            editor: ViewerEditorState::default(),
            pending_delete: None,
        };
        view.sync_from_config();
        view
    }

    /// Reloads viewer overrides, TTS state, and filter/sort cache from `self.session.config()`.
    pub fn sync_from_config(&mut self) {
        let cfg = self.session.config();
        self.tts_enabled = cfg.tts.enabled;
        self.enabled_models = cfg.tts.effective_enabled_models();
        self.cfg_snapshot = cfg;
        self.rebuild_filtered_keys();
    }

    /// Handles incoming reactive [`UiEvent`]s pushed by the shell's `UiBus`.
    pub fn handle_event(&mut self, event: &UiEvent) {
        if matches!(event, UiEvent::ConfigChanged) {
            self.sync_from_config();
        }
    }

    /// Populates realistic sample viewer profiles into the session for demos and docshots.
    pub fn seed_demo_data(&mut self) {
        let demo_entries: Vec<(&str, ViewerConfig)> = vec![
            (
                "twitch:mrpoundsign",
                ViewerConfig {
                    platform: "twitch".into(),
                    user_id: "mrpoundsign".into(),
                    accounts: vec![
                        ViewerAccount {
                            platform: "twitch".into(),
                            user_id: "mrpoundsign".into(),
                        },
                        ViewerAccount {
                            platform: "youtube".into(),
                            user_id: "@MrPoundSignYT".into(),
                        },
                    ],
                    voice: "am_adam".into(),
                    speed: 1.05,
                    pitch: -1.5,
                    nickname: "Pound".into(),
                    ignored: false,
                    allowed: true,
                },
            ),
            (
                "twitch:sarahfan",
                ViewerConfig {
                    platform: "twitch".into(),
                    user_id: "SarahFan".into(),
                    accounts: vec![ViewerAccount {
                        platform: "twitch".into(),
                        user_id: "SarahFan".into(),
                    }],
                    voice: "af_sarah".into(),
                    speed: 1.2,
                    pitch: 2.0,
                    nickname: "Sarah".into(),
                    ignored: false,
                    allowed: false,
                },
            ),
            (
                "kick:highchipmunk",
                ViewerConfig {
                    platform: "kick".into(),
                    user_id: "HighChipmunk".into(),
                    accounts: vec![
                        ViewerAccount {
                            platform: "kick".into(),
                            user_id: "HighChipmunk".into(),
                        },
                        ViewerAccount {
                            platform: "tiktok".into(),
                            user_id: "chipmunk.live".into(),
                        },
                    ],
                    voice: String::new(),
                    speed: 0.0,
                    pitch: 4.5,
                    nickname: String::new(),
                    ignored: false,
                    allowed: true,
                },
            ),
            (
                "youtube:spambot_99",
                ViewerConfig {
                    platform: "youtube".into(),
                    user_id: "spambot_99".into(),
                    accounts: vec![ViewerAccount {
                        platform: "youtube".into(),
                        user_id: "spambot_99".into(),
                    }],
                    voice: "bm_george".into(),
                    speed: 1.0,
                    pitch: 0.0,
                    nickname: String::new(),
                    ignored: true,
                    allowed: false,
                },
            ),
            (
                "tiktok:cozyreader",
                ViewerConfig {
                    platform: "tiktok".into(),
                    user_id: "cozyreader".into(),
                    accounts: vec![ViewerAccount {
                        platform: "tiktok".into(),
                        user_id: "cozyreader".into(),
                    }],
                    voice: "af_bella".into(),
                    speed: 0.9,
                    pitch: 0.0,
                    nickname: "Cozy".into(),
                    ignored: false,
                    allowed: false,
                },
            ),
        ];

        let _ = self.session.update_config(|cfg| {
            for (k, v) in demo_entries {
                cfg.viewers.insert(k.to_string(), v);
            }
        });
        self.sync_from_config();
    }

    /// Returns the currently visible (filtered + sorted) viewer map keys.
    pub fn visible_keys(&self) -> &[String] {
        &self.filtered_keys
    }

    /// Returns the total number of configured viewer overrides.
    pub fn viewer_count(&self) -> usize {
        self.cfg_snapshot.viewers.len()
    }

    /// Returns the currently active filter pill.
    pub fn filter(&self) -> ViewerFilter {
        self.filter
    }

    /// Sets the active filter pill and refreshes the visible list.
    pub fn set_filter(&mut self, filter: ViewerFilter) {
        if self.filter != filter {
            self.filter = filter;
            self.rebuild_filtered_keys();
        }
    }

    /// Returns the currently active sort order.
    pub fn sort(&self) -> ViewerSort {
        self.sort
    }

    /// Sets the active sort order and refreshes the visible list.
    pub fn set_sort(&mut self, sort: ViewerSort) {
        if self.sort != sort {
            self.sort = sort;
            self.rebuild_filtered_keys();
        }
    }

    /// Sets the search query string and refreshes the visible list.
    pub fn set_search_query(&mut self, query: impl Into<String>) {
        self.search_query = query.into();
        self.rebuild_filtered_keys();
    }

    /// Opens the Add Viewer modal dialog.
    pub fn open_add_dialog(&mut self) {
        self.editor.open_add();
    }

    /// Opens the Edit Viewer modal dialog for `key` if it exists in config.
    pub fn open_edit_dialog(&mut self, key: &str) {
        if let Some(vc) = self.cfg_snapshot.viewers.get(key) {
            self.editor.open_edit(key, vc);
        }
    }

    /// Returns a shared reference to the editor modal state.
    pub fn editor(&self) -> &ViewerEditorState {
        &self.editor
    }

    /// Returns a mutable reference to the editor modal state.
    pub fn editor_mut(&mut self) -> &mut ViewerEditorState {
        &mut self.editor
    }

    /// Deletes a viewer override directly from `self.session` and refreshes the list.
    pub fn delete_viewer(&mut self, key: &str) {
        let lower = key.to_ascii_lowercase();
        let _ = self.session.update_config(|cfg| {
            cfg.viewers.remove(key);
            cfg.viewers.remove(&lower);
        });
        self.sync_from_config();
    }

    /// Renders the complete Viewers tab UI including stats row, toolbar, virtualized list,
    /// Add/Edit modal dialog, and delete confirmation dialog.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        // Keep lightweight view stats synchronized with any external config change.
        if self.cfg_snapshot.viewers != self.session.config_snapshot().viewers
            || self.cfg_snapshot.tts.enabled != self.session.config_snapshot().tts.enabled
        {
            self.sync_from_config();
        }

        // KPI stats row
        ui.columns(4, |cols| {
            metric_tile(
                &mut cols[0],
                "Configured Overrides",
                &self.stats.total.to_string(),
                BadgeTone::Sky,
            );
            metric_tile(
                &mut cols[1],
                "Custom Voices",
                &self.stats.custom_voice.to_string(),
                BadgeTone::Purple,
            );
            metric_tile(
                &mut cols[2],
                "Always Allowed",
                &self.stats.allowed.to_string(),
                BadgeTone::Emerald,
            );
            metric_tile(
                &mut cols[3],
                "Ignored / Muted",
                &self.stats.ignored.to_string(),
                BadgeTone::Rose,
            );
        });

        ui.add_space(10.0);

        let mut open_add = false;
        let mut edit_target: Option<String> = None;
        let mut delete_request: Option<(String, String)> = None;
        let mut test_voice_request: Option<(String, String, f32, f32)> = None;

        section_card_with_header_right(
            ui,
            "Viewer Voice & Moderation Overrides",
            "Assign custom neural voices, pitch/speed offsets, spoken nicknames, and allow/ignore rules across linked platforms",
            |ui| {
                if primary_button(ui, "+ Add Viewer").clicked() {
                    open_add = true;
                }
            },
            |ui| {
                self.render_toolbar(ui);
                ui.add_space(8.0);
                self.render_filter_pills(ui);
                ui.add_space(10.0);
                subtle_divider(ui);
                ui.add_space(8.0);

                if self.filtered_keys.is_empty() {
                    let (title, subtitle) = if self.stats.total == 0 {
                        (
                            "No viewer overrides configured.",
                            "Click \"+ Add Viewer\" to assign a custom voice, nickname, or moderation rule.",
                        )
                    } else {
                        (
                            "No viewers match your search or filter.",
                            "Try clearing the search box or switching to the All filter.",
                        )
                    };
                    empty_state(ui, title, subtitle);
                } else {
                    let total_rows = self.filtered_keys.len();
                    let list_height = (ui.available_height() - 56.0).max(220.0);
                    egui::ScrollArea::vertical()
                        .id_salt("tc_viewers_list_scroll")
                        .max_height(list_height)
                        .auto_shrink([false, false])
                        .show_rows(ui, VIEWER_ROW_HEIGHT, total_rows, |ui, row_range| {
                            for idx in row_range {
                                let key = &self.filtered_keys[idx];
                                let Some(vc) = self.cfg_snapshot.viewers.get(key) else {
                                    continue;
                                };
                                ui.push_id(key, |ui| {
                                    let row_action = render_viewer_row(
                                        ui,
                                        key,
                                        vc,
                                        &self.cfg_snapshot,
                                        self.tts_enabled,
                                    );
                                    match row_action {
                                        RowAction::None => {}
                                        RowAction::Edit => edit_target = Some(key.clone()),
                                        RowAction::Delete => {
                                            delete_request = Some((
                                                key.clone(),
                                                format_viewer_accounts_title(vc),
                                            ));
                                        }
                                        RowAction::TestVoice => {
                                            let plat = primary_platform(vc);
                                            let base_spd =
                                                effective_base_speed(&self.cfg_snapshot, &plat);
                                            let base_pitch =
                                                effective_base_pitch(&self.cfg_snapshot, &plat);
                                            let eff_spd =
                                                resolve_effective_speed(base_spd, vc.speed);
                                            let eff_pitch =
                                                resolve_effective_pitch(base_pitch, vc.pitch);
                                            let voice = if vc.voice.trim().is_empty() {
                                                self.cfg_snapshot.effective_chat_rules(&plat).voice
                                            } else {
                                                vc.voice.clone()
                                            };
                                            let speaker = if !vc.nickname.trim().is_empty() {
                                                vc.nickname.trim().to_string()
                                            } else {
                                                primary_user_id(vc)
                                            };
                                            test_voice_request =
                                                Some((speaker, voice, eff_spd, eff_pitch));
                                        }
                                    }
                                });
                            }
                        });
                }

                ui.add_space(10.0);
                callout_banner(
                    ui,
                    "Voice Priority: Viewer Override > Event Voice > Platform Override > Global Default Voice. Click Edit on any row to link multiple platform accounts.",
                    BadgeTone::Sky,
                );
            },
        );

        if open_add {
            self.open_add_dialog();
        }
        if let Some(key) = edit_target {
            self.open_edit_dialog(&key);
        }
        if let Some(req) = delete_request {
            self.pending_delete = Some(req);
        }
        if let Some((speaker, voice, eff_spd, eff_pitch)) = test_voice_request {
            trigger_voice_preview(ctx, &self.session, &speaker, &voice, eff_spd, eff_pitch);
        }

        // Add/Edit modal dialog
        let editor_action = self.editor.ui(
            ui.ctx(),
            ctx,
            &self.cfg_snapshot,
            self.tts_enabled,
            &self.enabled_models,
        );
        if let EditorAction::Saved { title, .. } = editor_action {
            self.sync_from_config();
            let msg = format!("Saved override for {title}");
            ctx.set_status(msg.clone());
            ctx.toast_success(msg);
        }

        // Delete confirmation modal
        self.render_delete_confirm(ui.ctx(), ctx);
    }

    fn render_toolbar(&mut self, ui: &mut Ui) {
        let mut query_changed = false;
        let mut sort_changed = false;

        ui.horizontal(|ui| {
            ui.label(RichText::new("Search:").size(12.5).color(COLOR_SLATE_MUTED));
            let search_w = (ui.available_width() - 320.0).clamp(180.0, 480.0);
            if ui
                .add(
                    egui::TextEdit::singleline(&mut self.search_query)
                        .hint_text("Search viewer overrides by name, alias, platform, or ID...")
                        .desired_width(search_w),
                )
                .changed()
            {
                query_changed = true;
            }
            if !self.search_query.is_empty() && ui.small_button("Clear").clicked() {
                self.search_query.clear();
                query_changed = true;
            }

            ui.add_space(10.0);
            ui.label(RichText::new("Sort:").size(12.5).color(COLOR_SLATE_MUTED));
            egui::ComboBox::from_id_salt("tc_viewers_sort_selector")
                .selected_text(self.sort.label())
                .width(105.0)
                .show_ui(ui, |ui| {
                    for &s in ViewerSort::ALL {
                        if ui.selectable_value(&mut self.sort, s, s.label()).changed() {
                            sort_changed = true;
                        }
                    }
                });

            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                ui.label(
                    RichText::new(format!(
                        "Showing {} of {} configured overrides",
                        self.filtered_keys.len(),
                        self.stats.total
                    ))
                    .size(12.0)
                    .color(COLOR_DISABLED_SLATE),
                );
            });
        });

        if query_changed || sort_changed {
            self.rebuild_filtered_keys();
        }
    }

    fn render_filter_pills(&mut self, ui: &mut Ui) {
        let mut next_filter = self.filter;
        ui.horizontal(|ui| {
            ui.label(
                RichText::new("Filter:")
                    .size(12.0)
                    .color(COLOR_DISABLED_SLATE),
            );
            for &f in ViewerFilter::ALL {
                let count = match f {
                    ViewerFilter::All => self.stats.total,
                    ViewerFilter::CustomVoice => self.stats.custom_voice,
                    ViewerFilter::Ignored => self.stats.ignored,
                    ViewerFilter::Allowed => self.stats.allowed,
                };
                let active = self.filter == f;
                let (fill, stroke, text_color) = if active {
                    match f {
                        ViewerFilter::All => BadgeTone::Sky.colors(),
                        ViewerFilter::CustomVoice => BadgeTone::Purple.colors(),
                        ViewerFilter::Ignored => BadgeTone::Rose.colors(),
                        ViewerFilter::Allowed => BadgeTone::Emerald.colors(),
                    }
                } else {
                    (
                        Color32::from_rgb(0x14, 0x1E, 0x30),
                        Color32::from_rgb(0x2D, 0x3E, 0x57),
                        COLOR_SLATE_MUTED,
                    )
                };
                let label = format!("{} ({count})", f.label());
                let btn =
                    egui::Button::new(RichText::new(label).size(12.0).strong().color(text_color))
                        .fill(fill)
                        .stroke(Stroke::new(if active { 1.4 } else { 1.0 }, stroke))
                        .corner_radius(CornerRadius::same(14));
                if ui.add(btn).clicked() {
                    next_filter = f;
                }
            }
        });
        if next_filter != self.filter {
            self.set_filter(next_filter);
        }
    }

    fn render_delete_confirm(&mut self, egui_ctx: &egui::Context, ctx: &mut UiContext) {
        let Some((key, title)) = self.pending_delete.clone() else {
            return;
        };
        let mut keep_open = true;
        let mut confirm_delete = false;
        let mut cancel_delete = false;
        let frame = Frame::NONE
            .fill(COLOR_CARD_SURFACE)
            .stroke(Stroke::new(1.5, COLOR_CARD_BORDER))
            .corner_radius(CornerRadius::same(10))
            .inner_margin(Margin::same(16));

        egui::Window::new("Delete Override")
            .id(Id::unique("tc_viewer_delete_confirm"))
            .open(&mut keep_open)
            .collapsible(false)
            .resizable(false)
            .anchor(Align2::CENTER_CENTER, Vec2::ZERO)
            .fixed_size(Vec2::new(440.0, 150.0))
            .frame(frame)
            .show(egui_ctx, |ui| {
                ui.label(
                    RichText::new(format!("Remove voice override for {title}?"))
                        .size(13.5)
                        .color(COLOR_CHROME_WHITE),
                );
                ui.add_space(16.0);
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if danger_button(ui, "Delete", true).clicked() {
                        confirm_delete = true;
                    }
                    ui.add_space(6.0);
                    if ui.button("Cancel").clicked() {
                        cancel_delete = true;
                    }
                });
            });

        if confirm_delete {
            self.delete_viewer(&key);
            self.pending_delete = None;
            ctx.set_status("Override removed.");
            ctx.toast_info(format!("Removed override for {title}"));
        } else if !keep_open || cancel_delete {
            self.pending_delete = None;
        }
    }

    fn rebuild_filtered_keys(&mut self) {
        self.stats = compute_viewer_stats(&self.cfg_snapshot.viewers);
        let viewers: &BTreeMap<String, ViewerConfig> = &self.cfg_snapshot.viewers;
        let mut keys: Vec<String> = viewers
            .iter()
            .filter(|(k, vc)| {
                viewer_matches_filter(vc, self.filter)
                    && viewer_matches_query(k, vc, &self.search_query)
            })
            .map(|(k, _)| k.clone())
            .collect();
        sort_viewer_keys(viewers, &mut keys, self.sort);
        self.filtered_keys = keys;
    }
}

enum RowAction {
    None,
    TestVoice,
    Edit,
    Delete,
}

fn render_viewer_row(
    ui: &mut Ui,
    _key: &str,
    vc: &ViewerConfig,
    cfg: &Config,
    tts_enabled: bool,
) -> RowAction {
    let mut action = RowAction::None;
    let accs = vc.effective_accounts();
    let plat = primary_platform(vc);
    let tone = if vc.allowed {
        BadgeTone::Emerald
    } else if vc.ignored {
        BadgeTone::Rose
    } else if has_custom_voice(vc) {
        BadgeTone::Sky
    } else {
        BadgeTone::Slate
    };
    let (_, _, accent) = tone.colors();

    let card_resp = row_card(ui, |ui| {
        ui.horizontal(|ui| {
            // Left semantic accent bar
            let (bar_rect, _) = ui.allocate_exact_size(Vec2::new(3.5, 44.0), egui::Sense::hover());
            ui.painter()
                .rect_filled(bar_rect, CornerRadius::same(2), accent);
            ui.add_space(6.0);

            // Center text info
            let info_width = (ui.available_width() - 220.0).max(160.0);
            ui.allocate_ui_with_layout(
                Vec2::new(info_width, 46.0),
                Layout::top_down(Align::LEFT),
                |ui| {
                    // Title row: linked platform accounts + nickname + status pills
                    ui.horizontal(|ui| {
                        let dot_color = platform_color(&plat);
                        let (dot_rect, _) =
                            ui.allocate_exact_size(Vec2::splat(8.0), egui::Sense::hover());
                        ui.painter()
                            .circle_filled(dot_rect.center(), 4.0, dot_color);

                        let compact_accounts = format_viewer_accounts_compact(vc);
                        ui.label(
                            RichText::new(compact_accounts)
                                .size(13.5)
                                .strong()
                                .color(COLOR_CHROME_WHITE),
                        );

                        if vc.allowed {
                            badge_pill_small(ui, "Allowed", BadgeTone::Emerald);
                        }
                        if vc.ignored {
                            badge_pill_small(ui, "Ignored", BadgeTone::Rose);
                        }
                        if !vc.nickname.is_empty() {
                            badge_pill_small(
                                ui,
                                &format!("Spoken: {}", vc.nickname),
                                BadgeTone::Slate,
                            );
                        }
                        if accs.len() > 1 {
                            badge_pill_small(
                                ui,
                                &format!("+{} Linked", accs.len() - 1),
                                platform_badge_tone(&accs[1].platform),
                            );
                        }
                    });

                    // Meta row: voice + speed + pitch offset badge
                    ui.horizontal(|ui| {
                        if tts_enabled {
                            let voice_name = clean_voice_display_name(&vc.voice);
                            let base_spd = effective_base_speed(cfg, &plat);
                            let base_pitch = effective_base_pitch(cfg, &plat);
                            let speed_summary = format_speed_summary(base_spd, vc.speed);
                            let pitch_clamped = clamp_pitch_semitones(vc.pitch);
                            let pitch_badge = format_pitch_semitones(pitch_clamped);
                            let pitch_hint = format_effective_pitch_hint(base_pitch, pitch_clamped);

                            if vc.ignored {
                                ui.label(
                                    RichText::new(format!(
                                        "Silenced  •  Saved voice: {voice_name}  •  Speed: {speed_summary}"
                                    ))
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                                );
                            } else {
                                ui.label(
                                    RichText::new(voice_name)
                                        .size(12.5)
                                        .strong()
                                        .color(COLOR_SKY_SOFT),
                                );
                                ui.label(
                                    RichText::new(format!("•  Speed: {speed_summary}"))
                                        .size(12.0)
                                        .color(COLOR_DISABLED_SLATE),
                                );
                            }

                            let pitch_tone = if pitch_clamped != 0.0 {
                                BadgeTone::Sky
                            } else {
                                BadgeTone::Slate
                            };
                            badge_pill_small(ui, &pitch_badge, pitch_tone)
                                .on_hover_text(pitch_hint);
                        } else if accs.len() > 1 {
                            let linked = accs[1..]
                                .iter()
                                .map(|a| {
                                    format!("{} ({})", a.user_id, platform_display_name(&a.platform))
                                })
                                .collect::<Vec<_>>()
                                .join(", ");
                            ui.label(
                                RichText::new(format!("Linked: {linked}"))
                                    .size(12.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        }
                    });
                },
            );

            // Right action buttons
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                if danger_button(ui, "Delete", false).clicked() {
                    action = RowAction::Delete;
                }
                ui.add_space(4.0);
                if ui.button("Edit").clicked() {
                    action = RowAction::Edit;
                }
                if tts_enabled {
                    ui.add_space(4.0);
                    if ui.button("Test Voice").clicked() {
                        action = RowAction::TestVoice;
                    }
                }
            });
        });
    });

    card_resp.on_hover_text(format_viewer_accounts_title(vc));
    action
}
