//! Shared Obsidian Slate SVG icon atlas with per-`egui::Context` GPU texture deduplication.
//!
//! Every custom vector icon from Go `internal/ui/logs_icons.go`, `internal/ui/platform_badge.go`,
//! and `internal/ui/curated_plugins.go` (plus clean monochrome navigation tab icons) is rasterized
//! ONCE at 2× HiDPI via `resvg` and shared across every draw call — zero per-row allocations.

use std::collections::HashMap;
use std::sync::Arc;

use egui::{
    Color32, Context, Id, Painter, Rect, Response, Sense, TextureHandle, TextureOptions, Ui, Vec2,
};
use parking_lot::Mutex;

use crate::media::rasterize_svg_bytes;

/// Canonical shared vector icons available across all TownCrier desktop UI crates.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum SvgIcon {
    // Platforms (full color)
    PlatformTwitch,
    PlatformYouTube,
    PlatformKick,
    PlatformTikTok,
    PlatformStt,
    PlatformAll,
    PlatformGeneric,

    // Status dots (full color)
    StatusDotGreen,
    StatusDotYellow,
    StatusDotRed,
    StatusDotGray,
    StatusDotAmber,
    StatusDotSlate,

    // Navigation & Settings sidebar (monochrome white for clean tinting)
    TabDashboard,
    TabViewers,
    TabLogs,
    TabBot,
    TabSettings,
    TabGeneral,
    TabTts,
    TabAudioDevices,
    TabTranslation,
    TabSpeechRec,
    TabVoiceSubtitles,
    TabRulesSafety,
    TabOverlays,
    TabLogStorage,
    TabPlugins,
    TabAbout,

    // Utility (monochrome white for clean tinting)
    IconExternalLink,
    IconClock,
    IconMic,
    IconBan,
    IconVolumeSlash,
    IconTrashMuted,

    // User Role / Tag icons (full color)
    RoleBroadcaster,
    RoleModerator,
    RoleVip,
    RoleSubscriber,
    RoleFollower,
    RolePaidEvent,

    // Stream Event icons (full color)
    EventFollow,
    EventSub,
    EventCheer,
    EventJewel,
    EventRaid,
    EventRedemption,
    EventStreak,

    // Filter & Moderation status icons (full color)
    FilterPassed,
    FilterBlocked,
    FilterMod,
    FilterHeld,

    // Spoken / Queue outcome icons (full color)
    SpokenYes,
    SpokenQueued,
    SpokenStale,
    SpokenPanic,
    SpokenSkipped,
    SpokenNo,

    // Voice status icons (full color)
    VoiceActive,
    VoiceUnassigned,

    // Node health & Processing origin icons (full color)
    NodeHealthy,
    NodeBackoff,
    NodeDisabled,
    OriginRemote,
    OriginLocal,
    OriginCloud,

    // Curated Plugin fallback icons (full color)
    CuratedWasmFallback,
    CuratedNativeFallback,
}

impl SvgIcon {
    /// Returns the raw SVG XML source bytes for this icon.
    pub fn svg_bytes(self) -> &'static [u8] {
        match self {
            // Platforms (from Go internal/ui/logs_icons.go)
            Self::PlatformTwitch => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#9146FF"/><path d="M7 5L5 8v10h4v3l3-3h3l4-4V5H7zm10 8l-2 2h-3l-2 2v-2H7V7h10v6z" fill="#FFFFFF"/><rect x="11" y="9" width="1.8" height="4" fill="#FFFFFF"/><rect x="14" y="9" width="1.8" height="4" fill="#FFFFFF"/></svg>"##,
            Self::PlatformYouTube => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="4" width="20" height="16" rx="4" fill="#EF4444"/><polygon points="10,8 16.5,12 10,16" fill="#FFFFFF"/></svg>"##,
            Self::PlatformTikTok => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#1E293B" stroke="#475569" stroke-width="1"/><path d="M16 8.2c-1.3-.3-2.3-1.3-2.6-2.6V5h-2.5v9.2c0 1.2-1 2.2-2.2 2.2s-2.2-1-2.2-2.2 1-2.2 2.2-2.2c.3 0 .5 0 .8.1V9.5c-.3 0-.5-.1-.8-.1-2.6 0-4.7 2.1-4.7 4.7S6.1 18.8 8.7 18.8s4.7-2.1 4.7-4.7V9.8c.8.6 1.8.9 2.9.9V8.2H16z" fill="#38BDF8"/></svg>"##,
            Self::PlatformKick => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#53FC18"/><path d="M7 6h3v4.5L14 6h3.5l-5 5.5L17.8 18H14l-4-5v5H7V6z" fill="#0F172A"/></svg>"##,
            Self::PlatformStt => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#0284C7"/><rect x="9.5" y="4.5" width="5" height="8.5" rx="2.5" fill="#FFFFFF"/><path d="M7 11a5 5 0 0 0 10 0h1.8a6.8 6.8 0 0 1-5.9 6.7V19.5h2.6V21H8.5v-1.5h2.6v-1.8A6.8 6.8 0 0 1 5.2 11H7z" fill="#FFFFFF"/></svg>"##,
            Self::PlatformAll => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#1E293B" stroke="#38BDF8" stroke-width="1.2"/><circle cx="12" cy="12" r="6.5" fill="none" stroke="#38BDF8" stroke-width="1.6"/><ellipse cx="12" cy="12" rx="3" ry="6.5" fill="none" stroke="#38BDF8" stroke-width="1.4"/><line x1="5.5" y1="12" x2="18.5" y2="12" stroke="#38BDF8" stroke-width="1.4"/></svg>"##,
            Self::PlatformGeneric => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#334155"/><circle cx="12" cy="12" r="6" fill="#38BDF8"/></svg>"##,

            // Status dots (from Go internal/ui/platform_badge.go & logs_icons.go)
            Self::StatusDotGreen => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16"><circle cx="8" cy="8" r="5" fill="#22C55E"/></svg>"##,
            Self::StatusDotYellow => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16"><circle cx="8" cy="8" r="5" fill="#F59E0B"/></svg>"##,
            Self::StatusDotRed => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16"><circle cx="8" cy="8" r="5" fill="#EF4444"/></svg>"##,
            Self::StatusDotGray => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16"><circle cx="8" cy="8" r="5" fill="#64748B"/></svg>"##,
            Self::StatusDotAmber => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16"><circle cx="8" cy="8" r="5" fill="#F59E0B"/></svg>"##,
            Self::StatusDotSlate => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16"><circle cx="8" cy="8" r="4.8" fill="none" stroke="#94A3B8" stroke-width="2.2"/></svg>"##,

            // Navigation & Settings sidebar (monochrome white for clean tinting)
            Self::TabDashboard => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="3" y="3" width="8" height="8" rx="1.8" fill="none" stroke="#FFFFFF" stroke-width="2"/><rect x="13" y="3" width="8" height="5" rx="1.5" fill="none" stroke="#FFFFFF" stroke-width="2"/><rect x="13" y="10" width="8" height="11" rx="1.8" fill="none" stroke="#FFFFFF" stroke-width="2"/><rect x="3" y="13" width="8" height="8" rx="1.8" fill="none" stroke="#FFFFFF" stroke-width="2"/></svg>"##,
            Self::TabViewers => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="9" cy="8" r="3.2" fill="none" stroke="#FFFFFF" stroke-width="2"/><path d="M3.5 19c0-3 2.5-5 5.5-5s5.5 2 5.5 5" fill="none" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round"/><circle cx="17" cy="9" r="2.4" fill="none" stroke="#FFFFFF" stroke-width="1.8"/><path d="M16.5 14.2c2.4.2 4 1.9 4 4.3" fill="none" stroke="#FFFFFF" stroke-width="1.8" stroke-linecap="round"/></svg>"##,
            Self::TabLogs => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="4" y="3.5" width="16" height="17" rx="2.5" fill="none" stroke="#FFFFFF" stroke-width="2"/><path d="M8 8.5h8M8 12.5h8M8 16.5h5" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round"/></svg>"##,
            Self::TabBot => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="2.6" r="1.4" fill="#FFFFFF"/><rect x="11" y="3.2" width="2" height="3.2" fill="#FFFFFF"/><rect x="1.5" y="10.5" width="2" height="4" rx="1" fill="#FFFFFF"/><rect x="20.5" y="10.5" width="2" height="4" rx="1" fill="#FFFFFF"/><path fill-rule="evenodd" d="M7.5 6h9A3.5 3.5 0 0 1 20 9.5v6.5A3.5 3.5 0 0 1 16.5 19.5h-9A3.5 3.5 0 0 1 4 16V9.5A3.5 3.5 0 0 1 7.5 6zm0 2A1.5 1.5 0 0 0 6 9.5V16a1.5 1.5 0 0 0 1.5 1.5h9A1.5 1.5 0 0 0 18 16V9.5A1.5 1.5 0 0 0 16.5 8h-9z" fill="#FFFFFF"/><circle cx="9.3" cy="11.5" r="1.4" fill="#FFFFFF"/><circle cx="14.7" cy="11.5" r="1.4" fill="#FFFFFF"/><rect x="8.5" y="14.7" width="7" height="1.7" rx="0.85" fill="#FFFFFF"/></svg>"##,
            Self::TabSettings => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="3.2" fill="none" stroke="#FFFFFF" stroke-width="2"/><path d="M12 2.5v2.4M12 19.1v2.4M4.9 4.9l1.7 1.7M17.4 17.4l1.7 1.7M2.5 12h2.4M19.1 12h2.4M4.9 19.1l1.7-1.7M17.4 6.6l1.7-1.7" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round"/><circle cx="12" cy="12" r="6.8" fill="none" stroke="#FFFFFF" stroke-width="1.8"/></svg>"##,
            Self::TabGeneral => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M4 7h16M4 12h16M4 17h16" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round"/><circle cx="9" cy="7" r="2.2" fill="#FFFFFF"/><circle cx="15" cy="12" r="2.2" fill="#FFFFFF"/><circle cx="10" cy="17" r="2.2" fill="#FFFFFF"/></svg>"##,
            Self::TabTts => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M4 9.5v5h3.8L12.5 19V5L7.8 9.5H4z" fill="none" stroke="#FFFFFF" stroke-width="2" stroke-linejoin="round"/><path d="M16 9a4.5 4.5 0 0 1 0 6M18.6 6.4a8 8 0 0 1 0 11.2" fill="none" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round"/></svg>"##,
            Self::TabAudioDevices => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M6 4v16M12 4v16M18 4v16" stroke="#FFFFFF" stroke-width="1.9" stroke-linecap="round"/><circle cx="6" cy="9" r="2.4" fill="#FFFFFF"/><circle cx="12" cy="15" r="2.4" fill="#FFFFFF"/><circle cx="18" cy="10" r="2.4" fill="#FFFFFF"/></svg>"##,
            Self::TabTranslation => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2.5" y="4.5" width="19" height="15" rx="3" fill="none" stroke="#FFFFFF" stroke-width="2"/><path d="M7.2 6.8h1.3v1.4h3.6v1.2H11c-.3 1.4-1 2.6-1.9 3.6.9.8 1.9 1.3 3.1 1.7l-.6 1.2c-1.3-.4-2.5-1.1-3.4-2-1 .9-2.2 1.6-3.6 2L4 14.7c1.3-.4 2.4-1 3.3-1.8-.8-.8-1.4-1.9-1.7-3.1l1.1-.3c.3.9.7 1.7 1.3 2.4.6-.8 1.1-1.7 1.3-2.7H4.8V8.2h2.4V6.8z" fill="#FFFFFF"/><path d="M15.4 10.6h1.5l2.8 7.4h-1.4l-.6-1.7h-3l-.6 1.7h-1.4l2.7-7.4zm-.4 4.5h2.2l-1.1-3.1-1.1 3.1z" fill="#FFFFFF"/></svg>"##,
            Self::TabSpeechRec => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="9" y="3" width="6" height="10" rx="3" fill="none" stroke="#FFFFFF" stroke-width="1.9"/><path d="M6 11a6 6 0 0 0 12 0M12 17v4M8.5 21h7" fill="none" stroke="#FFFFFF" stroke-width="1.9" stroke-linecap="round"/></svg>"##,
            Self::TabVoiceSubtitles => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2.5" y="4.5" width="19" height="15" rx="3" fill="none" stroke="#FFFFFF" stroke-width="2"/><path d="M9.8 10.2c-.4-.4-.9-.6-1.5-.6-1.2 0-2 .9-2 2.4s.8 2.4 2 2.4c.6 0 1.1-.2 1.5-.6l1 1c-.6.7-1.5 1.1-2.5 1.1-2.1 0-3.6-1.5-3.6-3.9s1.5-3.9 3.6-3.9c1 0 1.9.4 2.5 1.1l-1 1zm7 0c-.4-.4-.9-.6-1.5-.6-1.2 0-2 .9-2 2.4s.8 2.4 2 2.4c.6 0 1.1-.2 1.5-.6l1 1c-.6.7-1.5 1.1-2.5 1.1-2.1 0-3.6-1.5-3.6-3.9s1.5-3.9 3.6-3.9c1 0 1.9.4 2.5 1.1l-1 1z" fill="#FFFFFF"/></svg>"##,
            Self::TabRulesSafety => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M12 2.5L4.5 5.8v5.6c0 4.9 3.2 9.4 7.5 10.6 4.3-1.2 7.5-5.7 7.5-10.6V5.8L12 2.5zm0 2.1l5.5 2.4v4.4c0 3.9-2.4 7.5-5.5 8.6-3.1-1.1-5.5-4.7-5.5-8.6V7L12 4.6z" fill="#FFFFFF"/><path d="M10.4 15.2L7.7 12.5l1.3-1.3 1.4 1.4 4.3-4.3 1.3 1.3-5.6 5.6z" fill="#FFFFFF"/></svg>"##,
            Self::TabOverlays => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="3" y="4" width="14" height="11" rx="2.5" fill="none" stroke="#FFFFFF" stroke-width="2"/><path d="M7 18.5h12.5a2 2 0 0 0 2-2V8.5" fill="none" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round"/><path d="M6.5 9h7M6.5 12h4.5" stroke="#FFFFFF" stroke-width="1.8" stroke-linecap="round"/></svg>"##,
            Self::TabLogStorage => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><ellipse cx="12" cy="6.2" rx="7.5" ry="2.8" fill="none" stroke="#FFFFFF" stroke-width="2"/><path d="M4.5 6.2v11.6c0 1.55 3.36 2.8 7.5 2.8s7.5-1.25 7.5-2.8V6.2" fill="none" stroke="#FFFFFF" stroke-width="2"/><path d="M4.5 12c0 1.55 3.36 2.8 7.5 2.8s7.5-1.25 7.5-2.8" fill="none" stroke="#FFFFFF" stroke-width="2"/></svg>"##,
            Self::TabPlugins => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M9.5 4.5a2 2 0 0 1 4 0v1h3.5a1.5 1.5 0 0 1 1.5 1.5v3.5h1a2 2 0 0 1 0 4h-1V18a1.5 1.5 0 0 1-1.5 1.5H13.5v-1a2 2 0 0 0-4 0v1H6A1.5 1.5 0 0 1 4.5 18v-3.5h1a2 2 0 0 0 0-4h-1V7A1.5 1.5 0 0 1 6 5.5h3.5v-1z" fill="none" stroke="#FFFFFF" stroke-width="1.9" stroke-linejoin="round"/></svg>"##,
            Self::TabAbout => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="9" fill="none" stroke="#FFFFFF" stroke-width="2"/><circle cx="12" cy="8" r="1.3" fill="#FFFFFF"/><path d="M12 11.5v5" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round"/></svg>"##,

            // Utility icons (monochrome white for clean tinting)
            Self::IconExternalLink => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M5 4h6v2H6v12h12v-5h2v5a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2z" fill="#FFFFFF"/><path d="M14 4h6v6h-2V7.4l-6.3 6.3-1.4-1.4L16.6 6H14V4z" fill="#FFFFFF"/></svg>"##,
            Self::IconClock => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path fill-rule="evenodd" d="M12 2.5a9.5 9.5 0 1 1 0 19 9.5 9.5 0 0 1 0-19zm0 2a7.5 7.5 0 1 0 0 15 7.5 7.5 0 0 0 0-15z" fill="#FFFFFF"/><path d="M11 7h2v5.2l3.4 2-1 1.7L11 13.3V7z" fill="#FFFFFF"/></svg>"##,
            Self::IconMic => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="9" y="3" width="6" height="10" rx="3" fill="#FFFFFF"/><path d="M6.5 11a5.5 5.5 0 0 0 11 0h2a7.5 7.5 0 0 1-6.5 7.4V20h3v2H8v-2h3v-1.6A7.5 7.5 0 0 1 4.5 11h2z" fill="#FFFFFF"/></svg>"##,
            Self::IconBan => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path fill-rule="evenodd" d="M12 2.5a9.5 9.5 0 1 1 0 19 9.5 9.5 0 0 1 0-19zm-5.9 4.8A7.5 7.5 0 0 0 16.7 17.9L6.1 7.3zm1.4-1.4L18.1 16.5A7.5 7.5 0 0 0 7.5 5.9z" fill="#FFFFFF"/></svg>"##,
            Self::IconVolumeSlash => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M3 9v6h4l5 4V5L7 9H3z" fill="#FFFFFF"/><path d="M16.4 9.5L15 10.9 17.1 13 15 15.1l1.4 1.4 2.1-2.1 2.1 2.1 1.4-1.4-2.1-2.1 2.1-2.1-1.4-1.4-2.1 2.1-2.1-2.1z" fill="#FFFFFF"/></svg>"##,
            Self::IconTrashMuted => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M9 3.5h6l1 1.5h4v2H4V5h4l1-1.5zM6 8.5h12l-1 11a1.5 1.5 0 0 1-1.5 1.5h-7A1.5 1.5 0 0 1 7 19.5l-1-11zm3.5 2.5v7h1.8v-7H9.5zm3.2 0v7h1.8v-7h-1.8z" fill="#94A3B8"/></svg>"##,

            // Role / Tag icons (from Go internal/ui/logs_icons.go)
            Self::RoleBroadcaster => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#EF4444"/><polygon points="4,17 6,8 10,12 12,6 14,12 18,8 20,17" fill="#FDE047"/></svg>"##,
            Self::RoleModerator => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#22C55E"/><path d="M12 4L5 7v5c0 4.5 3 8.5 7 9.8 4-1.3 7-5.3 7-9.8V7l-7-3zm-1.2 12.2L7.3 12.7l1.4-1.4 2.1 2.1 4.5-4.5 1.4 1.4-5.9 5.9z" fill="#FFFFFF"/></svg>"##,
            Self::RoleVip => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#EC4899"/><polygon points="12,4 19,10 12,20 5,10" fill="#FFFFFF"/></svg>"##,
            Self::RoleSubscriber => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#8B5CF6"/><polygon points="12,4 14.5,9.2 20,10 16,14 17,19.5 12,16.8 7,19.5 8,14 4,10 9.5,9.2" fill="#FDE047"/></svg>"##,
            Self::RoleFollower => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#0EA5E9"/><path d="M12 18.5l-1.1-1C6.8 13.8 4.5 11.7 4.5 9.1 4.5 7 6.2 5.5 8.3 5.5c1.2 0 2.4.6 3.7 1.8 1.3-1.2 2.5-1.8 3.7-1.8 2.1 0 3.8 1.5 3.8 3.6 0 2.6-2.3 4.7-6.4 8.4l-1.1 1z" fill="#FFFFFF"/></svg>"##,
            Self::RolePaidEvent => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#F59E0B"/><circle cx="12" cy="12" r="6" fill="#FEF08A"/><rect x="11" y="8" width="2" height="8" fill="#B45309"/></svg>"##,

            // Stream Event icons
            Self::EventFollow => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#F43F5E"/><path d="M12 18.5l-1.1-1C6.8 13.8 4.5 11.7 4.5 9.1 4.5 7 6.2 5.5 8.3 5.5c1.2 0 2.4.6 3.7 1.8 1.3-1.2 2.5-1.8 3.7-1.8 2.1 0 3.8 1.5 3.8 3.6 0 2.6-2.3 4.7-6.4 8.4l-1.1 1z" fill="#FFFFFF"/></svg>"##,
            Self::EventSub => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#7C3AED"/><path d="M5 16.5L6.5 8.5L10.5 12L12 7L13.5 12L17.5 8.5L19 16.5H5ZM5 18H19V19.5H5V18Z" fill="#FDE047"/></svg>"##,
            Self::EventCheer => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#F59E0B"/><polygon points="12,4 19,11 12,20 5,11" fill="#FEF08A"/></svg>"##,
            Self::EventJewel => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#7F1D1D"/><polygon points="7,5 17,5 20,10 12,20 4,10" fill="#EF4444"/><polygon points="7,5 17,5 15,10 9,10" fill="#FCA5A5"/><polygon points="4,10 9,10 12,20" fill="#DC2626"/><polygon points="15,10 20,10 12,20" fill="#B91C1C"/></svg>"##,
            Self::EventRaid => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#0284C7"/><polygon points="13,4 6,13 11,13 10,20 18,11 13,11" fill="#FDE047"/></svg>"##,
            Self::EventRedemption => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#10B981"/><circle cx="12" cy="12" r="6" fill="#FFFFFF"/><circle cx="12" cy="12" r="3" fill="#10B981"/></svg>"##,
            Self::EventStreak => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2" width="20" height="20" rx="4" fill="#EA580C"/><path d="M13.5 4.5c.3 2.3-1 3.8-2.2 5.2-1.2 1.4-2 2.8-2 4.5 0 2.6 2.1 4.8 4.7 4.8s4.7-2.2 4.7-4.8c0-2.5-1.5-4.8-3.2-6.2-.4 1.3-1.2 2-2 2.2.5-1.5.5-3.7 0-5.7z" fill="#FDE047"/></svg>"##,

            // Filter & Moderation status icons
            Self::FilterPassed => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="10" fill="#22C55E"/><path d="M9.5 16.2L5.8 12.5l1.4-1.4 2.3 2.3 6.3-6.3 1.4 1.4-7.7 7.7z" fill="#FFFFFF"/></svg>"##,
            Self::FilterBlocked => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="10" fill="#EF4444"/><path d="M16.2 9.2L13.4 12l2.8 2.8-1.4 1.4L12 13.4l-2.8 2.8-1.4-1.4L10.6 12 7.8 9.2l1.4-1.4L12 10.6l2.8-2.8 1.4 1.4z" fill="#FFFFFF"/></svg>"##,
            Self::FilterMod => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M12 2L4 5v6.1c0 5 3.4 9.7 8 10.9 4.6-1.2 8-5.9 8-10.9V5l-8-3z" fill="#38BDF8"/></svg>"##,
            Self::FilterHeld => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M12 2L4 5v6.1c0 5 3.4 9.7 8 10.9 4.6-1.2 8-5.9 8-10.9V5l-8-3z" fill="#F59E0B"/><rect x="11" y="7" width="2" height="6" rx="1" fill="#0F172A"/><circle cx="12" cy="16" r="1.3" fill="#0F172A"/></svg>"##,

            // Spoken / Queue outcome icons
            Self::SpokenYes => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M3 9v6h4l5 5V4L7 9H3zm13.5 3c0-1.77-1.02-3.29-2.5-4.03v8.05c1.48-.73 2.5-2.25 2.5-4.02zM14 3.23v2.06c2.89.86 5 3.54 5 6.71s-2.11 5.85-5 6.71v2.06c4.01-.91 7-4.49 7-8.77s-2.99-7.86-7-8.77z" fill="#22C55E"/></svg>"##,
            Self::SpokenQueued => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="10" fill="#0284C7"/><path d="M11 6h2v6l4.2 2.5-1 1.7L11 13V6z" fill="#FFFFFF"/></svg>"##,
            Self::SpokenStale => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="10" fill="#F59E0B"/><path d="M11 6h2v6l4 2.4-1 1.6L11 13V6z" fill="#0F172A"/></svg>"##,
            Self::SpokenPanic => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M16.5 12c0-1.77-1.02-3.29-2.5-4.03v2.21l2.45 2.45c.03-.2.05-.41.05-.63zm2.5 0c0 .94-.2 1.82-.54 2.64l1.51 1.51C20.63 14.91 21 13.5 21 12c0-4.28-2.99-7.86-7-8.77v2.06c2.89.86 5 3.54 5 6.71zM4.27 3L3 4.27 7.73 9H3v6h4l5 5v-6.73l4.25 4.25c-.67.52-1.42.93-2.25 1.18v2.06c1.38-.31 2.63-.95 3.69-1.81L19.73 21 21 19.73l-9-9L4.27 3zM12 4L9.91 6.09 12 8.18V4z" fill="#EF4444"/></svg>"##,
            Self::SpokenSkipped => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M6 18l8.5-6L6 6v12zM16 6v12h2V6h-2z" fill="#F59E0B"/></svg>"##,
            Self::SpokenNo => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="8" fill="#334155"/><rect x="7" y="11" width="10" height="2" fill="#94A3B8"/></svg>"##,

            // Voice status icons
            Self::VoiceActive => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M12 14c1.66 0 3-1.34 3-3V5c0-1.66-1.34-3-3-3S9 3.34 9 5v6c0 1.66 1.34 3 3 3zm5.91-3c-.49 0-.9.36-.98.85C16.52 14.2 14.47 16 12 16s-4.52-1.8-4.93-4.15c-.08-.49-.49-.85-.98-.85-.61 0-1.09.54-1 1.14.49 3 2.89 5.35 5.91 5.78V20c0 .55.45 1 1 1s1-.45 1-1v-2.08c3.02-.43 5.42-2.78 5.91-5.78.1-.6-.39-1.14-1-1.14z" fill="#38BDF8"/></svg>"##,
            Self::VoiceUnassigned => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M12 14c1.66 0 3-1.34 3-3V5c0-1.66-1.34-3-3-3S9 3.34 9 5v6c0 1.66 1.34 3 3 3zm5.91-3c-.49 0-.9.36-.98.85C16.52 14.2 14.47 16 12 16s-4.52-1.8-4.93-4.15c-.08-.49-.49-.85-.98-.85-.61 0-1.09.54-1 1.14.49 3 2.89 5.35 5.91 5.78V20c0 .55.45 1 1 1s1-.45 1-1v-2.08c3.02-.43 5.42-2.78 5.91-5.78.1-.6-.39-1.14-1-1.14z" fill="#64748B"/></svg>"##,

            // Node health & Processing origin icons
            Self::NodeHealthy => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="10" fill="#10B981"/><path d="M9.5 16.2L5.8 12.5l1.4-1.4 2.3 2.3 6.3-6.3 1.4 1.4-7.7 7.7z" fill="#FFFFFF"/></svg>"##,
            Self::NodeBackoff => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="10" fill="#F59E0B"/><path d="M11 6h2v6l4.2 2.5-1 1.7L11 13V6z" fill="#0F172A"/></svg>"##,
            Self::NodeDisabled => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><circle cx="12" cy="12" r="9" fill="#334155" stroke="#64748B" stroke-width="1.5"/><rect x="7.5" y="11" width="9" height="2" rx="1" fill="#94A3B8"/></svg>"##,
            Self::OriginRemote => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="3" y="3" width="18" height="7" rx="2" fill="#0E2F47" stroke="#38BDF8" stroke-width="1.8"/><circle cx="7" cy="6.5" r="1.2" fill="#38BDF8"/><rect x="10.5" y="5.7" width="7" height="1.6" rx="0.8" fill="#7DD3FC"/><rect x="3" y="12.5" width="18" height="7" rx="2" fill="#0E2F47" stroke="#38BDF8" stroke-width="1.8"/><circle cx="7" cy="16" r="1.2" fill="#34D399"/><rect x="10.5" y="15.2" width="7" height="1.6" rx="0.8" fill="#7DD3FC"/><path d="M12 19.5V22M8 22h8" stroke="#38BDF8" stroke-width="1.8" stroke-linecap="round"/></svg>"##,
            Self::OriginLocal => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="3" y="4" width="18" height="12" rx="2" fill="#1E293B" stroke="#94A3B8" stroke-width="1.8"/><circle cx="12" cy="10" r="2.2" fill="#34D399"/><path d="M9 20h6M12 16v4" stroke="#94A3B8" stroke-width="1.8" stroke-linecap="round"/></svg>"##,
            Self::OriginCloud => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M7.5 18.5h9.5a4 4 0 0 0 .6-7.95A5.5 5.5 0 0 0 7 9.2 4.2 4.2 0 0 0 7.5 18.5z" fill="#1E1B4B" stroke="#818CF8" stroke-width="1.8" stroke-linejoin="round"/></svg>"##,

            // Curated Plugin fallback icons (from Go internal/ui/curated_plugins.go)
            Self::CuratedWasmFallback => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 44 44" width="44" height="44"><polygon points="22,6 36,14 36,30 22,38 8,30 8,14" fill="none" stroke="#38BDF8" stroke-width="2.4" stroke-linejoin="round"/><path d="M8,14 L22,22 L36,14 M22,22 L22,38" fill="none" stroke="#38BDF8" stroke-width="2" stroke-linejoin="round"/><circle cx="22" cy="14" r="2.2" fill="#7DD3FC"/></svg>"##,
            Self::CuratedNativeFallback => br##"<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 44 44" width="44" height="44"><rect x="7" y="9" width="30" height="26" rx="4" fill="none" stroke="#F59E0B" stroke-width="2.4"/><line x1="7" y1="16" x2="37" y2="16" stroke="#F59E0B" stroke-width="2"/><path d="M13,22 L18,26 L13,30" fill="none" stroke="#F59E0B" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/><line x1="21" y1="30" x2="30" y2="30" stroke="#FCD34D" stroke-width="2.4" stroke-linecap="round"/></svg>"##,
        }
    }

    /// 2× HiDPI raster size for crisp vector scaling across DPI factors.
    pub fn raster_size_px(self) -> (u32, u32) {
        match self {
            Self::StatusDotGreen
            | Self::StatusDotYellow
            | Self::StatusDotRed
            | Self::StatusDotGray
            | Self::StatusDotAmber
            | Self::StatusDotSlate => (32, 32),
            Self::CuratedWasmFallback | Self::CuratedNativeFallback => (88, 88),
            _ => (48, 48),
        }
    }

    /// Returns `true` for monochrome white icons intended to be tinted dynamically.
    pub fn is_monochrome(self) -> bool {
        matches!(
            self,
            Self::TabDashboard
                | Self::TabViewers
                | Self::TabLogs
                | Self::TabBot
                | Self::TabSettings
                | Self::TabGeneral
                | Self::TabTts
                | Self::TabAudioDevices
                | Self::TabTranslation
                | Self::TabSpeechRec
                | Self::TabVoiceSubtitles
                | Self::TabRulesSafety
                | Self::TabOverlays
                | Self::TabLogStorage
                | Self::TabPlugins
                | Self::TabAbout
                | Self::IconExternalLink
                | Self::IconClock
                | Self::IconMic
                | Self::IconBan
                | Self::IconVolumeSlash
        )
    }
}

#[derive(Clone, Default)]
struct SvgIconAtlas {
    textures: Arc<Mutex<HashMap<SvgIcon, TextureHandle>>>,
}

fn atlas_for_ctx(ctx: &Context) -> SvgIconAtlas {
    let key = Id::unique("tc_svg_icon_atlas");
    ctx.data_mut(|d| d.get_temp_mut_or_default::<SvgIconAtlas>(key).clone())
}

/// Returns the shared GPU texture handle for `icon` scoped to `ctx`, rasterizing once at 2× HiDPI.
pub fn svg_icon_texture(ctx: &Context, icon: SvgIcon) -> TextureHandle {
    let atlas = atlas_for_ctx(ctx);
    let mut map = atlas.textures.lock();
    if let Some(handle) = map.get(&icon) {
        return handle.clone();
    }
    let size = icon.raster_size_px();
    let img = rasterize_svg_bytes(icon.svg_bytes(), Some(size)).unwrap_or_else(|err| {
        tracing::warn!("Failed to rasterize SVG icon {:?}: {err}", icon);
        egui::ColorImage::filled([size.0 as usize, size.1 as usize], Color32::TRANSPARENT)
    });
    let handle = ctx.load_texture(format!("tc_svg_icon:{icon:?}"), img, TextureOptions::LINEAR);
    map.insert(icon, handle.clone());
    handle
}

/// Returns the number of rasterized icons currently cached inside `ctx`.
pub fn svg_icon_cache_len(ctx: &Context) -> usize {
    atlas_for_ctx(ctx).textures.lock().len()
}

/// Draws a full-color shared SVG icon at `size` into `ui`.
pub fn svg_icon(ui: &mut Ui, icon: SvgIcon, size: Vec2) -> Response {
    svg_icon_tinted(ui, icon, size, Color32::WHITE)
}

/// Draws a shared SVG icon tinted with `tint` at `size` into `ui`.
pub fn svg_icon_tinted(ui: &mut Ui, icon: SvgIcon, size: Vec2, tint: Color32) -> Response {
    let tex = svg_icon_texture(ui.ctx(), icon);
    ui.add(
        egui::Image::new(&tex)
            .fit_to_exact_size(size)
            .tint(tint)
            .sense(Sense::hover()),
    )
}

/// Paints a shared SVG icon directly onto `painter` within `rect` (zero widget layout overhead).
pub fn paint_svg_icon(painter: &Painter, ctx: &Context, icon: SvgIcon, rect: Rect, tint: Color32) {
    let tex = svg_icon_texture(ctx, icon);
    painter.image(
        tex.id(),
        rect,
        Rect::from_min_max(egui::pos2(0.0, 0.0), egui::pos2(1.0, 1.0)),
        tint,
    );
}

/// Maps a streaming platform identifier to its shared SVG logo icon.
pub fn platform_svg_icon(platform: &str) -> SvgIcon {
    match platform.trim().to_ascii_lowercase().as_str() {
        "twitch" => SvgIcon::PlatformTwitch,
        "youtube" | "yt" => SvgIcon::PlatformYouTube,
        "kick" => SvgIcon::PlatformKick,
        "tiktok" => SvgIcon::PlatformTikTok,
        "stt" | "local" => SvgIcon::PlatformStt,
        "all" | "all platforms" => SvgIcon::PlatformAll,
        _ => SvgIcon::PlatformGeneric,
    }
}

/// Maps a connection status string to its shared SVG status dot icon.
pub fn status_dot_svg_icon(status: &str) -> SvgIcon {
    match status.trim().to_ascii_lowercase().as_str() {
        "green" | "connected" | "live" | "ready" | "running" => SvgIcon::StatusDotGreen,
        "yellow" | "connecting" | "waiting" | "needs_config" | "reconnecting" | "starting" => {
            SvgIcon::StatusDotYellow
        }
        "red" | "disconnected" | "error" | "failed" => SvgIcon::StatusDotRed,
        _ => SvgIcon::StatusDotGray,
    }
}
