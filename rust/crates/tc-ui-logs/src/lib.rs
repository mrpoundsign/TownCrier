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
pub use rows::{
    effective_event_kind_for_color, filter_status_svg_icon, origin_svg_icon_for_entry,
    outcome_pill_meta, platform_badge_meta, render_log_row, resolve_name_color, resolve_row_bg,
    role_badge_meta, role_svg_icons, spoken_status_svg_icon, stream_event_svg_icon,
    voice_status_svg_icon, LogRowMedia,
};
pub use style::{
    parse_chat_tts_overlay_style, resolve_effective_log_style, style_base_font_px,
    style_bg_color32, style_name_color32, style_text_color32, style_trans_color32,
    ChatTTSOverlayStyle, LogStyleEditor, PlatformEventColors,
};
pub use summary::{
    build_structured_session_summary, SessionSummaryModal, SessionSummaryStatus, SummaryGeneratorFn,
};
pub use view::{LogsSubTab, LogsView, MAX_MEMORY_ENTRIES};

#[cfg(test)]
mod tests;
