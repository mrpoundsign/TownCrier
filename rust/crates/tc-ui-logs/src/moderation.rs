//! Inline moderation bar state, confirmation dialog, and Held-for-Review banner.
//!
//! Ported from Go `internal/ui/logs_moderation.go`.

use egui::{CornerRadius, Frame, Margin, RichText, Stroke, Ui};
use tc_eventlog::{Entry, EventOutcome};
use tc_ui_kit::{
    badge_pill_small, danger_button, BadgeTone, COLOR_CARD_BORDER, COLOR_CHROME_WHITE,
    COLOR_DANGER_RED, COLOR_SLATE_MUTED, COLOR_WARNING_AMBER,
};

/// Moderation or quick-action triggered from an inline row bar or held queue banner.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ModerationAction {
    Delete { entry_id: String },
    Timeout { entry_id: String, duration_sec: i32 },
    Ban { entry_id: String },
    ApproveHeld { entry_id: String },
    DenyHeld { entry_id: String },
    ToggleLocalMute { entry_id: String },
    CopyText { entry_id: String, text: String },
    ReplayTts { entry_id: String },
    ReplyTo { entry_id: String },
}

/// Pending destructive moderation confirmation state (used for Ban confirmation or feedback).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PendingModerationNotice {
    pub entry_id: String,
    pub action_label: String,
    pub user_name: String,
    pub message_preview: String,
}

/// Tracks selected row, pending confirmation, and last moderation status message.
#[derive(Debug, Clone, Default)]
pub struct ModerationBarState {
    pub selected_entry_id: Option<String>,
    pub hovered_entry_id: Option<String>,
    pub last_action_note: Option<String>,
    pub pending_ban: Option<PendingModerationNotice>,
    pub held_expanded: bool,
    pub locally_muted_users: Vec<String>,
}

impl ModerationBarState {
    pub fn new() -> Self {
        Self {
            held_expanded: true,
            ..Self::default()
        }
    }

    pub fn active_entry_id(&self) -> Option<&str> {
        self.selected_entry_id
            .as_deref()
            .or(self.hovered_entry_id.as_deref())
    }

    pub fn select_entry(&mut self, id: Option<String>) {
        self.selected_entry_id = id;
    }

    pub fn is_user_muted(&self, platform: &str, user_name: &str) -> bool {
        let key = format!(
            "{}:{}",
            platform.trim().to_ascii_lowercase(),
            user_name.trim().to_ascii_lowercase()
        );
        self.locally_muted_users.iter().any(|u| u == &key)
    }

    pub fn toggle_user_mute(&mut self, platform: &str, user_name: &str) -> bool {
        let key = format!(
            "{}:{}",
            platform.trim().to_ascii_lowercase(),
            user_name.trim().to_ascii_lowercase()
        );
        if let Some(pos) = self.locally_muted_users.iter().position(|u| u == &key) {
            self.locally_muted_users.remove(pos);
            false
        } else {
            self.locally_muted_users.push(key);
            true
        }
    }

    /// Renders the inline moderation bar for the given selected/hovered entry.
    pub fn ui_inline_bar(&mut self, ui: &mut Ui, entry: &Entry) -> Option<ModerationAction> {
        let mut emitted = None;
        let is_held = entry.outcome == EventOutcome::HeldForReview;
        let display = if !entry.display_name.is_empty() {
            entry.display_name.as_str()
        } else if !entry.user_name.is_empty() {
            entry.user_name.as_str()
        } else {
            "unknown"
        };

        Frame::NONE
            .fill(egui::Color32::from_rgb(0x16, 0x22, 0x38))
            .stroke(Stroke::new(
                1.0,
                if is_held {
                    COLOR_WARNING_AMBER
                } else {
                    COLOR_CARD_BORDER
                },
            ))
            .corner_radius(CornerRadius::same(6))
            .inner_margin(Margin::symmetric(10, 5))
            .show(ui, |ui| {
                ui.set_min_width(ui.available_width());
                ui.horizontal_wrapped(|ui| {
                    badge_pill_small(
                        ui,
                        if is_held { "HELD ACTION" } else { "MOD BAR" },
                        if is_held {
                            BadgeTone::Amber
                        } else {
                            BadgeTone::Slate
                        },
                    );
                    ui.label(
                        RichText::new(format!("@{display}"))
                            .strong()
                            .size(12.0)
                            .color(COLOR_CHROME_WHITE),
                    );

                    if is_held {
                        if ui.small_button("Approve").clicked() {
                            emitted = Some(ModerationAction::ApproveHeld {
                                entry_id: entry.id.clone(),
                            });
                        }
                        if ui.small_button("Deny").clicked() {
                            emitted = Some(ModerationAction::DenyHeld {
                                entry_id: entry.id.clone(),
                            });
                        }
                    }

                    if ui.small_button("Delete").clicked() {
                        emitted = Some(ModerationAction::Delete {
                            entry_id: entry.id.clone(),
                        });
                    }
                    if ui.small_button("Timeout 60s").clicked() {
                        emitted = Some(ModerationAction::Timeout {
                            entry_id: entry.id.clone(),
                            duration_sec: 60,
                        });
                    }
                    if ui.small_button("Timeout 600s").clicked() {
                        emitted = Some(ModerationAction::Timeout {
                            entry_id: entry.id.clone(),
                            duration_sec: 600,
                        });
                    }
                    if danger_button(ui, "Ban", false).clicked() {
                        let preview: String = entry.raw_text.chars().take(80).collect();
                        self.pending_ban = Some(PendingModerationNotice {
                            entry_id: entry.id.clone(),
                            action_label: "Permanent Ban".to_string(),
                            user_name: display.to_string(),
                            message_preview: preview,
                        });
                    }

                    let muted = self.is_user_muted(&entry.platform, &entry.user_name);
                    if ui
                        .small_button(if muted { "Unmute TTS" } else { "Mute TTS" })
                        .clicked()
                    {
                        emitted = Some(ModerationAction::ToggleLocalMute {
                            entry_id: entry.id.clone(),
                        });
                    }
                    if ui.small_button("Copy Text").clicked() {
                        let text = if !entry.raw_text.is_empty() {
                            entry.raw_text.clone()
                        } else {
                            entry.spoken_text.clone()
                        };
                        emitted = Some(ModerationAction::CopyText {
                            entry_id: entry.id.clone(),
                            text,
                        });
                    }
                    if ui.small_button("Replay TTS").clicked() {
                        emitted = Some(ModerationAction::ReplayTts {
                            entry_id: entry.id.clone(),
                        });
                    }
                    if ui.small_button("Reply").clicked() {
                        emitted = Some(ModerationAction::ReplyTo {
                            entry_id: entry.id.clone(),
                        });
                    }
                    if self.selected_entry_id.is_some() && ui.small_button("Close").clicked() {
                        self.selected_entry_id = None;
                    }
                });

                if let Some(pending) = self.pending_ban.clone() {
                    if pending.entry_id == entry.id {
                        ui.add_space(4.0);
                        ui.horizontal(|ui| {
                            ui.label(
                                RichText::new(format!(
                                    "Confirm permanent ban for @{}?",
                                    pending.user_name
                                ))
                                .strong()
                                .color(COLOR_DANGER_RED),
                            );
                            if danger_button(ui, "Confirm Ban", true).clicked() {
                                emitted = Some(ModerationAction::Ban {
                                    entry_id: pending.entry_id,
                                });
                                self.pending_ban = None;
                            }
                            if ui.small_button("Cancel").clicked() {
                                self.pending_ban = None;
                            }
                        });
                    }
                }
            });

        emitted
    }

    /// Renders the collapsible FIFO AutoMod Held-for-Review queue banner when items exist.
    pub fn ui_held_banner(
        &mut self,
        ui: &mut Ui,
        held_entries: &[&Entry],
    ) -> Option<ModerationAction> {
        if held_entries.is_empty() {
            return None;
        }
        let mut emitted = None;
        Frame::NONE
            .fill(egui::Color32::from_rgb(0x22, 0x13, 0x07))
            .stroke(Stroke::new(1.0, COLOR_WARNING_AMBER))
            .corner_radius(CornerRadius::same(7))
            .inner_margin(Margin::symmetric(10, 6))
            .show(ui, |ui| {
                ui.set_min_width(ui.available_width());
                ui.horizontal(|ui| {
                    badge_pill_small(
                        ui,
                        &format!("HELD FOR REVIEW ({})", held_entries.len()),
                        BadgeTone::Amber,
                    );
                    ui.label(
                        RichText::new("Oldest at top (FIFO)")
                            .size(11.5)
                            .color(COLOR_SLATE_MUTED),
                    );
                    if ui
                        .small_button(if self.held_expanded {
                            "Collapse"
                        } else {
                            "Expand"
                        })
                        .clicked()
                    {
                        self.held_expanded = !self.held_expanded;
                    }
                });
                if self.held_expanded {
                    ui.add_space(4.0);
                    for entry in held_entries.iter().take(3) {
                        let user = if !entry.display_name.is_empty() {
                            &entry.display_name
                        } else {
                            &entry.user_name
                        };
                        ui.horizontal(|ui| {
                            ui.spacing_mut().item_spacing.x = 8.0;
                            ui.label(
                                RichText::new(format!("@{user}: {}", entry.raw_text))
                                    .size(12.0)
                                    .color(COLOR_CHROME_WHITE),
                            );
                            ui.with_layout(
                                egui::Layout::right_to_left(egui::Align::Center),
                                |ui| {
                                    if ui.small_button("Deny").clicked() {
                                        emitted = Some(ModerationAction::DenyHeld {
                                            entry_id: entry.id.clone(),
                                        });
                                    }
                                    if ui.small_button("Approve").clicked() {
                                        emitted = Some(ModerationAction::ApproveHeld {
                                            entry_id: entry.id.clone(),
                                        });
                                    }
                                },
                            );
                        });
                    }
                    if held_entries.len() > 3 {
                        ui.label(
                            RichText::new(format!(
                                "+{} more held message(s) in queue",
                                held_entries.len() - 3
                            ))
                            .size(11.0)
                            .italics()
                            .color(COLOR_SLATE_MUTED),
                        );
                    }
                }
            });
        emitted
    }
}
