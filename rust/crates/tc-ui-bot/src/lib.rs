//! TownCrier Bot Automation Studio (`tc-ui-bot`).
//!
//! Provides the complete 5-sub-tab Obsidian Slate Bot Studio:
//! 1. **Actions** — compact master-detail editor, Deck visuals, recursive sub-action tree,
//!    clipboard Cut/Copy/Paste/Duplicate/Reorder/Delete, `speak_tts` with pitch & `@bot` routing,
//!    and traced Test Run modal.
//! 2. **Commands & Voice** — chat commands, Whisper voice commands, and live transcript feed.
//! 3. **Triggers & Timers** — event triggers, interval timers, and Cross-Link Inspector.
//! 4. **Queues & Variables** — execution queues with live stats + Global/Session variable inspector.
//! 5. **OBS & Streamer.bot** — OBS WebSocket v5 client, Streamer.bot WS compat server/bridge,
//!    C# sidecar status, and `.sb`/JSON importer dialog.

#![forbid(unsafe_code)]

pub mod actions;
pub mod clipboard;
pub mod commands;
pub mod deck_visual;
pub mod filter_sort;
pub mod integrations;
pub mod labels;
pub mod links;
pub mod queues_vars;
pub mod sb_import;
pub mod speak_tts;
pub mod test_runner;
pub mod triggers;

use std::sync::Arc;

use egui::{RichText, ScrollArea, Ui};
use tc_app::Session;
use tc_bot::VoiceTranscriptEvent;
use tc_config::{
    normalize_bot_automation_config, BotActionDef, BotAutomationConfig, BotCommandDef,
    BotDeckVisualDef, BotSubActionDef, BotTimerDef, BotTriggerDef, BotVariableDef,
    BotVoiceCommandDef, Config, BOT_VOICE_AUDIO_OUTPUT_SENTINEL, TTS_VOICE_MODE_BOT,
};
use tc_obs::ClientStatus as ObsClientStatus;
use tc_ui_kit::{
    badge_pill, toggle_switch, BadgeTone, UiContext, UiEvent, COLOR_CHROME_WHITE,
    COLOR_DISABLED_SLATE, COLOR_OBSIDIAN_SLATE, COLOR_SKY_BLUE,
};

pub use actions::ActionsTabState;
pub use clipboard::{
    build_clipboard_payload, count_steps_recursive, decode_clipboard_payload, duplicate_step,
    encode_clipboard_payload, insert_steps_at, move_step_down, move_step_up, new_bot_item_id,
    prepare_cloned_sub_actions_for_insert, remove_step, BranchSlot, SubActionClipboardPayload,
    SubActionPath, SUB_ACTION_CLIPBOARD_FORMAT,
};
pub use commands::{CommandsSection, CommandsTabState};
pub use filter_sort::SortField;
pub use integrations::{obs_status_badge, IntegrationsTabState};
pub use links::{BotAssocKind, BotAssocLink, BotLinkIndex};
pub use queues_vars::{QueuesVarsSection, QueuesVarsTabState};
pub use sb_import::{support_status_badge, SbImportDialogState};
pub use speak_tts::{apply_voice_mode_change, audio_output_choices, voice_mode_display_label};
pub use test_runner::TestRunnerModalState;
pub use triggers::{LinkJumpTarget, TriggersSection, TriggersTabState};

/// Top-level sub-tabs inside the Bot Studio workspace.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum BotSubTab {
    #[default]
    Actions,
    CommandsVoice,
    TriggersTimers,
    QueuesVars,
    Integrations,
}

impl BotSubTab {
    pub const ALL: &'static [BotSubTab] = &[
        Self::Actions,
        Self::CommandsVoice,
        Self::TriggersTimers,
        Self::QueuesVars,
        Self::Integrations,
    ];

    pub fn label(self) -> &'static str {
        match self {
            Self::Actions => "Actions",
            Self::CommandsVoice => "Commands & Voice",
            Self::TriggersTimers => "Triggers & Timers",
            Self::QueuesVars => "Queues & Variables",
            Self::Integrations => "OBS & Streamer.bot",
        }
    }
}

/// Complete Bot Automation Studio view bound to a `tc_app::Session`.
pub struct BotTabView {
    session: Arc<Session>,
    config_draft: Config,
    active_sub_tab: BotSubTab,
    obs_status: ObsClientStatus,
    link_index: BotLinkIndex,

    pub actions_state: ActionsTabState,
    pub commands_state: CommandsTabState,
    pub triggers_state: TriggersTabState,
    pub queues_vars_state: QueuesVarsTabState,
    pub integrations_state: IntegrationsTabState,
    pub test_runner: TestRunnerModalState,
    pub sb_import: SbImportDialogState,
}

impl BotTabView {
    /// Creates a new `BotTabView` initialized from `session`'s current configuration.
    pub fn new(session: Arc<Session>) -> Self {
        let mut config_draft = session.config();
        normalize_bot_automation_config(&mut config_draft.bot);
        let obs_status = session.obs_client().map(|c| c.status()).unwrap_or_default();
        let link_index = BotLinkIndex::build(&config_draft.bot);
        let first_action = config_draft.bot.actions.first().map(|a| a.id.clone());

        let actions_state = ActionsTabState {
            selected_action_id: first_action,
            ..Default::default()
        };

        Self {
            session,
            config_draft,
            active_sub_tab: BotSubTab::Actions,
            obs_status,
            link_index,
            actions_state,
            commands_state: CommandsTabState::default(),
            triggers_state: TriggersTabState::default(),
            queues_vars_state: QueuesVarsTabState::default(),
            integrations_state: IntegrationsTabState::default(),
            test_runner: TestRunnerModalState::default(),
            sb_import: SbImportDialogState::default(),
        }
    }

    pub fn active_sub_tab(&self) -> BotSubTab {
        self.active_sub_tab
    }

    pub fn set_active_sub_tab(&mut self, tab: BotSubTab) {
        self.active_sub_tab = tab;
    }

    pub fn bot_config(&self) -> &BotAutomationConfig {
        &self.config_draft.bot
    }

    pub fn obs_status(&self) -> &ObsClientStatus {
        &self.obs_status
    }

    pub fn voice_transcript_history(&self) -> &[VoiceTranscriptEvent] {
        &self.commands_state.transcript_history
    }

    pub fn link_index(&self) -> &BotLinkIndex {
        &self.link_index
    }

    /// Reloads the local draft and link index from `session.config()`.
    pub fn sync_from_config(&mut self) {
        let mut cfg = self.session.config();
        normalize_bot_automation_config(&mut cfg.bot);
        self.config_draft = cfg;
        self.link_index = BotLinkIndex::build(&self.config_draft.bot);
        if let Some(obs) = self.session.obs_client() {
            self.obs_status = obs.status();
        }
    }

    /// Handles incoming reactive `UiEvent` messages from the application event bus.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::ObsStatus(status) => {
                self.obs_status = status.clone();
            }
            UiEvent::VoiceTranscript(ev) => {
                self.commands_state.push_transcript(ev.clone());
            }
            UiEvent::ConfigChanged => {
                self.sync_from_config();
            }
            _ => {}
        }
    }

    /// Populates realistic in-memory demo data for docshots and interactive previews
    /// without mutating disk config outside the isolated session.
    pub fn seed_demo_data(&mut self) {
        let mut b = BotAutomationConfig {
            enabled: true,
            timer_min_gap_seconds: 120,
            ..Default::default()
        };
        normalize_bot_automation_config(&mut b);

        let act_so = BotActionDef {
            id: "act-shoutout".to_string(),
            name: "Auto Shoutout".to_string(),
            group: "Community".to_string(),
            enabled: true,
            expose_to_deck: true,
            stop_on_error: true,
            queue_id: "default".to_string(),
            deck_visual: Some(BotDeckVisualDef {
                title: "Shoutout".to_string(),
                subtitle: "LIVE".to_string(),
                color: "#38BDF8".to_string(),
                background_color: "#0F172A".to_string(),
                icon: "star".to_string(),
                state: 0,
                reset: false,
            }),
            sub_actions: vec![
                BotSubActionDef {
                    id: "step-so-comment".to_string(),
                    kind: "comment".to_string(),
                    enabled: true,
                    comment_color: "#38BDF8".to_string(),
                    operation: "comment".to_string(),
                    text: "Greet raiders and VIPs with chat + TTS".to_string(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "step-so-tts".to_string(),
                    kind: "speak_tts".to_string(),
                    enabled: true,
                    voice_mode: TTS_VOICE_MODE_BOT.to_string(),
                    pitch: 1.5,
                    speed: 1.05,
                    audio_output_id: BOT_VOICE_AUDIO_OUTPUT_SENTINEL.to_string(),
                    text: "Welcome in %targetUser%! Go show them some love.".to_string(),
                    ..Default::default()
                },
                BotSubActionDef {
                    id: "step-so-chat".to_string(),
                    kind: "send_chat".to_string(),
                    enabled: true,
                    platforms: vec!["twitch".to_string(), "youtube".to_string()],
                    text: "Check out %targetUser% on stream!".to_string(),
                    ..Default::default()
                },
            ],
            ..Default::default()
        };

        let act_brb = BotActionDef {
            id: "act-brb-scene".to_string(),
            name: "BRB Scene Toggle".to_string(),
            group: "OBS".to_string(),
            enabled: true,
            expose_to_deck: true,
            queue_id: "concurrent".to_string(),
            sub_actions: vec![BotSubActionDef {
                id: "step-brb-if".to_string(),
                kind: "if_else".to_string(),
                enabled: true,
                lhs: "%obs.scene%".to_string(),
                operator: "eq".to_string(),
                rhs: "BRB".to_string(),
                then_sub_actions: vec![BotSubActionDef {
                    id: "step-brb-main".to_string(),
                    kind: "obs".to_string(),
                    enabled: true,
                    obs_operation: "set_scene".to_string(),
                    obs_scene: "Live Gaming".to_string(),
                    ..Default::default()
                }],
                else_sub_actions: vec![BotSubActionDef {
                    id: "step-brb-away".to_string(),
                    kind: "obs".to_string(),
                    enabled: true,
                    obs_operation: "set_scene".to_string(),
                    obs_scene: "BRB".to_string(),
                    ..Default::default()
                }],
                ..Default::default()
            }],
            ..Default::default()
        };

        b.actions = vec![act_so, act_brb];
        b.commands = vec![BotCommandDef {
            id: "cmd-so".to_string(),
            name: "Shoutout".to_string(),
            group: "Community".to_string(),
            enabled: true,
            trigger: "!so".to_string(),
            aliases: vec!["!shoutout".to_string()],
            match_mode: "starts_with".to_string(),
            consume_tts: true,
            global_cooldown_sec: 15,
            user_cooldown_sec: 30,
            allowed_roles: vec!["moderator".to_string(), "broadcaster".to_string()],
            platforms: vec!["twitch".to_string()],
            action_id: "act-shoutout".to_string(),
            ..Default::default()
        }];
        b.voice_commands = vec![BotVoiceCommandDef {
            id: "vox-brb".to_string(),
            name: "Be Right Back".to_string(),
            group: "OBS".to_string(),
            enabled: true,
            phrase: "{switch|go} to brb".to_string(),
            match_mode: "contains".to_string(),
            ignore_wake_word: false,
            cooldown_sec: 5,
            action_id: "act-brb-scene".to_string(),
        }];
        b.triggers = vec![BotTriggerDef {
            id: "trg-raid".to_string(),
            name: "Incoming Raid Shoutout".to_string(),
            group: "Community".to_string(),
            enabled: true,
            source: "platform_event".to_string(),
            event_kind: "raid".to_string(),
            min_amount: 5.0,
            consume_tts: true,
            action_id: "act-shoutout".to_string(),
            ..Default::default()
        }];
        b.timers = vec![BotTimerDef {
            id: "tmr-socials".to_string(),
            name: "Socials Reminder".to_string(),
            group: "Community".to_string(),
            enabled: true,
            interval_seconds: 900,
            live_only: true,
            min_chat_lines: 5,
            action_id: "act-shoutout".to_string(),
            ..Default::default()
        }];
        b.variables = vec![
            BotVariableDef {
                name: "stream_topic".to_string(),
                group: "Stream".to_string(),
                scope: "session".to_string(),
                kind: "string".to_string(),
                default_value: "Building TownCrier Rust UI".to_string(),
                sensitive: false,
            },
            BotVariableDef {
                name: "webhook_token".to_string(),
                group: "Secrets".to_string(),
                scope: "global".to_string(),
                kind: "string".to_string(),
                default_value: "super-secret-value".to_string(),
                sensitive: true,
            },
        ];

        self.config_draft.bot = b.clone();
        let _ = self.session.update_config(|c| {
            c.bot = b;
            normalize_bot_automation_config(&mut c.bot);
        });
        self.actions_state.selected_action_id = Some("act-shoutout".to_string());
        self.commands_state.selected_cmd_id = Some("cmd-so".to_string());
        self.commands_state.selected_voice_id = Some("vox-brb".to_string());
        self.triggers_state.selected_trg_id = Some("trg-raid".to_string());
        self.triggers_state.selected_tmr_id = Some("tmr-socials".to_string());
        self.link_index = BotLinkIndex::build(&self.config_draft.bot);
    }

    fn persist_config(&mut self, ctx: &mut UiContext) {
        normalize_bot_automation_config(&mut self.config_draft.bot);
        self.link_index = BotLinkIndex::build(&self.config_draft.bot);
        let new_bot = self.config_draft.bot.clone();
        let new_vd = self.config_draft.voice_detection.clone();
        if let Err(e) = self.session.update_config(|c| {
            c.bot = new_bot;
            c.voice_detection = new_vd;
            normalize_bot_automation_config(&mut c.bot);
        }) {
            ctx.toast_error(format!("Failed to save bot config: {e}"));
        }
    }

    fn apply_link_jump(&mut self, target: LinkJumpTarget) {
        match target {
            LinkJumpTarget::Action(id) => {
                self.active_sub_tab = BotSubTab::Actions;
                self.actions_state.selected_action_id = Some(id);
            }
            LinkJumpTarget::Command(id) => {
                self.active_sub_tab = BotSubTab::CommandsVoice;
                self.commands_state.section = CommandsSection::ChatCommands;
                self.commands_state.selected_cmd_id = Some(id);
            }
            LinkJumpTarget::VoiceCommand(id) => {
                self.active_sub_tab = BotSubTab::CommandsVoice;
                self.commands_state.section = CommandsSection::VoiceCommands;
                self.commands_state.selected_voice_id = Some(id);
            }
            LinkJumpTarget::Trigger(id) => {
                self.active_sub_tab = BotSubTab::TriggersTimers;
                self.triggers_state.section = TriggersSection::EventTriggers;
                self.triggers_state.selected_trg_id = Some(id);
            }
            LinkJumpTarget::Timer(id) => {
                self.active_sub_tab = BotSubTab::TriggersTimers;
                self.triggers_state.section = TriggersSection::IntervalTimers;
                self.triggers_state.selected_tmr_id = Some(id);
            }
        }
    }

    /// Renders the complete Bot Automation Studio workspace.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let mut changed = false;
        let mut jump: Option<LinkJumpTarget> = None;

        // Top header bar
        ui.horizontal_wrapped(|ui| {
            ui.label(
                RichText::new("Bot Studio")
                    .size(20.0)
                    .strong()
                    .color(COLOR_CHROME_WHITE),
            );
            ui.add_space(10.0);
            changed |= toggle_switch(ui, &mut self.config_draft.bot.enabled).changed();
            let engine_badge = if self.config_draft.bot.enabled {
                ("Engine Active", BadgeTone::Emerald)
            } else {
                ("Engine Paused", BadgeTone::Slate)
            };
            badge_pill(ui, engine_badge.0, engine_badge.1);

            let (obs_lbl, obs_tone) = obs_status_badge(self.obs_status.state);
            badge_pill(ui, obs_lbl, obs_tone);

            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                ui.label(
                    RichText::new(format!(
                        "{} actions · {} cmds · {} triggers",
                        self.config_draft.bot.actions.len(),
                        self.config_draft.bot.commands.len(),
                        self.config_draft.bot.triggers.len()
                    ))
                    .size(11.5)
                    .color(COLOR_DISABLED_SLATE),
                );
            });
        });

        ui.add_space(6.0);

        // Sub-tab pill bar
        ui.horizontal_wrapped(|ui| {
            for &tab in BotSubTab::ALL {
                let active = self.active_sub_tab == tab;
                let text = if active {
                    RichText::new(tab.label())
                        .strong()
                        .color(COLOR_OBSIDIAN_SLATE)
                } else {
                    RichText::new(tab.label()).color(COLOR_CHROME_WHITE)
                };
                let btn = egui::Button::new(text)
                    .corner_radius(egui::CornerRadius::same(7))
                    .fill(if active {
                        COLOR_SKY_BLUE
                    } else {
                        egui::Color32::from_rgb(0x1E, 0x29, 0x3B)
                    });
                if ui.add(btn).clicked() {
                    self.active_sub_tab = tab;
                }
            }
        });

        ui.add_space(8.0);

        // Active sub-tab body: master-detail tabs own their own independent scroll panes
        // so sidebars and editors dynamically expand to fill the full window height.
        match self.active_sub_tab {
            BotSubTab::Actions => {
                let (c, run_act, j) =
                    self.actions_state
                        .ui(ui, ctx, &mut self.config_draft, &self.link_index);
                changed |= c;
                if let Some(act) = run_act {
                    self.test_runner.open_and_run(&act, ctx);
                }
                if j.is_some() {
                    jump = j;
                }
            }
            BotSubTab::CommandsVoice => {
                let (c, j) = self.commands_state.ui(ui, ctx, &mut self.config_draft);
                changed |= c;
                if let Some(aid) = j {
                    jump = Some(LinkJumpTarget::Action(aid));
                }
            }
            BotSubTab::TriggersTimers => {
                let (c, j) = self
                    .triggers_state
                    .ui(ui, &mut self.config_draft, &self.link_index);
                changed |= c;
                if j.is_some() {
                    jump = j;
                }
            }
            BotSubTab::QueuesVars | BotSubTab::Integrations => {
                ScrollArea::vertical()
                    .id_salt(("bot_studio_body", self.active_sub_tab as u8))
                    .auto_shrink([false, false])
                    .show(ui, |ui| match self.active_sub_tab {
                        BotSubTab::QueuesVars => {
                            changed |= self.queues_vars_state.ui(ui, ctx, &mut self.config_draft);
                        }
                        BotSubTab::Integrations => {
                            let (c, open_imp) = self.integrations_state.ui(
                                ui,
                                ctx,
                                &mut self.config_draft,
                                &self.obs_status,
                            );
                            changed |= c;
                            if open_imp {
                                self.sb_import.open = true;
                            }
                        }
                        _ => {}
                    });
            }
        }

        // Modals
        self.test_runner.ui(ui.ctx(), ctx);
        if self.sb_import.ui(ui.ctx(), ctx, &mut self.config_draft.bot) {
            changed = true;
        }

        if let Some(target) = jump {
            self.apply_link_jump(target);
        }
        if changed {
            self.persist_config(ctx);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tc_config::TTS_VOICE_MODE_DEFAULT;
    use tc_ui_kit::{create_isolated_test_ui_context, TestUiHarness};

    #[test]
    fn renders_all_five_sub_tabs_headless() {
        let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
        let mut view = BotTabView::new(session);
        view.seed_demo_data();
        let mut harness = TestUiHarness::default();

        for &tab in BotSubTab::ALL {
            view.set_active_sub_tab(tab);
            harness.run_frames(2, |ui| view.ui(ui, &mut ui_ctx));
            harness.assert_contains_text("Bot Studio");
        }

        // Verify each sub-tab renders its signature header
        view.set_active_sub_tab(BotSubTab::Actions);
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Actions Studio");

        view.set_active_sub_tab(BotSubTab::CommandsVoice);
        view.commands_state.section = CommandsSection::ChatCommands;
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Chat Commands");

        view.commands_state.section = CommandsSection::VoiceCommands;
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Whisper Voice Commands");

        view.commands_state.section = CommandsSection::TranscriptFeed;
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Live Voice Transcript Feed");

        view.set_active_sub_tab(BotSubTab::TriggersTimers);
        view.triggers_state.section = TriggersSection::EventTriggers;
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Event Triggers");

        view.triggers_state.section = TriggersSection::IntervalTimers;
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Interval Timers");

        view.triggers_state.section = TriggersSection::CrossLinks;
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Cross-Link Inspector");

        view.set_active_sub_tab(BotSubTab::QueuesVars);
        view.queues_vars_state.section = QueuesVarsSection::Queues;
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Execution Queues");

        view.queues_vars_state.section = QueuesVarsSection::Variables;
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Declared Variables");

        view.set_active_sub_tab(BotSubTab::Integrations);
        harness.run_frame(|ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("OBS Studio WebSocket v5");
        harness.assert_contains_text("Streamer.bot Compatibility & Importer");
    }

    #[test]
    fn sorting_search_and_grouping_actions() {
        let mut st = ActionsTabState::default();
        let actions = vec![
            BotActionDef {
                id: "1".into(),
                name: "Zeta 10".into(),
                group: "OBS".into(),
                enabled: false,
                ..Default::default()
            },
            BotActionDef {
                id: "2".into(),
                name: "Alpha".into(),
                group: "Community".into(),
                enabled: true,
                ..Default::default()
            },
            BotActionDef {
                id: "3".into(),
                name: "Zeta 2".into(),
                group: "".into(),
                enabled: true,
                ..Default::default()
            },
        ];

        // Natural name sort: Alpha, Zeta 2, Zeta 10
        st.sort = SortField::Name;
        let ordered = st.filtered_sorted_actions(&actions);
        assert_eq!(ordered, vec![1, 2, 0]);

        // Group sort: Community (Alpha), OBS (Zeta 10), Ungrouped (Zeta 2)
        st.sort = SortField::Group;
        assert_eq!(st.filtered_sorted_actions(&actions), vec![1, 0, 2]);

        // Enabled sort: enabled first (Alpha, Zeta 2), then disabled (Zeta 10)
        st.sort = SortField::Enabled;
        assert_eq!(st.filtered_sorted_actions(&actions), vec![1, 2, 0]);

        // Group filter
        st.group_filter = "OBS".into();
        assert_eq!(st.filtered_sorted_actions(&actions), vec![0]);

        st.group_filter = "__ungrouped__".into();
        assert_eq!(st.filtered_sorted_actions(&actions), vec![2]);

        // Search filter
        st.group_filter = filter_sort::GROUP_FILTER_ALL.into();
        st.search = "zeta".into();
        st.sort = SortField::Name;
        assert_eq!(st.filtered_sorted_actions(&actions), vec![2, 0]);
    }

    #[test]
    fn recursive_sub_action_tree_and_clipboard_ops() {
        let mut cfg = BotAutomationConfig::default();
        let nested_child = BotSubActionDef {
            id: "c1".into(),
            kind: "speak_tts".into(),
            enabled: true,
            text: "Nested Hello".into(),
            ..Default::default()
        };
        let if_step = BotSubActionDef {
            id: "if1".into(),
            kind: "if_else".into(),
            enabled: true,
            lhs: "%user%".into(),
            operator: "eq".into(),
            rhs: "mod".into(),
            then_sub_actions: vec![nested_child],
            ..Default::default()
        };
        let step2 = BotSubActionDef {
            id: "s2".into(),
            kind: "send_chat".into(),
            enabled: true,
            text: "After".into(),
            ..Default::default()
        };

        let mut root = vec![if_step, step2];
        assert_eq!(count_steps_recursive(&root), 3);

        // Copy & encode/decode clipboard roundtrip
        let payload = build_clipboard_payload(&cfg, &[root[0].clone()]);
        let encoded = encode_clipboard_payload(&payload).expect("encode");
        let decoded = decode_clipboard_payload(&encoded).expect("decode");
        assert_eq!(decoded.format, SUB_ACTION_CLIPBOARD_FORMAT);
        assert_eq!(count_steps_recursive(&decoded.steps), 2);

        // Prepare fresh IDs recursively on paste into Else branch
        let fresh = prepare_cloned_sub_actions_for_insert(&mut cfg, "act-1", "Demo", &decoded);
        assert_ne!(fresh[0].id, "if1");
        assert_ne!(fresh[0].then_sub_actions[0].id, "c1");

        let else_path = SubActionPath::root(0).branch_list_path(BranchSlot::Else);
        assert!(insert_steps_at(&mut root, &else_path, 0, fresh));
        assert_eq!(count_steps_recursive(&root), 5);

        // Duplicate nested child inside Then branch
        let child_path = SubActionPath::root(0).child(BranchSlot::Then, 0);
        let dup_path =
            duplicate_step(&mut root, &child_path, &mut cfg, "act-1", "Demo").expect("dup");
        assert_eq!(root[0].then_sub_actions.len(), 2);
        assert_ne!(
            root[0].then_sub_actions[0].id,
            root[0].then_sub_actions[1].id
        );

        // Reorder root steps down/up
        let moved_down = move_step_down(&mut root, &SubActionPath::root(0)).expect("down");
        assert_eq!(moved_down.index, 1);
        assert_eq!(root[0].id, "s2");
        assert_eq!(root[1].id, "if1");
        let moved_up = move_step_up(&mut root, &moved_down).expect("up");
        assert_eq!(moved_up.index, 0);
        assert_eq!(root[0].id, "if1");

        // Remove duplicated child (cut)
        let cut = remove_step(&mut root, &dup_path).expect("remove");
        assert_eq!(cut.kind, "speak_tts");
        assert_eq!(root[0].then_sub_actions.len(), 1);
    }

    #[test]
    fn speak_tts_voice_mode_pitch_and_bot_output_routing() {
        let mut full_cfg = Config::default();
        full_cfg.global_chat_rules.default_voice = "af_heart".into();
        full_cfg.global_chat_rules.default_speed = 1.1;
        full_cfg.voice_detection.response_output_id = "bot_aux".into();
        full_cfg.audio.outputs.push(tc_config::AudioOutputDef {
            id: "bot_aux".into(),
            name: "Bot Aux Channel".into(),
            ..Default::default()
        });

        let mut sa = BotSubActionDef {
            kind: "speak_tts".into(),
            enabled: true,
            ..Default::default()
        };

        // Switching to Bot Voice auto-routes empty output to @bot
        apply_voice_mode_change(&mut sa, TTS_VOICE_MODE_BOT, &full_cfg);
        assert_eq!(sa.voice_mode, TTS_VOICE_MODE_BOT);
        assert_eq!(sa.audio_output_id, BOT_VOICE_AUDIO_OUTPUT_SENTINEL);
        assert_eq!(
            voice_mode_display_label(&sa.voice_mode, &sa.voice_id),
            speak_tts::VOICE_MODE_BOT_LABEL
        );

        // Switching back to Default reverts auto @bot routing
        apply_voice_mode_change(&mut sa, TTS_VOICE_MODE_DEFAULT, &full_cfg);
        assert_eq!(sa.voice_mode, TTS_VOICE_MODE_DEFAULT);
        assert!(sa.audio_output_id.is_empty());

        // Switching to Custom seeds default voice & speed
        apply_voice_mode_change(&mut sa, "custom", &full_cfg);
        assert_eq!(sa.voice_id, "af_heart");
        assert!((sa.speed - 1.1).abs() < 0.001);

        // Output choices always include @bot and named outputs
        let choices = audio_output_choices(&full_cfg, "");
        assert!(choices
            .iter()
            .any(|(id, _)| id == BOT_VOICE_AUDIO_OUTPUT_SENTINEL));
        assert!(choices
            .iter()
            .any(|(id, l)| id == "bot_aux" && l.contains("Bot Aux Channel")));

        // Verify pitch bounds rendering clamps out-of-range pitch
        sa.pitch = 24.0;
        let (_session, ui_ctx, _rt) = create_isolated_test_ui_context();
        let mut harness = TestUiHarness::default();
        harness.run_frame(|ui| {
            speak_tts::render_speak_tts_editor(ui, "test_tts", &mut sa, &full_cfg, &ui_ctx);
        });
        harness.assert_contains_text("Voice Mode");
        harness.assert_contains_text("Pitch");
        harness.assert_contains_text("Audio Output");
        harness.assert_contains_text("Test TTS");
    }

    #[test]
    fn cross_link_index_tracks_incoming_outgoing_and_missing() {
        let cfg = BotAutomationConfig {
            actions: vec![
                BotActionDef {
                    id: "a1".into(),
                    name: "Caller".into(),
                    enabled: true,
                    sub_actions: vec![
                        BotSubActionDef {
                            id: "s1".into(),
                            kind: "run_action".into(),
                            target_action_id: "a2".into(),
                            ..Default::default()
                        },
                        BotSubActionDef {
                            id: "s2".into(),
                            kind: "if_else".into(),
                            then_sub_actions: vec![BotSubActionDef {
                                id: "s3".into(),
                                kind: "run_action".into(),
                                target_action_id: "ghost".into(),
                                ..Default::default()
                            }],
                            ..Default::default()
                        },
                    ],
                    ..Default::default()
                },
                BotActionDef {
                    id: "a2".into(),
                    name: "Callee".into(),
                    enabled: true,
                    ..Default::default()
                },
            ],
            commands: vec![BotCommandDef {
                id: "c1".into(),
                trigger: "!go".into(),
                action_id: "a1".into(),
                enabled: true,
                ..Default::default()
            }],
            triggers: vec![BotTriggerDef {
                id: "t1".into(),
                name: "On Follow".into(),
                action_id: "a2".into(),
                enabled: true,
                ..Default::default()
            }],
            timers: vec![BotTimerDef {
                id: "tm1".into(),
                name: "Promo".into(),
                action_id: "a2".into(),
                enabled: true,
                interval_seconds: 600,
                ..Default::default()
            }],
            voice_commands: vec![BotVoiceCommandDef {
                id: "v1".into(),
                name: "Say Go".into(),
                phrase: "go now".into(),
                action_id: "a1".into(),
                enabled: true,
                ..Default::default()
            }],
            ..Default::default()
        };

        let idx = BotLinkIndex::build(&cfg);
        assert_eq!(idx.incoming("a1").len(), 2); // cmd + voice
        assert_eq!(idx.outgoing("a1").len(), 2); // a2 + missing ghost
        assert_eq!(idx.incoming("a2").len(), 3); // trigger + timer + caller a1
        assert_eq!(idx.missing_refs.len(), 1);
        assert_eq!(idx.missing_refs[0].1, "ghost");
    }

    #[test]
    fn streamerbot_import_state_parses_and_applies() {
        let raw_json = r#"{
            "meta": { "name": "Demo Export" },
            "actions": [
                {
                    "id": "sb-act-1",
                    "name": "Hello Chat",
                    "group": "Greetings",
                    "enabled": true,
                    "subActions": [
                        {
                            "id": "sb-sa-1",
                            "type": 10,
                            "enabled": true,
                            "text": "Hello %userName%!"
                        }
                    ]
                }
            ]
        }"#;

        let mut imp = SbImportDialogState::default();
        imp.load_payload(raw_json, "").expect("parse valid SB JSON");
        assert!(imp.error_msg.is_none());
        let res = imp.result.as_ref().expect("mapping result");
        assert_eq!(res.actions.len(), 1);
        assert_eq!(imp.selected_count(), 1);

        let mut bot_cfg = BotAutomationConfig::default();
        let summary = imp.apply_to_config(&mut bot_cfg).expect("apply");
        assert_eq!(summary.actions_added, 1);
        assert_eq!(bot_cfg.actions.len(), 1);
        assert_eq!(bot_cfg.actions[0].name, "Hello Chat");

        // Invalid payload sets error without panicking
        let err = imp.load_payload("not-valid-sb-export", "");
        assert!(err.is_err());
        assert!(imp.error_msg.is_some());
        assert!(imp.result.is_none());
    }

    #[test]
    fn handle_event_updates_obs_and_transcript_feed() {
        let (session, _ui_ctx, _rt) = create_isolated_test_ui_context();
        let mut view = BotTabView::new(session);

        let status = ObsClientStatus {
            state: tc_obs::ConnectionState::Connected,
            obs_version: "30.2".into(),
            ..Default::default()
        };
        view.handle_event(&UiEvent::ObsStatus(status));
        assert_eq!(view.obs_status().state, tc_obs::ConnectionState::Connected);
        assert_eq!(view.obs_status().obs_version, "30.2");

        view.handle_event(&UiEvent::VoiceTranscript(VoiceTranscriptEvent {
            timestamp: chrono::Utc::now(),
            raw_text: "hey crier switch to brb".into(),
            normalized: "hey crier switch to brb".into(),
            detected_lang: "en".into(),
            decode_ms: 42,
            wake_word: "hey crier".into(),
            wake_state: "same_utterance".into(),
            effective: "switch to brb".into(),
            matches: Vec::new(),
            note: String::new(),
        }));
        assert_eq!(view.voice_transcript_history().len(), 1);
    }

    #[test]
    fn demo_data_and_link_jump_navigation() {
        let (session, _ui_ctx, _rt) = create_isolated_test_ui_context();
        let mut view = BotTabView::new(session);
        view.seed_demo_data();
        assert_eq!(view.bot_config().actions.len(), 2);
        assert!(view.link_index().incoming("act-shoutout").len() >= 3);

        view.apply_link_jump(LinkJumpTarget::Trigger("trg-raid".into()));
        assert_eq!(view.active_sub_tab(), BotSubTab::TriggersTimers);
        assert_eq!(view.triggers_state.section, TriggersSection::EventTriggers);
        assert_eq!(
            view.triggers_state.selected_trg_id.as_deref(),
            Some("trg-raid")
        );

        view.apply_link_jump(LinkJumpTarget::VoiceCommand("vox-brb".into()));
        assert_eq!(view.active_sub_tab(), BotSubTab::CommandsVoice);
        assert_eq!(view.commands_state.section, CommandsSection::VoiceCommands);
        assert_eq!(
            view.commands_state.selected_voice_id.as_deref(),
            Some("vox-brb")
        );

        view.apply_link_jump(LinkJumpTarget::Action("act-brb-scene".into()));
        assert_eq!(view.active_sub_tab(), BotSubTab::Actions);
        assert_eq!(
            view.actions_state.selected_action_id.as_deref(),
            Some("act-brb-scene")
        );
    }

    #[test]
    fn test_runner_renders_trace_and_masks_sensitive_vars() {
        let (_session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
        let mut runner = TestRunnerModalState::default();
        runner.show_result(tc_bot::ActionRunResult {
            action_id: "act-1".into(),
            action_name: "Demo Test".into(),
            status: "completed".into(),
            error: String::new(),
            started_at: chrono::Utc::now(),
            duration: std::time::Duration::from_millis(12),
            input_args: std::collections::HashMap::new(),
            steps: vec![tc_bot::StepTrace {
                index: 0,
                depth: 0,
                action_name: "Demo Test".into(),
                kind: "speak_tts".into(),
                summary: "Spoke greeting".into(),
                detail: "voice=af_heart".into(),
                status: tc_bot::StepStatus::Ok,
                duration: std::time::Duration::from_millis(10),
            }],
            var_changes: vec![tc_bot::VarChange {
                scope: "global".into(),
                key: "api_key".into(),
                kind: "string".into(),
                before: "old-secret".into(),
                after: "new-secret".into(),
                deleted: false,
                sensitive: true,
            }],
            final_action_vars: std::collections::HashMap::new(),
            final_args: std::collections::HashMap::new(),
        });

        let mut harness = TestUiHarness::default();
        harness.run_frames(2, |ui| {
            runner.ui(ui.ctx(), &mut ui_ctx);
        });
        harness.assert_contains_text("Completed");
        harness.assert_contains_text("Spoke greeting");
        harness.assert_contains_text(tc_bot::SENSITIVE_VALUE_MASK);
        harness.assert_not_contains_text("new-secret");
    }

    #[test]
    fn expanded_sub_action_editors_render_cleanly() {
        let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
        let mut view = BotTabView::new(session);
        view.seed_demo_data();
        // Add switch + http_request + plugin_action + repeat steps and expand all
        if let Some(act) = view.config_draft.bot.actions.first_mut() {
            act.sub_actions
                .push(ActionsTabState::make_default_sub_action("switch"));
            act.sub_actions
                .push(ActionsTabState::make_default_sub_action("http_request"));
            act.sub_actions
                .push(ActionsTabState::make_default_sub_action("plugin_action"));
            act.sub_actions
                .push(ActionsTabState::make_default_sub_action("repeat"));
            act.sub_actions
                .push(ActionsTabState::make_default_sub_action("deck_visual"));
            for sa in &act.sub_actions {
                view.actions_state.expanded_steps.insert(sa.id.clone());
            }
        }
        view.actions_state.show_deck_visual = true;
        view.actions_state.show_action_vars = true;
        let mut harness = TestUiHarness::new(egui::Vec2::new(1280.0, 2200.0));
        harness.run_frames(2, |ui| view.ui(ui, &mut ui_ctx));
        harness.assert_contains_text("Deck Button Visual");
        harness.assert_contains_text("Per-Action Variables");
        harness.assert_contains_text("Voice Mode");
        harness.assert_contains_text("Pitch");
        harness.assert_contains_text("Body (JSON)");
        harness.assert_contains_text("Plugin UUID");
        harness.assert_contains_text("Match Expression");
    }

    #[test]
    fn actions_sidebar_expands_with_large_window_height() {
        let (session, mut ui_ctx, _rt) = create_isolated_test_ui_context();
        let mut view = BotTabView::new(session);
        view.config_draft.bot.actions.clear();
        for i in 0..25 {
            view.config_draft.bot.actions.push(BotActionDef {
                id: format!("act-{i:02}"),
                name: format!("Action Item {i:02}"),
                enabled: true,
                queue_id: "default".to_string(),
                ..Default::default()
            });
        }
        view.actions_state.selected_action_id = Some("act-00".to_string());
        view.set_active_sub_tab(BotSubTab::Actions);

        let mut harness = TestUiHarness::new(egui::Vec2::new(1600.0, 1100.0));
        harness.run_frames(3, |ui| view.ui(ui, &mut ui_ctx));

        let mut max_bottom = 0.0_f32;
        fn walk_text(shapes: &[egui::Shape], max_b: &mut f32) {
            for s in shapes {
                match s {
                    egui::Shape::Text(t) if t.galley.job.text.starts_with("Action Item ") => {
                        *max_b = max_b.max(t.visual_bounding_rect().bottom());
                    }
                    egui::Shape::Vec(v) => walk_text(v, max_b),
                    _ => {}
                }
            }
        }
        walk_text(&harness.last_shapes, &mut max_bottom);
        assert!(
            max_bottom > 850.0,
            "expected Actions sidebar list to grow past hardcoded 560px in 1100px window, got max_bottom={max_bottom}"
        );
    }
}
