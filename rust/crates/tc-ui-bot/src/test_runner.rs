//! Test Run modal showing step-by-step execution trace and variable mutations.

use std::collections::{BTreeMap, HashMap};
use std::sync::Arc;
use std::time::Duration;

use egui::{Align2, RichText, ScrollArea, Ui, Vec2, Window};
use parking_lot::Mutex;
use tc_bot::{ActionRunResult, StepStatus, SENSITIVE_VALUE_MASK};
use tc_config::BotActionDef;
use tc_ui_kit::{
    badge_pill, badge_pill_small, callout_banner, empty_state, primary_button, row_card,
    subgroup_box, subsection_header, BadgeTone, UiContext, COLOR_DISABLED_SLATE, COLOR_SKY_SOFT,
};

type PendingTestResult = Arc<Mutex<Option<Result<ActionRunResult, String>>>>;

/// State for the Bot Action Test Run modal.
#[derive(Default)]
pub struct TestRunnerModalState {
    pub open: bool,
    pub action_id: String,
    pub action_name: String,
    pub running: bool,
    pub result: Option<ActionRunResult>,
    pub error: Option<String>,
    pub test_args: BTreeMap<String, String>,
    pub new_arg_key: String,
    pub new_arg_val: String,
    pending: Option<PendingTestResult>,
}

impl TestRunnerModalState {
    /// Opens the modal for `action`, pre-populating arguments and immediately launching a run.
    pub fn open_and_run(&mut self, action: &BotActionDef, ctx: &mut UiContext) {
        self.open = true;
        self.action_id = action.id.clone();
        self.action_name = if action.name.trim().is_empty() {
            action.id.clone()
        } else {
            action.name.clone()
        };
        self.test_args = action.test_args.clone();
        self.result = None;
        self.error = None;
        self.start_run(ctx);
    }

    /// Launches a traced execution of `self.action_id` on `ctx.rt` without blocking the UI thread.
    pub fn start_run(&mut self, ctx: &mut UiContext) {
        let Some(engine) = ctx.session.bot_engine() else {
            self.running = false;
            self.error = Some("Bot engine is not initialized in this session.".to_string());
            return;
        };
        let action_id = self.action_id.clone();
        let args: HashMap<String, String> = self
            .test_args
            .iter()
            .map(|(k, v)| (k.clone(), v.clone()))
            .collect();
        let slot: PendingTestResult = Arc::new(Mutex::new(None));
        self.pending = Some(Arc::clone(&slot));
        self.running = true;
        self.error = None;
        self.result = None;

        let bus = ctx.bus.clone();
        ctx.spawn(async move {
            let res = engine
                .test_action_by_id(&action_id, args)
                .await
                .map_err(|e| e.to_string());
            *slot.lock() = Some(res);
            bus.send(tc_ui_kit::UiEvent::StatusMessage(
                "Bot action test run completed".to_string(),
            ));
        });
    }

    /// Displays a completed execution trace in the modal without spawning a new run.
    pub fn show_result(&mut self, result: ActionRunResult) {
        self.open = true;
        self.running = false;
        self.pending = None;
        self.error = None;
        self.action_id = result.action_id.clone();
        self.action_name = result.action_name.clone();
        self.result = Some(result);
    }

    /// Polls any in-flight background test run.
    pub fn poll(&mut self) {
        let taken = self.pending.as_ref().and_then(|slot| slot.lock().take());
        if let Some(res) = taken {
            self.running = false;
            self.pending = None;
            match res {
                Ok(r) => {
                    self.result = Some(r);
                    self.error = None;
                }
                Err(e) => {
                    self.result = None;
                    self.error = Some(e);
                }
            }
        }
    }

    /// Renders the modal window when `self.open` is true.
    pub fn ui(&mut self, egui_ctx: &egui::Context, ui_ctx: &mut UiContext) {
        self.poll();
        if !self.open {
            return;
        }

        let mut open = self.open;
        let title = format!("Test Run — {}", self.action_name);
        Window::new(title)
            .open(&mut open)
            .anchor(Align2::CENTER_CENTER, Vec2::ZERO)
            .default_size(Vec2::new(720.0, 560.0))
            .resizable(true)
            .collapsible(false)
            .show(egui_ctx, |ui| {
                self.render_body(ui, ui_ctx);
            });
        self.open = open;
    }

    fn render_body(&mut self, ui: &mut Ui, ui_ctx: &mut UiContext) {
        ui.horizontal(|ui| {
            if self.running {
                badge_pill(ui, "Running...", BadgeTone::Sky);
            } else if let Some(ref res) = self.result {
                let (lbl, tone) = run_status_badge(&res.status);
                badge_pill(ui, lbl, tone);
                ui.label(
                    RichText::new(format!(
                        "{} step(s) in {}",
                        res.steps.len(),
                        format_trace_duration(res.duration)
                    ))
                    .size(12.0)
                    .color(COLOR_DISABLED_SLATE),
                );
            } else if self.error.is_some() {
                badge_pill(ui, "Error", BadgeTone::Rose);
            }

            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                if ui.button("Close").clicked() {
                    self.open = false;
                }
                if ui
                    .add_enabled(!self.running, egui::Button::new("Re-Run Test"))
                    .clicked()
                {
                    self.start_run(ui_ctx);
                }
            });
        });

        ui.add_space(6.0);

        if let Some(ref err) = self.error {
            callout_banner(ui, err, BadgeTone::Rose);
            ui.add_space(6.0);
        }

        // Editable test arguments
        egui::CollapsingHeader::new(format!("Test Arguments ({})", self.test_args.len()))
            .default_open(self.result.is_none())
            .show(ui, |ui| {
                let mut remove_key = None;
                let keys: Vec<String> = self.test_args.keys().cloned().collect();
                for k in keys {
                    if let Some(val) = self.test_args.get_mut(&k) {
                        ui.horizontal(|ui| {
                            ui.label(RichText::new(&k).strong().color(COLOR_SKY_SOFT));
                            ui.add(egui::TextEdit::singleline(val).desired_width(240.0));
                            if ui.small_button("X").clicked() {
                                remove_key = Some(k.clone());
                            }
                        });
                    }
                }
                if let Some(k) = remove_key {
                    self.test_args.remove(&k);
                }
                ui.horizontal(|ui| {
                    ui.add(
                        egui::TextEdit::singleline(&mut self.new_arg_key)
                            .hint_text("arg name (e.g. user)")
                            .desired_width(140.0),
                    );
                    ui.add(
                        egui::TextEdit::singleline(&mut self.new_arg_val)
                            .hint_text("value")
                            .desired_width(180.0),
                    );
                    if primary_button(ui, "+ Add Arg").clicked() {
                        let k = self.new_arg_key.trim().to_string();
                        if !k.is_empty() {
                            self.test_args
                                .insert(k, std::mem::take(&mut self.new_arg_val));
                            self.new_arg_key.clear();
                        }
                    }
                });
            });

        ui.separator();

        ScrollArea::vertical()
            .max_height(380.0)
            .auto_shrink([false, false])
            .show(ui, |ui| {
                if self.running {
                    empty_state(
                        ui,
                        "Executing action...",
                        "Waiting for sub-actions to complete and emit trace events.",
                    );
                    return;
                }
                let Some(ref res) = self.result else {
                    if self.error.is_none() {
                        empty_state(
                            ui,
                            "No trace yet",
                            "Click Re-Run Test to execute this action with the configured test arguments.",
                        );
                    }
                    return;
                };

                if !res.error.is_empty() {
                    callout_banner(ui, &res.error, BadgeTone::Rose);
                    ui.add_space(6.0);
                }

                subsection_header(ui, &format!("Execution Trace ({} steps)", res.steps.len()));
                ui.add_space(4.0);
                if res.steps.is_empty() {
                    ui.label(
                        RichText::new("No steps executed.")
                            .size(12.0)
                            .color(COLOR_DISABLED_SLATE),
                    );
                } else {
                    for step in &res.steps {
                        let indent = (step.depth as f32) * 16.0;
                        ui.horizontal(|ui| {
                            if indent > 0.0 {
                                ui.add_space(indent);
                            }
                            row_card(ui, |ui| {
                                ui.horizontal(|ui| {
                                    let (lbl, tone) = step_status_badge(step.status);
                                    badge_pill_small(ui, lbl, tone);
                                    badge_pill_small(ui, &step.kind, BadgeTone::Slate);
                                    ui.label(RichText::new(&step.summary).strong().size(12.0));
                                    ui.with_layout(
                                        egui::Layout::right_to_left(egui::Align::Center),
                                        |ui| {
                                            ui.label(
                                                RichText::new(format_trace_duration(step.duration))
                                                    .size(11.0)
                                                    .color(COLOR_DISABLED_SLATE),
                                            );
                                        },
                                    );
                                });
                                if !step.detail.is_empty() {
                                    ui.label(
                                        RichText::new(&step.detail)
                                            .size(11.5)
                                            .color(COLOR_DISABLED_SLATE),
                                    );
                                }
                            });
                        });
                        ui.add_space(3.0);
                    }
                }

                if !res.var_changes.is_empty() {
                    ui.add_space(8.0);
                    subsection_header(
                        ui,
                        &format!("Variable Changes ({})", res.var_changes.len()),
                    );
                    ui.add_space(4.0);
                    subgroup_box(ui, |ui| {
                        for vc in &res.var_changes {
                            let before = if vc.sensitive && !vc.before.is_empty() {
                                SENSITIVE_VALUE_MASK
                            } else {
                                vc.before.as_str()
                            };
                            let after = if vc.deleted {
                                "(deleted)"
                            } else if vc.sensitive && !vc.after.is_empty() {
                                SENSITIVE_VALUE_MASK
                            } else {
                                vc.after.as_str()
                            };
                            ui.horizontal(|ui| {
                                badge_pill_small(ui, &vc.scope, BadgeTone::Sky);
                                ui.label(RichText::new(&vc.key).strong().size(12.0));
                                ui.label(
                                    RichText::new(format!("{before:?} -> {after:?}"))
                                        .size(11.5)
                                        .color(COLOR_DISABLED_SLATE),
                                );
                            });
                        }
                    });
                }
            });
    }
}

pub fn format_trace_duration(d: Duration) -> String {
    if d < Duration::from_millis(1) {
        "<1ms".to_string()
    } else if d < Duration::from_secs(1) {
        format!("{}ms", d.as_millis())
    } else {
        format!("{:.2}s", d.as_secs_f64())
    }
}

pub fn run_status_badge(status: &str) -> (&'static str, BadgeTone) {
    match status.trim().to_ascii_lowercase().as_str() {
        "completed" => ("Completed", BadgeTone::Emerald),
        "stopped" => ("Stopped (Break)", BadgeTone::Amber),
        "disabled" => ("Disabled", BadgeTone::Slate),
        "canceled" => ("Canceled", BadgeTone::Amber),
        "error" => ("Error", BadgeTone::Rose),
        _ => ("Running...", BadgeTone::Sky),
    }
}

pub fn step_status_badge(status: StepStatus) -> (&'static str, BadgeTone) {
    match status {
        StepStatus::Ok => ("OK", BadgeTone::Emerald),
        StepStatus::Skipped => ("Skipped", BadgeTone::Slate),
        StepStatus::Warning => ("Warning", BadgeTone::Amber),
        StepStatus::Error => ("Error", BadgeTone::Rose),
        StepStatus::Break => ("Break", BadgeTone::Amber),
    }
}
