//! LLM Session Summary modal state, generator hook, and markdown formatter.

use std::collections::HashMap;
use std::sync::Arc;

use egui::{Context, RichText, ScrollArea, Ui, Window};
use tc_eventlog::{Entry, EventOutcome};
use tc_ui_kit::{
    badge_pill_small, callout_banner, primary_button, BadgeTone, COLOR_CHROME_WHITE,
    COLOR_DISABLED_SLATE,
};

/// Optional custom LLM summary generator hook (e.g. Ollama or remote worker wired by `tc-ui-shell`).
pub type SummaryGeneratorFn = Arc<dyn Fn(&[Entry], i64) -> Result<String, String> + Send + Sync>;

/// Current status of the session summary modal.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub enum SessionSummaryStatus {
    #[default]
    Idle,
    Generating,
    Ready,
    Error(String),
}

/// Modal state for generating, viewing, and copying a stream session summary.
#[derive(Default)]
pub struct SessionSummaryModal {
    pub open: bool,
    pub status: SessionSummaryStatus,
    pub summary_markdown: String,
    pub session_label: String,
    pub entry_count: usize,
    pub copied_feedback: bool,
    generator: Option<SummaryGeneratorFn>,
}

impl std::fmt::Debug for SessionSummaryModal {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("SessionSummaryModal")
            .field("open", &self.open)
            .field("status", &self.status)
            .field("session_label", &self.session_label)
            .field("entry_count", &self.entry_count)
            .field("copied_feedback", &self.copied_feedback)
            .finish()
    }
}

impl SessionSummaryModal {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn set_generator(&mut self, gen: Option<SummaryGeneratorFn>) {
        self.generator = gen;
    }

    /// Opens the modal and triggers summary generation from `entries`.
    pub fn open_and_generate(&mut self, entries: &[Entry], session_id: i64, session_label: String) {
        self.open = true;
        self.session_label = session_label;
        self.entry_count = entries.len();
        self.copied_feedback = false;
        self.status = SessionSummaryStatus::Generating;

        let res = if let Some(gen) = self.generator.clone() {
            gen(entries, session_id)
        } else {
            Ok(build_structured_session_summary(entries, session_id))
        };

        match res {
            Ok(md) => {
                self.summary_markdown = md;
                self.status = SessionSummaryStatus::Ready;
            }
            Err(err) => {
                self.summary_markdown.clear();
                self.status = SessionSummaryStatus::Error(err);
            }
        }
    }

    /// Renders the modal window if open. Returns `true` if the user clicked "Regenerate".
    pub fn ui(&mut self, ctx: &Context) -> bool {
        if !self.open {
            return false;
        }
        let mut regenerate = false;
        let mut is_open = self.open;

        Window::new("Session Summary (LLM / Analytics)")
            .id(egui::Id::unique("tc_logs_session_summary_modal"))
            .open(&mut is_open)
            .resizable(true)
            .default_width(600.0)
            .default_height(460.0)
            .show(ctx, |ui| {
                ui.horizontal(|ui| {
                    badge_pill_small(ui, &self.session_label, BadgeTone::Sky);
                    ui.label(
                        RichText::new(format!("{} entries analyzed", self.entry_count))
                            .size(12.0)
                            .color(COLOR_DISABLED_SLATE),
                    );
                });
                ui.add_space(6.0);

                match &self.status {
                    SessionSummaryStatus::Idle => {
                        callout_banner(
                            ui,
                            "Click Generate Summary to analyze the currently loaded log entries.",
                            BadgeTone::Slate,
                        );
                    }
                    SessionSummaryStatus::Generating => {
                        callout_banner(ui, "Generating session summary...", BadgeTone::Sky);
                    }
                    SessionSummaryStatus::Error(err) => {
                        callout_banner(
                            ui,
                            &format!("Summary generation failed: {err}"),
                            BadgeTone::Rose,
                        );
                    }
                    SessionSummaryStatus::Ready => {
                        ScrollArea::vertical()
                            .max_height(320.0)
                            .show(ui, |ui: &mut Ui| {
                                ui.add(
                                    egui::TextEdit::multiline(&mut self.summary_markdown.as_str())
                                        .desired_width(f32::INFINITY)
                                        .font(egui::TextStyle::Monospace)
                                        .text_color(COLOR_CHROME_WHITE),
                                );
                            });
                    }
                }

                ui.add_space(8.0);
                ui.horizontal(|ui| {
                    if primary_button(ui, "Regenerate").clicked() {
                        regenerate = true;
                    }
                    if ui
                        .add_enabled(
                            !self.summary_markdown.is_empty(),
                            egui::Button::new("Copy Summary"),
                        )
                        .clicked()
                    {
                        ui.ctx().copy_text(self.summary_markdown.clone());
                        self.copied_feedback = true;
                    }
                    if self.copied_feedback {
                        badge_pill_small(ui, "Copied!", BadgeTone::Emerald);
                    }
                });
            });

        self.open = is_open;
        regenerate
    }
}

/// Builds a concise, structured markdown recap from any slice of `Entry` records.
pub fn build_structured_session_summary(entries: &[Entry], session_id: i64) -> String {
    let mut by_platform: HashMap<String, usize> = HashMap::new();
    let mut by_chatter: HashMap<String, usize> = HashMap::new();
    let mut spoken = 0usize;
    let mut skipped = 0usize;
    let mut blocked = 0usize;
    let mut held = 0usize;
    let mut errors = 0usize;
    let mut stt_count = 0usize;
    let mut subs = 0usize;
    let mut follows = 0usize;
    let mut raids = 0usize;
    let mut bits = 0.0f64;
    let mut highlights: Vec<String> = Vec::new();

    for e in entries {
        let plat = if e.platform.is_empty() {
            "local".to_string()
        } else {
            e.platform.to_ascii_lowercase()
        };
        *by_platform.entry(plat).or_insert(0) += 1;

        let chatter = if !e.display_name.is_empty() {
            e.display_name.clone()
        } else if !e.user_name.is_empty() {
            e.user_name.clone()
        } else {
            String::new()
        };
        if !chatter.is_empty() && !e.kind.eq_ignore_ascii_case("stt") {
            *by_chatter.entry(chatter.clone()).or_insert(0) += 1;
        }

        match &e.outcome {
            EventOutcome::Spoken => spoken += 1,
            EventOutcome::Skipped
            | EventOutcome::DroppedStale
            | EventOutcome::DroppedPanic
            | EventOutcome::TtsDisabled => skipped += 1,
            EventOutcome::DroppedBot
            | EventOutcome::DroppedBotCommand
            | EventOutcome::DroppedReadRules
            | EventOutcome::DroppedDisabled
            | EventOutcome::DroppedThreshold
            | EventOutcome::DroppedSanitized
            | EventOutcome::DroppedModeration => blocked += 1,
            EventOutcome::HeldForReview => held += 1,
            EventOutcome::ErrorTts => errors += 1,
            EventOutcome::Stt => stt_count += 1,
            _ => {}
        }

        match e.kind.to_ascii_lowercase().as_str() {
            "sub" | "resub" | "gift_sub" | "membership" => {
                subs += 1;
                if highlights.len() < 5 {
                    highlights.push(format!("- [{}] @{chatter}: {}", e.kind, e.raw_text));
                }
            }
            "follow" => follows += 1,
            "raid" => {
                raids += 1;
                if highlights.len() < 5 {
                    highlights.push(format!(
                        "- [raid] @{chatter} raided with {} viewers",
                        e.count.max(1)
                    ));
                }
            }
            "cheer" => {
                bits += e.amount;
                if highlights.len() < 5 {
                    highlights.push(format!(
                        "- [cheer] @{chatter} cheered {:.0} bits: {}",
                        e.amount, e.raw_text
                    ));
                }
            }
            "super_chat" | "superchat" | "gift" if highlights.len() < 5 => {
                highlights.push(format!(
                    "- [{}] @{chatter} ({:.2} {}): {}",
                    e.kind, e.amount, e.currency, e.raw_text
                ));
            }
            _ => {}
        }
    }

    let mut top_chatters: Vec<(String, usize)> = by_chatter.into_iter().collect();
    top_chatters.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.0.cmp(&b.0)));

    let mut platforms_sorted: Vec<(String, usize)> = by_platform.into_iter().collect();
    platforms_sorted.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.0.cmp(&b.0)));

    let header = if session_id > 0 {
        format!("# Stream Session #{session_id} Summary")
    } else {
        "# Stream Activity Summary".to_string()
    };

    let mut lines = vec![
        header,
        String::new(),
        format!("- **Total Entries:** {}", entries.len()),
        format!("- **Unique Chatters:** {}", top_chatters.len()),
        format!(
            "- **Outcomes:** {spoken} spoken, {skipped} skipped, {blocked} blocked, {held} held, {errors} errors"
        ),
        format!("- **STT Transcripts:** {stt_count}"),
        format!(
            "- **Alerts:** {subs} subs, {follows} follows, {raids} raids, {bits:.0} bits"
        ),
    ];

    if !platforms_sorted.is_empty() {
        lines.push(String::new());
        lines.push("## Platform Breakdown".to_string());
        for (plat, cnt) in platforms_sorted {
            lines.push(format!("- **{plat}:** {cnt}"));
        }
    }

    if !top_chatters.is_empty() {
        lines.push(String::new());
        lines.push("## Top Chatters".to_string());
        for (name, cnt) in top_chatters.iter().take(5) {
            lines.push(format!("- @{name}: {cnt} messages"));
        }
    }

    if !highlights.is_empty() {
        lines.push(String::new());
        lines.push("## Highlights".to_string());
        lines.extend(highlights);
    }

    lines.join("\n")
}
