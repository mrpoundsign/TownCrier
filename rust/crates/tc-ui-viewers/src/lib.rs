//! TownCrier Viewers tab: chatter voice overrides, multi-platform linked accounts,
//! spoken nickname aliases, speed & additive pitch offsets, and ignore/allow moderation rules.

#![forbid(unsafe_code)]

mod editor;
mod helpers;
mod view;

pub use editor::{EditorAction, ViewerEditorState};
pub use helpers::{
    build_viewer_profile, clean_voice_display_name, compute_viewer_stats, effective_base_pitch,
    effective_base_speed, format_effective_pitch_hint, format_pitch_semitones,
    format_speed_summary, format_viewer_accounts_compact, format_viewer_accounts_title,
    has_custom_voice, normalize_account_handle, normalize_accounts, normalize_viewer_speed,
    primary_platform, primary_user_id, resolve_effective_pitch, sort_viewer_keys,
    viewer_matches_filter, viewer_matches_query, ViewerFilter, ViewerSort, ViewerStats,
    MAX_VIEWER_SPEED, MIN_VIEWER_SPEED, SUPPORTED_PLATFORMS,
};
pub use view::ViewersTabView;

#[cfg(test)]
mod tests;
