//! TownCrier OBS Browser Source overlays tab: URL cards, interactive 16:9 WYSIWYG Unified
//! Canvas editor, per-widget style editors (including compact bottom TikTok likes popup mode),
//! plugin overlay styles, and monospaced Custom CSS editor.

#![forbid(unsafe_code)]

pub mod canvas_editor;
pub mod style_editors;
pub mod url_cards;

pub use canvas_editor::{
    align_rect, apply_drag_move, apply_resize, clamp_rect, compute_stage_metrics, handle_rects,
    hit_test_stage, move_layer_z, normalize_canvas_preset, snap_value, widget_screen_rect,
    CanvasItem, OverlayCanvasEditor, ResizeHandle, SnapResult, StageMetrics, WidgetAlignment,
    CANVAS_PRESETS, WIDGET_KEY_TIKTOK_LIKES,
};
pub use style_editors::{
    format_tiktok_likes_mode_option, parse_tiktok_likes_mode_option, seed_plugin_defaults,
    ChatOverlayStyleState, CustomCssTarget, OverlayStyleEditors, PluginOverlayStyleState,
    SubtitlesOverlayStyleState, TtsOverlayStyleState, BADGE_MODE_OPTIONS, CHAT_FADE_OPTIONS,
    CHAT_SCROLL_OPTIONS, CHAT_SUMMARY_POS_OPTIONS, SUBTITLES_ALIGN_OPTIONS,
    SUBTITLES_MAX_LINES_OPTIONS, SUBTITLES_OVERFLOW_DIR_OPTIONS, SUBTITLES_OVERFLOW_OPTIONS,
    SUBTITLES_PARTIAL_MODE_OPTIONS, TIKTOK_LIKES_MODE_OPTIONS, TTS_POSITION_OPTIONS,
};
pub use url_cards::{OverlayServerState, OverlayUrlCards, OverlayUrlEntry};

use std::sync::Arc;

use egui::Ui;
use tc_app::Session;
use tc_ui_kit::{UiContext, UiEvent};

/// Sub-tabs within [`OverlaysTabView`].
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum OverlaysSubTab {
    #[default]
    Overview,
    Canvas,
    TtsAndChat,
    SubtitlesAndCss,
}

/// Complete OBS Overlays configuration tab view.
pub struct OverlaysTabView {
    session: Arc<Session>,
    active_subtab: OverlaysSubTab,
    url_cards: OverlayUrlCards,
    canvas_editor: OverlayCanvasEditor,
    style_editors: OverlayStyleEditors,
}

impl OverlaysTabView {
    /// Creates a new [`OverlaysTabView`] initialized from `session`.
    pub fn new(session: Arc<Session>) -> Self {
        let mut view = Self {
            session,
            active_subtab: OverlaysSubTab::Overview,
            url_cards: OverlayUrlCards::new(),
            canvas_editor: OverlayCanvasEditor::new(),
            style_editors: OverlayStyleEditors::new(),
        };
        view.sync_from_config();
        view
    }

    /// Refreshes all overlay URL cards, canvas layout, and style editor states from `session`.
    pub fn sync_from_config(&mut self) {
        self.url_cards.sync_from_session(&self.session);
        self.canvas_editor.sync_from_session(&self.session);
        self.style_editors.sync_from_session(&self.session);
    }

    /// Reacts to [`UiEvent`] notifications from the reactive UI bus.
    pub fn handle_event(&mut self, event: &UiEvent) {
        match event {
            UiEvent::ConfigChanged
            | UiEvent::OverlayLayoutChanged
            | UiEvent::PluginStatusChanged => {
                self.sync_from_config();
            }
            _ => {}
        }
    }

    /// Renders the OBS Overlays tab inside an Obsidian Slate scroll view.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        ui.horizontal_wrapped(|ui| {
            ui.selectable_value(
                &mut self.active_subtab,
                OverlaysSubTab::Overview,
                "Overview & URLs",
            );
            ui.selectable_value(
                &mut self.active_subtab,
                OverlaysSubTab::Canvas,
                "Unified Canvas",
            );
            ui.selectable_value(
                &mut self.active_subtab,
                OverlaysSubTab::TtsAndChat,
                "TTS & Chat Style",
            );
            ui.selectable_value(
                &mut self.active_subtab,
                OverlaysSubTab::SubtitlesAndCss,
                "Subtitles & Custom CSS",
            );
        });
        ui.add_space(8.0);

        egui::ScrollArea::vertical()
            .auto_shrink([false, false])
            .show(ui, |ui| match self.active_subtab {
                OverlaysSubTab::Overview => {
                    self.url_cards.ui(ui, &self.session, ctx);
                    ui.add_space(10.0);
                    self.style_editors.ui_global_theme(ui, &self.session, ctx);
                    if !self.style_editors.plugin_state.widgets.is_empty() {
                        ui.add_space(10.0);
                        self.style_editors.ui_plugin_styles(ui, &self.session, ctx);
                    }
                }
                OverlaysSubTab::Canvas => {
                    self.canvas_editor.ui(ui, &self.session, ctx);
                }
                OverlaysSubTab::TtsAndChat => {
                    self.style_editors.ui_tts_style(ui, &self.session, ctx);
                    ui.add_space(10.0);
                    self.style_editors.ui_chat_style(ui, &self.session, ctx);
                }
                OverlaysSubTab::SubtitlesAndCss => {
                    self.style_editors
                        .ui_subtitles_and_css(ui, &self.session, ctx);
                }
            });
    }

    pub fn active_subtab(&self) -> OverlaysSubTab {
        self.active_subtab
    }

    pub fn set_active_subtab(&mut self, tab: OverlaysSubTab) {
        self.active_subtab = tab;
    }

    pub fn url_cards(&self) -> &OverlayUrlCards {
        &self.url_cards
    }

    pub fn url_cards_mut(&mut self) -> &mut OverlayUrlCards {
        &mut self.url_cards
    }

    pub fn canvas_editor(&self) -> &OverlayCanvasEditor {
        &self.canvas_editor
    }

    pub fn canvas_editor_mut(&mut self) -> &mut OverlayCanvasEditor {
        &mut self.canvas_editor
    }

    pub fn style_editors(&self) -> &OverlayStyleEditors {
        &self.style_editors
    }

    pub fn style_editors_mut(&mut self) -> &mut OverlayStyleEditors {
        &mut self.style_editors
    }
}

#[cfg(test)]
mod tests;
