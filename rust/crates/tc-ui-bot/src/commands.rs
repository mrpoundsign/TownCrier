//! Commands & Voice sub-tab: chat commands, Whisper voice commands, and live transcript feed.

use egui::{RichText, ScrollArea, Ui};
use tc_bot::VoiceTranscriptEvent;
use tc_config::{BotCommandDef, BotVoiceCommandDef, Config};
use tc_ui_kit::{
    badge_pill_small, callout_banner, danger_button, empty_state, form_row, primary_button,
    row_card, row_card_selected, section_card, subgroup_box, toggle_switch, BadgeTone, UiContext,
    COLOR_DISABLED_SLATE, COLOR_SKY_SOFT, COLOR_STATUS_GRAY, COLOR_SUCCESS_GREEN,
};

use crate::clipboard::new_bot_item_id;
use crate::filter_sort::{
    collect_groups, compare_items, matches_group_filter, render_action_picker, render_group_chips,
    render_sort_combo, SortField, GROUP_FILTER_ALL,
};
use crate::labels::{
    option_label, COMMAND_MATCH_MODE_OPTIONS, ROLE_OPTIONS, VOICE_MATCH_MODE_OPTIONS,
};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum CommandsSection {
    #[default]
    ChatCommands,
    VoiceCommands,
    TranscriptFeed,
}

/// UI state for the Commands & Voice sub-tab.
#[derive(Debug, Clone)]
pub struct CommandsTabState {
    pub section: CommandsSection,
    // Chat commands browser
    pub cmd_search: String,
    pub cmd_group_filter: String,
    pub cmd_sort: SortField,
    pub selected_cmd_id: Option<String>,
    pub aliases_draft: String,
    pub aliases_draft_for: String,
    // Voice commands browser
    pub voice_search: String,
    pub voice_group_filter: String,
    pub voice_sort: SortField,
    pub selected_voice_id: Option<String>,
    // Live transcript feed
    pub test_transcript: String,
    pub test_execute: bool,
    pub transcript_history: Vec<VoiceTranscriptEvent>,
}

impl Default for CommandsTabState {
    fn default() -> Self {
        Self {
            section: CommandsSection::ChatCommands,
            cmd_search: String::new(),
            cmd_group_filter: GROUP_FILTER_ALL.to_string(),
            cmd_sort: SortField::Name,
            selected_cmd_id: None,
            aliases_draft: String::new(),
            aliases_draft_for: String::new(),
            voice_search: String::new(),
            voice_group_filter: GROUP_FILTER_ALL.to_string(),
            voice_sort: SortField::Name,
            selected_voice_id: None,
            test_transcript: String::new(),
            test_execute: false,
            transcript_history: Vec::new(),
        }
    }
}

impl CommandsTabState {
    pub fn push_transcript(&mut self, ev: VoiceTranscriptEvent) {
        self.transcript_history.insert(0, ev);
        if self.transcript_history.len() > 100 {
            self.transcript_history.truncate(100);
        }
    }

    /// Returns `(config_changed, jump_to_action_id)`.
    pub fn ui(
        &mut self,
        ui: &mut Ui,
        ctx: &mut UiContext,
        full_cfg: &mut Config,
    ) -> (bool, Option<String>) {
        let mut changed = false;
        let mut jump_action = None;

        ui.horizontal(|ui| {
            for (sec, lbl) in [
                (
                    CommandsSection::ChatCommands,
                    format!("Chat Commands ({})", full_cfg.bot.commands.len()),
                ),
                (
                    CommandsSection::VoiceCommands,
                    format!("Voice Commands ({})", full_cfg.bot.voice_commands.len()),
                ),
                (
                    CommandsSection::TranscriptFeed,
                    format!("Live Transcript Feed ({})", self.transcript_history.len()),
                ),
            ] {
                if ui.selectable_label(self.section == sec, lbl).clicked() {
                    self.section = sec;
                }
            }
        });
        ui.add_space(6.0);

        match self.section {
            CommandsSection::ChatCommands => {
                let (c, j) = self.render_chat_commands(ui, full_cfg);
                changed |= c;
                jump_action = j;
            }
            CommandsSection::VoiceCommands => {
                let (c, j) = self.render_voice_commands(ui, full_cfg);
                changed |= c;
                jump_action = j;
            }
            CommandsSection::TranscriptFeed => {
                self.render_transcript_feed(ui, ctx);
            }
        }

        (changed, jump_action)
    }

    fn filtered_sorted_commands(&self, cmds: &[BotCommandDef]) -> Vec<usize> {
        let q = self.cmd_search.trim().to_ascii_lowercase();
        let mut indices: Vec<usize> = cmds
            .iter()
            .enumerate()
            .filter(|(_, c)| {
                if !matches_group_filter(&c.group, &self.cmd_group_filter) {
                    return false;
                }
                if q.is_empty() {
                    return true;
                }
                c.name.to_ascii_lowercase().contains(&q)
                    || c.trigger.to_ascii_lowercase().contains(&q)
                    || c.group.to_ascii_lowercase().contains(&q)
                    || c.aliases
                        .iter()
                        .any(|a| a.to_ascii_lowercase().contains(&q))
            })
            .map(|(i, _)| i)
            .collect();

        indices.sort_by(|&a, &b| {
            let ca = &cmds[a];
            let cb = &cmds[b];
            compare_items(
                self.cmd_sort,
                if ca.name.is_empty() {
                    &ca.trigger
                } else {
                    &ca.name
                },
                &ca.group,
                ca.enabled,
                if cb.name.is_empty() {
                    &cb.trigger
                } else {
                    &cb.name
                },
                &cb.group,
                cb.enabled,
            )
        });
        indices
    }

    fn render_chat_commands(
        &mut self,
        ui: &mut Ui,
        full_cfg: &mut Config,
    ) -> (bool, Option<String>) {
        let mut changed = false;
        let mut jump_action = None;

        section_card(
            ui,
            "Chat Commands",
            "Respond to !commands across Twitch, YouTube, Kick, and TikTok with cooldowns and role gating.",
            |ui| {
                let groups = collect_groups(full_cfg.bot.commands.iter().map(|c| c.group.as_str()));
                let has_ungrouped = full_cfg.bot.commands.iter().any(|c| c.group.trim().is_empty());

                ui.horizontal(|ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.cmd_search)
                            .hint_text("Search commands, !trigger, alias...")
                            .desired_width(240.0),
                    );
                    render_sort_combo(ui, "cmd_sort", &mut self.cmd_sort);
                    ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                        if primary_button(ui, "+ New Command").clicked() {
                            let id = new_bot_item_id("cmd");
                            full_cfg.bot.commands.push(BotCommandDef {
                                id: id.clone(),
                                name: "New Command".to_string(),
                                group: if self.cmd_group_filter != GROUP_FILTER_ALL
                                    && self.cmd_group_filter != "__ungrouped__"
                                {
                                    self.cmd_group_filter.clone()
                                } else {
                                    String::new()
                                },
                                enabled: true,
                                trigger: "!hello".to_string(),
                                match_mode: "exact".to_string(),
                                action_id: full_cfg
                                    .bot
                                    .actions
                                    .first()
                                    .map(|a| a.id.clone())
                                    .unwrap_or_default(),
                                ..Default::default()
                            });
                            self.selected_cmd_id = Some(id);
                            changed = true;
                        }
                    });
                });
                ui.add_space(4.0);
                render_group_chips(ui, &groups, has_ungrouped, &mut self.cmd_group_filter);
                ui.add_space(6.0);

                let visible = self.filtered_sorted_commands(&full_cfg.bot.commands);
                let avail_w = ui.available_width();
                let panel_h = (ui.available_height() - 12.0).max(280.0);
                let side_w = (avail_w * 0.30).clamp(210.0, 320.0);

                ui.horizontal_top(|ui| {
                    // Sidebar list
                    ui.allocate_ui_with_layout(
                        egui::vec2(side_w, panel_h),
                        egui::Layout::top_down(egui::Align::Min),
                        |ui| {
                        ScrollArea::vertical()
                            .id_salt("cmd_list_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                                if visible.is_empty() {
                                    empty_state(ui, "No commands", "Click + New Command to add one.");
                                    return;
                                }
                                for idx in &visible {
                                    let cmd = &full_cfg.bot.commands[*idx];
                                    let selected =
                                        self.selected_cmd_id.as_deref() == Some(cmd.id.as_str());
                                    let resp = row_card_selected(ui, selected, |ui| {
                                        ui.horizontal(|ui| {
                                            let dot = if cmd.enabled {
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
                                                RichText::new(if cmd.trigger.is_empty() {
                                                    &cmd.name
                                                } else {
                                                    &cmd.trigger
                                                })
                                                .strong()
                                                .size(12.5),
                                            );
                                        });
                                        ui.horizontal(|ui| {
                                            if !cmd.group.is_empty() {
                                                badge_pill_small(ui, &cmd.group, BadgeTone::Slate);
                                            }
                                            if cmd.consume_tts {
                                                badge_pill_small(ui, "No TTS", BadgeTone::Amber);
                                            }
                                        });
                                    });
                                    if resp.interact(egui::Sense::click()).clicked() {
                                        self.selected_cmd_id = Some(cmd.id.clone());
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

                    // Detail pane
                    let actions_snapshot = full_cfg.bot.actions.clone();
                    let right_w = ui.available_width().max(320.0);
                    ui.allocate_ui_with_layout(
                        egui::vec2(right_w, panel_h),
                        egui::Layout::top_down(egui::Align::Min),
                        |ui| {
                        ScrollArea::vertical()
                            .id_salt("cmd_detail_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                        let sel_idx = self
                            .selected_cmd_id
                            .as_deref()
                            .and_then(|id| full_cfg.bot.commands.iter().position(|c| c.id == id));
                        let Some(idx) = sel_idx else {
                            empty_state(
                                ui,
                                "Select a command",
                                "Pick a command on the left to edit its trigger, cooldowns, and permissions.",
                            );
                            return;
                        };

                        let mut delete_me = false;
                        let cmd = &mut full_cfg.bot.commands[idx];
                        if self.aliases_draft_for != cmd.id {
                            self.aliases_draft = cmd.aliases.join(", ");
                            self.aliases_draft_for = cmd.id.clone();
                        }

                        ui.horizontal(|ui| {
                            changed |= toggle_switch(ui, &mut cmd.enabled).changed();
                            ui.label(
                                RichText::new(if cmd.enabled { "Enabled" } else { "Disabled" })
                                    .size(12.0),
                            );
                            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                                if danger_button(ui, "Delete", false).clicked() {
                                    delete_me = true;
                                }
                            });
                        });
                        ui.add_space(6.0);

                        form_row(ui, 125.0, "Name", |ui| {
                            changed |= ui
                                .add(egui::TextEdit::singleline(&mut cmd.name).desired_width(240.0))
                                .changed();
                        });
                        form_row(ui, 125.0, "Group / Category", |ui| {
                            changed |= ui
                                .add(
                                    egui::TextEdit::singleline(&mut cmd.group)
                                        .hint_text("e.g. Moderation, Fun")
                                        .desired_width(240.0),
                                )
                                .changed();
                        });
                        form_row(ui, 125.0, "Trigger (!cmd)", |ui| {
                            changed |= ui
                                .add(
                                    egui::TextEdit::singleline(&mut cmd.trigger)
                                        .hint_text("!lurk")
                                        .desired_width(180.0),
                                )
                                .changed();
                        });
                        form_row(ui, 125.0, "Aliases", |ui| {
                            if ui
                                .add(
                                    egui::TextEdit::singleline(&mut self.aliases_draft)
                                        .hint_text("!brb, !afk")
                                        .desired_width(240.0),
                                )
                                .changed()
                            {
                                cmd.aliases = self
                                    .aliases_draft
                                    .split(',')
                                    .map(|s| s.trim().to_string())
                                    .filter(|s| !s.is_empty())
                                    .collect();
                                changed = true;
                            }
                        });
                        form_row(ui, 125.0, "Match Mode", |ui| {
                            let lbl = option_label(COMMAND_MATCH_MODE_OPTIONS, &cmd.match_mode);
                            egui::ComboBox::from_id_salt(("cmd_mm", &cmd.id))
                                .selected_text(lbl)
                                .show_ui(ui, |ui| {
                                    for opt in COMMAND_MATCH_MODE_OPTIONS {
                                        if ui
                                            .selectable_label(
                                                cmd.match_mode.eq_ignore_ascii_case(opt.key),
                                                opt.label,
                                            )
                                            .clicked()
                                        {
                                            cmd.match_mode = opt.key.to_string();
                                            changed = true;
                                        }
                                    }
                                });
                            changed |= ui
                                .checkbox(&mut cmd.case_sensitive, "Case Sensitive")
                                .changed();
                        });
                        form_row(ui, 125.0, "Target Action", |ui| {
                            let (c, j) = render_action_picker(
                                ui,
                                ("cmd_act", &cmd.id),
                                &mut cmd.action_id,
                                &actions_snapshot,
                            );
                            changed |= c;
                            if j.is_some() {
                                jump_action = j;
                            }
                        });
                        form_row(ui, 125.0, "Consume TTS", |ui| {
                            changed |= ui
                                .checkbox(
                                    &mut cmd.consume_tts,
                                    "Suppress TTS readout when this command matches",
                                )
                                .changed();
                        });
                        form_row(ui, 125.0, "Cooldowns (sec)", |ui| {
                            ui.label("Global:");
                            changed |= ui
                                .add(egui::DragValue::new(&mut cmd.global_cooldown_sec).range(0..=3600))
                                .changed();
                            ui.add_space(10.0);
                            ui.label("Per User:");
                            changed |= ui
                                .add(egui::DragValue::new(&mut cmd.user_cooldown_sec).range(0..=3600))
                                .changed();
                        });
                        form_row(ui, 125.0, "Allowed Roles", |ui| {
                            ui.horizontal_wrapped(|ui| {
                                for &role in ROLE_OPTIONS {
                                    let mut has = cmd
                                        .allowed_roles
                                        .iter()
                                        .any(|r| r.eq_ignore_ascii_case(role));
                                    if ui.checkbox(&mut has, role).changed() {
                                        if has {
                                            cmd.allowed_roles.push(role.to_string());
                                        } else {
                                            cmd.allowed_roles
                                                .retain(|r| !r.eq_ignore_ascii_case(role));
                                        }
                                        changed = true;
                                    }
                                }
                            });
                        });
                        form_row(ui, 125.0, "Platforms", |ui| {
                            ui.horizontal_wrapped(|ui| {
                                for plat in ["twitch", "youtube", "kick", "tiktok"] {
                                    let mut has = cmd
                                        .platforms
                                        .iter()
                                        .any(|p| p.eq_ignore_ascii_case(plat));
                                    if ui.checkbox(&mut has, plat).changed() {
                                        if has {
                                            cmd.platforms.push(plat.to_string());
                                        } else {
                                            cmd.platforms
                                                .retain(|p| !p.eq_ignore_ascii_case(plat));
                                        }
                                        changed = true;
                                    }
                                }
                                if cmd.platforms.is_empty() {
                                    ui.label(
                                        RichText::new("(all platforms)")
                                            .size(11.0)
                                            .color(COLOR_DISABLED_SLATE),
                                    );
                                }
                            });
                        });

                        if delete_me {
                            full_cfg.bot.commands.remove(idx);
                            self.selected_cmd_id = None;
                            changed = true;
                        }
                            });
                    });
                });
            },
        );

        (changed, jump_action)
    }

    fn filtered_sorted_voice(&self, vcs: &[BotVoiceCommandDef]) -> Vec<usize> {
        let q = self.voice_search.trim().to_ascii_lowercase();
        let mut indices: Vec<usize> = vcs
            .iter()
            .enumerate()
            .filter(|(_, vc)| {
                if !matches_group_filter(&vc.group, &self.voice_group_filter) {
                    return false;
                }
                if q.is_empty() {
                    return true;
                }
                vc.name.to_ascii_lowercase().contains(&q)
                    || vc.phrase.to_ascii_lowercase().contains(&q)
                    || vc.group.to_ascii_lowercase().contains(&q)
            })
            .map(|(i, _)| i)
            .collect();

        indices.sort_by(|&a, &b| {
            let va = &vcs[a];
            let vb = &vcs[b];
            compare_items(
                self.voice_sort,
                if va.name.is_empty() {
                    &va.phrase
                } else {
                    &va.name
                },
                &va.group,
                va.enabled,
                if vb.name.is_empty() {
                    &vb.phrase
                } else {
                    &vb.name
                },
                &vb.group,
                vb.enabled,
            )
        });
        indices
    }

    fn render_voice_commands(
        &mut self,
        ui: &mut Ui,
        full_cfg: &mut Config,
    ) -> (bool, Option<String>) {
        let mut changed = false;
        let mut jump_action = None;

        section_card(
            ui,
            "Whisper Voice Commands",
            "Trigger actions from local Whisper speech recognition with optional wake-word gating.",
            |ui| {
                // Global Wake Word settings strip
                subgroup_box(ui, |ui| {
                    ui.horizontal_wrapped(|ui| {
                        ui.label(RichText::new("Wake Word:").strong().size(12.0));
                        changed |= ui
                            .add(
                                egui::TextEdit::singleline(&mut full_cfg.voice_detection.wake_word)
                                    .hint_text("e.g. hey crier (blank = always listen)")
                                    .desired_width(180.0),
                            )
                            .changed();
                        ui.label("Window (s):");
                        changed |= ui
                            .add(
                                egui::DragValue::new(&mut full_cfg.voice_detection.wake_window_sec)
                                    .range(0..=60),
                            )
                            .changed();
                        let mut wake_snd = full_cfg.voice_detection.effective_wake_sound_enabled();
                        if ui.checkbox(&mut wake_snd, "Wake Chime").changed() {
                            full_cfg.voice_detection.set_wake_sound_enabled(wake_snd);
                            changed = true;
                        }
                    });
                });
                ui.add_space(6.0);

                let groups =
                    collect_groups(full_cfg.bot.voice_commands.iter().map(|v| v.group.as_str()));
                let has_ungrouped = full_cfg
                    .bot
                    .voice_commands
                    .iter()
                    .any(|v| v.group.trim().is_empty());

                ui.horizontal(|ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.voice_search)
                            .hint_text("Search voice commands or phrases...")
                            .desired_width(240.0),
                    );
                    render_sort_combo(ui, "voice_sort", &mut self.voice_sort);
                    ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                        if primary_button(ui, "+ New Voice Command").clicked() {
                            let id = new_bot_item_id("vox");
                            full_cfg.bot.voice_commands.push(BotVoiceCommandDef {
                                id: id.clone(),
                                name: "New Voice Command".to_string(),
                                enabled: true,
                                phrase: "switch scene".to_string(),
                                match_mode: "contains".to_string(),
                                action_id: full_cfg
                                    .bot
                                    .actions
                                    .first()
                                    .map(|a| a.id.clone())
                                    .unwrap_or_default(),
                                ..Default::default()
                            });
                            self.selected_voice_id = Some(id);
                            changed = true;
                        }
                    });
                });
                ui.add_space(4.0);
                render_group_chips(ui, &groups, has_ungrouped, &mut self.voice_group_filter);
                ui.add_space(6.0);

                let visible = self.filtered_sorted_voice(&full_cfg.bot.voice_commands);
                let panel_h = (ui.available_height() - 12.0).max(280.0);
                let side_w = (ui.available_width() * 0.30).clamp(210.0, 320.0);

                ui.horizontal_top(|ui| {
                    ui.allocate_ui_with_layout(
                        egui::vec2(side_w, panel_h),
                        egui::Layout::top_down(egui::Align::Min),
                        |ui| {
                        ScrollArea::vertical()
                            .id_salt("voice_list_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                                if visible.is_empty() {
                                    empty_state(
                                        ui,
                                        "No voice commands",
                                        "Click + New Voice Command to add one.",
                                    );
                                    return;
                                }
                                for idx in &visible {
                                    let vc = &full_cfg.bot.voice_commands[*idx];
                                    let selected =
                                        self.selected_voice_id.as_deref() == Some(vc.id.as_str());
                                    let resp = row_card_selected(ui, selected, |ui| {
                                        ui.horizontal(|ui| {
                                            let dot = if vc.enabled {
                                                COLOR_SUCCESS_GREEN
                                            } else {
                                                COLOR_STATUS_GRAY
                                            };
                                            let (dr, _) = ui.allocate_exact_size(
                                                egui::vec2(8.0, 8.0),
                                                egui::Sense::hover(),
                                            );
                                            ui.painter().circle_filled(dr.center(), 4.0, dot);
                                            ui.label(RichText::new(&vc.name).strong().size(12.5));
                                        });
                                        ui.horizontal(|ui| {
                                            ui.label(
                                                RichText::new(format!("\"{}\"", vc.phrase))
                                                    .size(11.0)
                                                    .color(COLOR_DISABLED_SLATE),
                                            );
                                            if vc.ignore_wake_word {
                                                badge_pill_small(ui, "Bypass Wake", BadgeTone::Purple);
                                            }
                                        });
                                    });
                                    if resp.interact(egui::Sense::click()).clicked() {
                                        self.selected_voice_id = Some(vc.id.clone());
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
                            .id_salt("voice_detail_scroll")
                            .auto_shrink([false, false])
                            .show(ui, |ui| {
                        let sel_idx = self.selected_voice_id.as_deref().and_then(|id| {
                            full_cfg.bot.voice_commands.iter().position(|v| v.id == id)
                        });
                        let Some(idx) = sel_idx else {
                            empty_state(
                                ui,
                                "Select a voice command",
                                "Pick a voice command on the left to configure phrase matching and wake bypass.",
                            );
                            return;
                        };
                        let mut delete_me = false;
                        let vc = &mut full_cfg.bot.voice_commands[idx];
                        ui.horizontal(|ui| {
                            changed |= toggle_switch(ui, &mut vc.enabled).changed();
                            ui.label(if vc.enabled { "Enabled" } else { "Disabled" });
                            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                                if danger_button(ui, "Delete", false).clicked() {
                                    delete_me = true;
                                }
                            });
                        });
                        ui.add_space(6.0);

                        form_row(ui, 125.0, "Name", |ui| {
                            changed |= ui
                                .add(egui::TextEdit::singleline(&mut vc.name).desired_width(240.0))
                                .changed();
                        });
                        form_row(ui, 125.0, "Group / Category", |ui| {
                            changed |= ui
                                .add(egui::TextEdit::singleline(&mut vc.group).desired_width(240.0))
                                .changed();
                        });
                        form_row(ui, 125.0, "Phrase", |ui| {
                            changed |= ui
                                .add(
                                    egui::TextEdit::singleline(&mut vc.phrase)
                                        .hint_text("e.g. {switch|change} to {brb|pause}")
                                        .desired_width(280.0),
                                )
                                .changed();
                        });
                        form_row(ui, 125.0, "Match Mode", |ui| {
                            let lbl = option_label(VOICE_MATCH_MODE_OPTIONS, &vc.match_mode);
                            egui::ComboBox::from_id_salt(("vox_mm", &vc.id))
                                .selected_text(lbl)
                                .show_ui(ui, |ui| {
                                    for opt in VOICE_MATCH_MODE_OPTIONS {
                                        if ui
                                            .selectable_label(
                                                vc.match_mode.eq_ignore_ascii_case(opt.key),
                                                opt.label,
                                            )
                                            .clicked()
                                        {
                                            vc.match_mode = opt.key.to_string();
                                            changed = true;
                                        }
                                    }
                                });
                        });
                        form_row(ui, 125.0, "Wake Bypass", |ui| {
                            changed |= ui
                                .checkbox(
                                    &mut vc.ignore_wake_word,
                                    "Always listen (ignore wake word requirement)",
                                )
                                .changed();
                        });
                        form_row(ui, 125.0, "Cooldown (sec)", |ui| {
                            changed |= ui
                                .add(egui::DragValue::new(&mut vc.cooldown_sec).range(0..=3600))
                                .changed();
                        });
                        form_row(ui, 125.0, "Target Action", |ui| {
                            let (c, j) = render_action_picker(
                                ui,
                                ("vox_act", &vc.id),
                                &mut vc.action_id,
                                &actions_snapshot,
                            );
                            changed |= c;
                            if j.is_some() {
                                jump_action = j;
                            }
                        });

                        if delete_me {
                            full_cfg.bot.voice_commands.remove(idx);
                            self.selected_voice_id = None;
                            changed = true;
                        }
                            });
                    });
                });
            },
        );

        (changed, jump_action)
    }

    fn render_transcript_feed(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        section_card(
            ui,
            "Live Voice Transcript Feed",
            "Inspect incoming Whisper transcripts, wake-word states, and matched voice commands.",
            |ui| {
                ui.horizontal(|ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.test_transcript)
                            .hint_text("Type a phrase to test voice matching...")
                            .desired_width(280.0),
                    );
                    ui.checkbox(&mut self.test_execute, "Execute matched action");
                    if primary_button(ui, "Test Phrase").clicked() {
                        let phrase = self.test_transcript.trim().to_string();
                        if !phrase.is_empty() {
                            if let Some(engine) = ctx.session.bot_engine() {
                                let ev = engine.test_voice_transcript(&phrase, self.test_execute);
                                self.push_transcript(ev);
                            } else {
                                ctx.toast_warn("Bot engine is not active in this session.");
                            }
                        }
                    }
                    if ui.button("Clear Feed").clicked() {
                        self.transcript_history.clear();
                    }
                });
                ui.add_space(6.0);

                if self.transcript_history.is_empty() {
                    callout_banner(
                        ui,
                        "No transcripts yet. Speak into your mic with Voice Detection enabled, or enter a test phrase above.",
                        BadgeTone::Sky,
                    );
                    return;
                }

                ScrollArea::vertical()
                    .id_salt("vox_feed_scroll")
                    .max_height((ui.available_height() - 12.0).max(280.0))
                    .auto_shrink([false, false])
                    .show(ui, |ui| {
                        for ev in &self.transcript_history {
                            row_card(ui, |ui| {
                                ui.horizontal(|ui| {
                                    ui.label(
                                        RichText::new(ev.timestamp.format("%H:%M:%S").to_string())
                                            .size(11.0)
                                            .color(COLOR_DISABLED_SLATE),
                                    );
                                    if !ev.wake_state.is_empty() {
                                        let tone = match ev.wake_state.as_str() {
                                            "same_utterance" | "armed" | "armed_window" => {
                                                BadgeTone::Emerald
                                            }
                                            "waiting" => BadgeTone::Amber,
                                            _ => BadgeTone::Slate,
                                        };
                                        badge_pill_small(ui, &ev.wake_state, tone);
                                    }
                                    ui.label(RichText::new(&ev.raw_text).strong().size(12.5));
                                    if ev.decode_ms > 0 {
                                        ui.label(
                                            RichText::new(format!("({}ms)", ev.decode_ms))
                                                .size(11.0)
                                                .color(COLOR_DISABLED_SLATE),
                                        );
                                    }
                                });
                                if !ev.note.is_empty() {
                                    ui.label(
                                        RichText::new(&ev.note).size(11.0).color(COLOR_SKY_SOFT),
                                    );
                                }
                                for m in &ev.matches {
                                    ui.horizontal(|ui| {
                                        let (lbl, tone) = if m.fired {
                                            ("FIRED", BadgeTone::Emerald)
                                        } else {
                                            ("SKIP", BadgeTone::Slate)
                                        };
                                        badge_pill_small(ui, lbl, tone);
                                        ui.label(RichText::new(&m.command_name).size(11.5));
                                        if !m.skip_reason.is_empty() {
                                            ui.label(
                                                RichText::new(format!("({})", m.skip_reason))
                                                    .size(11.0)
                                                    .color(COLOR_DISABLED_SLATE),
                                            );
                                        }
                                    });
                                }
                            });
                            ui.add_space(4.0);
                        }
                    });
            },
        );
    }
}
