//! Rich virtualized log row rendering matching TownCrier's Obsidian Slate styling,
//! Go `logs_icons.go` SVG icons, `ChatTTSOverlayStyle` row/event/platform coloring,
//! circular user avatars, and inline static/animated GIF emotes.

use egui::{Align, Color32, CornerRadius, Layout, Response, RichText, Sense, Stroke, Ui, Vec2};
use tc_eventlog::{Entry, EventOutcome};
use tc_tts::voice_display_name;
use tc_ui_kit::{
    badge_pill_small, ensure_readable_on_dark, parse_hex_color, platform_svg_icon,
    readable_fg_for_bg, relative_luminance, render_avatar, render_message_with_emotes, svg_icon,
    BadgeTone, MediaCaches, SvgIcon, COLOR_CARD_BORDER, COLOR_DISABLED_SLATE, COLOR_HOVER_SURFACE,
    COLOR_OBSIDIAN_SLATE, COLOR_RAIL_ACTIVE_BG, COLOR_SKY_BLUE, COLOR_SKY_SOFT,
    COLOR_WARNING_AMBER,
};
use tc_ws::{platform_name_hex, ChatTTSOverlayStyle};

use crate::filter::LogDensity;
use crate::style::{
    style_base_font_px, style_bg_color32, style_name_color32, style_text_color32,
    style_trans_color32,
};

/// Media rendering context passed into [`render_log_row`].
pub struct LogRowMedia<'a> {
    pub media: &'a MediaCaches,
    pub rt: Option<&'a tokio::runtime::Handle>,
    pub animate_emotes: bool,
}

/// Maps an entry's outcome/kind into the event color lookup key used by `ChatTTSOverlayStyle`.
pub fn effective_event_kind_for_color(entry: &Entry) -> &str {
    if entry.outcome == EventOutcome::HeldForReview {
        return "held_for_review";
    }
    if entry.outcome == EventOutcome::ModerationEvent {
        return "moderation";
    }
    entry.kind.as_str()
}

/// Compact outcome pill classification for log rows.
pub fn outcome_pill_meta(entry: &Entry) -> (&'static str, BadgeTone) {
    match &entry.outcome {
        EventOutcome::Spoken => ("spoken", BadgeTone::Emerald),
        EventOutcome::Queued => ("queued", BadgeTone::Sky),
        EventOutcome::Skipped
        | EventOutcome::DroppedStale
        | EventOutcome::DroppedPanic
        | EventOutcome::TtsDisabled => ("skipped", BadgeTone::Slate),
        EventOutcome::DroppedBot
        | EventOutcome::DroppedBotCommand
        | EventOutcome::DroppedReadRules
        | EventOutcome::DroppedDisabled
        | EventOutcome::DroppedThreshold
        | EventOutcome::DroppedSanitized
        | EventOutcome::DroppedModeration => ("blocked", BadgeTone::Rose),
        EventOutcome::HeldForReview => ("held", BadgeTone::Amber),
        EventOutcome::ErrorTts => ("error", BadgeTone::Rose),
        EventOutcome::ModerationEvent => ("mod", BadgeTone::Amber),
        EventOutcome::Stt => ("stt", BadgeTone::Sky),
        EventOutcome::Other(s) if s.is_empty() => {
            if entry.spoken {
                ("spoken", BadgeTone::Emerald)
            } else {
                ("logged", BadgeTone::Slate)
            }
        }
        EventOutcome::Other(_) => ("event", BadgeTone::Slate),
    }
}

/// Returns short platform tag label and tone.
pub fn platform_badge_meta(entry: &Entry) -> (&'static str, BadgeTone) {
    if entry.kind.eq_ignore_ascii_case("stt") || entry.outcome == EventOutcome::Stt {
        return ("STT", BadgeTone::Sky);
    }
    match entry.platform.trim().to_ascii_lowercase().as_str() {
        "twitch" => ("TW", BadgeTone::Purple),
        "youtube" | "yt" => ("YT", BadgeTone::Rose),
        "kick" => ("KK", BadgeTone::Emerald),
        "tiktok" => ("TT", BadgeTone::Rose),
        _ => ("EV", BadgeTone::Slate),
    }
}

/// Returns role badge label and color for a viewer role string.
pub fn role_badge_meta(role: &str) -> Option<(&'static str, Color32)> {
    match role.trim().to_ascii_lowercase().as_str() {
        "broadcaster" | "streamer" | "owner" => Some(("HOST", Color32::from_rgb(0xFB, 0x71, 0x85))),
        "moderator" | "mod" => Some(("MOD", Color32::from_rgb(0x34, 0xD3, 0x99))),
        "vip" => Some(("VIP", Color32::from_rgb(0xF4, 0x72, 0xB6))),
        "subscriber" | "sub" | "founder" | "member" => Some(("SUB", COLOR_SKY_SOFT)),
        "follower" => Some(("FOL", COLOR_SKY_BLUE)),
        "bot" => Some(("BOT", COLOR_DISABLED_SLATE)),
        _ => None,
    }
}

/// Returns deduplicated vector role SVG icons and hover tooltips for `entry`.
pub fn role_svg_icons(entry: &Entry) -> Vec<(SvgIcon, &'static str)> {
    let mut out = Vec::new();
    let mut seen = [false; 5];
    for raw in &entry.roles {
        match raw.trim().to_ascii_lowercase().as_str() {
            "broadcaster" | "streamer" | "owner" if !seen[0] => {
                seen[0] = true;
                out.push((SvgIcon::RoleBroadcaster, "Tag: Broadcaster / Streamer"));
            }
            "moderator" | "mod" if !seen[1] => {
                seen[1] = true;
                out.push((SvgIcon::RoleModerator, "Tag: Moderator"));
            }
            "vip" if !seen[2] => {
                seen[2] = true;
                out.push((SvgIcon::RoleVip, "Tag: VIP"));
            }
            "subscriber" | "sub" | "founder" | "member" if !seen[3] => {
                seen[3] = true;
                out.push((SvgIcon::RoleSubscriber, "Tag: Subscriber / Member"));
            }
            "follower" if !seen[4] => {
                seen[4] = true;
                out.push((SvgIcon::RoleFollower, "Tag: Follower"));
            }
            _ => {}
        }
    }
    out
}

/// Returns the stream event SVG icon and enriched tooltip when `entry` is a paid/stream event.
pub fn stream_event_svg_icon(entry: &Entry) -> Option<(SvgIcon, String)> {
    let kind_lower = entry.kind.trim().to_ascii_lowercase();
    let is_event = entry.is_paid_or_event
        || (!kind_lower.is_empty()
            && !matches!(
                kind_lower.as_str(),
                "message" | "chat" | "moderation" | "stt"
            ));
    if !is_event {
        return None;
    }

    let icon = match kind_lower.as_str() {
        "follow" | "share" => SvgIcon::EventFollow,
        "sub" | "resub" | "gift_sub" | "giftsub" | "gift_redemption" | "sub_upgrade"
        | "membership" | "gift_membership" => SvgIcon::EventSub,
        "gift" => {
            if entry.platform.eq_ignore_ascii_case("youtube")
                || entry.currency.eq_ignore_ascii_case("jewels")
                || entry.currency.eq_ignore_ascii_case("jewel")
            {
                SvgIcon::EventJewel
            } else {
                SvgIcon::EventCheer
            }
        }
        "cheer" | "bits_badge_tier" | "bits_powerup" | "superchat" | "supersticker"
        | "super_chat" | "super_sticker" | "charity_donation" => SvgIcon::EventCheer,
        "raid" | "outgoing_raid" | "announcement" => SvgIcon::EventRaid,
        "redemption" => SvgIcon::EventRedemption,
        "watch_streak" => SvgIcon::EventStreak,
        _ => SvgIcon::RolePaidEvent,
    };

    let mut tip = format!("Stream Event: {}", entry.kind.to_ascii_uppercase());
    if !entry.recipient.is_empty() {
        tip.push_str(&format!(" (to @{})", entry.recipient));
    }
    if !entry.sub_tier.is_empty() {
        tip.push_str(&format!(" [{}]", entry.sub_tier));
    }
    if entry.amount > 0.0 {
        if !entry.currency.is_empty() {
            tip.push_str(&format!(" ({:.0} {})", entry.amount, entry.currency));
        } else {
            tip.push_str(&format!(" ({:.0})", entry.amount));
        }
    }
    if entry.months > 0 {
        tip.push_str(&format!(" ({} months)", entry.months));
    }
    if entry.count > 0 {
        tip.push_str(&format!(" (x{})", entry.count));
    }
    Some((icon, tip))
}

/// Returns the filter status SVG icon and hover tooltip matching Go `filterStatusIconAndTip`.
pub fn filter_status_svg_icon(entry: &Entry) -> (SvgIcon, String) {
    if entry.kind.eq_ignore_ascii_case("stt") || entry.outcome == EventOutcome::Stt {
        let mut tip = "Speech-to-Text (Microphone)".to_string();
        if !entry.outcome_detail.is_empty() {
            tip.push_str(": ");
            tip.push_str(&entry.outcome_detail);
        }
        return (SvgIcon::FilterMod, tip);
    }
    if entry.kind.eq_ignore_ascii_case("moderation")
        || entry.outcome == EventOutcome::ModerationEvent
    {
        let mut tip = "Moderation Sync Event".to_string();
        if !entry.outcome_detail.is_empty() {
            tip.push_str(": ");
            tip.push_str(&entry.outcome_detail);
        }
        return (SvgIcon::FilterMod, tip);
    }
    if entry.outcome == EventOutcome::HeldForReview {
        let mut tip = "Held for Review (AutoMod / Blocked Term)".to_string();
        if !entry.outcome_detail.is_empty() {
            tip.push_str(": ");
            tip.push_str(&entry.outcome_detail);
        }
        return (SvgIcon::FilterHeld, tip);
    }
    if entry.passed_filters {
        return (
            SvgIcon::FilterPassed,
            "Passed Filters: Yes (Eligible for TTS Queue)".to_string(),
        );
    }
    let mut tip = format!(
        "Passed Filters: No — {}",
        outcome_pill_meta(entry).0.to_ascii_uppercase()
    );
    if !entry.outcome_detail.is_empty() {
        tip.push_str(&format!(" ({})", entry.outcome_detail));
    }
    (SvgIcon::FilterBlocked, tip)
}

/// Returns the spoken / queue fate SVG icon and hover tooltip matching Go `spokenStatusIconAndTip`.
pub fn spoken_status_svg_icon(entry: &Entry) -> (SvgIcon, String) {
    if entry.spoken || entry.outcome == EventOutcome::Spoken {
        let mut tip = "Spoken: Yes".to_string();
        if entry.speed > 0.0 {
            tip.push_str(&format!(" ({:.2}x speed)", entry.speed));
        }
        return (SvgIcon::SpokenYes, tip);
    }
    match &entry.outcome {
        EventOutcome::Queued => (
            SvgIcon::SpokenQueued,
            "Spoken: Pending in Speech Queue".to_string(),
        ),
        EventOutcome::DroppedStale => {
            let mut tip = "Spoken: No — Catch-Up Dropped (>30s stale TTL)".to_string();
            if !entry.outcome_detail.is_empty() {
                tip.push_str(": ");
                tip.push_str(&entry.outcome_detail);
            }
            (SvgIcon::SpokenStale, tip)
        }
        EventOutcome::DroppedPanic => (
            SvgIcon::SpokenPanic,
            "Spoken: No — Aborted by Emergency Panic Mute".to_string(),
        ),
        EventOutcome::ErrorTts => {
            let mut tip = "Spoken: No — TTS / Audio Playback Error".to_string();
            if !entry.outcome_detail.is_empty() {
                tip.push_str(": ");
                tip.push_str(&entry.outcome_detail);
            }
            (SvgIcon::SpokenPanic, tip)
        }
        EventOutcome::DroppedModeration | EventOutcome::Skipped => {
            let mut tip = format!("Spoken: No — {}", outcome_pill_meta(entry).0);
            if !entry.outcome_detail.is_empty() {
                tip.push_str(&format!(" ({})", entry.outcome_detail));
            }
            (SvgIcon::SpokenSkipped, tip)
        }
        EventOutcome::TtsDisabled => (
            SvgIcon::SpokenNo,
            "Spoken: No — Text-to-Speech (TTS) Disabled".to_string(),
        ),
        EventOutcome::Stt => (
            SvgIcon::SpokenNo,
            "Microphone Speech-to-Text (Not queued for TTS)".to_string(),
        ),
        _ => (
            SvgIcon::SpokenNo,
            "Spoken: No (Filtered before reaching queue)".to_string(),
        ),
    }
}

/// Returns the voice status SVG icon and hover tooltip matching Go `voiceStatusIconAndTip`.
pub fn voice_status_svg_icon(entry: &Entry) -> (SvgIcon, String) {
    if entry.kind.eq_ignore_ascii_case("stt") || entry.outcome == EventOutcome::Stt {
        return (
            SvgIcon::VoiceActive,
            "Speech-to-Text (Microphone)".to_string(),
        );
    }
    if !entry.voice_id.is_empty() {
        let mut tip = format!("Voice: {}", voice_display_name(&entry.voice_id));
        if entry.speed > 0.0 {
            tip.push_str(&format!(" @ {:.2}x", entry.speed));
        }
        return (SvgIcon::VoiceActive, tip);
    }
    (SvgIcon::VoiceUnassigned, "Voice: Unassigned".to_string())
}

/// Infers a processing origin SVG icon when `outcome_detail` records remote/cloud/local routing.
pub fn origin_svg_icon_for_entry(entry: &Entry) -> Option<(SvgIcon, &'static str)> {
    let detail = entry.outcome_detail.trim().to_ascii_lowercase();
    if detail.is_empty() {
        return None;
    }
    if detail.contains("remote") || detail.contains("lan") {
        Some((SvgIcon::OriginRemote, "Processed on Remote LAN Server"))
    } else if detail.contains("cloud")
        || detail.contains("google")
        || detail.contains("deepl")
        || detail.contains("mymemory")
    {
        Some((SvgIcon::OriginCloud, "Processed via Cloud API"))
    } else if detail.contains("local") {
        Some((SvgIcon::OriginLocal, "Processed Locally"))
    } else {
        None
    }
}

/// Computes background color matching Go `resolveLogRowColors`:
/// selection -> solid `event_type_colors` (per-platform if enabled) -> `HeldForReview` fallback
/// -> `platform_row_colors` -> `bg_color` -> subtle odd-row zebra lift `(+6, +9, +12)`.
pub fn resolve_row_bg(
    entry: &Entry,
    row_idx: usize,
    selected: bool,
    style: &ChatTTSOverlayStyle,
) -> Color32 {
    if selected {
        return COLOR_RAIL_ACTIVE_BG;
    }
    if style.event_type_colors {
        let eff_kind = effective_event_kind_for_color(entry);
        if let Some(hex) = style.event_accent_for_platform(&entry.platform, eff_kind) {
            if let Some(col) = parse_hex_color(&hex) {
                return col;
            }
        }
    }
    if !style.event_type_colors && entry.outcome == EventOutcome::HeldForReview {
        return Color32::from_rgb(0x2D, 0x1A, 0x08);
    }
    let mut base = style_bg_color32(style);
    if style.platform_row_colors {
        if let Some(hex) = style.platform_bg_hex(&entry.platform) {
            if let Some(col) = parse_hex_color(&hex) {
                base = col;
            }
        }
    }
    if row_idx % 2 == 1 {
        base = Color32::from_rgba_unmultiplied(
            base.r().saturating_add(6),
            base.g().saturating_add(9),
            base.b().saturating_add(12),
            base.a(),
        );
    }
    base
}

/// Resolves display color for a chatter's name matching Go `resolveLogUserColor`.
pub fn resolve_name_color(entry: &Entry, bg: Color32, style: &ChatTTSOverlayStyle) -> Color32 {
    let mut col = style_name_color32(style);
    if style.platform_name_colors {
        if let Some(hex) = platform_name_hex(&entry.platform) {
            if let Some(pc) = parse_hex_color(hex) {
                col = pc;
            }
        }
    }
    if style.use_user_name_colors && !entry.user_color.trim().is_empty() {
        if let Some(uc) = parse_hex_color(&entry.user_color) {
            col = uc;
        }
    }
    if relative_luminance(bg) >= 0.36 {
        COLOR_OBSIDIAN_SLATE
    } else {
        ensure_readable_on_dark(col)
    }
}

/// Renders one fixed-height log row inside a virtualized `ScrollArea::show_rows` pass.
#[allow(clippy::too_many_arguments)]
pub fn render_log_row(
    ui: &mut Ui,
    entry: &Entry,
    row_idx: usize,
    row_height: f32,
    density: LogDensity,
    font_scale: f32,
    selected: bool,
    grouped: bool,
    style: &ChatTTSOverlayStyle,
    row_media: &LogRowMedia<'_>,
) -> Response {
    let is_stt = entry.kind.eq_ignore_ascii_case("stt") || entry.outcome == EventOutcome::Stt;
    let width = ui.available_width().max(240.0);
    let (rect, resp) = ui.allocate_exact_size(Vec2::new(width, row_height), Sense::click());

    if !ui.is_rect_visible(rect) {
        return resp;
    }

    let base_bg = resolve_row_bg(entry, row_idx, selected, style);
    let bg = if resp.hovered() && !selected {
        if relative_luminance(base_bg) >= 0.36 {
            base_bg
        } else if base_bg == style_bg_color32(style) {
            COLOR_HOVER_SURFACE
        } else {
            Color32::from_rgb(
                base_bg.r().saturating_add(14),
                base_bg.g().saturating_add(14),
                base_bg.b().saturating_add(14),
            )
        }
    } else {
        base_bg
    };

    let border = if selected {
        Stroke::new(1.25, COLOR_SKY_BLUE)
    } else if entry.outcome == EventOutcome::HeldForReview {
        Stroke::new(1.0, COLOR_WARNING_AMBER)
    } else {
        Stroke::new(0.5, COLOR_CARD_BORDER)
    };

    let painter = ui.painter();
    painter.rect(
        rect,
        CornerRadius::same(4),
        bg,
        border,
        egui::StrokeKind::Inside,
    );

    let font_px = (style_base_font_px(style) * font_scale).clamp(9.0, 28.0);
    let meta_px = (font_px - 2.0).max(9.0);
    let text_color = readable_fg_for_bg(bg, style_text_color32(style));
    let trans_color = readable_fg_for_bg(bg, style_trans_color32(style));
    let meta_color = if relative_luminance(bg) >= 0.36 {
        Color32::from_rgb(0x1E, 0x29, 0x3B)
    } else {
        COLOR_DISABLED_SLATE
    };

    let display_name = if !entry.display_name.is_empty() {
        entry.display_name.as_str()
    } else if !entry.user_name.is_empty() {
        entry.user_name.as_str()
    } else if is_stt {
        "Mic (STT)"
    } else {
        "system"
    };

    let body_text = if !entry.raw_text.is_empty() {
        entry.raw_text.as_str()
    } else if !entry.spoken_text.is_empty() {
        entry.spoken_text.as_str()
    } else if !entry.item_name.is_empty() {
        entry.item_name.as_str()
    } else {
        entry.reward_title.as_str()
    };

    let inner_rect = rect.shrink2(Vec2::new(8.0, 2.0));
    let mut child_ui = ui.new_child(
        egui::UiBuilder::new()
            .max_rect(inner_rect)
            .layout(Layout::left_to_right(Align::Center)),
    );
    child_ui.set_clip_rect(ui.clip_rect().intersect(inner_rect));

    if density == LogDensity::Expanded {
        child_ui.vertical(|ui| {
            ui.horizontal(|ui| {
                render_header_strip(
                    ui,
                    entry,
                    display_name,
                    meta_px,
                    font_px,
                    meta_color,
                    bg,
                    grouped,
                    is_stt,
                    style,
                    row_media,
                );
            });
            ui.horizontal(|ui| {
                if grouped {
                    ui.add_space(18.0);
                }
                render_message_with_emotes(
                    ui,
                    body_text,
                    &entry.platform,
                    &entry.emotes,
                    entry.is_action,
                    font_px,
                    text_color,
                    &row_media.media.emotes,
                    row_media.rt,
                    row_media.animate_emotes,
                    false,
                );
                if !entry.translated_text.is_empty() {
                    ui.add_space(6.0);
                    ui.label(
                        RichText::new(format!(
                            "→ {} {}",
                            if entry.source_lang.is_empty() {
                                String::new()
                            } else {
                                format!("[{}]", entry.source_lang)
                            },
                            entry.translated_text
                        ))
                        .size(meta_px)
                        .italics()
                        .color(trans_color),
                    );
                }
            });
        });
    } else {
        render_header_strip(
            &mut child_ui,
            entry,
            display_name,
            meta_px,
            font_px,
            meta_color,
            bg,
            grouped,
            is_stt,
            style,
            row_media,
        );
        child_ui.add_space(4.0);

        // Trailing status SVG icons pinned right when enabled
        if style.show_status_icon {
            let status_w = 56.0
                + if origin_svg_icon_for_entry(entry).is_some() {
                    18.0
                } else {
                    0.0
                };
            let msg_w = (child_ui.available_width() - status_w).max(60.0);
            child_ui.allocate_ui_with_layout(
                Vec2::new(msg_w, child_ui.available_height()),
                Layout::left_to_right(Align::Center),
                |ui| {
                    ui.set_clip_rect(ui.clip_rect().intersect(ui.max_rect()));
                    render_message_with_emotes(
                        ui,
                        body_text,
                        &entry.platform,
                        &entry.emotes,
                        entry.is_action,
                        font_px,
                        text_color,
                        &row_media.media.emotes,
                        row_media.rt,
                        row_media.animate_emotes,
                        true,
                    );
                    if !entry.translated_text.is_empty() {
                        ui.add_space(5.0);
                        ui.label(
                            RichText::new(format!("→ {}", entry.translated_text))
                                .size(meta_px)
                                .italics()
                                .color(trans_color),
                        );
                    }
                },
            );

            child_ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                ui.spacing_mut().item_spacing.x = 3.0;
                let ic_sz = Vec2::splat((meta_px + 3.0).clamp(13.0, 18.0));
                let (voice_ic, voice_tip) = voice_status_svg_icon(entry);
                svg_icon(ui, voice_ic, ic_sz).on_hover_text(voice_tip);
                let (spoken_ic, spoken_tip) = spoken_status_svg_icon(entry);
                svg_icon(ui, spoken_ic, ic_sz).on_hover_text(spoken_tip);
                let (filter_ic, filter_tip) = filter_status_svg_icon(entry);
                svg_icon(ui, filter_ic, ic_sz).on_hover_text(filter_tip);
                if let Some((orig_ic, orig_tip)) = origin_svg_icon_for_entry(entry) {
                    svg_icon(ui, orig_ic, ic_sz).on_hover_text(orig_tip);
                }
            });
        } else {
            render_message_with_emotes(
                &mut child_ui,
                body_text,
                &entry.platform,
                &entry.emotes,
                entry.is_action,
                font_px,
                text_color,
                &row_media.media.emotes,
                row_media.rt,
                row_media.animate_emotes,
                true,
            );
            if !entry.translated_text.is_empty() {
                child_ui.add_space(5.0);
                child_ui.label(
                    RichText::new(format!("→ {}", entry.translated_text))
                        .size(meta_px)
                        .italics()
                        .color(trans_color),
                );
            }
        }
    }

    resp
}

#[allow(clippy::too_many_arguments)]
fn render_header_strip(
    ui: &mut Ui,
    entry: &Entry,
    display_name: &str,
    meta_px: f32,
    font_px: f32,
    meta_color: Color32,
    bg: Color32,
    grouped: bool,
    is_stt: bool,
    style: &ChatTTSOverlayStyle,
    row_media: &LogRowMedia<'_>,
) {
    let ic_sz = Vec2::splat((meta_px + 4.0).clamp(14.0, 20.0));

    let ts = entry
        .created_at
        .map(|dt| dt.format("%H:%M:%S").to_string())
        .unwrap_or_else(|| "--:--:--".to_string());
    ui.label(
        RichText::new(ts)
            .monospace()
            .size(meta_px)
            .color(meta_color),
    );

    // Platform badge obeying platform_badge_mode ("tag" | "icon" | "both" | "off")
    let badge_mode = if style.platform_badge_mode.trim().is_empty() {
        if style.show_platform_tag {
            "tag"
        } else {
            "off"
        }
    } else {
        style.platform_badge_mode.trim()
    };
    let show_icon =
        badge_mode.eq_ignore_ascii_case("icon") || badge_mode.eq_ignore_ascii_case("both");
    let show_tag =
        badge_mode.eq_ignore_ascii_case("tag") || badge_mode.eq_ignore_ascii_case("both");

    if show_icon {
        let icon = if is_stt {
            SvgIcon::PlatformStt
        } else {
            platform_svg_icon(&entry.platform)
        };
        let tip = if is_stt {
            "Service: Voice (STT)".to_string()
        } else {
            format!("Service: {}", entry.platform.to_ascii_uppercase())
        };
        svg_icon(ui, icon, ic_sz).on_hover_text(tip);
    }
    if show_tag {
        let (ptag, ptone) = platform_badge_meta(entry);
        badge_pill_small(ui, ptag, ptone);
    }

    if !grouped {
        if style.show_user_avatars {
            let accent = resolve_name_color(entry, bg, style);
            render_avatar(
                ui,
                &entry.avatar_url,
                display_name,
                accent,
                (font_px + 6.0).clamp(18.0, 28.0),
                &row_media.media.avatars,
                row_media.rt,
            );
        }

        for (role_ic, role_tip) in role_svg_icons(entry).into_iter().take(3) {
            svg_icon(ui, role_ic, Vec2::splat((meta_px + 3.0).clamp(13.0, 18.0)))
                .on_hover_text(role_tip);
        }

        if let Some((ev_ic, ev_tip)) = stream_event_svg_icon(entry) {
            svg_icon(ui, ev_ic, Vec2::splat((meta_px + 3.0).clamp(13.0, 18.0)))
                .on_hover_text(ev_tip);
        }

        let name_color = resolve_name_color(entry, bg, style);
        ui.label(
            RichText::new(format!("{display_name}:"))
                .strong()
                .size(font_px)
                .color(name_color),
        );
    } else {
        ui.label(RichText::new("↳").size(meta_px).color(meta_color));
    }
}
