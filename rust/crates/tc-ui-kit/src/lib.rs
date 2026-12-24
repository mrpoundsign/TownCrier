//! TownCrier Obsidian Slate UI kit: theme, components, reactive `UiBus`, OS bridge,
//! LRU image/emote caches, voice picker/blender widgets, and headless test harness.

#![forbid(unsafe_code)]

pub mod bus;
pub mod components;
pub mod icons;
pub mod media;
pub mod os_bridge;
pub mod test_harness;
pub mod theme;
pub mod voice_ui;

pub use bus::{
    default_platform_dialogs, wire_session_events, MockPlatformDialogs, PlatformDialogs,
    PromptRequest, Toast, ToastKind, TopNavRequest, UiBus, UiContext, UiEvent,
};
pub use components::{
    badge_pill, badge_pill_small, callout_banner, color_picker_row, danger_button, empty_state,
    form_row, metric_tile, model_color_badge, platform_connection_badge, primary_button, row_card,
    row_card_selected, searchable_picker, section_card, section_card_highlighted,
    section_card_with_header_right, stacked_impact_bar, subgroup_box, subsection_header,
    subtle_divider, template_help_popup, toggle_switch, vu_meter, ImpactSegment, TemplateVarDoc,
};
pub use icons::{
    paint_svg_icon, platform_svg_icon, status_dot_svg_icon, svg_icon, svg_icon_cache_len,
    svg_icon_texture, svg_icon_tinted, SvgIcon,
};
pub use media::{
    animation_frame_index, apply_circular_mask, decode_image_bytes, is_svg_bytes,
    next_animation_frame_delay, rasterize_svg_bytes, render_avatar, render_message_with_emotes,
    split_message_with_emotes, validate_image_url, AnimFrame, CachedImage, ImageCache, MediaCaches,
    MessageSegment, AVATAR_CACHE_MAX_ENTRIES, EMOTE_CACHE_MAX_ENTRIES, MAX_IMAGE_DOWNLOAD_BYTES,
    PLUGIN_IMAGE_CACHE_MAX_ENTRIES,
};
pub use os_bridge::{
    clamp_window_rect, normalize_window_size, open_external_url, open_local_path, parse_hotkey,
    resolve_windows_shell_target, set_open_path_override, set_open_url_override, HotkeyRegistrar,
    HotkeySpec, NullHotkeyRegistrar, NullTrayController, TrayAction, TrayController, TrayState,
    WindowGeometry, DEFAULT_WINDOW_HEIGHT, DEFAULT_WINDOW_WIDTH, MIN_WINDOW_HEIGHT,
    MIN_WINDOW_WIDTH, MOD_ALT, MOD_CONTROL, MOD_NO_REPEAT, MOD_SHIFT, SUPPORTED_HOTKEY_KEYS,
};
pub use test_harness::{create_isolated_test_ui_context, TestUiHarness};
pub use theme::{
    apply_obsidian_theme, apply_ui_scale, ensure_readable_on_dark, format_hex_color,
    format_ui_scale_label, model_family_color, normalize_ui_scale, obsidian_visuals,
    parse_hex_color, parse_ui_scale_label, platform_color, platform_display_name,
    readable_fg_for_bg, relative_luminance, status_dot_color, ui_scale_options,
    ui_scale_zoom_factor, BadgeTone, COLOR_BUTTON_SURFACE, COLOR_CARD_BORDER, COLOR_CARD_HEADER,
    COLOR_CARD_HEADER_SEP, COLOR_CARD_SURFACE, COLOR_CHROME_WHITE, COLOR_DANGER_RED,
    COLOR_DISABLED_BUTTON, COLOR_DISABLED_SLATE, COLOR_FOOTER_SURFACE, COLOR_HOVER_SURFACE,
    COLOR_INPUT_BORDER, COLOR_INPUT_WELL, COLOR_OBSIDIAN_SLATE, COLOR_PLACEHOLDER_GRAY,
    COLOR_PLATFORM_KICK, COLOR_PLATFORM_TIKTOK, COLOR_PLATFORM_TWITCH, COLOR_PLATFORM_YOUTUBE,
    COLOR_RAIL_ACTIVE_BG, COLOR_ROW_BORDER, COLOR_ROW_SURFACE, COLOR_SCROLL_BAR,
    COLOR_SCROLL_TRACK, COLOR_SKY_BLUE, COLOR_SKY_BLUE_DIM, COLOR_SKY_SOFT, COLOR_SLATE_BORDER,
    COLOR_SLATE_MUTED, COLOR_SLATE_SURFACE, COLOR_STATUS_GRAY, COLOR_SUBGROUP_SURFACE,
    COLOR_SUCCESS_GREEN, COLOR_WARNING_AMBER, MAIN_WINDOW_TITLE, UI_SCALE_075, UI_SCALE_085,
    UI_SCALE_090, UI_SCALE_100, UI_SCALE_115, UI_SCALE_125, UI_SCALE_150, UI_SCALE_AUTO,
};
pub use voice_ui::{
    filter_voices, normalize_blend_weights, voice_picker, BlendIngredient, VoiceBlenderState,
    VoiceReplacementState,
};

#[cfg(test)]
mod tests;
