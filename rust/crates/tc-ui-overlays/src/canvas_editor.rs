//! Interactive 16:9 WYSIWYG Unified Overlay Canvas editor built with `egui::Painter`.
//!
//! Supports pointer drag-to-move, 8-handle resizing (NW/N/NE/E/SE/S/SW/W), 2% grid snapping,
//! center magnetic alignment guides, z-order layering, visibility toggles, alignment presets,
//! and `unified_layout_json` serialization.

use std::collections::BTreeMap;

use egui::{
    Align2, Color32, CornerRadius, CursorIcon, FontId, Pos2, Rect, RichText, Sense, Stroke,
    StrokeKind, Ui, Vec2,
};
use tc_app::Session;
use tc_config::{normalize_unified_overlay_size, TIKTOK_LIKES_MODE_TICKER};
use tc_ui_kit::{
    badge_pill_small, form_row, row_card_selected, section_card_with_header_right, subgroup_box,
    subsection_header, BadgeTone, UiContext, COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE,
    COLOR_SKY_BLUE, COLOR_SLATE_MUTED, COLOR_SUCCESS_GREEN,
};
use tc_ws::{
    marshal_unified_layout, parse_unified_layout, PluginOverlayWidget, UnifiedWidgetLayout,
};

/// Canonical canvas widget key for the compact bottom TikTok likes popup.
pub const WIDGET_KEY_TIKTOK_LIKES: &str = "tiktok_likes";

/// Supported Unified Canvas resolution presets.
pub const CANVAS_PRESETS: &[(&str, i32, i32)] = &[
    ("1920×1080 (1080p)", 1920, 1080),
    ("1280×720 (720p)", 1280, 720),
    ("2560×1440 (1440p)", 2560, 1440),
    ("3840×2160 (4K)", 3840, 2160),
    ("1080×1920 (Vertical)", 1080, 1920),
];

/// Returns the preset label matching `(w, h)`, or `"Custom..."`.
pub fn normalize_canvas_preset(w: i32, h: i32) -> &'static str {
    for &(label, pw, ph) in CANVAS_PRESETS {
        if pw == w && ph == h {
            return label;
        }
    }
    "Custom..."
}

/// The 8 resize handles around a selected overlay widget box.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum ResizeHandle {
    NW,
    N,
    NE,
    E,
    SE,
    S,
    SW,
    W,
}

impl ResizeHandle {
    pub const ALL: [ResizeHandle; 8] = [
        Self::NW,
        Self::N,
        Self::NE,
        Self::E,
        Self::SE,
        Self::S,
        Self::SW,
        Self::W,
    ];

    pub fn cursor(self) -> CursorIcon {
        match self {
            Self::NW | Self::SE => CursorIcon::ResizeNwSe,
            Self::NE | Self::SW => CursorIcon::ResizeNeSw,
            Self::N | Self::S => CursorIcon::ResizeVertical,
            Self::E | Self::W => CursorIcon::ResizeHorizontal,
        }
    }
}

/// Quick alignment actions for an overlay widget box.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum WidgetAlignment {
    Left,
    CenterH,
    Right,
    Top,
    CenterV,
    Bottom,
}

/// Computed screen-space stage rectangle and logical canvas dimensions.
#[derive(Debug, Clone, Copy, PartialEq)]
pub struct StageMetrics {
    pub rect: Rect,
    pub canvas_w: i32,
    pub canvas_h: i32,
}

/// Result of a pointer drag-move operation including magnetic center snap flags.
#[derive(Debug, Clone, Copy, PartialEq)]
pub struct SnapResult {
    pub rect: UnifiedWidgetLayout,
    pub snapped_cx: bool,
    pub snapped_cy: bool,
}

/// One widget item displayed and edited on the Unified Canvas stage.
#[derive(Debug, Clone, PartialEq)]
pub struct CanvasItem {
    pub key: String,
    pub title: String,
    pub sample_body: String,
    pub available: bool,
    pub enabled: bool,
    pub is_plugin: bool,
    pub min_w: f64,
    pub min_h: f64,
    pub rect: UnifiedWidgetLayout,
}

/// Computes a centered, aspect-preserving stage rectangle inside `avail`.
pub fn compute_stage_metrics(avail: Rect, canvas_w: i32, canvas_h: i32) -> StageMetrics {
    let (cw, ch) = normalize_unified_overlay_size(canvas_w, canvas_h);
    let cwf = cw as f32;
    let chf = ch as f32;
    let max_w = if ch > cw {
        avail.width().min(460.0)
    } else {
        avail.width().min(1200.0)
    }
    .max(120.0_f32.min(avail.width().max(1.0)));
    let max_h = if ch > cw {
        avail.height().min(620.0)
    } else {
        avail.height().min(680.0)
    }
    .max(120.0_f32.min(avail.height().max(1.0)));

    let mut stage_w = max_w;
    let mut stage_h = stage_w * chf / cwf;
    if stage_h > max_h {
        stage_h = max_h;
        stage_w = stage_h * cwf / chf;
    }
    let pos_x = avail.left() + ((avail.width() - stage_w) * 0.5).max(0.0);
    let pos_y = avail.top() + ((avail.height() - stage_h) * 0.5).max(0.0);
    StageMetrics {
        rect: Rect::from_min_size(Pos2::new(pos_x, pos_y), Vec2::new(stage_w, stage_h)),
        canvas_w: cw,
        canvas_h: ch,
    }
}

/// Converts a percentage-based [`UnifiedWidgetLayout`] into screen coordinates on `stage`.
pub fn widget_screen_rect(stage: Rect, layout: &UnifiedWidgetLayout) -> Rect {
    let x = stage.left() + (layout.x / 100.0) as f32 * stage.width();
    let y = stage.top() + (layout.y / 100.0) as f32 * stage.height();
    let w = ((layout.w / 100.0) as f32 * stage.width()).max(18.0);
    let h = ((layout.h / 100.0) as f32 * stage.height()).max(16.0);
    Rect::from_min_size(Pos2::new(x, y), Vec2::new(w, h))
}

/// Returns the 8 resize handle rectangles positioned along the perimeter of `box_rect`.
pub fn handle_rects(box_rect: Rect, handle_size: f32) -> [(ResizeHandle, Rect); 8] {
    let l = box_rect.left();
    let r = box_rect.right();
    let t = box_rect.top();
    let b = box_rect.bottom();
    let cx = box_rect.center().x;
    let cy = box_rect.center().y;
    let make = |p: Pos2| Rect::from_center_size(p, Vec2::splat(handle_size));
    [
        (ResizeHandle::NW, make(Pos2::new(l, t))),
        (ResizeHandle::N, make(Pos2::new(cx, t))),
        (ResizeHandle::NE, make(Pos2::new(r, t))),
        (ResizeHandle::E, make(Pos2::new(r, cy))),
        (ResizeHandle::SE, make(Pos2::new(r, b))),
        (ResizeHandle::S, make(Pos2::new(cx, b))),
        (ResizeHandle::SW, make(Pos2::new(l, b))),
        (ResizeHandle::W, make(Pos2::new(l, cy))),
    ]
}

/// Hit-tests `pos` against visible canvas items (front-to-back by Z-order).
///
/// Checks the 8 resize handles of the currently selected item first (so handles remain
/// reachable even near overlapping neighbors), then falls back to item handles and bodies.
pub fn hit_test_stage(
    stage: Rect,
    items: &[CanvasItem],
    pos: Pos2,
    selected_key: Option<&str>,
    handle_hit_size: f32,
) -> Option<(String, Option<ResizeHandle>)> {
    let mut visible: Vec<&CanvasItem> = items
        .iter()
        .filter(|it| it.enabled && it.rect.visible)
        .collect();
    visible.sort_by(|a, b| a.rect.z.cmp(&b.rect.z).then_with(|| a.key.cmp(&b.key)));

    // 1. Selected widget handles take priority.
    if let Some(sel_key) = selected_key {
        if let Some(sel) = visible.iter().rev().find(|it| it.key == sel_key) {
            let br = widget_screen_rect(stage, &sel.rect);
            for (handle, hr) in handle_rects(br, handle_hit_size) {
                if hr.contains(pos) {
                    return Some((sel.key.clone(), Some(handle)));
                }
            }
        }
    }

    // 2. Check handles & bodies in front-to-back order.
    for it in visible.into_iter().rev() {
        let br = widget_screen_rect(stage, &it.rect);
        for (handle, hr) in handle_rects(br, handle_hit_size) {
            if hr.contains(pos) {
                return Some((it.key.clone(), Some(handle)));
            }
        }
        if br.contains(pos) {
            return Some((it.key.clone(), None));
        }
    }
    None
}

/// Snaps a percentage coordinate to a `2%` grid when `snap_grid` is true, else `0.1%`.
pub fn snap_value(v: f64, snap_grid: bool) -> f64 {
    if !v.is_finite() {
        return 0.0;
    }
    if snap_grid {
        (v / 2.0).round() * 2.0
    } else {
        (v * 10.0).round() / 10.0
    }
}

/// Clamps a widget rectangle within `[0, 100]` respecting minimum width/height percentages.
pub fn clamp_rect(rect: &mut UnifiedWidgetLayout, min_w: f64, min_h: f64) {
    let mw = min_w.clamp(1.0, 100.0);
    let mh = min_h.clamp(1.0, 100.0);
    rect.w = if rect.w.is_finite() {
        rect.w.clamp(mw, 100.0)
    } else {
        mw
    };
    rect.h = if rect.h.is_finite() {
        rect.h.clamp(mh, 100.0)
    } else {
        mh
    };
    rect.x = if rect.x.is_finite() {
        rect.x.clamp(0.0, (100.0 - rect.w).max(0.0))
    } else {
        0.0
    };
    rect.y = if rect.y.is_finite() {
        rect.y.clamp(0.0, (100.0 - rect.h).max(0.0))
    } else {
        0.0
    };
    rect.x = (rect.x * 10.0).round() / 10.0;
    rect.y = (rect.y * 10.0).round() / 10.0;
    rect.w = (rect.w * 10.0).round() / 10.0;
    rect.h = (rect.h * 10.0).round() / 10.0;
    rect.scale = rect.scale.clamp(50, 200);
    rect.z = rect.z.clamp(-999, 999);
}

/// Applies a pointer move delta (in stage percentage units) with optional grid snapping
/// and magnetic center alignment snapping (`<= 1.5%`).
pub fn apply_drag_move(
    orig: &UnifiedWidgetLayout,
    dx_pct: f64,
    dy_pct: f64,
    snap_grid: bool,
    min_w: f64,
    min_h: f64,
) -> SnapResult {
    let mut updated = *orig;
    let max_x = (100.0 - orig.w).max(0.0);
    let max_y = (100.0 - orig.h).max(0.0);
    let raw_x = (orig.x + dx_pct).clamp(0.0, max_x);
    let raw_y = (orig.y + dy_pct).clamp(0.0, max_y);
    let center_x = (((100.0 - orig.w) * 0.5) * 10.0).round() / 10.0;
    let center_y = (((100.0 - orig.h) * 0.5) * 10.0).round() / 10.0;

    let mut snapped_cx = false;
    let mut snapped_cy = false;

    if (raw_x - center_x).abs() <= 1.5 {
        updated.x = center_x;
        snapped_cx = true;
    } else {
        updated.x = snap_value(raw_x, snap_grid).clamp(0.0, max_x);
    }

    if (raw_y - center_y).abs() <= 1.5 {
        updated.y = center_y;
        snapped_cy = true;
    } else {
        updated.y = snap_value(raw_y, snap_grid).clamp(0.0, max_y);
    }

    clamp_rect(&mut updated, min_w, min_h);
    SnapResult {
        rect: updated,
        snapped_cx,
        snapped_cy,
    }
}

/// Applies a resize delta (in stage percentage units) for any of the 8 [`ResizeHandle`]s,
/// keeping opposite edges anchored and clamping inside `[0, 100]` with minimum dimensions.
pub fn apply_resize(
    orig: &UnifiedWidgetLayout,
    handle: ResizeHandle,
    dx_pct: f64,
    dy_pct: f64,
    snap_grid: bool,
    min_w: f64,
    min_h: f64,
) -> UnifiedWidgetLayout {
    let mw = min_w.clamp(1.0, 100.0);
    let mh = min_h.clamp(1.0, 100.0);
    let mut updated = *orig;

    let orig_right = (orig.x + orig.w).min(100.0);
    let orig_bottom = (orig.y + orig.h).min(100.0);

    // Horizontal axis
    match handle {
        ResizeHandle::NW | ResizeHandle::W | ResizeHandle::SW => {
            let max_left = (orig_right - mw).max(0.0);
            let new_left = snap_value(orig.x + dx_pct, snap_grid).clamp(0.0, max_left);
            updated.x = new_left;
            updated.w = orig_right - new_left;
        }
        ResizeHandle::NE | ResizeHandle::E | ResizeHandle::SE => {
            let max_w = (100.0 - orig.x).max(mw);
            updated.w = snap_value(orig.w + dx_pct, snap_grid).clamp(mw, max_w);
        }
        ResizeHandle::N | ResizeHandle::S => {}
    }

    // Vertical axis
    match handle {
        ResizeHandle::NW | ResizeHandle::N | ResizeHandle::NE => {
            let max_top = (orig_bottom - mh).max(0.0);
            let new_top = snap_value(orig.y + dy_pct, snap_grid).clamp(0.0, max_top);
            updated.y = new_top;
            updated.h = orig_bottom - new_top;
        }
        ResizeHandle::SW | ResizeHandle::S | ResizeHandle::SE => {
            let max_h = (100.0 - orig.y).max(mh);
            updated.h = snap_value(orig.h + dy_pct, snap_grid).clamp(mh, max_h);
        }
        ResizeHandle::E | ResizeHandle::W => {}
    }

    clamp_rect(&mut updated, mw, mh);
    updated
}

/// Aligns a widget rectangle to a canvas edge or center axis.
pub fn align_rect(rect: &mut UnifiedWidgetLayout, alignment: WidgetAlignment) {
    match alignment {
        WidgetAlignment::Left => rect.x = 0.0,
        WidgetAlignment::CenterH => rect.x = (100.0 - rect.w) * 0.5,
        WidgetAlignment::Right => rect.x = 100.0 - rect.w,
        WidgetAlignment::Top => rect.y = 0.0,
        WidgetAlignment::CenterV => rect.y = (100.0 - rect.h) * 0.5,
        WidgetAlignment::Bottom => rect.y = 100.0 - rect.h,
    }
    clamp_rect(rect, 1.0, 1.0);
}

/// Moves `key` forward (`delta > 0`, toward front/higher Z) or backward (`delta < 0`,
/// toward back/lower Z) within `ordered_keys_desc` (index 0 = frontmost).
///
/// Normalizes colliding Z indices deterministically before swapping so ordering is always strict.
pub fn move_layer_z(
    layout: &mut BTreeMap<String, UnifiedWidgetLayout>,
    ordered_keys_desc: &[String],
    key: &str,
    delta_toward_front: i32,
) -> bool {
    let Some(idx) = ordered_keys_desc.iter().position(|k| k == key) else {
        return false;
    };
    let target_idx = if delta_toward_front > 0 {
        if idx == 0 {
            return false;
        }
        idx - 1
    } else if delta_toward_front < 0 {
        if idx + 1 >= ordered_keys_desc.len() {
            return false;
        }
        idx + 1
    } else {
        return false;
    };

    // Normalize strict descending Z indices matching ordered_keys_desc before swapping.
    let mut keys = ordered_keys_desc.to_vec();
    keys.swap(idx, target_idx);
    let total = keys.len() as i32;
    for (pos, k) in keys.iter().enumerate() {
        if let Some(slot) = layout.get_mut(k) {
            slot.z = total - pos as i32;
        }
    }
    true
}

#[derive(Debug, Clone)]
struct ActiveDrag {
    key: String,
    handle: Option<ResizeHandle>,
    orig: UnifiedWidgetLayout,
    start_pos: Pos2,
    min_w: f64,
    min_h: f64,
}

/// Interactive 16:9 WYSIWYG Unified Overlay Canvas editor.
pub struct OverlayCanvasEditor {
    pub canvas_w: i32,
    pub canvas_h: i32,
    pub width_text: String,
    pub height_text: String,
    pub snap_grid: bool,
    pub show_grid: bool,
    pub selected_key: Option<String>,
    pub layout: BTreeMap<String, UnifiedWidgetLayout>,
    pub plugin_widgets: Vec<PluginOverlayWidget>,
    pub layout_json_draft: String,
    pub show_raw_json: bool,
    active_drag: Option<ActiveDrag>,
    last_stage_rect: Option<Rect>,
    snapped_cx: bool,
    snapped_cy: bool,
    tts_service_enabled: bool,
    chat_service_enabled: bool,
    sub_service_enabled: bool,
    tts_overlay_enabled: bool,
    chat_overlay_enabled: bool,
    sub_overlay_enabled: bool,
    tiktok_likes_ticker_active: bool,
}

impl Default for OverlayCanvasEditor {
    fn default() -> Self {
        Self::new()
    }
}

impl OverlayCanvasEditor {
    pub fn new() -> Self {
        let mut layout = parse_unified_layout("", &[]);
        layout
            .entry(WIDGET_KEY_TIKTOK_LIKES.to_string())
            .or_insert(default_tiktok_likes_layout());
        let json = marshal_unified_layout(&layout);
        Self {
            canvas_w: 1920,
            canvas_h: 1080,
            width_text: "1920".to_string(),
            height_text: "1080".to_string(),
            snap_grid: true,
            show_grid: true,
            selected_key: Some("tts".to_string()),
            layout,
            plugin_widgets: Vec::new(),
            layout_json_draft: json,
            show_raw_json: false,
            active_drag: None,
            last_stage_rect: None,
            snapped_cx: false,
            snapped_cy: false,
            tts_service_enabled: true,
            chat_service_enabled: true,
            sub_service_enabled: true,
            tts_overlay_enabled: true,
            chat_overlay_enabled: true,
            sub_overlay_enabled: true,
            tiktok_likes_ticker_active: false,
        }
    }

    /// Synchronizes canvas dimensions, layout JSON, plugin widgets, and service flags from [`Session`].
    pub fn sync_from_session(&mut self, session: &Session) {
        let cfg = session.config_snapshot();
        self.plugin_widgets = session.list_plugin_overlay_widgets();
        let (cw, ch) = normalize_unified_overlay_size(
            cfg.websocket.unified_overlay_width,
            cfg.websocket.unified_overlay_height,
        );
        self.canvas_w = cw;
        self.canvas_h = ch;
        self.width_text = cw.to_string();
        self.height_text = ch.to_string();
        self.tts_service_enabled = cfg.tts.enabled;
        self.chat_service_enabled = cfg.logging.enabled;
        self.sub_service_enabled = cfg.voice_subtitles.enabled;
        let (_, tts_on, chat_on, _) = cfg.effective_websocket_features();
        self.tts_overlay_enabled = tts_on;
        self.chat_overlay_enabled = chat_on;
        self.sub_overlay_enabled = cfg.effective_subtitles_overlay_enabled();
        self.tiktok_likes_ticker_active =
            cfg.websocket.effective_chat_overlay_tiktok_likes_mode() == TIKTOK_LIKES_MODE_TICKER;

        let mut parsed =
            parse_unified_layout(&cfg.websocket.unified_layout_json, &self.plugin_widgets);
        parsed
            .entry(WIDGET_KEY_TIKTOK_LIKES.to_string())
            .or_insert_with(|| {
                let mut l = default_tiktok_likes_layout();
                l.visible = self.tiktok_likes_ticker_active;
                l
            });
        self.layout = parsed;
        self.layout_json_draft = marshal_unified_layout(&self.layout);
    }

    /// Returns the screen-space stage rectangle from the most recent frame, if rendered.
    pub fn last_stage_rect(&self) -> Option<Rect> {
        self.last_stage_rect
    }

    /// Returns all canvas items (core widgets, TikTok likes popup, and running plugin widgets).
    pub fn items(&self) -> Vec<CanvasItem> {
        let mut out = Vec::with_capacity(4 + self.plugin_widgets.len());
        out.push(CanvasItem {
            key: "tts".to_string(),
            title: "Now Speaking".to_string(),
            sample_body: "StreamerFan42: This stream overlay looks awesome!".to_string(),
            available: self.tts_service_enabled,
            enabled: self.tts_overlay_enabled,
            is_plugin: false,
            min_w: 10.0,
            min_h: 8.0,
            rect: self.layout.get("tts").copied().unwrap_or_default(),
        });
        out.push(CanvasItem {
            key: "chat".to_string(),
            title: "Live Chat".to_string(),
            sample_body: "NightOwl: Let's gooo! • Carlos_MX: ¡Hola!".to_string(),
            available: self.chat_service_enabled,
            enabled: self.chat_overlay_enabled,
            is_plugin: false,
            min_w: 10.0,
            min_h: 8.0,
            rect: self.layout.get("chat").copied().unwrap_or_default(),
        });
        out.push(CanvasItem {
            key: "subtitles".to_string(),
            title: "Voice Subtitles".to_string(),
            sample_body: "[EN] Hello everyone! • [ES] ¡Hola a todos!".to_string(),
            available: self.sub_service_enabled,
            enabled: self.sub_overlay_enabled,
            is_plugin: false,
            min_w: 10.0,
            min_h: 8.0,
            rect: self.layout.get("subtitles").copied().unwrap_or_default(),
        });
        out.push(CanvasItem {
            key: WIDGET_KEY_TIKTOK_LIKES.to_string(),
            title: "TikTok Likes Popup".to_string(),
            sample_body: "♥ +250 likes from @viewer".to_string(),
            available: true,
            enabled: self.chat_overlay_enabled && self.tiktok_likes_ticker_active,
            is_plugin: false,
            min_w: 10.0,
            min_h: 6.0,
            rect: self
                .layout
                .get(WIDGET_KEY_TIKTOK_LIKES)
                .copied()
                .unwrap_or_else(default_tiktok_likes_layout),
        });
        for pw in &self.plugin_widgets {
            let min_w = if pw.min_w <= 0.0 { 10.0 } else { pw.min_w };
            let min_h = if pw.min_h <= 0.0 { 8.0 } else { pw.min_h };
            let title = if pw.name.trim().is_empty() {
                pw.widget_id.clone()
            } else {
                pw.name.clone()
            };
            let sample = if pw.description.trim().is_empty() {
                "Plugin Overlay Widget".to_string()
            } else {
                pw.description.clone()
            };
            out.push(CanvasItem {
                key: pw.key.clone(),
                title,
                sample_body: sample,
                available: true,
                enabled: true,
                is_plugin: true,
                min_w,
                min_h,
                rect: self.layout.get(&pw.key).copied().unwrap_or_default(),
            });
        }
        out
    }

    /// Returns enabled items ordered front-to-back (descending Z).
    pub fn enabled_sorted_descending(&self) -> Vec<CanvasItem> {
        let mut enabled: Vec<CanvasItem> = self.items().into_iter().filter(|i| i.enabled).collect();
        enabled.sort_by(|a, b| b.rect.z.cmp(&a.rect.z).then_with(|| a.key.cmp(&b.key)));
        enabled
    }

    /// Serializes current layout state into `unified_layout_json` and saves it via [`Session`].
    pub fn save_layout(&mut self, session: &Session) -> Result<(), String> {
        let json = marshal_unified_layout(&self.layout);
        self.layout_json_draft = json.clone();
        session.save_unified_layout(self.canvas_w, self.canvas_h, &json)
    }

    /// Resets dimensions to 1920×1080 and clears `unified_layout_json` to defaults.
    pub fn reset_layout(&mut self, session: &Session) -> Result<(), String> {
        self.canvas_w = 1920;
        self.canvas_h = 1080;
        self.width_text = "1920".to_string();
        self.height_text = "1080".to_string();
        let mut defaults = parse_unified_layout("", &self.plugin_widgets);
        let mut tt = default_tiktok_likes_layout();
        tt.visible = self.tiktok_likes_ticker_active;
        defaults.insert(WIDGET_KEY_TIKTOK_LIKES.to_string(), tt);
        self.layout = defaults;
        self.layout_json_draft = marshal_unified_layout(&self.layout);
        session.save_unified_layout(1920, 1080, "")
    }

    /// Parses and applies `self.layout_json_draft` onto `self.layout`.
    pub fn apply_raw_json(&mut self, session: &Session) -> Result<(), String> {
        let trimmed = self.layout_json_draft.trim();
        if trimmed.is_empty() {
            return self.reset_layout(session);
        }
        let val: serde_json::Value =
            serde_json::from_str(trimmed).map_err(|e| format!("Invalid layout JSON: {e}"))?;
        if !val.is_object() {
            return Err("Layout JSON must be an object mapping widget keys to rects.".to_string());
        }
        self.layout = parse_unified_layout(trimmed, &self.plugin_widgets);
        self.save_layout(session)
    }

    /// Brings `key` one layer closer to the front.
    pub fn bring_forward(&mut self, session: &Session, key: &str) -> bool {
        let keys: Vec<String> = self
            .enabled_sorted_descending()
            .into_iter()
            .map(|i| i.key)
            .collect();
        if move_layer_z(&mut self.layout, &keys, key, 1) {
            let _ = self.save_layout(session);
            return true;
        }
        false
    }

    /// Sends `key` one layer further back.
    pub fn send_back(&mut self, session: &Session, key: &str) -> bool {
        let keys: Vec<String> = self
            .enabled_sorted_descending()
            .into_iter()
            .map(|i| i.key)
            .collect();
        if move_layer_z(&mut self.layout, &keys, key, -1) {
            let _ = self.save_layout(session);
            return true;
        }
        false
    }

    /// Toggles visibility for `key` (updating core overlay flags or plugin layout visibility).
    pub fn set_widget_visible(&mut self, session: &Session, key: &str, visible: bool) {
        if let Some(slot) = self.layout.get_mut(key) {
            slot.visible = visible;
        }
        match key {
            "tts" => {
                self.tts_overlay_enabled = visible;
                let _ = session.update_config(|c| c.websocket.tts_overlay_enabled = visible);
            }
            "chat" => {
                self.chat_overlay_enabled = visible;
                let _ = session.update_config(|c| c.websocket.chat_overlay_enabled = visible);
            }
            "subtitles" => {
                self.sub_overlay_enabled = visible;
                let _ = session.update_config(|c| c.websocket.subtitles_overlay_enabled = visible);
            }
            _ => {}
        }
        let _ = self.save_layout(session);
    }

    /// Renders the complete interactive canvas editor section.
    pub fn ui(&mut self, ui: &mut Ui, session: &Session, ctx: &mut UiContext) {
        let mut dirty_save = false;
        let mut do_reset = false;
        let mut do_save_btn = false;
        section_card_with_header_right(
            ui,
            "Unified Canvas Layout",
            "Drag boxes to move, use any of the 8 handles to resize, and reorder Z-layers",
            |ui| {
                if ui.small_button("Reset Layout").clicked() {
                    do_reset = true;
                }
                if ui.small_button("Save Layout JSON").clicked() {
                    do_save_btn = true;
                }
            },
            |ui| {
                // Resolution & snap controls
                subgroup_box(ui, |ui| {
                    ui.horizontal_wrapped(|ui| {
                        let preset_label = normalize_canvas_preset(self.canvas_w, self.canvas_h);
                        ui.label(RichText::new("Preset:").color(COLOR_SLATE_MUTED));
                        egui::ComboBox::from_id_salt("canvas_res_preset")
                            .selected_text(preset_label)
                            .show_ui(ui, |ui| {
                                for &(label, pw, ph) in CANVAS_PRESETS {
                                    if ui
                                        .selectable_label(
                                            self.canvas_w == pw && self.canvas_h == ph,
                                            label,
                                        )
                                        .clicked()
                                    {
                                        self.canvas_w = pw;
                                        self.canvas_h = ph;
                                        self.width_text = pw.to_string();
                                        self.height_text = ph.to_string();
                                        dirty_save = true;
                                        ctx.set_status(format!(
                                            "Canvas resolution set to {pw}×{ph}."
                                        ));
                                    }
                                }
                            });

                        ui.add_space(10.0);
                        ui.label(RichText::new("Size:").color(COLOR_SLATE_MUTED));
                        ui.add(
                            egui::TextEdit::singleline(&mut self.width_text).desired_width(60.0),
                        );
                        ui.label("×");
                        ui.add(
                            egui::TextEdit::singleline(&mut self.height_text).desired_width(60.0),
                        );
                        if ui.small_button("Apply").clicked() {
                            let w = self
                                .width_text
                                .trim()
                                .parse::<i32>()
                                .unwrap_or(self.canvas_w);
                            let h = self
                                .height_text
                                .trim()
                                .parse::<i32>()
                                .unwrap_or(self.canvas_h);
                            let (nw, nh) = normalize_unified_overlay_size(w, h);
                            self.canvas_w = nw;
                            self.canvas_h = nh;
                            self.width_text = nw.to_string();
                            self.height_text = nh.to_string();
                            dirty_save = true;
                            ctx.set_status(format!("Canvas resolution set to {nw}×{nh}."));
                        }

                        ui.add_space(10.0);
                        ui.checkbox(&mut self.snap_grid, "Snap to 2% Grid");
                        ui.checkbox(&mut self.show_grid, "Show Grid");
                    });
                });

                ui.add_space(8.0);

                // Selected widget quick toolbar
                if let Some(sel_key) = self.selected_key.clone() {
                    if let Some(sel_rect) = self.layout.get(&sel_key).copied() {
                        subgroup_box(ui, |ui| {
                            ui.horizontal_wrapped(|ui| {
                                ui.label(
                                    RichText::new(format!("Selected: {sel_key}"))
                                        .strong()
                                        .color(COLOR_SKY_BLUE),
                                );
                                if ui.small_button("Bring Forward").clicked()
                                    && self.bring_forward(session, &sel_key)
                                {
                                    ctx.set_status(format!("Brought {sel_key} forward."));
                                }
                                if ui.small_button("Send Back").clicked()
                                    && self.send_back(session, &sel_key)
                                {
                                    ctx.set_status(format!("Sent {sel_key} back."));
                                }
                                let mut vis = sel_rect.visible;
                                if ui.checkbox(&mut vis, "Visible").changed() {
                                    self.set_widget_visible(session, &sel_key, vis);
                                }
                                ui.separator();
                                for (lbl, al) in [
                                    ("Left", WidgetAlignment::Left),
                                    ("Center H", WidgetAlignment::CenterH),
                                    ("Right", WidgetAlignment::Right),
                                    ("Center V", WidgetAlignment::CenterV),
                                ] {
                                    if ui.small_button(lbl).clicked() {
                                        if let Some(slot) = self.layout.get_mut(&sel_key) {
                                            align_rect(slot, al);
                                            dirty_save = true;
                                        }
                                    }
                                }
                            });
                        });
                        ui.add_space(6.0);
                    }
                }

                // Interactive scaled 16:9 WYSIWYG stage
                let avail_w = ui.available_width().max(320.0);
                let target_h = if self.canvas_h > self.canvas_w {
                    460.0
                } else {
                    (avail_w * self.canvas_h as f32 / self.canvas_w.max(1) as f32)
                        .clamp(240.0, 520.0)
                };
                let (outer_rect, resp) =
                    ui.allocate_exact_size(Vec2::new(avail_w, target_h), Sense::click_and_drag());
                let metrics = compute_stage_metrics(outer_rect, self.canvas_w, self.canvas_h);
                let stage = metrics.rect;
                self.last_stage_rect = Some(stage);

                let items = self.items();
                // Handle pointer interaction
                if resp.hovered() {
                    if let Some(pos) = resp.hover_pos() {
                        if let Some((_, Some(handle))) =
                            hit_test_stage(stage, &items, pos, self.selected_key.as_deref(), 12.0)
                        {
                            ui.ctx().set_cursor_icon(handle.cursor());
                        } else if hit_test_stage(
                            stage,
                            &items,
                            pos,
                            self.selected_key.as_deref(),
                            12.0,
                        )
                        .is_some()
                        {
                            ui.ctx().set_cursor_icon(CursorIcon::Grab);
                        }
                    }
                }

                if resp.clicked() {
                    if let Some(pos) = resp.interact_pointer_pos() {
                        if let Some((key, _)) =
                            hit_test_stage(stage, &items, pos, self.selected_key.as_deref(), 12.0)
                        {
                            self.selected_key = Some(key);
                        }
                    }
                }

                if resp.drag_started() {
                    if let Some(pos) = ui.input(|i| i.pointer.press_origin()) {
                        if let Some((key, handle)) =
                            hit_test_stage(stage, &items, pos, self.selected_key.as_deref(), 14.0)
                        {
                            self.selected_key = Some(key.clone());
                            if let Some(it) = items.iter().find(|i| i.key == key) {
                                self.active_drag = Some(ActiveDrag {
                                    key,
                                    handle,
                                    orig: it.rect,
                                    start_pos: pos,
                                    min_w: it.min_w,
                                    min_h: it.min_h,
                                });
                            }
                        }
                    }
                }

                if resp.dragged() {
                    if let (Some(drag), Some(pos)) =
                        (self.active_drag.clone(), resp.interact_pointer_pos())
                    {
                        let dx_pct =
                            ((pos.x - drag.start_pos.x) / stage.width().max(1.0)) as f64 * 100.0;
                        let dy_pct =
                            ((pos.y - drag.start_pos.y) / stage.height().max(1.0)) as f64 * 100.0;
                        if let Some(handle) = drag.handle {
                            ui.ctx().set_cursor_icon(handle.cursor());
                            let next = apply_resize(
                                &drag.orig,
                                handle,
                                dx_pct,
                                dy_pct,
                                self.snap_grid,
                                drag.min_w,
                                drag.min_h,
                            );
                            self.snapped_cx = false;
                            self.snapped_cy = false;
                            self.layout.insert(drag.key, next);
                        } else {
                            ui.ctx().set_cursor_icon(CursorIcon::Grabbing);
                            let res = apply_drag_move(
                                &drag.orig,
                                dx_pct,
                                dy_pct,
                                self.snap_grid,
                                drag.min_w,
                                drag.min_h,
                            );
                            self.snapped_cx = res.snapped_cx;
                            self.snapped_cy = res.snapped_cy;
                            self.layout.insert(drag.key, res.rect);
                        }
                        self.layout_json_draft = marshal_unified_layout(&self.layout);
                    }
                }

                if resp.drag_stopped() && self.active_drag.take().is_some() {
                    self.snapped_cx = false;
                    self.snapped_cy = false;
                    dirty_save = true;
                    ctx.set_status("Auto-saved Unified Canvas placement.");
                }

                // Paint the stage
                self.paint_stage(ui.painter(), stage, &self.items());

                ui.add_space(10.0);
                subsection_header(ui, "Layers & Exact Geometry (Top = Front)");
                ui.add_space(4.0);

                // Layer rows sorted front-to-back
                let all_items = self.items();
                let mut ordered = all_items.clone();
                ordered.sort_by(|a, b| {
                    b.enabled
                        .cmp(&a.enabled)
                        .then_with(|| b.rect.z.cmp(&a.rect.z))
                        .then_with(|| a.key.cmp(&b.key))
                });
                let enabled_count = ordered.iter().filter(|i| i.enabled).count();
                let mut enabled_idx = 0usize;

                for item in ordered {
                    let is_sel = self.selected_key.as_deref() == Some(item.key.as_str());
                    row_card_selected(ui, is_sel, |ui| {
                        ui.horizontal(|ui| {
                            if ui
                                .selectable_label(is_sel, RichText::new(&item.title).strong())
                                .clicked()
                            {
                                self.selected_key = Some(item.key.clone());
                            }
                            ui.label(
                                RichText::new(&item.key)
                                    .monospace()
                                    .size(11.0)
                                    .color(COLOR_DISABLED_SLATE),
                            );
                            if item.is_plugin {
                                badge_pill_small(ui, "Plugin", BadgeTone::Purple);
                            }
                            if !item.enabled {
                                badge_pill_small(ui, "Inactive", BadgeTone::Slate);
                            }
                            ui.with_layout(
                                egui::Layout::right_to_left(egui::Align::Center),
                                |ui| {
                                    let px_w =
                                        (item.rect.w * self.canvas_w as f64 / 100.0).round() as i32;
                                    let px_h =
                                        (item.rect.h * self.canvas_h as f64 / 100.0).round() as i32;
                                    ui.label(
                                        RichText::new(format!(
                                            "Z:{} · {px_w}×{px_h}px",
                                            item.rect.z
                                        ))
                                        .monospace()
                                        .size(11.0)
                                        .color(COLOR_DISABLED_SLATE),
                                    );
                                    if item.enabled {
                                        let row_i = enabled_idx;
                                        enabled_idx += 1;
                                        if ui
                                            .add_enabled(
                                                row_i + 1 < enabled_count,
                                                egui::Button::new("Back").small(),
                                            )
                                            .clicked()
                                        {
                                            self.send_back(session, &item.key);
                                        }
                                        if ui
                                            .add_enabled(
                                                row_i > 0,
                                                egui::Button::new("Forward").small(),
                                            )
                                            .clicked()
                                        {
                                            self.bring_forward(session, &item.key);
                                        }
                                    }
                                    let mut vis = item.rect.visible;
                                    if ui.checkbox(&mut vis, "Show").changed() {
                                        self.set_widget_visible(session, &item.key, vis);
                                    }
                                },
                            );
                        });

                        if is_sel {
                            ui.add_space(4.0);
                            if let Some(slot) = self.layout.get_mut(&item.key) {
                                let mut row_changed = false;
                                ui.horizontal_wrapped(|ui| {
                                    ui.label("X%:");
                                    row_changed |= ui
                                        .add(
                                            egui::DragValue::new(&mut slot.x)
                                                .range(0.0..=100.0)
                                                .speed(0.5)
                                                .fixed_decimals(1),
                                        )
                                        .changed();
                                    ui.label("Y%:");
                                    row_changed |= ui
                                        .add(
                                            egui::DragValue::new(&mut slot.y)
                                                .range(0.0..=100.0)
                                                .speed(0.5)
                                                .fixed_decimals(1),
                                        )
                                        .changed();
                                    ui.label("W%:");
                                    row_changed |= ui
                                        .add(
                                            egui::DragValue::new(&mut slot.w)
                                                .range(item.min_w..=100.0)
                                                .speed(0.5)
                                                .fixed_decimals(1),
                                        )
                                        .changed();
                                    ui.label("H%:");
                                    row_changed |= ui
                                        .add(
                                            egui::DragValue::new(&mut slot.h)
                                                .range(item.min_h..=100.0)
                                                .speed(0.5)
                                                .fixed_decimals(1),
                                        )
                                        .changed();
                                    ui.label("Scale%:");
                                    row_changed |= ui
                                        .add(
                                            egui::DragValue::new(&mut slot.scale)
                                                .range(50..=200)
                                                .speed(1.0),
                                        )
                                        .changed();
                                });
                                if row_changed {
                                    clamp_rect(slot, item.min_w, item.min_h);
                                    dirty_save = true;
                                }
                            }
                        }
                    });
                    ui.add_space(4.0);
                }

                // Collapsible raw JSON inspector/editor
                ui.add_space(6.0);
                ui.horizontal(|ui| {
                    if ui
                        .small_button(if self.show_raw_json {
                            "Hide Layout JSON"
                        } else {
                            "Edit Layout JSON"
                        })
                        .clicked()
                    {
                        self.show_raw_json = !self.show_raw_json;
                    }
                });
                if self.show_raw_json {
                    subgroup_box(ui, |ui| {
                        form_row(ui, 120.0, "Layout JSON:", |ui| {
                            ui.add(
                                egui::TextEdit::multiline(&mut self.layout_json_draft)
                                    .code_editor()
                                    .desired_rows(6)
                                    .desired_width(ui.available_width().max(260.0)),
                            );
                        });
                        ui.horizontal(|ui| {
                            if ui.small_button("Apply JSON").clicked() {
                                match self.apply_raw_json(session) {
                                    Ok(()) => ctx.toast_success("Applied unified_layout_json."),
                                    Err(err) => ctx.toast_error(err),
                                }
                            }
                            if ui.small_button("Reload from Current").clicked() {
                                self.layout_json_draft = marshal_unified_layout(&self.layout);
                            }
                        });
                    });
                }
            },
        );

        if do_reset {
            match self.reset_layout(session) {
                Ok(()) => {
                    ctx.toast_info("Reset Unified Canvas layout to 1920×1080 defaults.");
                    ctx.set_status("Reset Unified Canvas layout.");
                }
                Err(err) => ctx.toast_error(err),
            }
        } else if do_save_btn {
            match self.save_layout(session) {
                Ok(()) => {
                    ctx.toast_success("Saved Unified Canvas layout JSON.");
                    ctx.set_status("Saved unified_layout_json.");
                }
                Err(err) => ctx.toast_error(err),
            }
        } else if dirty_save {
            if let Err(err) = self.save_layout(session) {
                ctx.toast_error(err);
            }
        }
    }

    fn paint_stage(&self, painter: &egui::Painter, stage: Rect, items: &[CanvasItem]) {
        // Stage background (#090D16)
        painter.rect(
            stage,
            CornerRadius::same(8),
            Color32::from_rgb(0x09, 0x0D, 0x16),
            Stroke::new(1.5, Color32::from_rgba_unmultiplied(0x38, 0xBD, 0xF8, 0x80)),
            StrokeKind::Inside,
        );

        // Optional 5% grid overlay
        if self.show_grid {
            let grid_stroke =
                Stroke::new(1.0, Color32::from_rgba_unmultiplied(0x94, 0xA3, 0xB8, 0x1A));
            for i in 1..20 {
                let frac = i as f32 * 0.05;
                let x = stage.left() + stage.width() * frac;
                let y = stage.top() + stage.height() * frac;
                painter.line_segment(
                    [Pos2::new(x, stage.top()), Pos2::new(x, stage.bottom())],
                    grid_stroke,
                );
                painter.line_segment(
                    [Pos2::new(stage.left(), y), Pos2::new(stage.right(), y)],
                    grid_stroke,
                );
            }
        }

        // Visible widgets sorted ascending by Z-order (front drawn last)
        let mut visible: Vec<&CanvasItem> = items
            .iter()
            .filter(|it| it.enabled && it.rect.visible)
            .collect();
        visible.sort_by(|a, b| a.rect.z.cmp(&b.rect.z).then_with(|| a.key.cmp(&b.key)));

        for it in visible {
            let br = widget_screen_rect(stage, &it.rect);
            let selected = self.selected_key.as_deref() == Some(it.key.as_str());
            let accent = if selected {
                COLOR_SUCCESS_GREEN
            } else if it.is_plugin {
                Color32::from_rgb(0xA7, 0x8B, 0xFA)
            } else if it.key == WIDGET_KEY_TIKTOK_LIKES {
                Color32::from_rgb(0xFE, 0x2C, 0x55)
            } else {
                COLOR_SKY_BLUE
            };

            let fill = Color32::from_rgba_unmultiplied(0x0F, 0x17, 0x2A, 0xD4);
            painter.rect(
                br,
                CornerRadius::same(7),
                fill,
                Stroke::new(if selected { 2.0 } else { 1.5 }, accent),
                StrokeKind::Inside,
            );

            // Header bar
            let hdr_h = br.height().min(22.0);
            let hdr_rect = Rect::from_min_size(
                Pos2::new(br.left() + 1.0, br.top() + 1.0),
                Vec2::new((br.width() - 2.0).max(0.0), (hdr_h - 1.0).max(0.0)),
            );
            painter.rect_filled(
                hdr_rect,
                CornerRadius {
                    nw: 6,
                    ne: 6,
                    sw: 0,
                    se: 0,
                },
                Color32::from_rgba_unmultiplied(0x1E, 0x29, 0x3B, 0xEC),
            );

            painter.text(
                Pos2::new(br.left() + 6.0, br.top() + hdr_h * 0.5),
                Align2::LEFT_CENTER,
                &it.title,
                FontId::proportional(11.0),
                accent,
            );

            if br.width() > 125.0 {
                let px_w = (it.rect.w * self.canvas_w as f64 / 100.0).round() as i32;
                let px_h = (it.rect.h * self.canvas_h as f64 / 100.0).round() as i32;
                painter.text(
                    Pos2::new(br.right() - 6.0, br.top() + hdr_h * 0.5),
                    Align2::RIGHT_CENTER,
                    format!("Z:{} · {px_w}×{px_h}", it.rect.z),
                    FontId::monospace(9.5),
                    COLOR_DISABLED_SLATE,
                );
            }

            if br.height() > hdr_h + 18.0 && br.width() > 80.0 {
                painter.text(
                    Pos2::new(
                        br.center().x,
                        br.top() + hdr_h + (br.height() - hdr_h) * 0.5,
                    ),
                    Align2::CENTER_CENTER,
                    &it.sample_body,
                    FontId::proportional(10.5),
                    COLOR_SLATE_MUTED,
                );
            }

            // 8 resize handles on the selected widget (compact corner dot otherwise)
            if selected {
                for (_, hr) in handle_rects(br, 8.0) {
                    painter.rect(
                        hr,
                        CornerRadius::same(2),
                        accent,
                        Stroke::new(1.0, COLOR_CHROME_WHITE),
                        StrokeKind::Outside,
                    );
                }
            } else {
                let se_knob = Rect::from_min_size(
                    Pos2::new(br.right() - 9.0, br.bottom() - 9.0),
                    Vec2::splat(7.0),
                );
                painter.rect_filled(se_knob, CornerRadius::same(2), accent);
            }
        }

        // Center magnetic snap guides
        let cx_stroke = if self.snapped_cx {
            Stroke::new(1.75, COLOR_SUCCESS_GREEN)
        } else {
            Stroke::new(1.0, Color32::from_rgba_unmultiplied(0x38, 0xBD, 0xF8, 0x40))
        };
        let cy_stroke = if self.snapped_cy {
            Stroke::new(1.75, COLOR_SUCCESS_GREEN)
        } else {
            Stroke::new(1.0, Color32::from_rgba_unmultiplied(0x38, 0xBD, 0xF8, 0x40))
        };
        painter.line_segment(
            [
                Pos2::new(stage.center().x, stage.top()),
                Pos2::new(stage.center().x, stage.bottom()),
            ],
            cx_stroke,
        );
        painter.line_segment(
            [
                Pos2::new(stage.left(), stage.center().y),
                Pos2::new(stage.right(), stage.center().y),
            ],
            cy_stroke,
        );
    }
}

fn default_tiktok_likes_layout() -> UnifiedWidgetLayout {
    UnifiedWidgetLayout {
        x: 68.0,
        y: 84.0,
        w: 28.0,
        h: 12.0,
        z: 4,
        scale: 100,
        visible: false,
    }
}
