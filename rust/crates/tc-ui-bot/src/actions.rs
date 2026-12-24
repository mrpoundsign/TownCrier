//! Actions sub-tab: compact master-detail layout with group chips, instant search, sort,
//! `Expose to Deck` + Deck Visual editor, `Stop on Error`, queue selector, action variables,
//! and recursive nested sub-action tree editor with Cut/Copy/Paste/Duplicate/Reorder/Delete.

use std::collections::BTreeSet;

use egui::{Color32, RichText, ScrollArea, Ui};
use tc_config::{
    normalize_comment_color, BotActionDef, BotDeckVisualDef, BotSubActionDef, BotVariableDef,
    Config,
};
use tc_ui_kit::{
    badge_pill_small, color_picker_row, danger_button, empty_state, form_row, parse_hex_color,
    primary_button, row_card, row_card_selected, section_card, subgroup_box, template_help_popup,
    toggle_switch, BadgeTone, UiContext, COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_STATUS_GRAY,
    COLOR_SUCCESS_GREEN,
};

use crate::clipboard::{
    build_clipboard_payload, count_steps_recursive, duplicate_step, insert_steps_at,
    move_step_down, move_step_up, new_bot_item_id, prepare_cloned_sub_actions_for_insert,
    remove_step, BranchSlot, SubActionClipboardPayload, SubActionPath,
};
use crate::deck_visual::render_deck_visual_editor;
use crate::filter_sort::{
    collect_groups, compare_items, matches_group_filter, render_action_picker, render_group_chips,
    render_sort_combo, SortField, GROUP_FILTER_ALL,
};
use crate::labels::{
    is_container_sub_action, option_label, sub_action_kind_badge, ANNOUNCEMENT_COLORS,
    BOT_CONTROL_OP_OPTIONS, BOT_TEMPLATE_VARS, BREAK_MODE_OPTIONS, COMMENT_COLOR_PRESETS,
    CONDITION_OPERATOR_OPTIONS, FILE_IO_OP_OPTIONS, HTTP_METHOD_OPTIONS, LOOP_EXEC_MODE_OPTIONS,
    MODERATE_OPERATION_OPTIONS, OBS_OPERATION_OPTIONS, OUTBOUND_PLATFORMS, PLATFORM_OPTIONS,
    QUOTE_OP_OPTIONS, SET_VAR_VALUE_MODE_OPTIONS, SOUND_PRESET_OPTIONS, SUB_ACTION_KIND_OPTIONS,
    VAR_KIND_OPTIONS, VAR_SCOPE_OPTIONS,
};
use crate::links::{BotAssocKind, BotLinkIndex};
use crate::speak_tts::{audio_output_choices, render_speak_tts_editor};
use crate::triggers::LinkJumpTarget;

/// Deferred tree mutation emitted while walking the recursive sub-action tree.
enum TreeOp {
    Cut(SubActionPath),
    Copy(SubActionPath),
    PasteInto(Vec<(usize, BranchSlot)>, usize),
    Duplicate(SubActionPath),
    MoveUp(SubActionPath),
    MoveDown(SubActionPath),
    Delete(SubActionPath),
    AddChild(Vec<(usize, BranchSlot)>, String),
}

/// UI state for the Actions sub-tab.
#[derive(Debug, Clone)]
pub struct ActionsTabState {
    pub search: String,
    pub group_filter: String,
    pub sort: SortField,
    pub selected_action_id: Option<String>,
    pub expanded_steps: BTreeSet<String>,
    pub show_deck_visual: bool,
    pub show_action_vars: bool,
    pub clipboard: Option<SubActionClipboardPayload>,
    pub add_step_kind: String,
    pub new_var_name: String,
    pub new_var_default: String,
    pub new_var_sensitive: bool,
    // Temporary header / param entry drafts keyed by step id
    pub draft_kv_key: String,
    pub draft_kv_val: String,
}

impl Default for ActionsTabState {
    fn default() -> Self {
        Self {
            search: String::new(),
            group_filter: GROUP_FILTER_ALL.to_string(),
            sort: SortField::Name,
            selected_action_id: None,
            expanded_steps: BTreeSet::new(),
            show_deck_visual: false,
            show_action_vars: false,
            clipboard: None,
            add_step_kind: "send_chat".to_string(),
            new_var_name: String::new(),
            new_var_default: String::new(),
            new_var_sensitive: false,
            draft_kv_key: String::new(),
            draft_kv_val: String::new(),
        }
    }
}

impl ActionsTabState {
    /// Returns filtered and sorted action indices according to `group_filter`, `search`, and `sort`.
    pub fn filtered_sorted_actions(&self, actions: &[BotActionDef]) -> Vec<usize> {
        let q = self.search.trim().to_ascii_lowercase();
        let mut indices: Vec<usize> = actions
            .iter()
            .enumerate()
            .filter(|(_, a)| {
                if !matches_group_filter(&a.group, &self.group_filter) {
                    return false;
                }
                if q.is_empty() {
                    return true;
                }
                a.name.to_ascii_lowercase().contains(&q)
                    || a.group.to_ascii_lowercase().contains(&q)
                    || a.id.to_ascii_lowercase().contains(&q)
                    || a.sub_actions.iter().any(|s| {
                        s.kind.to_ascii_lowercase().contains(&q)
                            || s.text.to_ascii_lowercase().contains(&q)
                    })
            })
            .map(|(i, _)| i)
            .collect();

        indices.sort_by(|&a, &b| {
            let aa = &actions[a];
            let ab = &actions[b];
            compare_items(
                self.sort,
                if aa.name.is_empty() { &aa.id } else { &aa.name },
                &aa.group,
                aa.enabled,
                if ab.name.is_empty() { &ab.id } else { &ab.name },
                &ab.group,
                ab.enabled,
            )
        });
        indices
    }

    /// Creates a new default sub-action for `kind`.
    pub fn make_default_sub_action(kind: &str) -> BotSubActionDef {
        let id = new_bot_item_id("step");
        let mut sa = BotSubActionDef {
            id,
            kind: kind.to_string(),
            enabled: true,
            ..Default::default()
        };
        match kind {
            "speak_tts" => {
                sa.voice_mode = "default".to_string();
                sa.text = "Hello %user%!".to_string();
            }
            "http_request" => {
                sa.method = "POST".to_string();
            }
            "if_else" => {
                sa.operator = "eq".to_string();
                sa.case_insensitive = Some(true);
            }
            "repeat" => {
                sa.mode = "inline".to_string();
                sa.repeat_count = "3".to_string();
            }
            "foreach" | "while" => {
                sa.mode = "inline".to_string();
            }
            "delay" => {
                sa.delay_ms = 500;
            }
            "obs" => {
                sa.obs_operation = "set_scene".to_string();
                sa.obs_visible = true;
            }
            "moderate" => {
                sa.operation = "timeout".to_string();
                sa.duration_seconds = 60;
            }
            "set_var" => {
                sa.scope = "action".to_string();
                sa.var_kind = "string".to_string();
                sa.value_mode = "set".to_string();
            }
            "inc_var" => {
                sa.scope = "global".to_string();
                sa.delta = 1.0;
            }
            "comment" => {
                sa.comment_color = "#38BDF8".to_string();
                sa.operation = "comment".to_string();
            }
            "deck_visual" => {
                sa.deck_visual = Some(BotDeckVisualDef::default());
            }
            "break" => {
                sa.mode = "action".to_string();
            }
            "random_group" => {
                sa.weight = 1.0;
            }
            "play_sound" => {
                sa.sound_preset = "chime".to_string();
                sa.sound_volume = 1.0;
            }
            _ => {}
        }
        sa
    }

    /// Returns `(config_changed, test_run_action, link_jump)`.
    pub fn ui(
        &mut self,
        ui: &mut Ui,
        ctx: &mut UiContext,
        full_cfg: &mut Config,
        link_index: &BotLinkIndex,
    ) -> (bool, Option<BotActionDef>, Option<LinkJumpTarget>) {
        let mut changed = false;
        let mut run_test: Option<BotActionDef> = None;
        let mut link_jump: Option<LinkJumpTarget> = None;

        section_card(
            ui,
            "Actions Studio",
            "Build reusable automation workflows with nested logic, TTS/pitch/audio routing, OBS v5, HTTP, and Deck button visuals.",
            |ui| {
                let groups = collect_groups(full_cfg.bot.actions.iter().map(|a| a.group.as_str()));
                let has_ungrouped = full_cfg.bot.actions.iter().any(|a| a.group.trim().is_empty());

                // Top toolbar
                ui.horizontal_wrapped(|ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.search)
                            .hint_text("Search actions, groups, steps...")
                            .desired_width(240.0),
                    );
                    render_sort_combo(ui, "act_sort", &mut self.sort);
                    if let Some(ref clip) = self.clipboard {
                        badge_pill_small(
                            ui,
                            &format!("Clipboard: {} step(s)", clip.steps.len()),
                            BadgeTone::Purple,
                        );
                    }
                    ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                        if primary_button(ui, "+ New Action").clicked() {
                            let id = new_bot_item_id("act");
                            let group = if self.group_filter != GROUP_FILTER_ALL
                                && self.group_filter != "__ungrouped__"
                            {
                                self.group_filter.clone()
                            } else {
                                String::new()
                            };
                            full_cfg.bot.actions.push(BotActionDef {
                                id: id.clone(),
                                name: "New Action".to_string(),
                                group,
                                enabled: true,
                                queue_id: "default".to_string(),
                                ..Default::default()
                            });
                            self.selected_action_id = Some(id);
                            changed = true;
                        }
                    });
                });
                ui.add_space(4.0);
                render_group_chips(ui, &groups, has_ungrouped, &mut self.group_filter);
                ui.add_space(6.0);

                let visible = self.filtered_sorted_actions(&full_cfg.bot.actions);
                let panel_h = (ui.available_height() - 12.0).max(320.0);
                let side_w = (ui.available_width() * 0.28).clamp(210.0, 310.0);

                ui.horizontal_top(|ui| {
                    // Left compact sidebar (explicit top_down layout so action cards stack vertically)
                    ui.allocate_ui_with_layout(
                        egui::vec2(side_w, panel_h),
                        egui::Layout::top_down(egui::Align::Min),
                        |ui| {
                        ScrollArea::vertical()
                            .id_salt("act_sidebar_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                                if visible.is_empty() {
                                    empty_state(
                                        ui,
                                        "No actions found",
                                        "Adjust filters or click + New Action.",
                                    );
                                    return;
                                }
                                for idx in &visible {
                                    let act = &full_cfg.bot.actions[*idx];
                                    let selected =
                                        self.selected_action_id.as_deref() == Some(act.id.as_str());
                                    let step_count = count_steps_recursive(&act.sub_actions);
                                    let link_count = link_index.total_links(&act.id);

                                    let resp = row_card_selected(ui, selected, |ui| {
                                        ui.horizontal(|ui| {
                                            let dot = if act.enabled {
                                                COLOR_SUCCESS_GREEN
                                            } else {
                                                COLOR_STATUS_GRAY
                                            };
                                            let (dr, _) = ui.allocate_exact_size(
                                                egui::vec2(8.0, 8.0),
                                                egui::Sense::hover(),
                                            );
                                            ui.painter().circle_filled(dr.center(), 4.0, dot);
                                            ui.label(
                                                RichText::new(if act.name.is_empty() {
                                                    &act.id
                                                } else {
                                                    &act.name
                                                })
                                                .strong()
                                                .size(12.5),
                                            );
                                        });
                                        ui.horizontal_wrapped(|ui| {
                                            if !act.group.is_empty() {
                                                badge_pill_small(ui, &act.group, BadgeTone::Slate);
                                            }
                                            badge_pill_small(
                                                ui,
                                                &format!("{step_count} steps"),
                                                BadgeTone::Sky,
                                            );
                                            if act.expose_to_deck {
                                                badge_pill_small(ui, "Deck", BadgeTone::Emerald);
                                            }
                                            if link_count > 0 {
                                                badge_pill_small(
                                                    ui,
                                                    &format!("{link_count} link"),
                                                    BadgeTone::Purple,
                                                );
                                            }
                                        });
                                    });
                                    if resp.interact(egui::Sense::click()).clicked() {
                                        self.selected_action_id = Some(act.id.clone());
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

                    // Right detail pane
                    let all_actions_snapshot = full_cfg.bot.actions.clone();
                    let queues_snapshot = full_cfg.bot.queues.clone();
                    let cfg_snapshot_for_tts = full_cfg.clone();
                    let mut bot_cfg_mut = full_cfg.bot.clone();
                    let right_w = ui.available_width().max(320.0);

                    let sel_idx = self
                        .selected_action_id
                        .as_deref()
                        .and_then(|id| bot_cfg_mut.actions.iter().position(|a| a.id == id));

                    ui.allocate_ui_with_layout(
                        egui::vec2(right_w, panel_h),
                        egui::Layout::top_down(egui::Align::Min),
                        |ui| {
                        ScrollArea::vertical()
                            .id_salt("act_detail_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                        let Some(idx) = sel_idx else {
                            empty_state(
                                ui,
                                "Select an action",
                                "Pick an action from the sidebar to edit its steps, deck tile, and variables.",
                            );
                            return;
                        };

                        let mut delete_action = false;
                        let mut duplicate_action = false;
                        let mut tree_ops: Vec<TreeOp> = Vec::new();
                        let act_id_copy = bot_cfg_mut.actions[idx].id.clone();
                        let act_name_copy = bot_cfg_mut.actions[idx].name.clone();

                        // Header controls
                        {
                            let act = &mut bot_cfg_mut.actions[idx];
                            ui.horizontal_wrapped(|ui| {
                                changed |= toggle_switch(ui, &mut act.enabled).changed();
                                ui.label(RichText::new(if act.enabled {
                                    "Enabled"
                                } else {
                                    "Disabled"
                                }).strong());
                                ui.add_space(8.0);
                                if primary_button(ui, "Test Run").clicked() {
                                    run_test = Some(act.clone());
                                }
                                if ui.button("Duplicate").clicked() {
                                    duplicate_action = true;
                                }
                                ui.with_layout(
                                    egui::Layout::right_to_left(egui::Align::Center),
                                    |ui| {
                                        if danger_button(ui, "Delete", false).clicked() {
                                            delete_action = true;
                                        }
                                    },
                                );
                            });
                            ui.add_space(6.0);

                            // Core action metadata
                            subgroup_box(ui, |ui| {
                                ui.horizontal_wrapped(|ui| {
                                    ui.label("Name:");
                                    changed |= ui
                                        .add(
                                            egui::TextEdit::singleline(&mut act.name)
                                                .desired_width(200.0),
                                        )
                                        .changed();
                                    ui.label("Group:");
                                    changed |= ui
                                        .add(
                                            egui::TextEdit::singleline(&mut act.group)
                                                .hint_text("e.g. Alerts, OBS")
                                                .desired_width(140.0),
                                        )
                                        .changed();
                                    ui.label("Queue:");
                                    let q_lbl = queues_snapshot
                                        .iter()
                                        .find(|q| q.id == act.queue_id)
                                        .map(|q| q.name.as_str())
                                        .unwrap_or("Default (Blocking)");
                                    egui::ComboBox::from_id_salt(("act_queue", &act.id))
                                        .selected_text(q_lbl)
                                        .width(150.0)
                                        .show_ui(ui, |ui| {
                                            for q in &queues_snapshot {
                                                if ui
                                                    .selectable_label(act.queue_id == q.id, &q.name)
                                                    .clicked()
                                                {
                                                    act.queue_id = q.id.clone();
                                                    changed = true;
                                                }
                                            }
                                        });
                                });
                                ui.horizontal_wrapped(|ui| {
                                    changed |= ui
                                        .checkbox(&mut act.stop_on_error, "Stop on Error")
                                        .on_hover_text(
                                            "Halt remaining sub-actions immediately if any step errors.",
                                        )
                                        .changed();
                                    changed |= ui
                                        .checkbox(&mut act.expose_to_deck, "Expose to Deck")
                                        .on_hover_text(
                                            "Export this action as a selectable button for PoundControl / Stream Deck.",
                                        )
                                        .changed();
                                    if act.expose_to_deck
                                        && ui
                                            .small_button(if self.show_deck_visual {
                                                "Hide Deck Visual"
                                            } else {
                                                "Edit Deck Visual"
                                            })
                                            .clicked()
                                    {
                                        self.show_deck_visual = !self.show_deck_visual;
                                    }
                                    if ui
                                        .small_button(format!(
                                            "Action Vars ({})",
                                            act.variables.len()
                                        ))
                                        .clicked()
                                    {
                                        self.show_action_vars = !self.show_action_vars;
                                    }
                                });
                            });

                            // Deck Visual Editor
                            if act.expose_to_deck && self.show_deck_visual {
                                ui.add_space(4.0);
                                let vis = act.deck_visual.get_or_insert_with(BotDeckVisualDef::default);
                                let fb_title = act.name.clone();
                                subgroup_box(ui, |ui| {
                                    ui.label(
                                        RichText::new("Deck Button Visual (Default Tile)")
                                            .strong()
                                            .size(12.0)
                                            .color(COLOR_SKY_SOFT),
                                    );
                                    changed |= render_deck_visual_editor(
                                        ui,
                                        ("act_deck_vis", &act.id),
                                        vis,
                                        &fb_title,
                                        false,
                                    );
                                });
                            }

                            // Action Variables Editor
                            if self.show_action_vars {
                                ui.add_space(4.0);
                                subgroup_box(ui, |ui| {
                                    ui.label(
                                        RichText::new("Per-Action Variables")
                                            .strong()
                                            .size(12.0)
                                            .color(COLOR_SKY_SOFT),
                                    );
                                    let mut rem = None;
                                    for (vi, v) in act.variables.iter_mut().enumerate() {
                                        ui.horizontal(|ui| {
                                            ui.label(RichText::new(&v.name).strong().size(12.0));
                                            changed |= ui
                                                .add(
                                                    egui::TextEdit::singleline(&mut v.default_value)
                                                        .hint_text("default")
                                                        .desired_width(140.0),
                                                )
                                                .changed();
                                            changed |=
                                                ui.checkbox(&mut v.sensitive, "Sensitive").changed();
                                            if ui.small_button("X").clicked() {
                                                rem = Some(vi);
                                            }
                                        });
                                    }
                                    if let Some(vi) = rem {
                                        act.variables.remove(vi);
                                        changed = true;
                                    }
                                    ui.horizontal(|ui| {
                                        ui.add(
                                            egui::TextEdit::singleline(&mut self.new_var_name)
                                                .hint_text("name")
                                                .desired_width(110.0),
                                        );
                                        ui.add(
                                            egui::TextEdit::singleline(&mut self.new_var_default)
                                                .hint_text("default")
                                                .desired_width(120.0),
                                        );
                                        ui.checkbox(&mut self.new_var_sensitive, "Sensitive");
                                        if ui.small_button("+ Add Var").clicked() {
                                            let name = self.new_var_name.trim().to_string();
                                            if !name.is_empty() {
                                                act.variables.push(BotVariableDef {
                                                    name,
                                                    scope: "action".to_string(),
                                                    kind: "string".to_string(),
                                                    default_value: std::mem::take(
                                                        &mut self.new_var_default,
                                                    ),
                                                    sensitive: self.new_var_sensitive,
                                                    ..Default::default()
                                                });
                                                self.new_var_name.clear();
                                                self.new_var_sensitive = false;
                                                changed = true;
                                            }
                                        }
                                    });
                                });
                            }
                        }

                        // Incoming / outgoing links pill strip
                        let incoming = link_index.incoming(&act_id_copy);
                        let outgoing = link_index.outgoing(&act_id_copy);
                        if !incoming.is_empty() || !outgoing.is_empty() {
                            ui.add_space(4.0);
                            ui.horizontal_wrapped(|ui| {
                                ui.label(
                                    RichText::new("Links:")
                                        .size(11.0)
                                        .color(COLOR_DISABLED_SLATE),
                                );
                                for link in incoming.iter().chain(outgoing.iter()) {
                                    let tag =
                                        format!("[{}] {}", link.kind.short_prefix(), link.label);
                                    if ui.small_button(tag).on_hover_text(&link.tooltip).clicked() {
                                        link_jump = Some(match link.kind {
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
                                                LinkJumpTarget::VoiceCommand(link.id.clone())
                                            }
                                            _ => LinkJumpTarget::Action(link.id.clone()),
                                        });
                                    }
                                }
                            });
                        }

                        ui.add_space(6.0);

                        // Add / Paste Sub-Action bar
                        ui.horizontal_wrapped(|ui| {
                            ui.label(
                                RichText::new("Sub-Actions")
                                    .strong()
                                    .size(13.0)
                                    .color(COLOR_SKY_SOFT),
                            );
                            let kind_lbl =
                                option_label(SUB_ACTION_KIND_OPTIONS, &self.add_step_kind);
                            egui::ComboBox::from_id_salt("add_root_step_kind")
                                .selected_text(kind_lbl)
                                .width(200.0)
                                .show_ui(ui, |ui| {
                                    for opt in SUB_ACTION_KIND_OPTIONS {
                                        if ui
                                            .selectable_label(
                                                self.add_step_kind == opt.key,
                                                opt.label,
                                            )
                                            .clicked()
                                        {
                                            self.add_step_kind = opt.key.to_string();
                                        }
                                    }
                                });
                            if primary_button(ui, "+ Add Step").clicked() {
                                tree_ops.push(TreeOp::AddChild(
                                    Vec::new(),
                                    self.add_step_kind.clone(),
                                ));
                            }
                            if let Some(ref clip) = self.clipboard {
                                if ui
                                    .button(format!("Paste ({})", clip.steps.len()))
                                    .clicked()
                                {
                                    let len = bot_cfg_mut.actions[idx].sub_actions.len();
                                    tree_ops.push(TreeOp::PasteInto(Vec::new(), len));
                                }
                            }
                        });
                        ui.add_space(4.0);

                        // Recursive sub-action tree (rendered directly in outer ScrollArea to avoid nested scrolling)
                        ui.push_id(("act_steps_list", &act_id_copy), |ui| {
                            let act = &mut bot_cfg_mut.actions[idx];
                            if act.sub_actions.is_empty() {
                                empty_state(
                                    ui,
                                    "No sub-actions yet",
                                    "Pick a step type above and click + Add Step to build this workflow.",
                                );
                            } else {
                                let len = act.sub_actions.len();
                                for (si, step) in act.sub_actions.iter_mut().enumerate() {
                                    let path = SubActionPath::root(si);
                                    changed |= render_sub_action_node(
                                        ui,
                                        step,
                                        &path,
                                        0,
                                        si > 0,
                                        si + 1 < len,
                                        self.clipboard.is_some(),
                                        &mut self.expanded_steps,
                                        &mut self.draft_kv_key,
                                        &mut self.draft_kv_val,
                                        &cfg_snapshot_for_tts,
                                        &all_actions_snapshot,
                                        ctx,
                                        &mut tree_ops,
                                    );
                                }
                            }
                        });

                        // Apply deferred tree mutations safely
                        for op in tree_ops {
                            changed |= self.apply_tree_op(
                                op,
                                &mut bot_cfg_mut,
                                idx,
                                &act_id_copy,
                                &act_name_copy,
                            );
                        }

                        if duplicate_action {
                            let mut cloned = bot_cfg_mut.actions[idx].clone();
                            let new_id = new_bot_item_id("act");
                            cloned.id = new_id.clone();
                            cloned.name = format!("{} (Copy)", cloned.name);
                            let clip = build_clipboard_payload(&bot_cfg_mut, &cloned.sub_actions);
                            cloned.sub_actions = prepare_cloned_sub_actions_for_insert(
                                &mut bot_cfg_mut,
                                &new_id,
                                &cloned.name,
                                &clip,
                            );
                            bot_cfg_mut.actions.push(cloned);
                            self.selected_action_id = Some(new_id);
                            changed = true;
                        }
                        if delete_action {
                            bot_cfg_mut.actions.remove(idx);
                            self.selected_action_id = None;
                            changed = true;
                        }
                            });
                    });

                    full_cfg.bot = bot_cfg_mut;
                });
            },
        );

        (changed, run_test, link_jump)
    }

    fn apply_tree_op(
        &mut self,
        op: TreeOp,
        bot_cfg: &mut tc_config::BotAutomationConfig,
        act_idx: usize,
        act_id: &str,
        act_name: &str,
    ) -> bool {
        match op {
            TreeOp::Copy(path) => {
                if let Some(list) = crate::clipboard::resolve_list_mut(
                    &mut bot_cfg.actions[act_idx].sub_actions,
                    &path.ancestors,
                ) {
                    if let Some(step) = list.get(path.index) {
                        let cloned = step.clone();
                        self.clipboard = Some(build_clipboard_payload(bot_cfg, &[cloned]));
                    }
                }
                false
            }
            TreeOp::Cut(path) => {
                if let Some(removed) = remove_step(&mut bot_cfg.actions[act_idx].sub_actions, &path)
                {
                    self.clipboard = Some(build_clipboard_payload(bot_cfg, &[removed]));
                    true
                } else {
                    false
                }
            }
            TreeOp::PasteInto(list_path, insert_idx) => {
                let Some(clip) = self.clipboard.clone() else {
                    return false;
                };
                let prepared =
                    prepare_cloned_sub_actions_for_insert(bot_cfg, act_id, act_name, &clip);
                insert_steps_at(
                    &mut bot_cfg.actions[act_idx].sub_actions,
                    &list_path,
                    insert_idx,
                    prepared,
                )
            }
            TreeOp::Duplicate(path) => {
                let mut steps = std::mem::take(&mut bot_cfg.actions[act_idx].sub_actions);
                let ok = duplicate_step(&mut steps, &path, bot_cfg, act_id, act_name).is_some();
                bot_cfg.actions[act_idx].sub_actions = steps;
                ok
            }
            TreeOp::MoveUp(path) => {
                move_step_up(&mut bot_cfg.actions[act_idx].sub_actions, &path).is_some()
            }
            TreeOp::MoveDown(path) => {
                move_step_down(&mut bot_cfg.actions[act_idx].sub_actions, &path).is_some()
            }
            TreeOp::Delete(path) => {
                remove_step(&mut bot_cfg.actions[act_idx].sub_actions, &path).is_some()
            }
            TreeOp::AddChild(list_path, kind) => {
                let sa = Self::make_default_sub_action(&kind);
                let new_id = sa.id.clone();
                let ok = insert_steps_at(
                    &mut bot_cfg.actions[act_idx].sub_actions,
                    &list_path,
                    usize::MAX,
                    vec![sa],
                );
                if ok {
                    self.expanded_steps.insert(new_id);
                }
                ok
            }
        }
    }
}

#[allow(clippy::too_many_arguments)]
fn render_sub_action_node(
    ui: &mut Ui,
    sa: &mut BotSubActionDef,
    path: &SubActionPath,
    depth: usize,
    can_up: bool,
    can_down: bool,
    has_clipboard: bool,
    expanded: &mut BTreeSet<String>,
    draft_key: &mut String,
    draft_val: &mut String,
    full_cfg: &Config,
    all_actions: &[BotActionDef],
    ctx: &UiContext,
    ops: &mut Vec<TreeOp>,
) -> bool {
    let mut changed = false;
    let is_expanded = expanded.contains(&sa.id);
    let badge = sub_action_kind_badge(&sa.kind);
    let badge_tone = step_badge_tone(&sa.kind);
    let summary = step_summary(sa, all_actions);

    let indent_px = (depth.min(6) as i8) * 16;
    egui::Frame::NONE
        .inner_margin(egui::Margin {
            left: indent_px,
            right: 0,
            top: 0,
            bottom: 0,
        })
        .show(ui, |ui| {
            row_card(ui, |ui| {
                // Comment tint accent bar when comment_color is set
                if sa.kind.eq_ignore_ascii_case("comment") {
                    if let Some(c) = parse_hex_color(&normalize_comment_color(&sa.comment_color)) {
                        let (r, _) = ui.allocate_exact_size(
                            egui::vec2(ui.available_width(), 3.0),
                            egui::Sense::hover(),
                        );
                        ui.painter().rect_filled(r, egui::CornerRadius::same(2), c);
                    }
                }

                // Header strip
                ui.horizontal(|ui| {
                    changed |= ui.checkbox(&mut sa.enabled, "").changed();
                    let exp_lbl = if is_expanded { "v" } else { ">" };
                    if ui.small_button(exp_lbl).clicked() {
                        if is_expanded {
                            expanded.remove(&sa.id);
                        } else {
                            expanded.insert(sa.id.clone());
                        }
                    }
                    badge_pill_small(ui, badge, badge_tone);
                    let max_summary_w = (ui.available_width() - 220.0).max(80.0);
                    ui.allocate_ui_with_layout(
                        egui::vec2(max_summary_w, 20.0),
                        egui::Layout::left_to_right(egui::Align::Center),
                        |ui| {
                            ui.add(
                                egui::Label::new(RichText::new(&summary).size(12.0).color(
                                    if sa.enabled {
                                        Color32::from_rgb(0xF1, 0xF5, 0xF9)
                                    } else {
                                        COLOR_DISABLED_SLATE
                                    },
                                ))
                                .truncate(),
                            );
                        },
                    );

                    ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                        if ui
                            .small_button("Del")
                            .on_hover_text("Delete step")
                            .clicked()
                        {
                            ops.push(TreeOp::Delete(path.clone()));
                        }
                        if has_clipboard
                            && ui
                                .small_button("Paste")
                                .on_hover_text("Paste clipboard after this step")
                                .clicked()
                        {
                            ops.push(TreeOp::PasteInto(path.parent_list_path(), path.index + 1));
                        }
                        if ui.small_button("Copy").on_hover_text("Copy step").clicked() {
                            ops.push(TreeOp::Copy(path.clone()));
                        }
                        if ui.small_button("Cut").on_hover_text("Cut step").clicked() {
                            ops.push(TreeOp::Cut(path.clone()));
                        }
                        if ui
                            .small_button("Dup")
                            .on_hover_text("Duplicate step")
                            .clicked()
                        {
                            ops.push(TreeOp::Duplicate(path.clone()));
                        }
                        if ui
                            .add_enabled(can_down, egui::Button::new("v").small())
                            .on_hover_text("Move down")
                            .clicked()
                        {
                            ops.push(TreeOp::MoveDown(path.clone()));
                        }
                        if ui
                            .add_enabled(can_up, egui::Button::new("^").small())
                            .on_hover_text("Move up")
                            .clicked()
                        {
                            ops.push(TreeOp::MoveUp(path.clone()));
                        }
                    });
                });

                if is_expanded {
                    ui.separator();
                    changed |= render_step_editor_body(
                        ui,
                        sa,
                        draft_key,
                        draft_val,
                        full_cfg,
                        all_actions,
                        ctx,
                    );
                    ui.horizontal(|ui| {
                        changed |= ui
                            .checkbox(&mut sa.stop_on_error, "Stop action if this step errors")
                            .changed();
                    });
                }

                // Recursive nested branch editors
                if sa.kind.eq_ignore_ascii_case("if_else") {
                    ui.add_space(4.0);
                    changed |= render_branch_block(
                        ui,
                        "Then Branch",
                        &mut sa.then_sub_actions,
                        path,
                        BranchSlot::Then,
                        depth + 1,
                        has_clipboard,
                        expanded,
                        draft_key,
                        draft_val,
                        full_cfg,
                        all_actions,
                        ctx,
                        ops,
                    );
                    ui.add_space(3.0);
                    changed |= render_branch_block(
                        ui,
                        "Else Branch",
                        &mut sa.else_sub_actions,
                        path,
                        BranchSlot::Else,
                        depth + 1,
                        has_clipboard,
                        expanded,
                        draft_key,
                        draft_val,
                        full_cfg,
                        all_actions,
                        ctx,
                        ops,
                    );
                } else if is_container_sub_action(&sa.kind)
                    && !sa.kind.eq_ignore_ascii_case("if_else")
                {
                    let label = match sa.kind.to_ascii_lowercase().as_str() {
                        "switch" => "Switch Cases / Steps",
                        "random_group" => "Random Candidates",
                        _ => "Loop Body",
                    };
                    if sa.is_inline_loop()
                        || sa.kind.eq_ignore_ascii_case("switch")
                        || sa.kind.eq_ignore_ascii_case("random_group")
                    {
                        ui.add_space(4.0);
                        changed |= render_branch_block(
                            ui,
                            label,
                            &mut sa.sub_actions,
                            path,
                            BranchSlot::Body,
                            depth + 1,
                            has_clipboard,
                            expanded,
                            draft_key,
                            draft_val,
                            full_cfg,
                            all_actions,
                            ctx,
                            ops,
                        );
                    }
                }
            });
        });
    ui.add_space(3.0);
    changed
}

#[allow(clippy::too_many_arguments)]
fn render_branch_block(
    ui: &mut Ui,
    title: &str,
    children: &mut [BotSubActionDef],
    parent_path: &SubActionPath,
    slot: BranchSlot,
    depth: usize,
    has_clipboard: bool,
    expanded: &mut BTreeSet<String>,
    draft_key: &mut String,
    draft_val: &mut String,
    full_cfg: &Config,
    all_actions: &[BotActionDef],
    ctx: &UiContext,
    ops: &mut Vec<TreeOp>,
) -> bool {
    let mut changed = false;
    let list_path = parent_path.branch_list_path(slot);

    subgroup_box(ui, |ui| {
        ui.horizontal(|ui| {
            ui.label(
                RichText::new(format!("{title} ({})", children.len()))
                    .strong()
                    .size(11.5)
                    .color(COLOR_SKY_SOFT),
            );
            if ui.small_button("+ Step").clicked() {
                ops.push(TreeOp::AddChild(list_path.clone(), "send_chat".to_string()));
            }
            if ui.small_button("+ If").clicked() {
                ops.push(TreeOp::AddChild(list_path.clone(), "if_else".to_string()));
            }
            if ui.small_button("+ TTS").clicked() {
                ops.push(TreeOp::AddChild(list_path.clone(), "speak_tts".to_string()));
            }
            if has_clipboard && ui.small_button("Paste Here").clicked() {
                ops.push(TreeOp::PasteInto(list_path.clone(), children.len()));
            }
        });

        let len = children.len();
        for (ci, child) in children.iter_mut().enumerate() {
            let child_path = parent_path.child(slot, ci);
            changed |= render_sub_action_node(
                ui,
                child,
                &child_path,
                depth,
                ci > 0,
                ci + 1 < len,
                has_clipboard,
                expanded,
                draft_key,
                draft_val,
                full_cfg,
                all_actions,
                ctx,
                ops,
            );
        }
    });
    changed
}

fn render_step_editor_body(
    ui: &mut Ui,
    sa: &mut BotSubActionDef,
    draft_key: &mut String,
    draft_val: &mut String,
    full_cfg: &Config,
    all_actions: &[BotActionDef],
    ctx: &UiContext,
) -> bool {
    let mut changed = false;
    let kind = sa.kind.trim().to_ascii_lowercase();
    let step_id = sa.id.clone();

    match kind.as_str() {
        "speak_tts" => {
            changed |= render_speak_tts_editor(ui, ("tts_ed", &step_id), sa, full_cfg, ctx);
        }
        "play_sound" => {
            form_row(ui, 115.0, "Sound Preset", |ui| {
                let lbl = option_label(SOUND_PRESET_OPTIONS, &sa.sound_preset);
                egui::ComboBox::from_id_salt(("sfx_preset", &step_id))
                    .selected_text(lbl)
                    .show_ui(ui, |ui| {
                        for opt in SOUND_PRESET_OPTIONS {
                            if ui
                                .selectable_label(
                                    sa.sound_preset.eq_ignore_ascii_case(opt.key),
                                    opt.label,
                                )
                                .clicked()
                            {
                                sa.sound_preset = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
            });
            form_row(ui, 115.0, "File Path", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.sound_path)
                            .hint_text("Optional custom .wav/.mp3 path")
                            .desired_width(260.0),
                    )
                    .changed();
            });
            form_row(ui, 115.0, "Volume", |ui| {
                let mut vol = if sa.sound_volume <= 0.0 {
                    1.0
                } else {
                    sa.sound_volume
                };
                if ui
                    .add(egui::Slider::new(&mut vol, 0.05..=2.0).fixed_decimals(2))
                    .changed()
                {
                    sa.sound_volume = vol;
                    changed = true;
                }
            });
            form_row(ui, 115.0, "Audio Output", |ui| {
                let choices = audio_output_choices(full_cfg, &sa.audio_output_id);
                let cur = choices
                    .iter()
                    .find(|(id, _)| id.eq_ignore_ascii_case(sa.audio_output_id.trim()))
                    .map(|(_, l)| l.as_str())
                    .unwrap_or("Default Output (Main TTS)");
                egui::ComboBox::from_id_salt(("sfx_out", &step_id))
                    .selected_text(cur)
                    .width(260.0)
                    .show_ui(ui, |ui| {
                        for (oid, olbl) in &choices {
                            if ui
                                .selectable_label(
                                    sa.audio_output_id.eq_ignore_ascii_case(oid),
                                    olbl,
                                )
                                .clicked()
                            {
                                sa.audio_output_id = oid.clone();
                                changed = true;
                            }
                        }
                    });
            });
        }
        "send_chat" => {
            form_row(ui, 115.0, "Platforms", |ui| {
                ui.horizontal_wrapped(|ui| {
                    let mut all_mode = sa.platforms.iter().any(|p| p.eq_ignore_ascii_case("all"));
                    if ui.checkbox(&mut all_mode, "All Connected").changed() {
                        if all_mode {
                            sa.platforms = vec!["all".to_string()];
                        } else {
                            sa.platforms.clear();
                        }
                        changed = true;
                    }
                    if !all_mode {
                        for &p in OUTBOUND_PLATFORMS {
                            let mut has = sa.platforms.iter().any(|x| x.eq_ignore_ascii_case(p));
                            if ui.checkbox(&mut has, p).changed() {
                                if has {
                                    sa.platforms.push(p.to_string());
                                } else {
                                    sa.platforms.retain(|x| !x.eq_ignore_ascii_case(p));
                                }
                                changed = true;
                            }
                        }
                    }
                });
            });
            form_row(ui, 115.0, "Message", |ui| {
                ui.vertical(|ui| {
                    ui.horizontal(|ui| {
                        template_help_popup(ui, ("chat_help", &step_id), BOT_TEMPLATE_VARS);
                        changed |= ui
                            .checkbox(&mut sa.as_announcement, "Send as Announcement")
                            .changed();
                        if sa.as_announcement {
                            let cur = if sa.announcement_color.is_empty() {
                                "primary"
                            } else {
                                sa.announcement_color.as_str()
                            };
                            egui::ComboBox::from_id_salt(("ann_col", &step_id))
                                .selected_text(cur)
                                .show_ui(ui, |ui| {
                                    for &c in ANNOUNCEMENT_COLORS {
                                        if ui
                                            .selectable_label(sa.announcement_color == c, c)
                                            .clicked()
                                        {
                                            sa.announcement_color = c.to_string();
                                            changed = true;
                                        }
                                    }
                                });
                        }
                    });
                    changed |= ui
                        .add(
                            egui::TextEdit::multiline(&mut sa.text)
                                .desired_rows(2)
                                .desired_width(ui.available_width().max(220.0))
                                .hint_text("e.g. Shoutout to %targetUser%!"),
                        )
                        .changed();
                });
            });
            form_row(ui, 115.0, "Reply To / Ch", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.reply_to_message_id)
                            .hint_text("optional reply msg id")
                            .desired_width(150.0),
                    )
                    .changed();
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.channel)
                            .hint_text("optional channel override")
                            .desired_width(150.0),
                    )
                    .changed();
            });
        }
        "moderate" => {
            form_row(ui, 115.0, "Operation", |ui| {
                let lbl = option_label(MODERATE_OPERATION_OPTIONS, &sa.operation);
                egui::ComboBox::from_id_salt(("mod_op", &step_id))
                    .selected_text(lbl)
                    .show_ui(ui, |ui| {
                        for opt in MODERATE_OPERATION_OPTIONS {
                            if ui
                                .selectable_label(sa.operation == opt.key, opt.label)
                                .clicked()
                            {
                                sa.operation = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
            });
            form_row(ui, 115.0, "Platform", |ui| {
                let lbl = option_label(PLATFORM_OPTIONS, &sa.platform);
                egui::ComboBox::from_id_salt(("mod_plat", &step_id))
                    .selected_text(lbl)
                    .show_ui(ui, |ui| {
                        for opt in PLATFORM_OPTIONS {
                            if ui
                                .selectable_label(sa.platform == opt.key, opt.label)
                                .clicked()
                            {
                                sa.platform = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
            });
            form_row(ui, 115.0, "Target / Sec", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.target)
                            .hint_text("%targetUser% or %user%")
                            .desired_width(180.0),
                    )
                    .changed();
                changed |= ui
                    .add(
                        egui::DragValue::new(&mut sa.duration_seconds)
                            .range(0..=1_209_600)
                            .suffix("s"),
                    )
                    .changed();
            });
            form_row(ui, 115.0, "Reason", |ui| {
                changed |= ui
                    .add(egui::TextEdit::singleline(&mut sa.reason).desired_width(240.0))
                    .changed();
            });
        }
        "http_request" => {
            form_row(ui, 115.0, "Method / URL", |ui| {
                let m = if sa.method.is_empty() {
                    "GET"
                } else {
                    sa.method.as_str()
                };
                egui::ComboBox::from_id_salt(("http_method", &step_id))
                    .selected_text(m)
                    .width(80.0)
                    .show_ui(ui, |ui| {
                        for opt in HTTP_METHOD_OPTIONS {
                            if ui
                                .selectable_label(sa.method == opt.key, opt.label)
                                .clicked()
                            {
                                sa.method = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.url)
                            .hint_text("https://api.example.com/hook")
                            .desired_width(280.0),
                    )
                    .changed();
            });
            // Dynamic headers map
            form_row(ui, 115.0, "Headers", |ui| {
                ui.vertical(|ui| {
                    let mut remove_h = None;
                    let keys: Vec<String> = sa.headers.keys().cloned().collect();
                    for k in keys {
                        if let Some(v) = sa.headers.get_mut(&k) {
                            ui.horizontal(|ui| {
                                ui.label(RichText::new(&k).strong().size(11.5));
                                changed |= ui
                                    .add(egui::TextEdit::singleline(v).desired_width(180.0))
                                    .changed();
                                if ui.small_button("X").clicked() {
                                    remove_h = Some(k.clone());
                                }
                            });
                        }
                    }
                    if let Some(k) = remove_h {
                        sa.headers.remove(&k);
                        changed = true;
                    }
                    ui.horizontal(|ui| {
                        ui.add(
                            egui::TextEdit::singleline(draft_key)
                                .hint_text("Header name")
                                .desired_width(120.0),
                        );
                        ui.add(
                            egui::TextEdit::singleline(draft_val)
                                .hint_text("Value")
                                .desired_width(140.0),
                        );
                        if ui.small_button("+ Header").clicked() {
                            let k = draft_key.trim().to_string();
                            if !k.is_empty() {
                                sa.headers.insert(k, std::mem::take(draft_val));
                                draft_key.clear();
                                changed = true;
                            }
                        }
                    });
                });
            });
            form_row(ui, 115.0, "Body (JSON)", |ui| {
                ui.vertical(|ui| {
                    let json_ok = sa.body.trim().is_empty()
                        || serde_json::from_str::<serde_json::Value>(&sa.body).is_ok();
                    ui.horizontal(|ui| {
                        ui.label(
                            RichText::new(
                                "Tokens inside JSON strings are auto-escaped at runtime.",
                            )
                            .size(11.0)
                            .color(COLOR_DISABLED_SLATE),
                        );
                        badge_pill_small(
                            ui,
                            if json_ok {
                                "Valid JSON"
                            } else {
                                "Raw/Template"
                            },
                            if json_ok {
                                BadgeTone::Emerald
                            } else {
                                BadgeTone::Amber
                            },
                        );
                    });
                    changed |= ui
                        .add(
                            egui::TextEdit::multiline(&mut sa.body)
                                .desired_rows(3)
                                .desired_width(ui.available_width().max(240.0))
                                .hint_text(r#"{"user": "%user%", "msg": "%message%"}"#),
                        )
                        .changed();
                });
            });
            form_row(ui, 115.0, "Save Response", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.save_var)
                            .hint_text("action var name")
                            .desired_width(140.0),
                    )
                    .changed();
                changed |= ui.checkbox(&mut sa.parse_json, "Parse JSON").changed();
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.prefix)
                            .hint_text("key prefix")
                            .desired_width(100.0),
                    )
                    .changed();
            });
        }
        k if k == "obs" || k.starts_with("obs_") => {
            form_row(ui, 115.0, "OBS Operation", |ui| {
                let lbl = option_label(OBS_OPERATION_OPTIONS, &sa.obs_operation);
                egui::ComboBox::from_id_salt(("obs_op", &step_id))
                    .selected_text(lbl)
                    .show_ui(ui, |ui| {
                        for opt in OBS_OPERATION_OPTIONS {
                            if ui
                                .selectable_label(sa.obs_operation == opt.key, opt.label)
                                .clicked()
                            {
                                sa.obs_operation = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
            });
            let snap = ctx.session.obs_client().map(|c| c.discovery_snapshot());
            form_row(ui, 115.0, "Scene", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.obs_scene)
                            .hint_text("OBS scene name")
                            .desired_width(200.0),
                    )
                    .changed();
                if let Some(ref s) = snap {
                    if !s.scenes.is_empty() {
                        egui::ComboBox::from_id_salt(("obs_scene_pick", &step_id))
                            .selected_text("Pick")
                            .width(70.0)
                            .show_ui(ui, |ui| {
                                for sc in &s.scenes {
                                    if ui.selectable_label(sa.obs_scene == *sc, sc).clicked() {
                                        sa.obs_scene = sc.clone();
                                        changed = true;
                                    }
                                }
                            });
                    }
                }
            });
            form_row(ui, 115.0, "Source / Input", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.obs_source)
                            .hint_text("Scene item / source")
                            .desired_width(150.0),
                    )
                    .changed();
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.obs_input)
                            .hint_text("Audio/text input")
                            .desired_width(150.0),
                    )
                    .changed();
            });
            form_row(ui, 115.0, "Filter / State", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.obs_filter)
                            .hint_text("Filter name")
                            .desired_width(140.0),
                    )
                    .changed();
                changed |= ui.checkbox(&mut sa.obs_visible, "Visible").changed();
                changed |= ui.checkbox(&mut sa.obs_muted, "Muted").changed();
                changed |= ui
                    .add(
                        egui::DragValue::new(&mut sa.obs_volume_pct)
                            .range(0.0..=100.0)
                            .suffix("%"),
                    )
                    .changed();
            });
            if sa.obs_operation == "set_text_source" || sa.obs_operation == "custom_request" {
                form_row(ui, 115.0, "Text / Payload", |ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.text)
                                .hint_text("Text source value")
                                .desired_width(240.0),
                        )
                        .changed();
                });
            }
            if sa.obs_operation == "custom_request" {
                form_row(ui, 115.0, "Request Type", |ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.obs_request_type)
                                .hint_text("e.g. SetSourceFilterSettings")
                                .desired_width(220.0),
                        )
                        .changed();
                });
                form_row(ui, 115.0, "Request JSON", |ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::multiline(&mut sa.obs_request_data)
                                .desired_rows(2)
                                .desired_width(260.0),
                        )
                        .changed();
                });
            }
        }
        "plugin_action" => {
            form_row(ui, 115.0, "Plugin UUID", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.plugin_uuid)
                            .hint_text("com.example.plugin")
                            .desired_width(240.0),
                    )
                    .changed();
                if let Some(mgr) = ctx.session.plugin_manager() {
                    let plugins = mgr.plugins();
                    if !plugins.is_empty() {
                        egui::ComboBox::from_id_salt(("plg_pick", &step_id))
                            .selected_text("Installed")
                            .width(90.0)
                            .show_ui(ui, |ui| {
                                for p in plugins {
                                    if ui
                                        .selectable_label(sa.plugin_uuid == p.uuid, &p.name)
                                        .clicked()
                                    {
                                        sa.plugin_uuid = p.uuid.clone();
                                        changed = true;
                                    }
                                }
                            });
                    }
                }
            });
            form_row(ui, 115.0, "Action ID", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.plugin_action_id)
                            .hint_text("action_id")
                            .desired_width(220.0),
                    )
                    .changed();
            });
            form_row(ui, 115.0, "Parameters", |ui| {
                ui.vertical(|ui| {
                    let mut remove_k = None;
                    let keys: Vec<String> = sa.params.keys().cloned().collect();
                    for k in keys {
                        if let Some(v) = sa.params.get_mut(&k) {
                            ui.horizontal(|ui| {
                                ui.label(RichText::new(&k).strong().size(11.5));
                                changed |= ui
                                    .add(egui::TextEdit::singleline(v).desired_width(180.0))
                                    .changed();
                                if ui.small_button("X").clicked() {
                                    remove_k = Some(k.clone());
                                }
                            });
                        }
                    }
                    if let Some(k) = remove_k {
                        sa.params.remove(&k);
                        changed = true;
                    }
                    ui.horizontal(|ui| {
                        ui.add(
                            egui::TextEdit::singleline(draft_key)
                                .hint_text("param key")
                                .desired_width(110.0),
                        );
                        ui.add(
                            egui::TextEdit::singleline(draft_val)
                                .hint_text("value")
                                .desired_width(130.0),
                        );
                        if ui.small_button("+ Param").clicked() {
                            let k = draft_key.trim().to_string();
                            if !k.is_empty() {
                                sa.params.insert(k, std::mem::take(draft_val));
                                draft_key.clear();
                                changed = true;
                            }
                        }
                    });
                });
            });
        }
        "set_var" | "inc_var" => {
            form_row(ui, 115.0, "Scope / Key", |ui| {
                let slbl = option_label(VAR_SCOPE_OPTIONS, &sa.scope);
                egui::ComboBox::from_id_salt(("var_scope", &step_id))
                    .selected_text(slbl)
                    .width(140.0)
                    .show_ui(ui, |ui| {
                        for opt in VAR_SCOPE_OPTIONS {
                            if ui
                                .selectable_label(sa.scope == opt.key, opt.label)
                                .clicked()
                            {
                                sa.scope = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.key)
                            .hint_text("variable name")
                            .desired_width(160.0),
                    )
                    .changed();
            });
            if kind == "inc_var" {
                form_row(ui, 115.0, "Delta", |ui| {
                    changed |= ui
                        .add(egui::DragValue::new(&mut sa.delta).speed(0.5))
                        .changed();
                });
            } else {
                form_row(ui, 115.0, "Type / Mode", |ui| {
                    let klbl = option_label(VAR_KIND_OPTIONS, &sa.var_kind);
                    egui::ComboBox::from_id_salt(("var_kind", &step_id))
                        .selected_text(klbl)
                        .width(120.0)
                        .show_ui(ui, |ui| {
                            for opt in VAR_KIND_OPTIONS {
                                if ui
                                    .selectable_label(sa.var_kind == opt.key, opt.label)
                                    .clicked()
                                {
                                    sa.var_kind = opt.key.to_string();
                                    changed = true;
                                }
                            }
                        });
                    let mlbl = option_label(SET_VAR_VALUE_MODE_OPTIONS, &sa.value_mode);
                    egui::ComboBox::from_id_salt(("var_mode", &step_id))
                        .selected_text(mlbl)
                        .width(160.0)
                        .show_ui(ui, |ui| {
                            for opt in SET_VAR_VALUE_MODE_OPTIONS {
                                if ui
                                    .selectable_label(sa.value_mode == opt.key, opt.label)
                                    .clicked()
                                {
                                    sa.value_mode = opt.key.to_string();
                                    changed = true;
                                }
                            }
                        });
                });
                form_row(ui, 115.0, "Value", |ui| {
                    changed |= ui
                        .add(egui::TextEdit::singleline(&mut sa.value).desired_width(240.0))
                        .changed();
                    changed |= ui.checkbox(&mut sa.delete, "Delete Var").changed();
                });
                if sa.value_mode == "regex" {
                    form_row(ui, 115.0, "Regex / Output", |ui| {
                        changed |= ui
                            .add(
                                egui::TextEdit::singleline(&mut sa.regex_pattern)
                                    .hint_text("pattern")
                                    .desired_width(140.0),
                            )
                            .changed();
                        changed |= ui
                            .add(
                                egui::TextEdit::singleline(&mut sa.regex_output)
                                    .hint_text("capture group e.g. $1")
                                    .desired_width(120.0),
                            )
                            .changed();
                    });
                }
            }
        }
        "delay" => {
            form_row(ui, 115.0, "Delay (ms)", |ui| {
                changed |= ui
                    .add(egui::DragValue::new(&mut sa.delay_ms).range(0..=3_600_000))
                    .changed();
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.delay_expr)
                            .hint_text("or %var% expression")
                            .desired_width(180.0),
                    )
                    .changed();
            });
        }
        "notification" => {
            form_row(ui, 115.0, "Title", |ui| {
                changed |= ui
                    .add(egui::TextEdit::singleline(&mut sa.title).desired_width(240.0))
                    .changed();
            });
            form_row(ui, 115.0, "Body", |ui| {
                changed |= ui
                    .add(egui::TextEdit::singleline(&mut sa.text).desired_width(300.0))
                    .changed();
            });
        }
        "run_action" => {
            form_row(ui, 115.0, "Target Action", |ui| {
                let (c, _) = render_action_picker(
                    ui,
                    ("run_act", &step_id),
                    &mut sa.target_action_id,
                    all_actions,
                );
                changed |= c;
            });
        }
        "if_else" => {
            form_row(ui, 115.0, "Condition", |ui| {
                ui.horizontal_wrapped(|ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.lhs)
                                .hint_text("%obs.scene% or %user%")
                                .desired_width(150.0),
                        )
                        .changed();
                    let op_lbl = option_label(CONDITION_OPERATOR_OPTIONS, &sa.operator);
                    egui::ComboBox::from_id_salt(("cond_op", &step_id))
                        .selected_text(op_lbl)
                        .width(150.0)
                        .show_ui(ui, |ui| {
                            for opt in CONDITION_OPERATOR_OPTIONS {
                                if ui
                                    .selectable_label(sa.operator == opt.key, opt.label)
                                    .clicked()
                                {
                                    sa.operator = opt.key.to_string();
                                    changed = true;
                                }
                            }
                        });
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.rhs)
                                .hint_text("comparison value")
                                .desired_width(150.0),
                        )
                        .changed();
                });
            });
            form_row(ui, 115.0, "Case Folding", |ui| {
                let mut ci = sa.is_case_insensitive();
                if ui.checkbox(&mut ci, "Case Insensitive").changed() {
                    sa.case_insensitive = Some(ci);
                    changed = true;
                }
            });
        }
        "switch" => {
            form_row(ui, 115.0, "Match Expression", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.lhs)
                            .hint_text("%arg0% or %obs.scene%")
                            .desired_width(220.0),
                    )
                    .changed();
                ui.label(
                    RichText::new("Add nested case steps inside the block below.")
                        .size(11.0)
                        .color(COLOR_DISABLED_SLATE),
                );
            });
        }
        "repeat" | "foreach" | "while" => {
            form_row(ui, 115.0, "Execution Mode", |ui| {
                let lbl = option_label(LOOP_EXEC_MODE_OPTIONS, &sa.mode);
                egui::ComboBox::from_id_salt(("loop_mode", &step_id))
                    .selected_text(lbl)
                    .show_ui(ui, |ui| {
                        for opt in LOOP_EXEC_MODE_OPTIONS {
                            if ui.selectable_label(sa.mode == opt.key, opt.label).clicked() {
                                sa.mode = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
                changed |= ui
                    .checkbox(&mut sa.stop_on_break, "Stop on break")
                    .changed();
            });
            if kind == "repeat" {
                form_row(ui, 115.0, "Repeat Count", |ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.repeat_count)
                                .hint_text("e.g. 3 or %count%")
                                .desired_width(140.0),
                        )
                        .changed();
                });
            } else if kind == "foreach" {
                form_row(ui, 115.0, "List / Item Var", |ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.list_source)
                                .hint_text("%global.items%")
                                .desired_width(160.0),
                        )
                        .changed();
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.item_var)
                                .hint_text("item var name")
                                .desired_width(120.0),
                        )
                        .changed();
                });
            } else {
                form_row(ui, 115.0, "While Condition", |ui| {
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.lhs)
                                .hint_text("%action.i%")
                                .desired_width(120.0),
                        )
                        .changed();
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.operator)
                                .hint_text("lt")
                                .desired_width(60.0),
                        )
                        .changed();
                    changed |= ui
                        .add(
                            egui::TextEdit::singleline(&mut sa.rhs)
                                .hint_text("10")
                                .desired_width(120.0),
                        )
                        .changed();
                });
            }
            if !sa.is_inline_loop() {
                form_row(ui, 115.0, "Target Action", |ui| {
                    let (c, _) = render_action_picker(
                        ui,
                        ("loop_act", &step_id),
                        &mut sa.target_action_id,
                        all_actions,
                    );
                    changed |= c;
                });
            }
        }
        "comment" => {
            form_row(ui, 115.0, "Mode / Color", |ui| {
                let mut is_log = sa.operation.eq_ignore_ascii_case("log");
                if ui.checkbox(&mut is_log, "Emit to runtime log").changed() {
                    sa.operation = if is_log {
                        "log".to_string()
                    } else {
                        "comment".to_string()
                    };
                    changed = true;
                }
                changed |= color_picker_row(ui, "", &mut sa.comment_color, COMMENT_COLOR_PRESETS);
            });
            form_row(ui, 115.0, "Note Text", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::multiline(&mut sa.text)
                            .desired_rows(2)
                            .desired_width(ui.available_width().max(220.0)),
                    )
                    .changed();
            });
        }
        "deck_visual" => {
            form_row(ui, 115.0, "Target Action", |ui| {
                let (c, _) = render_action_picker(
                    ui,
                    ("dv_act", &step_id),
                    &mut sa.target_action_id,
                    all_actions,
                );
                changed |= c;
            });
            let vis = sa.deck_visual.get_or_insert_with(BotDeckVisualDef::default);
            changed |= render_deck_visual_editor(ui, ("dv_step", &step_id), vis, "Tile", true);
        }
        "break" => {
            form_row(ui, 115.0, "Break Mode", |ui| {
                let lbl = option_label(BREAK_MODE_OPTIONS, &sa.mode);
                egui::ComboBox::from_id_salt(("brk_mode", &step_id))
                    .selected_text(lbl)
                    .show_ui(ui, |ui| {
                        for opt in BREAK_MODE_OPTIONS {
                            if ui.selectable_label(sa.mode == opt.key, opt.label).clicked() {
                                sa.mode = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
            });
        }
        "file_io" => {
            form_row(ui, 115.0, "Operation", |ui| {
                let lbl = option_label(FILE_IO_OP_OPTIONS, &sa.operation);
                egui::ComboBox::from_id_salt(("fio_op", &step_id))
                    .selected_text(lbl)
                    .show_ui(ui, |ui| {
                        for opt in FILE_IO_OP_OPTIONS {
                            if ui
                                .selectable_label(sa.operation == opt.key, opt.label)
                                .clicked()
                            {
                                sa.operation = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
            });
            form_row(ui, 115.0, "File Path", |ui| {
                changed |= ui
                    .add(egui::TextEdit::singleline(&mut sa.file_path).desired_width(240.0))
                    .changed();
            });
            form_row(ui, 115.0, "Text / Save Var", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.text)
                            .hint_text("content to write")
                            .desired_width(160.0),
                    )
                    .changed();
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.save_var)
                            .hint_text("save var")
                            .desired_width(110.0),
                    )
                    .changed();
            });
        }
        "bot_control" => {
            form_row(ui, 115.0, "Operation", |ui| {
                let lbl = option_label(BOT_CONTROL_OP_OPTIONS, &sa.operation);
                egui::ComboBox::from_id_salt(("bc_op", &step_id))
                    .selected_text(lbl)
                    .show_ui(ui, |ui| {
                        for opt in BOT_CONTROL_OP_OPTIONS {
                            if ui
                                .selectable_label(sa.operation == opt.key, opt.label)
                                .clicked()
                            {
                                sa.operation = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
            });
            form_row(ui, 115.0, "Target / Mode", |ui| {
                changed |= ui
                    .add(egui::TextEdit::singleline(&mut sa.target).desired_width(180.0))
                    .changed();
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.mode)
                            .hint_text("enable/disable/toggle")
                            .desired_width(140.0),
                    )
                    .changed();
            });
        }
        "quote" => {
            form_row(ui, 115.0, "Quote Op", |ui| {
                let lbl = option_label(QUOTE_OP_OPTIONS, &sa.operation);
                egui::ComboBox::from_id_salt(("qt_op", &step_id))
                    .selected_text(lbl)
                    .show_ui(ui, |ui| {
                        for opt in QUOTE_OP_OPTIONS {
                            if ui
                                .selectable_label(sa.operation == opt.key, opt.label)
                                .clicked()
                            {
                                sa.operation = opt.key.to_string();
                                changed = true;
                            }
                        }
                    });
            });
            form_row(ui, 115.0, "Text / Save Var", |ui| {
                changed |= ui
                    .add(egui::TextEdit::singleline(&mut sa.text).desired_width(180.0))
                    .changed();
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.save_var)
                            .hint_text("save var")
                            .desired_width(110.0),
                    )
                    .changed();
            });
        }
        _ => {
            form_row(ui, 115.0, "Target / Text", |ui| {
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.target)
                            .hint_text("target")
                            .desired_width(160.0),
                    )
                    .changed();
                changed |= ui
                    .add(
                        egui::TextEdit::singleline(&mut sa.text)
                            .hint_text("text / payload")
                            .desired_width(200.0),
                    )
                    .changed();
            });
        }
    }

    changed
}

fn step_badge_tone(kind: &str) -> BadgeTone {
    match kind.trim().to_ascii_lowercase().as_str() {
        "speak_tts" | "play_sound" => BadgeTone::Sky,
        "send_chat" | "platform_action" | "moderate" => BadgeTone::Emerald,
        "if_else" | "foreach" | "repeat" | "while" | "switch" | "random_group" | "break" => {
            BadgeTone::Purple
        }
        "obs" => BadgeTone::Amber,
        k if k.starts_with("obs_") => BadgeTone::Amber,
        "http_request" | "plugin_action" | "streamerbot_action" => BadgeTone::Rose,
        _ => BadgeTone::Slate,
    }
}

fn step_summary(sa: &BotSubActionDef, all_actions: &[BotActionDef]) -> String {
    match sa.kind.trim().to_ascii_lowercase().as_str() {
        "speak_tts" => {
            let mode = if sa.voice_mode.is_empty() {
                "auto"
            } else {
                sa.voice_mode.as_str()
            };
            let out = if sa.audio_output_id.is_empty() {
                String::new()
            } else {
                format!(" -> {}", sa.audio_output_id)
            };
            let pitch = if sa.pitch.abs() > 0.01 {
                format!(" {:+.1}st", sa.pitch)
            } else {
                String::new()
            };
            format!("[{mode}{pitch}{out}] {}", truncate_text(&sa.text, 48))
        }
        "send_chat" => truncate_text(&sa.text, 56),
        "http_request" => format!(
            "{} {}",
            if sa.method.is_empty() {
                "GET"
            } else {
                &sa.method
            },
            truncate_text(&sa.url, 48)
        ),
        "if_else" => format!("{} {} {}", sa.lhs, sa.operator, sa.rhs),
        "switch" => format!("match {}", sa.lhs),
        "repeat" => format!("repeat {}x", sa.repeat_count),
        "foreach" => format!("for {} in {}", sa.item_var, sa.list_source),
        "while" => format!("while {} {} {}", sa.lhs, sa.operator, sa.rhs),
        "delay" => {
            if !sa.delay_expr.is_empty() {
                format!("wait {} ms", sa.delay_expr)
            } else {
                format!("wait {} ms", sa.delay_ms)
            }
        }
        "obs" => format!("{} {}", sa.obs_operation, sa.obs_scene),
        k if k.starts_with("obs_") => format!("{} {}", sa.obs_operation, sa.obs_scene),
        "set_var" => format!("{}.{} = {}", sa.scope, sa.key, truncate_text(&sa.value, 32)),
        "inc_var" => format!("{}.{} += {}", sa.scope, sa.key, sa.delta),
        "run_action" => {
            let target = all_actions
                .iter()
                .find(|a| a.id == sa.target_action_id)
                .map(|a| a.name.as_str())
                .unwrap_or(&sa.target_action_id);
            format!("-> {target}")
        }
        "plugin_action" => format!("{}.{}", sa.plugin_uuid, sa.plugin_action_id),
        "comment" => truncate_text(&sa.text, 60),
        "notification" => format!("{}: {}", sa.title, truncate_text(&sa.text, 36)),
        "moderate" => format!("{} {}", sa.operation, sa.target),
        "play_sound" => {
            if !sa.sound_preset.is_empty() {
                format!("preset: {}", sa.sound_preset)
            } else {
                truncate_text(&sa.sound_path, 40)
            }
        }
        "break" => format!("break ({})", sa.break_mode()),
        _ => option_label(SUB_ACTION_KIND_OPTIONS, &sa.kind).to_string(),
    }
}

fn truncate_text(s: &str, max_chars: usize) -> String {
    let clean = s.replace('\n', " ");
    let trimmed = clean.trim();
    if trimmed.chars().count() <= max_chars {
        return trimmed.to_string();
    }
    let mut out: String = trimmed.chars().take(max_chars.saturating_sub(1)).collect();
    out.push('…');
    out
}
