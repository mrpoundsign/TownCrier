//! Streaming platform tabs (Twitch, YouTube, Kick, TikTok) and shared
//! read rules, notifications, template docs, and chat/voice/pitch overrides panels.

#![forbid(unsafe_code)]

pub mod common;
pub mod kick;
pub mod overrides;
pub mod template_vars;
pub mod tiktok;
pub mod twitch;
pub mod youtube;

pub use common::{
    parse_comma_prefixes, platform_subnav_bar, status_indicator_row, NotificationEventSpec,
    NotificationsCard, ReadRulesCard,
};
pub use kick::{KickTabView, KICK_CHANNEL_INFO_LOOKUP_URL};
pub use overrides::{BoolOverrideField, PlatformOverridesPanel};
pub use template_vars::{
    event_template_vars, format_pitch_semitones, format_voice_speed_pitch_summary, PlatformRoleDef,
};
pub use tiktok::TikTokTabView;
pub use twitch::TwitchTabView;
pub use youtube::YouTubeTabView;

#[cfg(test)]
mod tests;
