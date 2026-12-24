#![forbid(unsafe_code)]
//! TownCrier Event Logs, virtualized high-throughput row list, inline moderation bar,
//! bottom Send Chat composer, detached Live Log pop-out windows, style editor,
//! and LLM Session Summary modal.

pub mod composer;
pub mod filter;
pub mod live_window;
pub mod moderation;
pub mod rows;
pub mod style;
pub mod summary;
pub mod view;

pub use composer::{ChatComposerState, ChatTarget, ComposerSubmitRequest, ReplyContext};
pub use filter::{
    entry_matches_view_filter, row_height_for_density, LogDensity, LogEventKindFilter,
    LogFilterState, LogOutcomeFilter, LogPlatformFilter, LogStatsSnapshot,
};
pub use live_window::{
    filter_state_from_preset, render_live_log_presets_tab, LiveLogWindowState, PresetEditorState,
    PresetTabAction,
};
pub use moderation::{ModerationAction, ModerationBarState, PendingModerationNotice};
pub use rows::{outcome_pill_meta, platform_badge_meta, render_log_row, role_badge_meta};
pub use style::{LogStyleEditor, LogStyleSettings};
pub use summary::{
    build_structured_session_summary, SessionSummaryModal, SessionSummaryStatus, SummaryGeneratorFn,
};
pub use view::{LogsSubTab, LogsView, MAX_MEMORY_ENTRIES};

#[cfg(test)]
mod tests;
