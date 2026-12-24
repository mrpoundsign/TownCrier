//! Cross-link index connecting actions, commands, triggers, timers, voice commands,
//! and nested `run_action` / loop call edges.

use std::collections::{BTreeMap, BTreeSet};

use tc_config::{BotAutomationConfig, BotSubActionDef};

/// Kind of entity referenced by a [`BotAssocLink`].
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum BotAssocKind {
    Command,
    Trigger,
    Timer,
    VoiceCommand,
    CallerAction,
    CalleeAction,
    MissingAction,
}

impl BotAssocKind {
    pub fn short_prefix(self) -> &'static str {
        match self {
            Self::Command => "CMD",
            Self::Trigger => "TRG",
            Self::Timer => "TMR",
            Self::VoiceCommand => "VOX",
            Self::CallerAction => "FROM",
            Self::CalleeAction => "CALL",
            Self::MissingAction => "MISS",
        }
    }
}

/// Clickable cross-link entry connecting two bot automation entities.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BotAssocLink {
    pub kind: BotAssocKind,
    pub id: String,
    pub label: String,
    pub tooltip: String,
    pub enabled: bool,
}

/// Precomputed bidirectional association index for a `BotAutomationConfig`.
#[derive(Debug, Clone, Default)]
pub struct BotLinkIndex {
    pub incoming_by_action: BTreeMap<String, Vec<BotAssocLink>>,
    pub outgoing_by_action: BTreeMap<String, Vec<BotAssocLink>>,
    pub missing_refs: Vec<(String, String)>, // (source_label, missing_action_id)
}

impl BotLinkIndex {
    /// Builds a complete cross-link index from `cfg`.
    pub fn build(cfg: &BotAutomationConfig) -> Self {
        let mut idx = Self::default();
        let action_names: BTreeMap<&str, (&str, bool)> = cfg
            .actions
            .iter()
            .map(|a| {
                let lbl = if a.name.trim().is_empty() {
                    a.id.as_str()
                } else {
                    a.name.trim()
                };
                (a.id.as_str(), (lbl, a.enabled))
            })
            .collect();

        // Commands -> Action
        for cmd in &cfg.commands {
            let aid = cmd.action_id.trim();
            if aid.is_empty() {
                continue;
            }
            let lbl = if !cmd.trigger.trim().is_empty() {
                cmd.trigger.trim().to_string()
            } else if !cmd.name.trim().is_empty() {
                cmd.name.trim().to_string()
            } else {
                cmd.id.clone()
            };
            if action_names.contains_key(aid) {
                idx.incoming_by_action
                    .entry(aid.to_string())
                    .or_default()
                    .push(BotAssocLink {
                        kind: BotAssocKind::Command,
                        id: cmd.id.clone(),
                        label: lbl.clone(),
                        tooltip: format!("Command {lbl} (click to open)"),
                        enabled: cmd.enabled,
                    });
            } else {
                idx.missing_refs
                    .push((format!("Command {lbl}"), aid.to_string()));
            }
        }

        // Triggers -> Action
        for trg in &cfg.triggers {
            let aid = trg.action_id.trim();
            if aid.is_empty() {
                continue;
            }
            let lbl = if !trg.name.trim().is_empty() {
                trg.name.trim().to_string()
            } else if !trg.event_kind.trim().is_empty() {
                trg.event_kind.trim().to_string()
            } else {
                trg.id.clone()
            };
            if action_names.contains_key(aid) {
                idx.incoming_by_action
                    .entry(aid.to_string())
                    .or_default()
                    .push(BotAssocLink {
                        kind: BotAssocKind::Trigger,
                        id: trg.id.clone(),
                        label: lbl.clone(),
                        tooltip: format!("Trigger {lbl} (click to open)"),
                        enabled: trg.enabled,
                    });
            } else {
                idx.missing_refs
                    .push((format!("Trigger {lbl}"), aid.to_string()));
            }
        }

        // Timers -> Action
        for tmr in &cfg.timers {
            let aid = tmr.action_id.trim();
            if aid.is_empty() {
                continue;
            }
            let lbl = if !tmr.name.trim().is_empty() {
                tmr.name.trim().to_string()
            } else {
                tmr.id.clone()
            };
            if action_names.contains_key(aid) {
                idx.incoming_by_action
                    .entry(aid.to_string())
                    .or_default()
                    .push(BotAssocLink {
                        kind: BotAssocKind::Timer,
                        id: tmr.id.clone(),
                        label: lbl.clone(),
                        tooltip: format!("Timer {lbl} (click to open)"),
                        enabled: tmr.enabled,
                    });
            } else {
                idx.missing_refs
                    .push((format!("Timer {lbl}"), aid.to_string()));
            }
        }

        // Voice Commands -> Action
        for vc in &cfg.voice_commands {
            let aid = vc.action_id.trim();
            if aid.is_empty() {
                continue;
            }
            let lbl = if !vc.phrase.trim().is_empty() {
                vc.phrase.trim().to_string()
            } else if !vc.name.trim().is_empty() {
                vc.name.trim().to_string()
            } else {
                vc.id.clone()
            };
            if action_names.contains_key(aid) {
                idx.incoming_by_action
                    .entry(aid.to_string())
                    .or_default()
                    .push(BotAssocLink {
                        kind: BotAssocKind::VoiceCommand,
                        id: vc.id.clone(),
                        label: lbl.clone(),
                        tooltip: format!("Voice command {lbl} (click to open)"),
                        enabled: vc.enabled,
                    });
            } else {
                idx.missing_refs
                    .push((format!("Voice {lbl}"), aid.to_string()));
            }
        }

        // Action -> Callee Action (recursive sub-action scan)
        for act in &cfg.actions {
            let mut targets = BTreeSet::new();
            collect_target_actions(&act.sub_actions, &mut targets);
            let caller_lbl = if act.name.trim().is_empty() {
                act.id.as_str()
            } else {
                act.name.trim()
            };
            for target_id in targets {
                if let Some(&(callee_lbl, callee_enabled)) = action_names.get(target_id.as_str()) {
                    idx.outgoing_by_action
                        .entry(act.id.clone())
                        .or_default()
                        .push(BotAssocLink {
                            kind: BotAssocKind::CalleeAction,
                            id: target_id.clone(),
                            label: callee_lbl.to_string(),
                            tooltip: format!("Calls action {callee_lbl}"),
                            enabled: callee_enabled,
                        });
                    if target_id != act.id {
                        idx.incoming_by_action
                            .entry(target_id)
                            .or_default()
                            .push(BotAssocLink {
                                kind: BotAssocKind::CallerAction,
                                id: act.id.clone(),
                                label: caller_lbl.to_string(),
                                tooltip: format!("Called by action {caller_lbl}"),
                                enabled: act.enabled,
                            });
                    }
                } else {
                    idx.outgoing_by_action
                        .entry(act.id.clone())
                        .or_default()
                        .push(BotAssocLink {
                            kind: BotAssocKind::MissingAction,
                            id: target_id.clone(),
                            label: target_id.clone(),
                            tooltip: format!("Missing target action ID: {target_id}"),
                            enabled: false,
                        });
                    idx.missing_refs
                        .push((format!("Action {caller_lbl}"), target_id));
                }
            }
        }

        idx
    }

    pub fn incoming(&self, action_id: &str) -> &[BotAssocLink] {
        self.incoming_by_action
            .get(action_id)
            .map(Vec::as_slice)
            .unwrap_or(&[])
    }

    pub fn outgoing(&self, action_id: &str) -> &[BotAssocLink] {
        self.outgoing_by_action
            .get(action_id)
            .map(Vec::as_slice)
            .unwrap_or(&[])
    }

    pub fn total_links(&self, action_id: &str) -> usize {
        self.incoming(action_id).len() + self.outgoing(action_id).len()
    }
}

fn collect_target_actions(steps: &[BotSubActionDef], out: &mut BTreeSet<String>) {
    for sa in steps {
        let kind = sa.kind.trim().to_ascii_lowercase();
        let target = sa.target_action_id.trim();
        if !target.is_empty()
            && matches!(kind.as_str(), "run_action" | "foreach" | "repeat" | "while")
        {
            out.insert(target.to_string());
        }
        if !sa.then_sub_actions.is_empty() {
            collect_target_actions(&sa.then_sub_actions, out);
        }
        if !sa.else_sub_actions.is_empty() {
            collect_target_actions(&sa.else_sub_actions, out);
        }
        if !sa.sub_actions.is_empty() {
            collect_target_actions(&sa.sub_actions, out);
        }
    }
}
