//! Queues & Variables sub-tab: execution queue editor with live stats +
//! declared Global/Session variables and runtime SQLite state inspector.

use std::collections::BTreeSet;

use egui::{RichText, ScrollArea, Ui};
use tc_bot::{QueueStat, SENSITIVE_VALUE_MASK};
use tc_config::{BotQueueDef, BotVariableDef, Config};
use tc_ui_kit::{
    badge_pill_small, danger_button, empty_state, form_row, primary_button, row_card, section_card,
    subgroup_box, toggle_switch, BadgeTone, UiContext, COLOR_DISABLED_SLATE, COLOR_SKY_SOFT,
};

use crate::clipboard::new_bot_item_id;
use crate::filter_sort::{
    collect_groups, compare_items, matches_group_filter, render_group_chips, render_sort_combo,
    SortField, GROUP_FILTER_ALL,
};
use crate::labels::VAR_KIND_OPTIONS;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum QueuesVarsSection {
    #[default]
    Queues,
    Variables,
}

/// UI state for the Queues & Variables sub-tab.
#[derive(Debug, Clone)]
pub struct QueuesVarsTabState {
    pub section: QueuesVarsSection,
    pub var_search: String,
    pub var_group_filter: String,
    pub var_sort: SortField,
    pub revealed_vars: BTreeSet<String>,
    pub live_scope_ephemeral: bool,
    pub new_var_name: String,
    pub new_var_scope: String,
    pub new_var_kind: String,
    pub new_var_default: String,
    pub new_var_group: String,
    pub new_var_sensitive: bool,
}

impl Default for QueuesVarsTabState {
    fn default() -> Self {
        Self {
            section: QueuesVarsSection::Queues,
            var_search: String::new(),
            var_group_filter: GROUP_FILTER_ALL.to_string(),
            var_sort: SortField::Name,
            revealed_vars: BTreeSet::new(),
            live_scope_ephemeral: false,
            new_var_name: String::new(),
            new_var_scope: "global".to_string(),
            new_var_kind: "string".to_string(),
            new_var_default: String::new(),
            new_var_group: String::new(),
            new_var_sensitive: false,
        }
    }
}

impl QueuesVarsTabState {
    /// Returns `true` if `full_cfg` was modified and should be persisted.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext, full_cfg: &mut Config) -> bool {
        let mut changed = false;

        ui.horizontal(|ui| {
            if ui
                .selectable_label(
                    self.section == QueuesVarsSection::Queues,
                    format!("Execution Queues ({})", full_cfg.bot.queues.len()),
                )
                .clicked()
            {
                self.section = QueuesVarsSection::Queues;
            }
            if ui
                .selectable_label(
                    self.section == QueuesVarsSection::Variables,
                    format!("Variables & State ({})", full_cfg.bot.variables.len()),
                )
                .clicked()
            {
                self.section = QueuesVarsSection::Variables;
            }
        });
        ui.add_space(6.0);

        match self.section {
            QueuesVarsSection::Queues => changed |= self.render_queues(ui, ctx, full_cfg),
            QueuesVarsSection::Variables => changed |= self.render_variables(ui, ctx, full_cfg),
        }
        changed
    }

    fn render_queues(&mut self, ui: &mut Ui, ctx: &mut UiContext, full_cfg: &mut Config) -> bool {
        let mut changed = false;
        let stats: Vec<QueueStat> = ctx
            .session
            .bot_engine()
            .map(|e| e.queue_stats())
            .unwrap_or_default();

        section_card(
            ui,
            "Execution Queues",
            "Control blocking (sequential FIFO) vs concurrent action execution lanes and pending limits.",
            |ui| {
                ui.horizontal(|ui| {
                    if primary_button(ui, "+ New Queue").clicked() {
                        full_cfg.bot.queues.push(BotQueueDef {
                            id: new_bot_item_id("q"),
                            name: "Custom Queue".to_string(),
                            blocking: true,
                            max_pending: 64,
                        });
                        changed = true;
                    }
                    if let Some(engine) = ctx.session.bot_engine() {
                        ui.add_space(8.0);
                        if ui.button("Pause All").clicked() {
                            engine.pause_all_queues();
                        }
                        if ui.button("Resume All").clicked() {
                            engine.resume_all_queues(false);
                        }
                        if ui.button("Clear Pending").clicked() {
                            engine.clear_queues();
                        }
                    }
                });
                ui.add_space(6.0);

                let mut remove_idx = None;
                for (i, q) in full_cfg.bot.queues.iter_mut().enumerate() {
                    let is_builtin = q.id.eq_ignore_ascii_case("default")
                        || q.id.eq_ignore_ascii_case("concurrent");
                    let stat = stats.iter().find(|s| s.id == q.id);

                    row_card(ui, |ui| {
                        ui.horizontal(|ui| {
                            ui.label(RichText::new(&q.id).size(11.0).color(COLOR_SKY_SOFT));
                            changed |= ui
                                .add(egui::TextEdit::singleline(&mut q.name).desired_width(200.0))
                                .changed();
                            badge_pill_small(
                                ui,
                                if q.blocking { "Blocking" } else { "Concurrent" },
                                if q.blocking {
                                    BadgeTone::Amber
                                } else {
                                    BadgeTone::Emerald
                                },
                            );
                            if let Some(s) = stat {
                                badge_pill_small(
                                    ui,
                                    &format!("{} run / {} wait", s.running, s.pending),
                                    BadgeTone::Sky,
                                );
                            }
                            if is_builtin {
                                badge_pill_small(ui, "Built-in", BadgeTone::Slate);
                            }
                        });
                        ui.horizontal(|ui| {
                            changed |= ui
                                .checkbox(&mut q.blocking, "Blocking (one action at a time)")
                                .changed();
                            ui.add_space(12.0);
                            ui.label("Max Pending:");
                            changed |= ui
                                .add(egui::DragValue::new(&mut q.max_pending).range(1..=10_000))
                                .changed();

                            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                                if !is_builtin && danger_button(ui, "Delete", false).clicked() {
                                    remove_idx = Some(i);
                                }
                                if let Some(engine) = ctx.session.bot_engine() {
                                    if ui.small_button("Resume").clicked() {
                                        engine.resume_queue(&q.id, false);
                                    }
                                    if ui.small_button("Pause").clicked() {
                                        engine.pause_queue(&q.id);
                                    }
                                }
                            });
                        });
                    });
                    ui.add_space(4.0);
                }
                if let Some(idx) = remove_idx {
                    full_cfg.bot.queues.remove(idx);
                    changed = true;
                }
            },
        );
        changed
    }

    fn render_variables(
        &mut self,
        ui: &mut Ui,
        ctx: &mut UiContext,
        full_cfg: &mut Config,
    ) -> bool {
        let mut changed = false;

        section_card(
            ui,
            "Declared Variables",
            "Declare Global (persisted across restarts) and Session (reset each stream) variables with defaults and sensitivity masking.",
            |ui| {
                // Quick add bar
                subgroup_box(ui, |ui| {
                    ui.horizontal_wrapped(|ui| {
                        ui.add(
                            egui::TextEdit::singleline(&mut self.new_var_name)
                                .hint_text("Variable name")
                                .desired_width(140.0),
                        );
                        egui::ComboBox::from_id_salt("new_var_scope")
                            .selected_text(if self.new_var_scope == "session" {
                                "Session"
                            } else {
                                "Global"
                            })
                            .width(90.0)
                            .show_ui(ui, |ui| {
                                ui.selectable_value(
                                    &mut self.new_var_scope,
                                    "global".to_string(),
                                    "Global",
                                );
                                ui.selectable_value(
                                    &mut self.new_var_scope,
                                    "session".to_string(),
                                    "Session",
                                );
                            });
                        egui::ComboBox::from_id_salt("new_var_kind")
                            .selected_text(&self.new_var_kind)
                            .width(90.0)
                            .show_ui(ui, |ui| {
                                for opt in VAR_KIND_OPTIONS {
                                    ui.selectable_value(
                                        &mut self.new_var_kind,
                                        opt.key.to_string(),
                                        opt.label,
                                    );
                                }
                            });
                        ui.add(
                            egui::TextEdit::singleline(&mut self.new_var_group)
                                .hint_text("Group")
                                .desired_width(100.0),
                        );
                        ui.add(
                            egui::TextEdit::singleline(&mut self.new_var_default)
                                .hint_text("Default value")
                                .desired_width(130.0),
                        );
                        ui.checkbox(&mut self.new_var_sensitive, "Sensitive");
                        if primary_button(ui, "+ Declare").clicked() {
                            let name = self.new_var_name.trim().to_string();
                            if !name.is_empty() {
                                full_cfg.bot.variables.push(BotVariableDef {
                                    name,
                                    group: self.new_var_group.trim().to_string(),
                                    scope: self.new_var_scope.clone(),
                                    kind: self.new_var_kind.clone(),
                                    default_value: std::mem::take(&mut self.new_var_default),
                                    sensitive: self.new_var_sensitive,
                                });
                                self.new_var_name.clear();
                                self.new_var_sensitive = false;
                                changed = true;
                            }
                        }
                    });
                });
                ui.add_space(6.0);

                let groups = collect_groups(full_cfg.bot.variables.iter().map(|v| v.group.as_str()));
                let has_ungrouped = full_cfg
                    .bot
                    .variables
                    .iter()
                    .any(|v| v.group.trim().is_empty());

                ui.horizontal(|ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.var_search)
                            .hint_text("Search variables...")
                            .desired_width(220.0),
                    );
                    render_sort_combo(ui, "var_sort", &mut self.var_sort);
                });
                ui.add_space(4.0);
                render_group_chips(ui, &groups, has_ungrouped, &mut self.var_group_filter);
                ui.add_space(6.0);

                let q = self.var_search.trim().to_ascii_lowercase();
                let mut indices: Vec<usize> = full_cfg
                    .bot
                    .variables
                    .iter()
                    .enumerate()
                    .filter(|(_, v)| {
                        matches_group_filter(&v.group, &self.var_group_filter)
                            && (q.is_empty()
                                || v.name.to_ascii_lowercase().contains(&q)
                                || v.group.to_ascii_lowercase().contains(&q)
                                || v.scope.to_ascii_lowercase().contains(&q))
                    })
                    .map(|(i, _)| i)
                    .collect();
                indices.sort_by(|&a, &b| {
                    let va = &full_cfg.bot.variables[a];
                    let vb = &full_cfg.bot.variables[b];
                    compare_items(
                        self.var_sort,
                        &va.name,
                        &va.group,
                        va.scope.eq_ignore_ascii_case("global"),
                        &vb.name,
                        &vb.group,
                        vb.scope.eq_ignore_ascii_case("global"),
                    )
                });

                let mut remove_idx = None;
                if indices.is_empty() {
                    empty_state(
                        ui,
                        "No declared variables",
                        "Use the bar above to declare Global or Session variables.",
                    );
                } else {
                    ScrollArea::vertical()
                        .id_salt("declared_vars_scroll")
                        .max_height(240.0)
                        .auto_shrink([false, false])
                        .show(ui, |ui| {
                            for idx in indices {
                                let v = &mut full_cfg.bot.variables[idx];
                                let reveal_key = format!("{}:{}", v.scope, v.name);
                                let revealed = self.revealed_vars.contains(&reveal_key);
                                row_card(ui, |ui| {
                                    ui.horizontal(|ui| {
                                        badge_pill_small(
                                            ui,
                                            if v.scope.eq_ignore_ascii_case("session") {
                                                "Session"
                                            } else {
                                                "Global"
                                            },
                                            if v.scope.eq_ignore_ascii_case("session") {
                                                BadgeTone::Amber
                                            } else {
                                                BadgeTone::Sky
                                            },
                                        );
                                        badge_pill_small(ui, &v.kind, BadgeTone::Slate);
                                        if v.sensitive {
                                            badge_pill_small(ui, "Sensitive", BadgeTone::Rose);
                                        }
                                        ui.label(RichText::new(&v.name).strong().size(12.5));
                                        if !v.group.is_empty() {
                                            badge_pill_small(ui, &v.group, BadgeTone::Purple);
                                        }
                                        ui.with_layout(
                                            egui::Layout::right_to_left(egui::Align::Center),
                                            |ui| {
                                                if danger_button(ui, "Delete", false).clicked() {
                                                    remove_idx = Some(idx);
                                                }
                                                if let Some(engine) = ctx.session.bot_engine() {
                                                    if ui.small_button("Reset Live").clicked() {
                                                        let _ = engine
                                                            .reset_declared_var(&v.scope, &v.name);
                                                    }
                                                }
                                            },
                                        );
                                    });
                                    form_row(ui, 110.0, "Default Value", |ui| {
                                        if v.sensitive && !revealed {
                                            ui.label(
                                                RichText::new(SENSITIVE_VALUE_MASK)
                                                    .color(COLOR_DISABLED_SLATE),
                                            );
                                            if ui.small_button("Reveal").clicked() {
                                                self.revealed_vars.insert(reveal_key.clone());
                                            }
                                        } else {
                                            changed |= ui
                                                .add(
                                                    egui::TextEdit::singleline(&mut v.default_value)
                                                        .password(v.sensitive && !revealed)
                                                        .desired_width(220.0),
                                                )
                                                .changed();
                                            if v.sensitive && ui.small_button("Hide").clicked() {
                                                self.revealed_vars.remove(&reveal_key);
                                            }
                                        }
                                        ui.add_space(10.0);
                                        ui.label("Sensitive:");
                                        changed |= toggle_switch(ui, &mut v.sensitive).changed();
                                    });
                                });
                                ui.add_space(3.0);
                            }
                        });
                }
                if let Some(idx) = remove_idx {
                    full_cfg.bot.variables.remove(idx);
                    changed = true;
                }
            },
        );

        ui.add_space(8.0);

        // Live SQLite runtime variable inspector
        section_card(
            ui,
            "Live Runtime State (SQLite)",
            "Inspect active Global and Session values stored by the running Bot Engine.",
            |ui| {
                let Some(engine) = ctx.session.bot_engine() else {
                    empty_state(
                        ui,
                        "Bot engine offline",
                        "Start the application session to inspect live SQLite variable state.",
                    );
                    return;
                };
                ui.horizontal(|ui| {
                    ui.selectable_value(
                        &mut self.live_scope_ephemeral,
                        false,
                        "Global (Persisted)",
                    );
                    ui.selectable_value(
                        &mut self.live_scope_ephemeral,
                        true,
                        "Session (Ephemeral)",
                    );
                    ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                        if ui.button("Reset All Session Vars").clicked() {
                            engine.reset_session_vars();
                            ctx.toast_info("Reset session variables.");
                        }
                    });
                });
                ui.add_space(6.0);

                let entries = engine.store().list_global_vars(self.live_scope_ephemeral);
                if entries.is_empty() {
                    empty_state(
                        ui,
                        "No live variables",
                        "Variables written by actions will appear here.",
                    );
                    return;
                }
                ScrollArea::vertical()
                    .id_salt("live_vars_scroll")
                    .max_height(200.0)
                    .auto_shrink([false, false])
                    .show(ui, |ui| {
                        for entry in entries {
                            let scope = if self.live_scope_ephemeral {
                                "session"
                            } else {
                                "global"
                            };
                            let sensitive = full_cfg.bot.is_variable_sensitive(scope, &entry.key);
                            let reveal_key = format!("live:{scope}:{}", entry.key);
                            let revealed = self.revealed_vars.contains(&reveal_key);
                            let display_val = if sensitive && !revealed && !entry.value.is_empty() {
                                SENSITIVE_VALUE_MASK
                            } else {
                                entry.value.as_str()
                            };
                            row_card(ui, |ui| {
                                ui.horizontal(|ui| {
                                    ui.label(RichText::new(&entry.key).strong().size(12.0));
                                    badge_pill_small(ui, &entry.kind, BadgeTone::Slate);
                                    ui.label(
                                        RichText::new(display_val).size(12.0).color(COLOR_SKY_SOFT),
                                    );
                                    if sensitive
                                        && ui
                                            .small_button(if revealed { "Hide" } else { "Reveal" })
                                            .clicked()
                                    {
                                        if revealed {
                                            self.revealed_vars.remove(&reveal_key);
                                        } else {
                                            self.revealed_vars.insert(reveal_key);
                                        }
                                    }
                                    ui.with_layout(
                                        egui::Layout::right_to_left(egui::Align::Center),
                                        |ui| {
                                            if ui.small_button("Delete").clicked() {
                                                let _ = engine.store().delete_global_var(
                                                    &entry.key,
                                                    self.live_scope_ephemeral,
                                                );
                                            }
                                        },
                                    );
                                });
                            });
                            ui.add_space(3.0);
                        }
                    });
            },
        );

        changed
    }
}
