//! Triggers & Timers sub-tab: Event triggers, interval timers, and Cross-Link Inspector.

use egui::{RichText, ScrollArea, Ui};
use tc_config::{BotTimerDef, BotTriggerDef, Config};
use tc_ui_kit::{
    badge_pill_small, danger_button, empty_state, form_row, primary_button, row_card,
    row_card_selected, section_card, subgroup_box, toggle_switch, BadgeTone, COLOR_DISABLED_SLATE,
    COLOR_SKY_SOFT, COLOR_STATUS_GRAY, COLOR_SUCCESS_GREEN,
};

use crate::clipboard::new_bot_item_id;
use crate::filter_sort::{
    collect_groups, compare_items, matches_group_filter, render_action_picker, render_group_chips,
    render_sort_combo, SortField, GROUP_FILTER_ALL,
};
use crate::labels::{
    format_timer_duration, option_label, OBS_EVENT_PRESET_OPTIONS, PLATFORM_EVENT_OPTIONS,
    PLATFORM_OPTIONS, TRIGGER_SOURCE_OPTIONS,
};
use crate::links::{BotAssocKind, BotLinkIndex};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum TriggersSection {
    #[default]
    EventTriggers,
    IntervalTimers,
    CrossLinks,
}

/// Navigation jump emitted when clicking a pill inside the Cross-Link Inspector.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum LinkJumpTarget {
    Action(String),
    Command(String),
    Trigger(String),
    Timer(String),
    VoiceCommand(String),
}

/// UI state for the Triggers & Timers sub-tab.
#[derive(Debug, Clone)]
pub struct TriggersTabState {
    pub section: TriggersSection,
    // Triggers
    pub trg_search: String,
    pub trg_group_filter: String,
    pub trg_sort: SortField,
    pub selected_trg_id: Option<String>,
    // Timers
    pub tmr_search: String,
    pub tmr_group_filter: String,
    pub tmr_sort: SortField,
    pub selected_tmr_id: Option<String>,
    // Cross-Link Inspector
    pub link_search: String,
}

impl Default for TriggersTabState {
    fn default() -> Self {
        Self {
            section: TriggersSection::EventTriggers,
            trg_search: String::new(),
            trg_group_filter: GROUP_FILTER_ALL.to_string(),
            trg_sort: SortField::Name,
            selected_trg_id: None,
            tmr_search: String::new(),
            tmr_group_filter: GROUP_FILTER_ALL.to_string(),
            tmr_sort: SortField::Name,
            selected_tmr_id: None,
            link_search: String::new(),
        }
    }
}

impl TriggersTabState {
    /// Returns `(config_changed, optional_navigation_jump)`.
    pub fn ui(
        &mut self,
        ui: &mut Ui,
        full_cfg: &mut Config,
        link_index: &BotLinkIndex,
    ) -> (bool, Option<LinkJumpTarget>) {
        let mut changed = false;

        ui.horizontal(|ui| {
            for (sec, lbl) in [
                (
                    TriggersSection::EventTriggers,
                    format!("Event Triggers ({})", full_cfg.bot.triggers.len()),
                ),
                (
                    TriggersSection::IntervalTimers,
                    format!("Interval Timers ({})", full_cfg.bot.timers.len()),
                ),
                (
                    TriggersSection::CrossLinks,
                    format!(
                        "Cross-Link Inspector ({} actions)",
                        full_cfg.bot.actions.len()
                    ),
                ),
            ] {
                if ui.selectable_label(self.section == sec, lbl).clicked() {
                    self.section = sec;
                }
            }
        });
        ui.add_space(6.0);

        let jump = match self.section {
            TriggersSection::EventTriggers => {
                let (c, j) = self.render_triggers(ui, full_cfg);
                changed |= c;
                j.map(LinkJumpTarget::Action)
            }
            TriggersSection::IntervalTimers => {
                let (c, j) = self.render_timers(ui, full_cfg);
                changed |= c;
                j.map(LinkJumpTarget::Action)
            }
            TriggersSection::CrossLinks => self.render_cross_links(ui, full_cfg, link_index),
        };

        (changed, jump)
    }

    fn filtered_sorted_triggers(&self, trgs: &[BotTriggerDef]) -> Vec<usize> {
        let q = self.trg_search.trim().to_ascii_lowercase();
        let mut indices: Vec<usize> = trgs
            .iter()
            .enumerate()
            .filter(|(_, t)| {
                if !matches_group_filter(&t.group, &self.trg_group_filter) {
                    return false;
                }
                if q.is_empty() {
                    return true;
                }
                t.name.to_ascii_lowercase().contains(&q)
                    || t.group.to_ascii_lowercase().contains(&q)
                    || t.source.to_ascii_lowercase().contains(&q)
                    || t.event_kind.to_ascii_lowercase().contains(&q)
                    || t.platform.to_ascii_lowercase().contains(&q)
            })
            .map(|(i, _)| i)
            .collect();

        indices.sort_by(|&a, &b| {
            let ta = &trgs[a];
            let tb = &trgs[b];
            compare_items(
                self.trg_sort,
                if ta.name.is_empty() {
                    &ta.event_kind
                } else {
                    &ta.name
                },
                &ta.group,
                ta.enabled,
                if tb.name.is_empty() {
                    &tb.event_kind
                } else {
                    &tb.name
                },
                &tb.group,
                tb.enabled,
            )
        });
        indices
    }

    fn render_triggers(&mut self, ui: &mut Ui, full_cfg: &mut Config) -> (bool, Option<String>) {
        let mut changed = false;
        let mut jump_action = None;

        section_card(
            ui,
            "Event Triggers",
            "React to platform events, OBS state changes, plugin triggers, and global hotkeys.",
            |ui| {
                let groups = collect_groups(full_cfg.bot.triggers.iter().map(|t| t.group.as_str()));
                let has_ungrouped = full_cfg
                    .bot
                    .triggers
                    .iter()
                    .any(|t| t.group.trim().is_empty());

                ui.horizontal(|ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.trg_search)
                            .hint_text("Search triggers, source, event...")
                            .desired_width(240.0),
                    );
                    render_sort_combo(ui, "trg_sort", &mut self.trg_sort);
                    ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                        if primary_button(ui, "+ New Trigger").clicked() {
                            let id = new_bot_item_id("trg");
                            full_cfg.bot.triggers.push(BotTriggerDef {
                                id: id.clone(),
                                name: "New Trigger".to_string(),
                                enabled: true,
                                source: "platform_event".to_string(),
                                event_kind: "follow".to_string(),
                                action_id: full_cfg
                                    .bot
                                    .actions
                                    .first()
                                    .map(|a| a.id.clone())
                                    .unwrap_or_default(),
                                ..Default::default()
                            });
                            self.selected_trg_id = Some(id);
                            changed = true;
                        }
                    });
                });
                ui.add_space(4.0);
                render_group_chips(ui, &groups, has_ungrouped, &mut self.trg_group_filter);
                ui.add_space(6.0);

                let visible = self.filtered_sorted_triggers(&full_cfg.bot.triggers);
                let panel_h = (ui.available_height() - 12.0).max(280.0);
                let side_w = (ui.available_width() * 0.30).clamp(210.0, 320.0);

                ui.horizontal_top(|ui| {
                    ui.allocate_ui_with_layout(
                        egui::vec2(side_w, panel_h),
                        egui::Layout::top_down(egui::Align::Min),
                        |ui| {
                        ScrollArea::vertical()
                            .id_salt("trg_list_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                                if visible.is_empty() {
                                    empty_state(
                                        ui,
                                        "No triggers",
                                        "Click + New Trigger to react to stream or OBS events.",
                                    );
                                    return;
                                }
                                for idx in &visible {
                                    let trg = &full_cfg.bot.triggers[*idx];
                                    let selected =
                                        self.selected_trg_id.as_deref() == Some(trg.id.as_str());
                                    let resp = row_card_selected(ui, selected, |ui| {
                                        ui.horizontal(|ui| {
                                            let dot = if trg.enabled {
                                                COLOR_SUCCESS_GREEN
                                            } else {
                                                COLOR_STATUS_GRAY
                                            };
                                            let (dr, _) = ui.allocate_exact_size(
                                                egui::vec2(8.0, 8.0),
                                                egui::Sense::hover(),
                                            );
                                            ui.painter().circle_filled(dr.center(), 4.0, dot);
                                            ui.label(RichText::new(&trg.name).strong().size(12.5));
                                        });
                                        ui.horizontal_wrapped(|ui| {
                                            let tone = match trg.source.as_str() {
                                                "obs_event" => BadgeTone::Purple,
                                                "plugin_trigger" => BadgeTone::Amber,
                                                "hotkey" => BadgeTone::Emerald,
                                                _ => BadgeTone::Sky,
                                            };
                                            badge_pill_small(ui, &trg.event_kind, tone);
                                            if !trg.group.is_empty() {
                                                badge_pill_small(ui, &trg.group, BadgeTone::Slate);
                                            }
                                        });
                                    });
                                    if resp.interact(egui::Sense::click()).clicked() {
                                        self.selected_trg_id = Some(trg.id.clone());
                                    }
                                    ui.add_space(4.0);
                                }
                            });
                    });

                    ui.add_space(2.0);
                    let (sep_rect, _) =
                        ui.allocate_exact_size(egui::vec2(1.0, panel_h), egui::Sense::hover());
                    ui.painter()
                        .rect_filled(sep_rect, 0.0, ui.visuals().widgets.noninteractive.bg_stroke.color);
                    ui.add_space(4.0);

                    let actions_snapshot = full_cfg.bot.actions.clone();
                    let right_w = ui.available_width().max(320.0);
                    ui.allocate_ui_with_layout(
                        egui::vec2(right_w, panel_h),
                        egui::Layout::top_down(egui::Align::Min),
                        |ui| {
                        ScrollArea::vertical()
                            .id_salt("trg_detail_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                        let sel_idx = self
                            .selected_trg_id
                            .as_deref()
                            .and_then(|id| full_cfg.bot.triggers.iter().position(|t| t.id == id));
                        let Some(idx) = sel_idx else {
                            empty_state(
                                ui,
                                "Select a trigger",
                                "Pick a trigger on the left to configure its source, filters, and target action.",
                            );
                            return;
                        };
                        let mut delete_me = false;
                        let trg = &mut full_cfg.bot.triggers[idx];

                        ui.horizontal(|ui| {
                            changed |= toggle_switch(ui, &mut trg.enabled).changed();
                            ui.label(if trg.enabled { "Enabled" } else { "Disabled" });
                            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                                if danger_button(ui, "Delete", false).clicked() {
                                    delete_me = true;
                                }
                            });
                        });
                        ui.add_space(6.0);

                        form_row(ui, 130.0, "Name", |ui| {
                            changed |= ui
                                .add(egui::TextEdit::singleline(&mut trg.name).desired_width(240.0))
                                .changed();
                        });
                        form_row(ui, 130.0, "Group / Category", |ui| {
                            changed |= ui
                                .add(egui::TextEdit::singleline(&mut trg.group).desired_width(240.0))
                                .changed();
                        });
                        form_row(ui, 130.0, "Source", |ui| {
                            let lbl = option_label(TRIGGER_SOURCE_OPTIONS, &trg.source);
                            egui::ComboBox::from_id_salt(("trg_src", &trg.id))
                                .selected_text(lbl)
                                .show_ui(ui, |ui| {
                                    for opt in TRIGGER_SOURCE_OPTIONS {
                                        if ui
                                            .selectable_label(
                                                trg.source.eq_ignore_ascii_case(opt.key),
                                                opt.label,
                                            )
                                            .clicked()
                                        {
                                            trg.source = opt.key.to_string();
                                            changed = true;
                                        }
                                    }
                                });
                        });

                        match trg.source.as_str() {
                            "obs_event" => {
                                form_row(ui, 130.0, "OBS Event", |ui| {
                                    let lbl = option_label(OBS_EVENT_PRESET_OPTIONS, &trg.event_kind);
                                    egui::ComboBox::from_id_salt(("trg_obs_ev", &trg.id))
                                        .selected_text(lbl)
                                        .show_ui(ui, |ui| {
                                            for opt in OBS_EVENT_PRESET_OPTIONS {
                                                if ui
                                                    .selectable_label(
                                                        trg.event_kind == opt.key,
                                                        opt.label,
                                                    )
                                                    .clicked()
                                                {
                                                    trg.event_kind = opt.key.to_string();
                                                    changed = true;
                                                }
                                            }
                                        });
                                });
                                form_row(ui, 130.0, "OBS Input Filter", |ui| {
                                    changed |= ui
                                        .add(
                                            egui::TextEdit::singleline(&mut trg.obs_input_filter)
                                                .hint_text("Optional input / source name")
                                                .desired_width(220.0),
                                        )
                                        .changed();
                                });
                                form_row(ui, 130.0, "Mute State Filter", |ui| {
                                    let cur = if trg.obs_mute_state.is_empty() {
                                        "any"
                                    } else {
                                        trg.obs_mute_state.as_str()
                                    };
                                    egui::ComboBox::from_id_salt(("trg_obs_mute", &trg.id))
                                        .selected_text(cur)
                                        .show_ui(ui, |ui| {
                                            for st in ["", "muted", "unmuted"] {
                                                let lbl = if st.is_empty() { "any" } else { st };
                                                if ui
                                                    .selectable_label(
                                                        trg.obs_mute_state == st,
                                                        lbl,
                                                    )
                                                    .clicked()
                                                {
                                                    trg.obs_mute_state = st.to_string();
                                                    changed = true;
                                                }
                                            }
                                        });
                                });
                            }
                            "plugin_trigger" | "hotkey" => {
                                form_row(ui, 130.0, "Trigger ID / Key", |ui| {
                                    changed |= ui
                                        .add(
                                            egui::TextEdit::singleline(&mut trg.event_kind)
                                                .hint_text(if trg.source == "hotkey" {
                                                    "e.g. Ctrl+Shift+F9"
                                                } else {
                                                    "plugin trigger id"
                                                })
                                                .desired_width(240.0),
                                        )
                                        .changed();
                                });
                            }
                            _ => {
                                form_row(ui, 130.0, "Platform", |ui| {
                                    let lbl = option_label(PLATFORM_OPTIONS, &trg.platform);
                                    egui::ComboBox::from_id_salt(("trg_plat", &trg.id))
                                        .selected_text(lbl)
                                        .show_ui(ui, |ui| {
                                            for opt in PLATFORM_OPTIONS {
                                                if ui
                                                    .selectable_label(
                                                        trg.platform.eq_ignore_ascii_case(opt.key),
                                                        opt.label,
                                                    )
                                                    .clicked()
                                                {
                                                    trg.platform = opt.key.to_string();
                                                    changed = true;
                                                }
                                            }
                                        });
                                });
                                form_row(ui, 130.0, "Event Kind", |ui| {
                                    let lbl = option_label(PLATFORM_EVENT_OPTIONS, &trg.event_kind);
                                    egui::ComboBox::from_id_salt(("trg_plat_ev", &trg.id))
                                        .selected_text(lbl)
                                        .show_ui(ui, |ui| {
                                            for opt in PLATFORM_EVENT_OPTIONS {
                                                if ui
                                                    .selectable_label(
                                                        trg.event_kind == opt.key,
                                                        opt.label,
                                                    )
                                                    .clicked()
                                                {
                                                    trg.event_kind = opt.key.to_string();
                                                    changed = true;
                                                }
                                            }
                                        });
                                });
                                form_row(ui, 130.0, "Amount Range", |ui| {
                                    ui.label("Min:");
                                    changed |= ui
                                        .add(egui::DragValue::new(&mut trg.min_amount).range(0.0..=1_000_000.0))
                                        .changed();
                                    ui.add_space(8.0);
                                    ui.label("Max:");
                                    changed |= ui
                                        .add(egui::DragValue::new(&mut trg.max_amount).range(0.0..=1_000_000.0))
                                        .changed();
                                });
                                form_row(ui, 130.0, "Reward / Filter", |ui| {
                                    changed |= ui
                                        .add(
                                            egui::TextEdit::singleline(&mut trg.reward_filter)
                                                .hint_text("Optional reward or item match")
                                                .desired_width(220.0),
                                        )
                                        .changed();
                                });
                            }
                        }

                        form_row(ui, 130.0, "Cooldowns (sec)", |ui| {
                            ui.label("Global:");
                            changed |= ui
                                .add(egui::DragValue::new(&mut trg.cooldown_sec).range(0..=3600))
                                .changed();
                            ui.add_space(8.0);
                            ui.label("User:");
                            changed |= ui
                                .add(egui::DragValue::new(&mut trg.user_cooldown_sec).range(0..=3600))
                                .changed();
                        });
                        form_row(ui, 130.0, "Consume TTS", |ui| {
                            changed |= ui
                                .checkbox(
                                    &mut trg.consume_tts,
                                    "Suppress default TTS readout when this trigger matches",
                                )
                                .changed();
                        });
                        form_row(ui, 130.0, "Target Action", |ui| {
                            let (c, j) = render_action_picker(
                                ui,
                                ("trg_act", &trg.id),
                                &mut trg.action_id,
                                &actions_snapshot,
                            );
                            changed |= c;
                            if j.is_some() {
                                jump_action = j;
                            }
                        });

                        if delete_me {
                            full_cfg.bot.triggers.remove(idx);
                            self.selected_trg_id = None;
                            changed = true;
                        }
                            });
                    });
                });
            },
        );

        (changed, jump_action)
    }

    fn filtered_sorted_timers(&self, timers: &[BotTimerDef]) -> Vec<usize> {
        let q = self.tmr_search.trim().to_ascii_lowercase();
        let mut indices: Vec<usize> = timers
            .iter()
            .enumerate()
            .filter(|(_, t)| {
                if !matches_group_filter(&t.group, &self.tmr_group_filter) {
                    return false;
                }
                q.is_empty()
                    || t.name.to_ascii_lowercase().contains(&q)
                    || t.group.to_ascii_lowercase().contains(&q)
            })
            .map(|(i, _)| i)
            .collect();

        indices.sort_by(|&a, &b| {
            let ta = &timers[a];
            let tb = &timers[b];
            compare_items(
                self.tmr_sort,
                &ta.name,
                &ta.group,
                ta.enabled,
                &tb.name,
                &tb.group,
                tb.enabled,
            )
        });
        indices
    }

    fn render_timers(&mut self, ui: &mut Ui, full_cfg: &mut Config) -> (bool, Option<String>) {
        let mut changed = false;
        let mut jump_action = None;

        section_card(
            ui,
            "Interval Timers",
            "Run scheduled actions automatically when interval, live status, and chat-line rules are met.",
            |ui| {
                subgroup_box(ui, |ui| {
                    ui.horizontal(|ui| {
                        ui.label(
                            RichText::new("Global Minimum Gap Between Timers (sec):")
                                .strong()
                                .size(12.0),
                        );
                        changed |= ui
                            .add(
                                egui::DragValue::new(&mut full_cfg.bot.timer_min_gap_seconds)
                                    .range(0..=3600),
                            )
                            .changed();
                        ui.label(
                            RichText::new(format!(
                                "({})",
                                format_timer_duration(full_cfg.bot.timer_min_gap_seconds)
                            ))
                            .size(11.5)
                            .color(COLOR_DISABLED_SLATE),
                        );
                    });
                });
                ui.add_space(6.0);

                let groups = collect_groups(full_cfg.bot.timers.iter().map(|t| t.group.as_str()));
                let has_ungrouped = full_cfg
                    .bot
                    .timers
                    .iter()
                    .any(|t| t.group.trim().is_empty());

                ui.horizontal(|ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.tmr_search)
                            .hint_text("Search timers...")
                            .desired_width(220.0),
                    );
                    render_sort_combo(ui, "tmr_sort", &mut self.tmr_sort);
                    ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                        if primary_button(ui, "+ New Timer").clicked() {
                            let id = new_bot_item_id("tmr");
                            full_cfg.bot.timers.push(BotTimerDef {
                                id: id.clone(),
                                name: "New Timer".to_string(),
                                enabled: true,
                                interval_seconds: 600,
                                live_only: true,
                                action_id: full_cfg
                                    .bot
                                    .actions
                                    .first()
                                    .map(|a| a.id.clone())
                                    .unwrap_or_default(),
                                ..Default::default()
                            });
                            self.selected_tmr_id = Some(id);
                            changed = true;
                        }
                    });
                });
                ui.add_space(4.0);
                render_group_chips(ui, &groups, has_ungrouped, &mut self.tmr_group_filter);
                ui.add_space(6.0);

                let visible = self.filtered_sorted_timers(&full_cfg.bot.timers);
                let panel_h = (ui.available_height() - 12.0).max(280.0);
                let side_w = (ui.available_width() * 0.30).clamp(210.0, 320.0);

                ui.horizontal_top(|ui| {
                    ui.allocate_ui_with_layout(
                        egui::vec2(side_w, panel_h),
                        egui::Layout::top_down(egui::Align::Min),
                        |ui| {
                        ScrollArea::vertical()
                            .id_salt("tmr_list_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                                if visible.is_empty() {
                                    empty_state(
                                        ui,
                                        "No timers",
                                        "Click + New Timer to schedule recurring actions.",
                                    );
                                    return;
                                }
                                for idx in &visible {
                                    let tmr = &full_cfg.bot.timers[*idx];
                                    let selected =
                                        self.selected_tmr_id.as_deref() == Some(tmr.id.as_str());
                                    let resp = row_card_selected(ui, selected, |ui| {
                                        ui.horizontal(|ui| {
                                            let dot = if tmr.enabled {
                                                COLOR_SUCCESS_GREEN
                                            } else {
                                                COLOR_STATUS_GRAY
                                            };
                                            let (dr, _) = ui.allocate_exact_size(
                                                egui::vec2(8.0, 8.0),
                                                egui::Sense::hover(),
                                            );
                                            ui.painter().circle_filled(dr.center(), 4.0, dot);
                                            ui.label(RichText::new(&tmr.name).strong().size(12.5));
                                        });
                                        ui.horizontal(|ui| {
                                            badge_pill_small(
                                                ui,
                                                &format!(
                                                    "Every {}",
                                                    format_timer_duration(tmr.interval_seconds)
                                                ),
                                                BadgeTone::Sky,
                                            );
                                            if tmr.live_only {
                                                badge_pill_small(ui, "Live Only", BadgeTone::Amber);
                                            }
                                        });
                                    });
                                    if resp.interact(egui::Sense::click()).clicked() {
                                        self.selected_tmr_id = Some(tmr.id.clone());
                                    }
                                    ui.add_space(4.0);
                                }
                            });
                    });

                    ui.add_space(2.0);
                    let (sep_rect, _) =
                        ui.allocate_exact_size(egui::vec2(1.0, panel_h), egui::Sense::hover());
                    ui.painter()
                        .rect_filled(sep_rect, 0.0, ui.visuals().widgets.noninteractive.bg_stroke.color);
                    ui.add_space(4.0);

                    let actions_snapshot = full_cfg.bot.actions.clone();
                    let right_w = ui.available_width().max(320.0);
                    ui.allocate_ui_with_layout(
                        egui::vec2(right_w, panel_h),
                        egui::Layout::top_down(egui::Align::Min),
                        |ui| {
                        ScrollArea::vertical()
                            .id_salt("tmr_detail_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                        let sel_idx = self
                            .selected_tmr_id
                            .as_deref()
                            .and_then(|id| full_cfg.bot.timers.iter().position(|t| t.id == id));
                        let Some(idx) = sel_idx else {
                            empty_state(
                                ui,
                                "Select a timer",
                                "Pick a timer on the left to adjust its interval and live gating.",
                            );
                            return;
                        };
                        let mut delete_me = false;
                        let tmr = &mut full_cfg.bot.timers[idx];
                        ui.horizontal(|ui| {
                            changed |= toggle_switch(ui, &mut tmr.enabled).changed();
                            ui.label(if tmr.enabled { "Enabled" } else { "Disabled" });
                            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                                if danger_button(ui, "Delete", false).clicked() {
                                    delete_me = true;
                                }
                            });
                        });
                        ui.add_space(6.0);

                        form_row(ui, 140.0, "Name", |ui| {
                            changed |= ui
                                .add(egui::TextEdit::singleline(&mut tmr.name).desired_width(240.0))
                                .changed();
                        });
                        form_row(ui, 140.0, "Group / Category", |ui| {
                            changed |= ui
                                .add(egui::TextEdit::singleline(&mut tmr.group).desired_width(240.0))
                                .changed();
                        });
                        form_row(ui, 140.0, "Interval (sec)", |ui| {
                            changed |= ui
                                .add(
                                    egui::DragValue::new(&mut tmr.interval_seconds)
                                        .range(5..=86_400),
                                )
                                .changed();
                            ui.label(
                                RichText::new(format!(
                                    "({})",
                                    format_timer_duration(tmr.interval_seconds)
                                ))
                                .size(11.5)
                                .color(COLOR_SKY_SOFT),
                            );
                        });
                        form_row(ui, 140.0, "Initial Delay (sec)", |ui| {
                            changed |= ui
                                .add(
                                    egui::DragValue::new(&mut tmr.initial_delay_seconds)
                                        .range(0..=86_400),
                                )
                                .changed();
                        });
                        form_row(ui, 140.0, "Min Chat Lines", |ui| {
                            changed |= ui
                                .add(egui::DragValue::new(&mut tmr.min_chat_lines).range(0..=1000))
                                .changed();
                        });
                        form_row(ui, 140.0, "Options", |ui| {
                            ui.vertical(|ui| {
                                changed |= ui
                                    .checkbox(&mut tmr.live_only, "Only fire when stream is live")
                                    .changed();
                                changed |= ui
                                    .checkbox(
                                        &mut tmr.reset_on_manual_run,
                                        "Reset interval when target action is run manually",
                                    )
                                    .changed();
                                changed |= ui
                                    .checkbox(
                                        &mut tmr.ignore_min_gap,
                                        "Ignore global minimum gap between timers",
                                    )
                                    .changed();
                            });
                        });
                        form_row(ui, 140.0, "Target Action", |ui| {
                            let (c, j) = render_action_picker(
                                ui,
                                ("tmr_act", &tmr.id),
                                &mut tmr.action_id,
                                &actions_snapshot,
                            );
                            changed |= c;
                            if j.is_some() {
                                jump_action = j;
                            }
                        });

                        if delete_me {
                            full_cfg.bot.timers.remove(idx);
                            self.selected_tmr_id = None;
                            changed = true;
                        }
                            });
                    });
                });
            },
        );

        (changed, jump_action)
    }

    fn render_cross_links(
        &mut self,
        ui: &mut Ui,
        full_cfg: &Config,
        link_index: &BotLinkIndex,
    ) -> Option<LinkJumpTarget> {
        let mut jump = None;
        section_card(
            ui,
            "Cross-Link Inspector",
            "See which commands, triggers, timers, voice commands, and actions invoke each action.",
            |ui| {
                ui.add(
                    egui::TextEdit::singleline(&mut self.link_search)
                        .hint_text("Filter actions or links...")
                        .desired_width(280.0),
                );
                ui.add_space(6.0);

                if !link_index.missing_refs.is_empty() {
                    subgroup_box(ui, |ui| {
                        ui.label(
                            RichText::new(format!(
                                "Missing Action References ({})",
                                link_index.missing_refs.len()
                            ))
                            .strong()
                            .color(egui::Color32::from_rgb(0xFC, 0xA5, 0xA5)),
                        );
                        for (src, target_id) in &link_index.missing_refs {
                            ui.label(
                                RichText::new(format!("• {src} -> missing ID {target_id}"))
                                    .size(11.5)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                        }
                    });
                    ui.add_space(6.0);
                }

                let q = self.link_search.trim().to_ascii_lowercase();
                ScrollArea::vertical()
                    .id_salt("cross_links_scroll")
                    .max_height((ui.available_height() - 12.0).max(280.0))
                    .auto_shrink([false, false])
                    .show(ui, |ui| {
                        for act in &full_cfg.bot.actions {
                            let incoming = link_index.incoming(&act.id);
                            let outgoing = link_index.outgoing(&act.id);
                            if !q.is_empty()
                                && !act.name.to_ascii_lowercase().contains(&q)
                                && !act.group.to_ascii_lowercase().contains(&q)
                                && !incoming
                                    .iter()
                                    .any(|l| l.label.to_ascii_lowercase().contains(&q))
                                && !outgoing
                                    .iter()
                                    .any(|l| l.label.to_ascii_lowercase().contains(&q))
                            {
                                continue;
                            }

                            row_card(ui, |ui| {
                                ui.horizontal(|ui| {
                                    if ui
                                        .link(
                                            RichText::new(if act.name.is_empty() {
                                                &act.id
                                            } else {
                                                &act.name
                                            })
                                            .strong()
                                            .size(13.0),
                                        )
                                        .clicked()
                                    {
                                        jump = Some(LinkJumpTarget::Action(act.id.clone()));
                                    }
                                    if !act.group.is_empty() {
                                        badge_pill_small(ui, &act.group, BadgeTone::Slate);
                                    }
                                    if incoming.is_empty() && outgoing.is_empty() {
                                        badge_pill_small(ui, "Unlinked", BadgeTone::Amber);
                                    }
                                });

                                if !incoming.is_empty() {
                                    ui.horizontal_wrapped(|ui| {
                                        ui.label(
                                            RichText::new("Invoked by:")
                                                .size(11.0)
                                                .color(COLOR_DISABLED_SLATE),
                                        );
                                        for link in incoming {
                                            let tag = format!(
                                                "[{}] {}",
                                                link.kind.short_prefix(),
                                                link.label
                                            );
                                            if ui
                                                .small_button(tag)
                                                .on_hover_text(&link.tooltip)
                                                .clicked()
                                            {
                                                jump = Some(match link.kind {
                                                    BotAssocKind::Command => {
                                                        LinkJumpTarget::Command(link.id.clone())
                                                    }
                                                    BotAssocKind::Trigger => {
                                                        LinkJumpTarget::Trigger(link.id.clone())
                                                    }
                                                    BotAssocKind::Timer => {
                                                        LinkJumpTarget::Timer(link.id.clone())
                                                    }
                                                    BotAssocKind::VoiceCommand => {
                                                        LinkJumpTarget::VoiceCommand(
                                                            link.id.clone(),
                                                        )
                                                    }
                                                    _ => LinkJumpTarget::Action(link.id.clone()),
                                                });
                                            }
                                        }
                                    });
                                }

                                if !outgoing.is_empty() {
                                    ui.horizontal_wrapped(|ui| {
                                        ui.label(
                                            RichText::new("Calls:")
                                                .size(11.0)
                                                .color(COLOR_DISABLED_SLATE),
                                        );
                                        for link in outgoing {
                                            let tag = format!(
                                                "[{}] {}",
                                                link.kind.short_prefix(),
                                                link.label
                                            );
                                            if ui
                                                .small_button(tag)
                                                .on_hover_text(&link.tooltip)
                                                .clicked()
                                                && link.kind != BotAssocKind::MissingAction
                                            {
                                                jump =
                                                    Some(LinkJumpTarget::Action(link.id.clone()));
                                            }
                                        }
                                    });
                                }
                            });
                            ui.add_space(4.0);
                        }
                    });
            },
        );
        jump
    }
}
