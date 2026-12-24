//! Full keyed reconciler mapping `tc_proto::plugin::v1` `UiSnapshot` and `UiPatchBatch`
//! onto native Obsidian Slate `egui` widgets with focus/drag/tab preservation, async image
//! caching, confirmation dialogs, and sanitized export file saving.
//!
//! Ported from Go `internal/ui/plugin_ui_reconciler.go`.

use std::collections::HashMap;
use std::hash::{Hash, Hasher};
use std::path::Path;
use std::sync::Arc;
use std::time::{Duration, Instant};

use egui::{
    Align, Color32, CornerRadius, Frame, Layout, Margin, RichText, TextureHandle, TextureOptions,
    Ui, Vec2,
};
use tc_proto::plugin::v1 as pb;
use tc_ui_kit::{
    badge_pill, danger_button, decode_image_bytes, empty_state, primary_button, row_card,
    section_card, subtle_divider, BadgeTone, ImageCache, UiContext, COLOR_CHROME_WHITE,
    COLOR_DANGER_RED, COLOR_DISABLED_SLATE, COLOR_OBSIDIAN_SLATE, COLOR_SKY_BLUE,
    COLOR_SLATE_MUTED, COLOR_SUCCESS_GREEN, COLOR_WARNING_AMBER,
};

/// Callback sink receiving user interaction events emitted by declarative plugin widgets.
pub type UiEventSink = Arc<dyn Fn(pb::UiEvent) + Send + Sync>;

/// Host callbacks wired into a [`PluginUiReconciler`].
#[derive(Clone, Default)]
pub struct ReconcilerCallbacks {
    pub on_ui_event: Option<UiEventSink>,
    pub on_resync: Option<Arc<dyn Fn() + Send + Sync>>,
    pub on_toast: Option<Arc<dyn Fn(String, pb::SemanticTone) + Send + Sync>>,
    pub allowed_hosts: Vec<String>,
    pub enforce_hosts: bool,
}

#[derive(Debug, Clone)]
struct PendingDialog {
    dialog_id: String,
    title: String,
    body: String,
    confirm_label: String,
    cancel_label: String,
}

#[derive(Debug, Clone)]
struct DebouncedText {
    pending_text: String,
    deadline: Instant,
}

#[derive(Debug, Clone, Default)]
struct NodeLocalState {
    focused: bool,
    dragging: bool,
    selected_tab_id: Option<String>,
    debounced: Option<DebouncedText>,
    measured_right_w: Option<f32>,
}

/// Keyed reconciler for declarative `plugin::v1` UI trees rendered via `egui`.
pub struct PluginUiReconciler {
    view_id: String,
    revision: u64,
    root: Option<pb::UiNode>,
    /// Index of every live keyed node ID -> cloned `UiNode` (for O(1) patch lookups and tests).
    nodes: HashMap<String, pb::UiNode>,
    /// Transient UI state (focus, slider drag, selected tab, debounced input) preserved across patches.
    local_state: HashMap<String, NodeLocalState>,
    /// Pending confirmation dialogs queued via `ShowDialog` patch ops.
    active_dialogs: Vec<PendingDialog>,
    /// Optional custom image cache overriding `ctx.media.plugins` (used in unit tests).
    custom_image_cache: Option<Arc<ImageCache>>,
    /// Inline raw image textures (PNG/JPEG/WebP/GIF/SVG) keyed by `(node_id, data_hash)`.
    inline_textures: HashMap<(String, u64), TextureHandle>,
    cb: ReconcilerCallbacks,
    seq: u64,
}

impl PluginUiReconciler {
    /// Constructs a new reconciler bound to `view_id` and `cb`.
    pub fn new(view_id: impl Into<String>, cb: ReconcilerCallbacks) -> Self {
        Self {
            view_id: view_id.into(),
            revision: 0,
            root: None,
            nodes: HashMap::new(),
            local_state: HashMap::new(),
            active_dialogs: Vec::new(),
            custom_image_cache: None,
            inline_textures: HashMap::new(),
            cb,
            seq: 0,
        }
    }

    /// Replaces the image cache used for remote `ImageNode` URLs.
    pub fn with_image_cache(mut self, cache: Arc<ImageCache>) -> Self {
        self.custom_image_cache = Some(cache);
        self
    }

    /// Returns the number of currently cached inline image textures (for tests).
    pub fn inline_texture_count(&self) -> usize {
        self.inline_textures.len()
    }

    /// Returns the cached inline `TextureHandle` for `node_id` if present (for tests).
    pub fn inline_texture_for_node(&self, node_id: &str) -> Option<&TextureHandle> {
        self.inline_textures
            .iter()
            .find(|((id, _), _)| id == node_id)
            .map(|(_, h)| h)
    }

    pub fn view_id(&self) -> &str {
        &self.view_id
    }

    pub fn revision(&self) -> u64 {
        self.revision
    }

    pub fn node_count(&self) -> usize {
        self.nodes.len()
    }

    pub fn has_node(&self, id: &str) -> bool {
        self.nodes.contains_key(id)
    }

    pub fn active_dialog_count(&self) -> usize {
        self.active_dialogs.len()
    }

    /// Returns the text property for a `Text` or `Badge` node (or `None`).
    pub fn node_text(&self, id: &str) -> Option<&str> {
        match self.nodes.get(id)?.kind.as_ref()? {
            pb::ui_node::Kind::Text(t) => Some(t.text.as_str()),
            pb::ui_node::Kind::Badge(b) => Some(b.text.as_str()),
            pb::ui_node::Kind::Button(b) => Some(b.label.as_str()),
            pb::ui_node::Kind::Markdown(m) => Some(m.markdown.as_str()),
            _ => None,
        }
    }

    /// Returns the string value of a `TextInput` or `Select` node.
    pub fn node_value(&self, id: &str) -> Option<&str> {
        match self.nodes.get(id)?.kind.as_ref()? {
            pb::ui_node::Kind::TextInput(i) => Some(i.value.as_str()),
            pb::ui_node::Kind::Select(s) => Some(s.selected.as_str()),
            _ => None,
        }
    }

    /// Returns the numeric value of a `Progress`, `Meter`, or `Slider` node.
    pub fn node_number(&self, id: &str) -> Option<f64> {
        match self.nodes.get(id)?.kind.as_ref()? {
            pb::ui_node::Kind::Progress(p) => Some(p.value),
            pb::ui_node::Kind::Meter(m) => Some(m.value),
            pb::ui_node::Kind::Slider(s) => Some(s.value),
            _ => None,
        }
    }

    /// Returns the boolean checked state of a `Checkbox` node.
    pub fn node_bool(&self, id: &str) -> Option<bool> {
        match self.nodes.get(id)?.kind.as_ref()? {
            pb::ui_node::Kind::Checkbox(c) => Some(c.checked),
            _ => None,
        }
    }

    /// Marks a node as focused/unfocused (useful in headless tests verifying focus preservation).
    pub fn set_node_focused(&mut self, id: &str, focused: bool) {
        self.local_state.entry(id.to_string()).or_default().focused = focused;
    }

    /// Marks a slider node as actively dragged/released (useful in headless tests).
    pub fn set_node_dragging(&mut self, id: &str, dragging: bool) {
        self.local_state.entry(id.to_string()).or_default().dragging = dragging;
    }

    /// Replaces the active tree with a full `UiSnapshot`, preserving focus, drag, and selected tabs.
    pub fn apply_snapshot(&mut self, mut snapshot: pb::UiSnapshot) {
        let Some(mut root) = snapshot.root.take() else {
            return;
        };
        self.inline_textures.clear();
        if !snapshot.view_id.is_empty() {
            self.view_id = snapshot.view_id;
        }
        self.ensure_node_ids(&mut root);
        // Preserve in-progress focused TextInput value unless force_value=true.
        self.preserve_local_text_inputs(&mut root);
        self.revision = snapshot.revision;
        self.root = Some(root);
        self.rebuild_index();
    }

    /// Applies an incremental `UiPatchBatch`. Returns `false` and invokes `on_resync`
    /// if `base_revision` mismatches the current mounted revision.
    pub fn apply_patch(&mut self, batch: pb::UiPatchBatch, ui_ctx: Option<&mut UiContext>) -> bool {
        if batch.base_revision != 0 && self.revision != 0 && batch.base_revision != self.revision {
            if let Some(resync) = &self.cb.on_resync {
                resync();
            }
            return false;
        }

        let mut ui_ctx = ui_ctx;
        for op in batch.ops {
            let Some(kind) = op.op else {
                continue;
            };
            match kind {
                pb::ui_patch_op::Op::SetProps(sp) => self.apply_set_props(sp),
                pb::ui_patch_op::Op::ReplaceSubtree(rs) => self.apply_replace_subtree(rs),
                pb::ui_patch_op::Op::InsertChild(ic) => self.apply_insert_child(ic),
                pb::ui_patch_op::Op::RemoveChild(rc) => self.apply_remove_child(rc),
                pb::ui_patch_op::Op::ShowToast(st) => {
                    let tone = pb::SemanticTone::try_from(st.tone)
                        .unwrap_or(pb::SemanticTone::ToneDefault);
                    if let Some(toast_cb) = &self.cb.on_toast {
                        toast_cb(st.message.clone(), tone);
                    }
                    if let Some(ctx) = ui_ctx.as_deref_mut() {
                        match tone {
                            pb::SemanticTone::ToneSuccess => ctx.toast_success(st.message),
                            pb::SemanticTone::ToneWarning => ctx.toast_warn(st.message),
                            pb::SemanticTone::ToneDanger => ctx.toast_error(st.message),
                            _ => ctx.toast_info(st.message),
                        }
                    }
                }
                pb::ui_patch_op::Op::ShowDialog(sd) => {
                    self.active_dialogs.push(PendingDialog {
                        dialog_id: sd.dialog_id,
                        title: sd.title,
                        body: sd.body,
                        confirm_label: if sd.confirm_label.trim().is_empty() {
                            "Confirm".into()
                        } else {
                            sd.confirm_label
                        },
                        cancel_label: if sd.cancel_label.trim().is_empty() {
                            "Cancel".into()
                        } else {
                            sd.cancel_label
                        },
                    });
                }
                pb::ui_patch_op::Op::SaveFile(sf) => {
                    self.handle_save_file(sf, ui_ctx.as_deref_mut());
                }
            }
        }

        if batch.revision > 0 {
            self.revision = batch.revision;
        }
        true
    }

    /// Programmatically triggers a button click event (also useful for tests).
    pub fn emit_click(&self, node_id: &str) {
        self.emit_event(node_id, pb::UiEventKind::Click, String::new(), 0.0, false);
    }

    /// Programmatically confirms or cancels a pending `ShowDialog` modal.
    pub fn resolve_dialog(&mut self, dialog_id: &str, confirmed: bool) -> bool {
        let Some(pos) = self
            .active_dialogs
            .iter()
            .position(|d| d.dialog_id == dialog_id)
        else {
            return false;
        };
        let dlg = self.active_dialogs.remove(pos);
        let kind = if confirmed {
            pb::UiEventKind::DialogConfirmed
        } else {
            pb::UiEventKind::DialogCancelled
        };
        self.emit_event(&dlg.dialog_id, kind, String::new(), 0.0, confirmed);
        true
    }

    /// Renders the reconciled UI tree and any active confirmation modals.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        self.flush_debounced_inputs();

        let Some(mut root) = self.root.clone() else {
            empty_state(ui, "No view loaded", "Waiting for plugin UI snapshot…");
            return;
        };

        let mut events_to_emit = Vec::new();
        let mut dirty_index = false;
        self.render_node(ui, ctx, &mut root, &mut events_to_emit, &mut dirty_index);
        self.root = Some(root);
        if dirty_index {
            self.rebuild_index();
        }

        for ev in events_to_emit {
            self.emit_raw_event(ev);
        }

        self.render_active_dialogs(ui.ctx());
    }

    fn render_active_dialogs(&mut self, egui_ctx: &egui::Context) {
        let Some(dlg) = self.active_dialogs.first().cloned() else {
            return;
        };
        let mut outcome: Option<bool> = None;
        egui::Window::new(&dlg.title)
            .id(egui::Id::unique((
                "tc_plugin_ui_dialog",
                &self.view_id,
                &dlg.dialog_id,
            )))
            .collapsible(false)
            .resizable(false)
            .anchor(egui::Align2::CENTER_CENTER, Vec2::ZERO)
            .show(egui_ctx, |ui| {
                ui.set_max_width(420.0);
                ui.label(RichText::new(&dlg.body).color(COLOR_SLATE_MUTED));
                ui.add_space(10.0);
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if primary_button(ui, &dlg.confirm_label).clicked() {
                        outcome = Some(true);
                    }
                    if ui.button(&dlg.cancel_label).clicked() {
                        outcome = Some(false);
                    }
                });
            });
        if let Some(confirmed) = outcome {
            self.resolve_dialog(&dlg.dialog_id, confirmed);
        }
    }

    fn flush_debounced_inputs(&mut self) {
        let now = Instant::now();
        let mut ready = Vec::new();
        for (id, st) in &mut self.local_state {
            if let Some(deb) = &st.debounced {
                if now >= deb.deadline {
                    ready.push((id.clone(), deb.pending_text.clone()));
                    st.debounced = None;
                }
            }
        }
        for (id, text) in ready {
            self.emit_event(&id, pb::UiEventKind::Change, text, 0.0, false);
        }
    }

    fn ensure_node_ids(&mut self, node: &mut pb::UiNode) {
        if node.id.trim().is_empty() {
            self.seq += 1;
            node.id = format!("_anon-{}", self.seq);
        }
        if let Some(kind) = &mut node.kind {
            visit_children_mut(kind, &mut |ch| self.ensure_node_ids(ch));
        }
    }

    fn preserve_local_text_inputs(&self, node: &mut pb::UiNode) {
        if let Some(st) = self.local_state.get(&node.id) {
            if st.focused {
                if let Some(pb::ui_node::Kind::TextInput(inp)) = &mut node.kind {
                    if !inp.force_value {
                        if let Some(existing) = self.nodes.get(&node.id) {
                            if let Some(pb::ui_node::Kind::TextInput(prev)) = &existing.kind {
                                inp.value = prev.value.clone();
                            }
                        }
                    }
                }
            }
            if let Some(sel_tab) = &st.selected_tab_id {
                if let Some(pb::ui_node::Kind::Tabs(tabs)) = &mut node.kind {
                    if tabs.tabs.iter().any(|t| &t.id == sel_tab) {
                        tabs.selected_id = sel_tab.clone();
                    }
                }
            }
        }
        if let Some(kind) = &mut node.kind {
            visit_children_mut(kind, &mut |ch| self.preserve_local_text_inputs(ch));
        }
    }

    fn rebuild_index(&mut self) {
        self.nodes.clear();
        if let Some(root) = &self.root {
            index_subtree(root, &mut self.nodes);
        }
    }

    fn apply_set_props(&mut self, sp: pb::SetPropsOp) {
        let target_id = sp.target_id.clone();
        let focused = self.local_state.get(&target_id).is_some_and(|s| s.focused);
        let dragging = self.local_state.get(&target_id).is_some_and(|s| s.dragging);

        let mut applied = false;
        if let Some(root) = &mut self.root {
            applied = mutate_node_by_id(root, &target_id, &mut |node| {
                if let Some(hidden) = sp.hidden {
                    node.hidden = hidden;
                }
                let Some(kind) = &mut node.kind else {
                    return;
                };
                match kind {
                    pb::ui_node::Kind::Text(t) => {
                        if let Some(txt) = &sp.text {
                            t.text = txt.clone();
                        }
                        if let Some(tone) = sp.tone {
                            t.tone = tone;
                        }
                    }
                    pb::ui_node::Kind::Markdown(m) => {
                        if let Some(txt) = &sp.text {
                            m.markdown = txt.clone();
                        }
                    }
                    pb::ui_node::Kind::Badge(b) => {
                        if let Some(txt) = &sp.text {
                            b.text = txt.clone();
                        }
                        if let Some(tone) = sp.tone {
                            b.tone = tone;
                        }
                    }
                    pb::ui_node::Kind::Button(b) => {
                        if let Some(lbl) = &sp.label {
                            b.label = lbl.clone();
                        }
                        if let Some(icon) = &sp.icon_name {
                            b.icon_name = icon.clone();
                        }
                        if let Some(imp) = sp.importance {
                            b.importance = imp;
                        }
                        if let Some(tip) = &sp.tooltip {
                            b.tooltip = tip.clone();
                        }
                        if let Some(dis) = sp.disabled {
                            b.disabled = dis;
                        }
                    }
                    pb::ui_node::Kind::TextInput(i) => {
                        if let Some(val) = &sp.value {
                            if !focused || sp.force_value {
                                i.value = val.clone();
                            }
                        }
                        if let Some(dis) = sp.disabled {
                            i.disabled = dis;
                        }
                    }
                    pb::ui_node::Kind::Checkbox(c) => {
                        if let Some(lbl) = &sp.label {
                            c.label = lbl.clone();
                        }
                        if let Some(bv) = sp.bool_value {
                            c.checked = bv;
                        }
                        if let Some(dis) = sp.disabled {
                            c.disabled = dis;
                        }
                    }
                    pb::ui_node::Kind::Select(s) => {
                        if sp.replace_options {
                            s.options = sp.options.clone();
                        }
                        if let Some(val) = &sp.value {
                            s.selected = val.clone();
                        }
                        if let Some(dis) = sp.disabled {
                            s.disabled = dis;
                        }
                    }
                    pb::ui_node::Kind::Slider(s) => {
                        if let Some(num) = sp.number_value {
                            if !dragging {
                                let max_v = if s.max > s.min { s.max } else { s.min + 100.0 };
                                s.value = num.clamp(s.min, max_v);
                            }
                        }
                        if let Some(dis) = sp.disabled {
                            s.disabled = dis;
                        }
                    }
                    pb::ui_node::Kind::Progress(p) => {
                        if let Some(num) = sp.number_value {
                            p.value = num.clamp(0.0, 1.0);
                        }
                    }
                    pb::ui_node::Kind::Meter(m) => {
                        if let Some(num) = sp.number_value {
                            m.value = num.clamp(0.0, 1.0);
                        }
                        if let Some(lbl) = &sp.label {
                            m.label = lbl.clone();
                        }
                        if let Some(tone) = sp.tone {
                            m.tone = tone;
                        }
                    }
                    pb::ui_node::Kind::Image(im) => {
                        if let Some(url) = &sp.image_url {
                            im.url = url.clone();
                            im.data.clear();
                        }
                        if let Some(icon) = &sp.icon_name {
                            im.icon_name = icon.clone();
                        }
                    }
                    pb::ui_node::Kind::Tabs(t) => {
                        if let Some(tab_id) = &sp.selected_tab_id {
                            t.selected_id = tab_id.clone();
                            self.local_state
                                .entry(target_id.clone())
                                .or_default()
                                .selected_tab_id = Some(tab_id.clone());
                        }
                    }
                    _ => {}
                }
            });
        }
        if applied {
            self.rebuild_index();
        }
    }

    fn apply_replace_subtree(&mut self, op: pb::ReplaceSubtreeOp) {
        let Some(mut new_node) = op.node else {
            return;
        };
        self.ensure_node_ids(&mut new_node);
        let replaced = if let Some(root) = &mut self.root {
            if root.id == op.target_id {
                *root = new_node;
                true
            } else {
                replace_child_by_id(root, &op.target_id, &mut Some(new_node))
            }
        } else {
            false
        };
        if replaced {
            self.inline_textures
                .retain(|(nid, _), _| nid != &op.target_id);
            self.rebuild_index();
        }
    }

    fn apply_insert_child(&mut self, op: pb::InsertChildOp) {
        let Some(mut new_child) = op.node else {
            return;
        };
        self.ensure_node_ids(&mut new_child);
        let mut inserted = false;
        if let Some(root) = &mut self.root {
            inserted = mutate_node_by_id(root, &op.parent_id, &mut |parent| {
                let Some(kind) = &mut parent.kind else {
                    return;
                };
                let children = match kind {
                    pb::ui_node::Kind::Vbox(v) => &mut v.children,
                    pb::ui_node::Kind::Hbox(h) => &mut h.children,
                    pb::ui_node::Kind::Grid(g) => &mut g.children,
                    _ => return,
                };
                let idx = if op.index < 0 || (op.index as usize) >= children.len() {
                    children.len()
                } else {
                    op.index as usize
                };
                children.insert(idx, new_child.clone());
            });
        }
        if inserted {
            self.rebuild_index();
        }
    }

    fn apply_remove_child(&mut self, op: pb::RemoveChildOp) {
        let removed = if let Some(root) = &mut self.root {
            remove_child_by_id(root, &op.target_id)
        } else {
            false
        };
        if removed {
            self.local_state.remove(&op.target_id);
            self.inline_textures
                .retain(|(nid, _), _| nid != &op.target_id);
            self.rebuild_index();
        }
    }

    fn handle_save_file(&mut self, sf: pb::SaveFileOp, ui_ctx: Option<&mut UiContext>) {
        if sf.data.is_empty() {
            return;
        }
        let default_name = sanitize_plugin_export_filename(&sf.default_filename);
        let Some(ctx) = ui_ctx else {
            return;
        };
        let ext = Path::new(&default_name)
            .extension()
            .and_then(|e| e.to_str())
            .filter(|s| !s.is_empty());
        let exts: Vec<&str> = ext.into_iter().collect();
        let Some(target) = ctx
            .dialogs
            .save_file("Save Plugin Export", &default_name, &exts)
        else {
            return;
        };
        match std::fs::write(&target, &sf.data) {
            Ok(()) => {
                let name = target
                    .file_name()
                    .and_then(|s| s.to_str())
                    .unwrap_or(&default_name);
                let msg = format!("Saved {name}");
                if let Some(cb) = &self.cb.on_toast {
                    cb(msg.clone(), pb::SemanticTone::ToneSuccess);
                }
                ctx.toast_success(msg);
            }
            Err(err) => {
                let msg = format!("Save failed: {err}");
                if let Some(cb) = &self.cb.on_toast {
                    cb(msg.clone(), pb::SemanticTone::ToneDanger);
                }
                ctx.toast_error(msg);
            }
        }
    }

    fn render_node(
        &mut self,
        ui: &mut Ui,
        ctx: &mut UiContext,
        node: &mut pb::UiNode,
        events: &mut Vec<pb::UiEvent>,
        dirty_index: &mut bool,
    ) {
        if node.hidden {
            return;
        }
        let id = node.id.clone();
        let Some(kind) = &mut node.kind else {
            return;
        };

        match kind {
            pb::ui_node::Kind::Vbox(v) => {
                ui.vertical(|ui| {
                    for ch in &mut v.children {
                        self.render_node(ui, ctx, ch, events, dirty_index);
                    }
                });
            }
            pb::ui_node::Kind::Hbox(h) => {
                if let Some(spacer_pos) = h
                    .children
                    .iter()
                    .position(|c| !c.hidden && matches!(c.kind, Some(pb::ui_node::Kind::Spacer(_))))
                {
                    let (left_slice, rest) = h.children.split_at_mut(spacer_pos);
                    let right_slice = &mut rest[1..];
                    let est_right_w = self
                        .local_state
                        .get(&id)
                        .and_then(|s| s.measured_right_w)
                        .unwrap_or(0.0);
                    let mut actual_right_w: Option<f32> = None;

                    ui.horizontal(|ui| {
                        for ch in left_slice.iter_mut() {
                            self.render_node(ui, ctx, ch, events, dirty_index);
                        }
                        if !right_slice.is_empty() {
                            let spacing = ui.spacing().item_spacing.x;
                            let gap = if est_right_w > 0.0 {
                                (ui.available_width() - est_right_w - spacing).max(8.0)
                            } else {
                                8.0
                            };
                            ui.add_space(gap);
                            let resp = ui.horizontal(|ui| {
                                for ch in right_slice.iter_mut() {
                                    self.render_node(ui, ctx, ch, events, dirty_index);
                                }
                            });
                            actual_right_w = Some(resp.response.rect.width());
                        }
                    });
                    if let Some(w) = actual_right_w {
                        if (w - est_right_w).abs() > 1.0 {
                            self.local_state.entry(id).or_default().measured_right_w = Some(w);
                            ui.ctx().request_repaint();
                        }
                    }
                } else {
                    ui.horizontal(|ui| {
                        for ch in &mut h.children {
                            self.render_node(ui, ctx, ch, events, dirty_index);
                        }
                    });
                }
            }
            pb::ui_node::Kind::Border(b) => {
                self.render_border(ui, ctx, &id, b, events, dirty_index);
            }
            pb::ui_node::Kind::Split(s) => {
                let is_vertical =
                    pb::Orientation::try_from(s.orientation) == Ok(pb::Orientation::Vertical);
                if is_vertical {
                    ui.vertical(|ui| {
                        if let Some(lead) = s.leading.as_deref_mut() {
                            self.render_node(ui, ctx, lead, events, dirty_index);
                        }
                        subtle_divider(ui);
                        if let Some(trail) = s.trailing.as_deref_mut() {
                            self.render_node(ui, ctx, trail, events, dirty_index);
                        }
                    });
                } else {
                    ui.columns(2, |cols| {
                        if let Some(lead) = s.leading.as_deref_mut() {
                            self.render_node(&mut cols[0], ctx, lead, events, dirty_index);
                        }
                        if let Some(trail) = s.trailing.as_deref_mut() {
                            self.render_node(&mut cols[1], ctx, trail, events, dirty_index);
                        }
                    });
                }
            }
            pb::ui_node::Kind::Tabs(t) => {
                let view_id = self.view_id.clone();
                let st = self.local_state.entry(id.clone()).or_default();
                let mut selected = st
                    .selected_tab_id
                    .clone()
                    .unwrap_or_else(|| t.selected_id.clone());
                if selected.is_empty() || !t.tabs.iter().any(|ti| ti.id == selected) {
                    if let Some(first) = t.tabs.first() {
                        selected = first.id.clone();
                    }
                }
                ui.horizontal(|ui| {
                    for ti in &t.tabs {
                        let active = ti.id == selected;
                        let lbl = format_button_label(&ti.icon, &ti.title);
                        let text = if active {
                            RichText::new(lbl).strong().color(COLOR_OBSIDIAN_SLATE)
                        } else {
                            RichText::new(lbl).color(COLOR_CHROME_WHITE)
                        };
                        let btn = egui::Button::new(text)
                            .corner_radius(CornerRadius::same(7))
                            .fill(if active {
                                COLOR_SKY_BLUE
                            } else {
                                Color32::from_rgb(0x1E, 0x29, 0x3B)
                            });
                        if ui.add(btn).clicked() && !active {
                            selected = ti.id.clone();
                            t.selected_id = selected.clone();
                            st.selected_tab_id = Some(selected.clone());
                            *dirty_index = true;
                            events.push(pb::UiEvent {
                                view_id: view_id.clone(),
                                node_id: id.clone(),
                                kind: pb::UiEventKind::TabSelected as i32,
                                string_value: selected.clone(),
                                number_value: 0.0,
                                bool_value: false,
                            });
                        }
                    }
                });
                subtle_divider(ui);
                if let Some(active_tab) = t.tabs.iter_mut().find(|ti| ti.id == selected) {
                    if let Some(content) = active_tab.content.as_mut() {
                        self.render_node(ui, ctx, content, events, dirty_index);
                    }
                }
            }
            pb::ui_node::Kind::Scroll(sc) => {
                let mut area = if sc.horizontal {
                    egui::ScrollArea::horizontal()
                } else {
                    egui::ScrollArea::vertical()
                }
                .id_salt(("plugin_ui_scroll", &self.view_id, &id))
                .auto_shrink([false, false]);
                let avail_h = ui.available_height();
                let avail_w = ui.available_width();
                if sc.horizontal {
                    if avail_w.is_finite() && avail_w > 0.0 {
                        area = area.max_width(avail_w);
                    } else if sc.min_width > 0.0 {
                        area = area.min_scrolled_width(sc.min_width);
                    }
                } else {
                    if avail_w.is_finite() && avail_w > 0.0 {
                        area = area.max_width(avail_w);
                    }
                    if avail_h.is_finite() && avail_h > 0.0 {
                        area = area.max_height(avail_h);
                    } else if sc.min_height > 0.0 {
                        area = area.min_scrolled_height(sc.min_height);
                    }
                }
                area.show(ui, |ui| {
                    if !sc.horizontal && avail_w.is_finite() && avail_w > 0.0 {
                        ui.set_max_width(avail_w);
                    }
                    if let Some(content) = sc.content.as_deref_mut() {
                        self.render_node(ui, ctx, content, events, dirty_index);
                    }
                });
            }
            pb::ui_node::Kind::Grid(g) => {
                let cols = g.columns.max(1) as usize;
                egui::Grid::new(("plugin_ui_grid", &self.view_id, &id))
                    .num_columns(cols)
                    .striped(true)
                    .spacing(Vec2::new(10.0, 6.0))
                    .show(ui, |ui| {
                        for (idx, ch) in g.children.iter_mut().enumerate() {
                            self.render_node(ui, ctx, ch, events, dirty_index);
                            if (idx + 1) % cols == 0 {
                                ui.end_row();
                            }
                        }
                    });
            }
            pb::ui_node::Kind::Card(c) => {
                section_card(ui, &c.title, &c.subtitle, |ui| {
                    if let Some(content) = c.content.as_deref_mut() {
                        self.render_node(ui, ctx, content, events, dirty_index);
                    }
                });
            }
            pb::ui_node::Kind::Padded(p) => {
                Frame::NONE.inner_margin(Margin::same(8)).show(ui, |ui| {
                    if let Some(content) = p.content.as_deref_mut() {
                        self.render_node(ui, ctx, content, events, dirty_index);
                    }
                });
            }
            pb::ui_node::Kind::Spacer(_) => {
                ui.add_space(8.0);
            }
            pb::ui_node::Kind::Separator(_) => {
                subtle_divider(ui);
            }
            pb::ui_node::Kind::Text(t) => {
                let tone =
                    pb::SemanticTone::try_from(t.tone).unwrap_or(pb::SemanticTone::ToneDefault);
                let mut rt = RichText::new(&t.text).color(tone_color(tone));
                if t.size > 0.0 {
                    rt = rt.size(t.size);
                }
                if t.bold {
                    rt = rt.strong();
                }
                if t.italic {
                    rt = rt.italics();
                }
                if t.monospace {
                    rt = rt.monospace();
                }
                let mut label = egui::Label::new(rt);
                if t.truncate {
                    label = label.truncate();
                } else if t.wrap {
                    label = label.wrap();
                }
                match pb::TextAlign::try_from(t.align).unwrap_or(pb::TextAlign::Leading) {
                    pb::TextAlign::Center => {
                        ui.with_layout(Layout::top_down(Align::Center), |ui| {
                            ui.add(label);
                        });
                    }
                    pb::TextAlign::Trailing => {
                        ui.with_layout(Layout::top_down(Align::Max), |ui| {
                            ui.add(label);
                        });
                    }
                    _ => {
                        ui.add(label);
                    }
                }
            }
            pb::ui_node::Kind::Badge(b) => {
                let tone =
                    pb::SemanticTone::try_from(b.tone).unwrap_or(pb::SemanticTone::ToneDefault);
                badge_pill(ui, &b.text, tone_to_badge(tone));
            }
            pb::ui_node::Kind::Image(im) => {
                let desired = Vec2::new(
                    if im.width > 0.0 { im.width } else { 64.0 },
                    if im.height > 0.0 { im.height } else { 64.0 },
                );
                let tex = if !im.data.is_empty() {
                    let mut hasher = std::collections::hash_map::DefaultHasher::new();
                    im.data.hash(&mut hasher);
                    let data_hash = hasher.finish();
                    let cache_key = (id.clone(), data_hash);
                    if let Some(existing) = self.inline_textures.get(&cache_key) {
                        Some(existing.clone())
                    } else if let Ok(decoded) = decode_image_bytes(&im.data) {
                        self.inline_textures.retain(|(nid, _), _| nid != &id);
                        let handle = ui.ctx().load_texture(
                            format!("plugin_ui_inline:{id}:{data_hash:x}"),
                            decoded.first_frame().clone(),
                            TextureOptions::LINEAR,
                        );
                        self.inline_textures.insert(cache_key, handle.clone());
                        Some(handle)
                    } else {
                        None
                    }
                } else if !im.url.trim().is_empty() {
                    let allowed =
                        !self.cb.enforce_hosts || is_url_allowed(&im.url, &self.cb.allowed_hosts);
                    if allowed {
                        let cache = self
                            .custom_image_cache
                            .as_ref()
                            .unwrap_or(&ctx.media.plugins);
                        cache.get_or_fetch_texture(ui.ctx(), &ctx.rt, &im.url)
                    } else {
                        None
                    }
                } else {
                    None
                };

                if let Some(handle) = tex {
                    ui.add(
                        egui::Image::new(&handle)
                            .max_size(desired)
                            .fit_to_exact_size(desired),
                    );
                } else {
                    Frame::NONE
                        .fill(Color32::from_rgb(0x1E, 0x29, 0x3B))
                        .corner_radius(CornerRadius::same(6))
                        .show(ui, |ui| {
                            let (rect, _) = ui.allocate_exact_size(desired, egui::Sense::hover());
                            let (text, font) = if let Some(glyph) = plugin_icon_glyph(&im.icon_name)
                            {
                                (glyph, egui::FontId::proportional(15.0))
                            } else if !im.icon_name.is_empty() {
                                (im.icon_name.as_str(), egui::FontId::monospace(10.0))
                            } else {
                                ("▣", egui::FontId::proportional(14.0))
                            };
                            ui.painter().text(
                                rect.center(),
                                egui::Align2::CENTER_CENTER,
                                text,
                                font,
                                COLOR_DISABLED_SLATE,
                            );
                        });
                }
            }
            pb::ui_node::Kind::Progress(p) => {
                if p.indeterminate {
                    ui.spinner();
                } else {
                    let val = p.value.clamp(0.0, 1.0) as f32;
                    let w = ui.available_width().max(80.0);
                    ui.allocate_ui_with_layout(
                        Vec2::new(w, 22.0),
                        Layout::left_to_right(Align::Center),
                        |ui| {
                            ui.add(
                                egui::ProgressBar::new(val)
                                    .desired_width(w)
                                    .desired_height(10.0)
                                    .fill(COLOR_SKY_BLUE),
                            );
                        },
                    );
                }
            }
            pb::ui_node::Kind::Meter(m) => {
                let val = m.value.clamp(0.0, 1.0) as f32;
                let tone =
                    pb::SemanticTone::try_from(m.tone).unwrap_or(pb::SemanticTone::ToneAccent);
                let mut bar = egui::ProgressBar::new(val).fill(tone_color(tone));
                if !m.label.trim().is_empty() {
                    bar = bar.text(m.label.clone());
                }
                ui.add(bar);
            }
            pb::ui_node::Kind::Markdown(m) => {
                // Lightweight clean Obsidian markdown rendering without external markdown crate.
                for line in m.markdown.lines() {
                    let trimmed = line.trim();
                    if let Some(h1) = trimmed.strip_prefix("# ") {
                        ui.label(
                            RichText::new(h1)
                                .size(18.0)
                                .strong()
                                .color(COLOR_CHROME_WHITE),
                        );
                    } else if let Some(h2) = trimmed.strip_prefix("## ") {
                        ui.label(RichText::new(h2).size(15.0).strong().color(COLOR_SKY_BLUE));
                    } else if let Some(li) = trimmed.strip_prefix("- ") {
                        ui.label(RichText::new(format!("• {li}")).color(COLOR_SLATE_MUTED));
                    } else {
                        ui.label(RichText::new(line).color(COLOR_SLATE_MUTED));
                    }
                }
            }
            pb::ui_node::Kind::EmptyState(es) => {
                empty_state(ui, &es.title, &es.subtitle);
                if !es.action_label.trim().is_empty() {
                    let act_id = if es.action_id.trim().is_empty() {
                        id.clone()
                    } else {
                        es.action_id.clone()
                    };
                    if primary_button(ui, &es.action_label).clicked() {
                        events.push(self.make_event(
                            &act_id,
                            pb::UiEventKind::Click,
                            String::new(),
                            0.0,
                            false,
                        ));
                    }
                }
            }
            pb::ui_node::Kind::Button(b) => {
                let imp = pb::ButtonImportance::try_from(b.importance)
                    .unwrap_or(pb::ButtonImportance::Medium);
                let icon_only = b.label.trim().is_empty();
                let disp = format_button_label(&b.icon_name, &b.label);
                let resp = ui
                    .add_enabled_ui(!b.disabled, |ui| match imp {
                        pb::ButtonImportance::High => primary_button(ui, &disp),
                        pb::ButtonImportance::Danger => danger_button(ui, &disp, false),
                        pb::ButtonImportance::Warning => ui.add(
                            egui::Button::new(
                                RichText::new(&disp)
                                    .strong()
                                    .color(Color32::from_rgb(0x0F, 0x17, 0x2A)),
                            )
                            .fill(COLOR_WARNING_AMBER),
                        ),
                        pb::ButtonImportance::Low => {
                            let mut btn = egui::Button::new(&disp).small();
                            if icon_only {
                                btn = btn.min_size(Vec2::new(26.0, 22.0));
                            }
                            ui.add(btn)
                        }
                        _ => {
                            let mut btn = egui::Button::new(&disp);
                            if icon_only {
                                btn = btn.min_size(Vec2::new(28.0, 24.0));
                            }
                            ui.add(btn)
                        }
                    })
                    .inner;
                let resp = if !b.tooltip.is_empty() {
                    resp.on_hover_text(&b.tooltip)
                } else {
                    resp
                };
                if resp.clicked() {
                    events.push(self.make_event(
                        &id,
                        pb::UiEventKind::Click,
                        String::new(),
                        0.0,
                        false,
                    ));
                }
            }
            pb::ui_node::Kind::TextInput(inp) => {
                let mut val = inp.value.clone();
                let resp = ui
                    .add_enabled_ui(!inp.disabled, |ui| {
                        let te = if inp.multiline {
                            egui::TextEdit::multiline(&mut val).desired_rows(4)
                        } else {
                            egui::TextEdit::singleline(&mut val)
                        };
                        ui.add(
                            te.password(inp.password)
                                .hint_text(&inp.placeholder)
                                .desired_width(ui.available_width().max(80.0)),
                        )
                    })
                    .inner;

                let view_id = self.view_id.clone();
                let st = self.local_state.entry(id.clone()).or_default();
                st.focused = resp.has_focus();

                if resp.changed() {
                    inp.value = val.clone();
                    *dirty_index = true;
                    if inp.debounce_ms == 0 {
                        events.push(pb::UiEvent {
                            view_id: view_id.clone(),
                            node_id: id.clone(),
                            kind: pb::UiEventKind::Change as i32,
                            string_value: val.clone(),
                            number_value: 0.0,
                            bool_value: false,
                        });
                    } else {
                        st.debounced = Some(DebouncedText {
                            pending_text: val.clone(),
                            deadline: Instant::now()
                                + Duration::from_millis(inp.debounce_ms as u64),
                        });
                    }
                }
                if resp.lost_focus() {
                    if let Some(deb) = st.debounced.take() {
                        events.push(pb::UiEvent {
                            view_id: view_id.clone(),
                            node_id: id.clone(),
                            kind: pb::UiEventKind::Change as i32,
                            string_value: deb.pending_text,
                            number_value: 0.0,
                            bool_value: false,
                        });
                    }
                    if !inp.multiline && ui.input(|i| i.key_pressed(egui::Key::Enter)) {
                        events.push(pb::UiEvent {
                            view_id,
                            node_id: id,
                            kind: pb::UiEventKind::Submit as i32,
                            string_value: val,
                            number_value: 0.0,
                            bool_value: false,
                        });
                    }
                }
            }
            pb::ui_node::Kind::Checkbox(c) => {
                let mut checked = c.checked;
                let resp = ui
                    .add_enabled_ui(!c.disabled, |ui| ui.checkbox(&mut checked, &c.label))
                    .inner;
                if resp.changed() {
                    c.checked = checked;
                    *dirty_index = true;
                    events.push(self.make_event(
                        &id,
                        pb::UiEventKind::Change,
                        String::new(),
                        0.0,
                        checked,
                    ));
                }
            }
            pb::ui_node::Kind::Select(s) => {
                let mut selected = s.selected.clone();
                let display = if selected.is_empty() {
                    if s.placeholder.is_empty() {
                        "Select…".to_string()
                    } else {
                        s.placeholder.clone()
                    }
                } else {
                    selected.clone()
                };
                ui.add_enabled_ui(!s.disabled, |ui| {
                    let combo_w = ui.available_width().clamp(120.0, 600.0);
                    egui::ComboBox::from_id_salt(("plugin_ui_select", &self.view_id, &id))
                        .selected_text(display)
                        .width(combo_w)
                        .show_ui(ui, |ui| {
                            for opt in &s.options {
                                if ui
                                    .selectable_value(&mut selected, opt.clone(), opt)
                                    .clicked()
                                {
                                    s.selected = selected.clone();
                                    *dirty_index = true;
                                    events.push(self.make_event(
                                        &id,
                                        pb::UiEventKind::Change,
                                        selected.clone(),
                                        0.0,
                                        false,
                                    ));
                                }
                            }
                        });
                });
            }
            pb::ui_node::Kind::Slider(s) => {
                let min_v = s.min;
                let max_v = if s.max > s.min { s.max } else { s.min + 100.0 };
                let mut val = s.value.clamp(min_v, max_v);
                let mut slider = egui::Slider::new(&mut val, min_v..=max_v).show_value(false);
                if s.step > 0.0 {
                    slider = slider.step_by(s.step);
                }
                let slider_w = if ui.layout().main_dir().is_horizontal() {
                    96.0
                } else {
                    180.0
                };
                let resp = ui
                    .add_enabled_ui(!s.disabled, |ui| {
                        ui.spacing_mut().slider_width = slider_w;
                        ui.add(slider)
                    })
                    .inner;
                let view_id = self.view_id.clone();
                let st = self.local_state.entry(id.clone()).or_default();
                if resp.drag_started() {
                    st.dragging = true;
                }
                if resp.changed() {
                    s.value = val;
                    *dirty_index = true;
                    events.push(pb::UiEvent {
                        view_id: view_id.clone(),
                        node_id: id.clone(),
                        kind: pb::UiEventKind::Change as i32,
                        string_value: String::new(),
                        number_value: val,
                        bool_value: false,
                    });
                }
                if resp.drag_stopped() {
                    st.dragging = false;
                    events.push(pb::UiEvent {
                        view_id,
                        node_id: id,
                        kind: pb::UiEventKind::ChangeEnded as i32,
                        string_value: String::new(),
                        number_value: val,
                        bool_value: false,
                    });
                }
            }
            pb::ui_node::Kind::VirtualList(vl) => {
                let mut area = egui::ScrollArea::vertical()
                    .id_salt(("plugin_ui_vlist", &self.view_id, &id))
                    .auto_shrink([false, false]);
                let avail_w = ui.available_width();
                if avail_w.is_finite() && avail_w > 0.0 {
                    area = area.max_width(avail_w);
                }
                let max_h = if vl.min_height > 0.0 {
                    vl.min_height.max(120.0)
                } else {
                    ui.available_height().max(180.0)
                };
                area = area.max_height(max_h);
                let row_count = vl.rows.len();
                if row_count <= 200 {
                    area.show(ui, |ui| {
                        if avail_w.is_finite() && avail_w > 0.0 {
                            ui.set_max_width(avail_w);
                        }
                        for row in &mut vl.rows {
                            if let Some(content) = row.content.as_mut() {
                                row_card(ui, |ui| {
                                    self.render_node(ui, ctx, content, events, dirty_index);
                                });
                                ui.add_space(4.0);
                            }
                        }
                    });
                } else {
                    area.show_rows(ui, 56.0, row_count, |ui, range| {
                        if avail_w.is_finite() && avail_w > 0.0 {
                            ui.set_max_width(avail_w);
                        }
                        for idx in range {
                            if let Some(row) = vl.rows.get_mut(idx) {
                                if let Some(content) = row.content.as_mut() {
                                    row_card(ui, |ui| {
                                        self.render_node(ui, ctx, content, events, dirty_index);
                                    });
                                }
                            }
                        }
                    });
                }
            }
        }
    }

    fn render_border(
        &mut self,
        ui: &mut Ui,
        ctx: &mut UiContext,
        id: &str,
        b: &mut pb::BorderNode,
        events: &mut Vec<pb::UiEvent>,
        dirty_index: &mut bool,
    ) {
        let has_finite_avail_h = ui.available_height().is_finite() && ui.available_height() > 120.0;
        if b.bottom.is_some() && has_finite_avail_h {
            if let Some(top) = b.top.as_deref_mut() {
                egui::Panel::top(("plugin_ui_border_top", &self.view_id, id))
                    .frame(Frame::NONE)
                    .show_separator_line(false)
                    .show(ui, |ui| {
                        self.render_node(ui, ctx, top, events, dirty_index);
                    });
            }
            if let Some(bottom) = b.bottom.as_deref_mut() {
                egui::Panel::bottom(("plugin_ui_border_bottom", &self.view_id, id))
                    .frame(Frame::NONE)
                    .show_separator_line(false)
                    .show(ui, |ui| {
                        self.render_node(ui, ctx, bottom, events, dirty_index);
                    });
            }
            egui::CentralPanel::default()
                .frame(Frame::NONE)
                .show(ui, |ui| {
                    self.render_border_middle(
                        ui,
                        ctx,
                        id,
                        b.left.as_deref_mut(),
                        b.center.as_deref_mut(),
                        b.right.as_deref_mut(),
                        events,
                        dirty_index,
                    );
                });
        } else {
            ui.vertical(|ui| {
                if let Some(top) = b.top.as_deref_mut() {
                    self.render_node(ui, ctx, top, events, dirty_index);
                }
                self.render_border_middle(
                    ui,
                    ctx,
                    id,
                    b.left.as_deref_mut(),
                    b.center.as_deref_mut(),
                    b.right.as_deref_mut(),
                    events,
                    dirty_index,
                );
                if let Some(bottom) = b.bottom.as_deref_mut() {
                    self.render_node(ui, ctx, bottom, events, dirty_index);
                }
            });
        }
    }

    #[allow(clippy::too_many_arguments)]
    fn render_border_middle(
        &mut self,
        ui: &mut Ui,
        ctx: &mut UiContext,
        id: &str,
        left: Option<&mut pb::UiNode>,
        center: Option<&mut pb::UiNode>,
        right: Option<&mut pb::UiNode>,
        events: &mut Vec<pb::UiEvent>,
        dirty_index: &mut bool,
    ) {
        if left.is_none() && right.is_none() {
            if let Some(center) = center {
                self.render_node(ui, ctx, center, events, dirty_index);
            }
            return;
        }
        let est_right_w = self
            .local_state
            .get(id)
            .and_then(|s| s.measured_right_w)
            .unwrap_or(0.0);
        let mut actual_right_w: Option<f32> = None;
        let row_avail_w = ui.available_width().max(40.0);

        ui.allocate_ui_with_layout(
            Vec2::new(row_avail_w, 0.0),
            Layout::left_to_right(Align::Min),
            |ui| {
                let mut row_h = 26.0_f32;
                if let Some(left) = left {
                    let l_resp = ui.vertical(|ui| {
                        self.render_node(ui, ctx, left, events, dirty_index);
                    });
                    row_h = row_h.max(l_resp.response.rect.height());
                }
                let rem_w = ui.available_width().max(0.0);
                let spacing = ui.spacing().item_spacing.x;
                match (center, right) {
                    (Some(center), Some(right)) => {
                        let center_w = if est_right_w > 0.0 {
                            (rem_w - est_right_w - spacing).max(0.0)
                        } else {
                            (rem_w * 0.35)
                                .clamp(40.0, 240.0)
                                .min((rem_w - spacing).max(0.0))
                        };
                        if center_w >= 1.0 {
                            let c_resp = ui.allocate_ui_with_layout(
                                Vec2::new(center_w, 0.0),
                                Layout::top_down(Align::Min),
                                |ui| {
                                    ui.set_min_width(center_w);
                                    ui.set_max_width(center_w);
                                    // Clip horizontally to [left..right] only; never clamp height to 0.
                                    let cur_clip = ui.clip_rect();
                                    let max_r = ui.max_rect();
                                    ui.set_clip_rect(egui::Rect::from_min_max(
                                        egui::pos2(
                                            max_r.left().max(cur_clip.left()),
                                            cur_clip.top(),
                                        ),
                                        egui::pos2(
                                            max_r.right().min(cur_clip.right()),
                                            cur_clip.bottom(),
                                        ),
                                    ));
                                    self.render_node(ui, ctx, center, events, dirty_index);
                                },
                            );
                            row_h = row_h.max(c_resp.response.rect.height());
                        }
                        let resp = ui.allocate_ui_with_layout(
                            Vec2::new(0.0, row_h),
                            Layout::left_to_right(Align::Center),
                            |ui| {
                                self.render_node(ui, ctx, right, events, dirty_index);
                            },
                        );
                        actual_right_w = Some(resp.response.rect.width());
                    }
                    (None, Some(right)) => {
                        let gap = if est_right_w > 0.0 {
                            (rem_w - est_right_w - spacing).max(0.0)
                        } else {
                            8.0
                        };
                        ui.add_space(gap);
                        let resp = ui.allocate_ui_with_layout(
                            Vec2::new(0.0, row_h),
                            Layout::left_to_right(Align::Center),
                            |ui| {
                                self.render_node(ui, ctx, right, events, dirty_index);
                            },
                        );
                        actual_right_w = Some(resp.response.rect.width());
                    }
                    (Some(center), None) => {
                        if rem_w >= 1.0 {
                            ui.allocate_ui_with_layout(
                                Vec2::new(rem_w, 0.0),
                                Layout::top_down(Align::Min),
                                |ui| {
                                    ui.set_min_width(rem_w);
                                    ui.set_max_width(rem_w);
                                    let cur_clip = ui.clip_rect();
                                    let max_r = ui.max_rect();
                                    ui.set_clip_rect(egui::Rect::from_min_max(
                                        egui::pos2(
                                            max_r.left().max(cur_clip.left()),
                                            cur_clip.top(),
                                        ),
                                        egui::pos2(
                                            max_r.right().min(cur_clip.right()),
                                            cur_clip.bottom(),
                                        ),
                                    ));
                                    self.render_node(ui, ctx, center, events, dirty_index);
                                },
                            );
                        }
                    }
                    (None, None) => {}
                }
            },
        );

        if let Some(w) = actual_right_w {
            if (w - est_right_w).abs() > 1.0 {
                self.local_state
                    .entry(id.to_string())
                    .or_default()
                    .measured_right_w = Some(w);
                ui.ctx().request_repaint();
            }
        }
    }

    fn make_event(
        &self,
        node_id: &str,
        kind: pb::UiEventKind,
        string_value: String,
        number_value: f64,
        bool_value: bool,
    ) -> pb::UiEvent {
        pb::UiEvent {
            view_id: self.view_id.clone(),
            node_id: node_id.to_string(),
            kind: kind as i32,
            string_value,
            number_value,
            bool_value,
        }
    }

    fn emit_event(
        &self,
        node_id: &str,
        kind: pb::UiEventKind,
        string_value: String,
        number_value: f64,
        bool_value: bool,
    ) {
        self.emit_raw_event(self.make_event(node_id, kind, string_value, number_value, bool_value));
    }

    fn emit_raw_event(&self, ev: pb::UiEvent) {
        if let Some(sink) = &self.cb.on_ui_event {
            sink(ev);
        }
    }
}

/// Maps plugin SDK icon names to clean BMP symbols universally supported across OS fonts.
pub(crate) fn plugin_icon_glyph(name: &str) -> Option<&'static str> {
    match name.trim().to_ascii_lowercase().as_str() {
        "play" => Some("▶"),
        "pause" => Some("‖"),
        "stop" => Some("■"),
        "skip" | "next" => Some("»"),
        "prev" | "previous" => Some("«"),
        "volume" | "music" | "audio" => Some("♪"),
        "mute" => Some("✕"),
        "up" => Some("▲"),
        "down" => Some("▼"),
        "add" | "plus" => Some("+"),
        "delete" | "trash" | "remove" | "cancel" | "close" | "clear" => Some("✕"),
        "save" | "star" | "favorite" => Some("★"),
        "check" | "ok" | "approve" => Some("✓"),
        "refresh" | "reload" => Some("↻"),
        "history" => Some("↺"),
        "record" | "live" => Some("●"),
        "settings" | "gear" => Some("⚙"),
        "overlay" | "layout" => Some("▣"),
        "account" | "user" => Some("@"),
        _ => None,
    }
}

fn format_button_label(icon_name: &str, label: &str) -> String {
    let trimmed = label.trim();
    if let Some(glyph) = plugin_icon_glyph(icon_name) {
        if trimmed.is_empty() {
            glyph.to_string()
        } else if trimmed.starts_with(glyph) {
            trimmed.to_string()
        } else {
            format!("{glyph} {trimmed}")
        }
    } else if !trimmed.is_empty() {
        trimmed.to_string()
    } else if !icon_name.trim().is_empty() {
        icon_name.trim().to_string()
    } else {
        "•".to_string()
    }
}

/// Strips directory traversal and OS-illegal filename characters from a plugin export filename.
pub fn sanitize_plugin_export_filename(name: &str) -> String {
    let normalized = name.trim().replace('\\', "/");
    let base = normalized.rsplit('/').next().unwrap_or("");
    let cleaned: String = base
        .chars()
        .filter(|&c| {
            !c.is_control() && !matches!(c, '/' | '\\' | ':' | '*' | '?' | '"' | '<' | '>' | '|')
        })
        .collect();
    let trimmed = cleaned.trim();
    if trimmed.is_empty() || trimmed == "." || trimmed == ".." {
        "export.bin".into()
    } else {
        trimmed.into()
    }
}

fn is_url_allowed(raw: &str, allowed_hosts: &[String]) -> bool {
    let Ok(parsed) = url::Url::parse(raw.trim()) else {
        return false;
    };
    let Some(host) = parsed.host_str() else {
        return false;
    };
    let host_port = match parsed.port() {
        Some(p) => format!("{host}:{p}"),
        None => host.to_string(),
    };
    allowed_hosts.iter().any(|pattern| {
        let pat = pattern.trim().to_ascii_lowercase();
        if pat.is_empty() {
            return false;
        }
        if let Some(prefix) = pat.strip_suffix(":*") {
            return host.eq_ignore_ascii_case(prefix);
        }
        host.eq_ignore_ascii_case(&pat) || host_port.eq_ignore_ascii_case(&pat)
    })
}

fn tone_color(t: pb::SemanticTone) -> Color32 {
    match t {
        pb::SemanticTone::ToneMuted => COLOR_DISABLED_SLATE,
        pb::SemanticTone::ToneAccent => COLOR_SKY_BLUE,
        pb::SemanticTone::ToneSuccess => COLOR_SUCCESS_GREEN,
        pb::SemanticTone::ToneWarning => COLOR_WARNING_AMBER,
        pb::SemanticTone::ToneDanger => COLOR_DANGER_RED,
        pb::SemanticTone::ToneDefault => COLOR_CHROME_WHITE,
    }
}

fn tone_to_badge(t: pb::SemanticTone) -> BadgeTone {
    match t {
        pb::SemanticTone::ToneAccent => BadgeTone::Sky,
        pb::SemanticTone::ToneSuccess => BadgeTone::Emerald,
        pb::SemanticTone::ToneWarning => BadgeTone::Amber,
        pb::SemanticTone::ToneDanger => BadgeTone::Rose,
        _ => BadgeTone::Slate,
    }
}

fn visit_children_mut(kind: &mut pb::ui_node::Kind, f: &mut impl FnMut(&mut pb::UiNode)) {
    match kind {
        pb::ui_node::Kind::Vbox(v) => v.children.iter_mut().for_each(f),
        pb::ui_node::Kind::Hbox(h) => h.children.iter_mut().for_each(f),
        pb::ui_node::Kind::Grid(g) => g.children.iter_mut().for_each(f),
        pb::ui_node::Kind::Border(b) => {
            if let Some(c) = b.top.as_deref_mut() {
                f(c);
            }
            if let Some(c) = b.bottom.as_deref_mut() {
                f(c);
            }
            if let Some(c) = b.left.as_deref_mut() {
                f(c);
            }
            if let Some(c) = b.right.as_deref_mut() {
                f(c);
            }
            if let Some(c) = b.center.as_deref_mut() {
                f(c);
            }
        }
        pb::ui_node::Kind::Split(s) => {
            if let Some(c) = s.leading.as_deref_mut() {
                f(c);
            }
            if let Some(c) = s.trailing.as_deref_mut() {
                f(c);
            }
        }
        pb::ui_node::Kind::Tabs(t) => {
            for ti in &mut t.tabs {
                if let Some(c) = ti.content.as_mut() {
                    f(c);
                }
            }
        }
        pb::ui_node::Kind::Scroll(sc) => {
            if let Some(c) = sc.content.as_deref_mut() {
                f(c);
            }
        }
        pb::ui_node::Kind::Card(c) => {
            if let Some(ch) = c.content.as_deref_mut() {
                f(ch);
            }
        }
        pb::ui_node::Kind::Padded(p) => {
            if let Some(ch) = p.content.as_deref_mut() {
                f(ch);
            }
        }
        pb::ui_node::Kind::VirtualList(vl) => {
            for row in &mut vl.rows {
                if let Some(ch) = row.content.as_mut() {
                    f(ch);
                }
            }
        }
        _ => {}
    }
}

fn index_subtree(node: &pb::UiNode, out: &mut HashMap<String, pb::UiNode>) {
    if !node.id.is_empty() {
        out.insert(node.id.clone(), node.clone());
    }
    if let Some(kind) = &node.kind {
        match kind {
            pb::ui_node::Kind::Vbox(v) => v.children.iter().for_each(|c| index_subtree(c, out)),
            pb::ui_node::Kind::Hbox(h) => h.children.iter().for_each(|c| index_subtree(c, out)),
            pb::ui_node::Kind::Grid(g) => g.children.iter().for_each(|c| index_subtree(c, out)),
            pb::ui_node::Kind::Border(b) => {
                for c in [&b.top, &b.bottom, &b.left, &b.right, &b.center]
                    .into_iter()
                    .flatten()
                {
                    index_subtree(c, out);
                }
            }
            pb::ui_node::Kind::Split(s) => {
                if let Some(c) = &s.leading {
                    index_subtree(c, out);
                }
                if let Some(c) = &s.trailing {
                    index_subtree(c, out);
                }
            }
            pb::ui_node::Kind::Tabs(t) => {
                for ti in &t.tabs {
                    if let Some(c) = &ti.content {
                        index_subtree(c, out);
                    }
                }
            }
            pb::ui_node::Kind::Scroll(sc) => {
                if let Some(c) = &sc.content {
                    index_subtree(c, out);
                }
            }
            pb::ui_node::Kind::Card(c) => {
                if let Some(ch) = &c.content {
                    index_subtree(ch, out);
                }
            }
            pb::ui_node::Kind::Padded(p) => {
                if let Some(ch) = &p.content {
                    index_subtree(ch, out);
                }
            }
            pb::ui_node::Kind::VirtualList(vl) => {
                for row in &vl.rows {
                    if let Some(ch) = &row.content {
                        index_subtree(ch, out);
                    }
                }
            }
            _ => {}
        }
    }
}

fn mutate_node_by_id(
    node: &mut pb::UiNode,
    target_id: &str,
    f: &mut impl FnMut(&mut pb::UiNode),
) -> bool {
    if node.id == target_id {
        f(node);
        return true;
    }
    let mut found = false;
    if let Some(kind) = &mut node.kind {
        visit_children_mut(kind, &mut |ch| {
            if !found && mutate_node_by_id(ch, target_id, f) {
                found = true;
            }
        });
    }
    found
}

fn replace_child_by_id(
    node: &mut pb::UiNode,
    target_id: &str,
    replacement: &mut Option<pb::UiNode>,
) -> bool {
    let Some(kind) = &mut node.kind else {
        return false;
    };
    match kind {
        pb::ui_node::Kind::Vbox(v) => replace_in_vec(&mut v.children, target_id, replacement),
        pb::ui_node::Kind::Hbox(h) => replace_in_vec(&mut h.children, target_id, replacement),
        pb::ui_node::Kind::Grid(g) => replace_in_vec(&mut g.children, target_id, replacement),
        pb::ui_node::Kind::Border(b) => {
            for slot in [
                &mut b.top,
                &mut b.bottom,
                &mut b.left,
                &mut b.right,
                &mut b.center,
            ] {
                if replace_in_opt(slot, target_id, replacement) {
                    return true;
                }
            }
            false
        }
        pb::ui_node::Kind::Split(s) => {
            replace_in_opt(&mut s.leading, target_id, replacement)
                || replace_in_opt(&mut s.trailing, target_id, replacement)
        }
        pb::ui_node::Kind::Tabs(t) => {
            for ti in &mut t.tabs {
                if replace_in_opt_unboxed(&mut ti.content, target_id, replacement) {
                    return true;
                }
            }
            false
        }
        pb::ui_node::Kind::Scroll(sc) => replace_in_opt(&mut sc.content, target_id, replacement),
        pb::ui_node::Kind::Card(c) => replace_in_opt(&mut c.content, target_id, replacement),
        pb::ui_node::Kind::Padded(p) => replace_in_opt(&mut p.content, target_id, replacement),
        _ => false,
    }
}

fn replace_in_vec(
    children: &mut [pb::UiNode],
    target_id: &str,
    replacement: &mut Option<pb::UiNode>,
) -> bool {
    for ch in children.iter_mut() {
        if ch.id == target_id {
            if let Some(new_node) = replacement.take() {
                *ch = new_node;
                return true;
            }
            return false;
        }
        if replace_child_by_id(ch, target_id, replacement) {
            return true;
        }
    }
    false
}

fn replace_in_opt_unboxed(
    slot: &mut Option<pb::UiNode>,
    target_id: &str,
    replacement: &mut Option<pb::UiNode>,
) -> bool {
    let Some(child) = slot.as_mut() else {
        return false;
    };
    if child.id == target_id {
        if let Some(new_node) = replacement.take() {
            *child = new_node;
            return true;
        }
        return false;
    }
    replace_child_by_id(child, target_id, replacement)
}

fn replace_in_opt(
    slot: &mut Option<Box<pb::UiNode>>,
    target_id: &str,
    replacement: &mut Option<pb::UiNode>,
) -> bool {
    let Some(child) = slot.as_deref_mut() else {
        return false;
    };
    if child.id == target_id {
        if let Some(new_node) = replacement.take() {
            *child = new_node;
            return true;
        }
        return false;
    }
    replace_child_by_id(child, target_id, replacement)
}

fn remove_child_by_id(node: &mut pb::UiNode, target_id: &str) -> bool {
    let Some(kind) = &mut node.kind else {
        return false;
    };
    match kind {
        pb::ui_node::Kind::Vbox(v) => remove_in_vec(&mut v.children, target_id),
        pb::ui_node::Kind::Hbox(h) => remove_in_vec(&mut h.children, target_id),
        pb::ui_node::Kind::Grid(g) => remove_in_vec(&mut g.children, target_id),
        pb::ui_node::Kind::Border(b) => {
            for slot in [
                &mut b.top,
                &mut b.bottom,
                &mut b.left,
                &mut b.right,
                &mut b.center,
            ] {
                if remove_in_opt(slot, target_id) {
                    return true;
                }
            }
            false
        }
        pb::ui_node::Kind::Split(s) => {
            remove_in_opt(&mut s.leading, target_id) || remove_in_opt(&mut s.trailing, target_id)
        }
        pb::ui_node::Kind::Tabs(t) => {
            for ti in &mut t.tabs {
                if remove_in_opt_unboxed(&mut ti.content, target_id) {
                    return true;
                }
            }
            false
        }
        pb::ui_node::Kind::Scroll(sc) => remove_in_opt(&mut sc.content, target_id),
        pb::ui_node::Kind::Card(c) => remove_in_opt(&mut c.content, target_id),
        pb::ui_node::Kind::Padded(p) => remove_in_opt(&mut p.content, target_id),
        _ => false,
    }
}

fn remove_in_vec(children: &mut Vec<pb::UiNode>, target_id: &str) -> bool {
    if let Some(idx) = children.iter().position(|c| c.id == target_id) {
        children.remove(idx);
        return true;
    }
    for ch in children.iter_mut() {
        if remove_child_by_id(ch, target_id) {
            return true;
        }
    }
    false
}

fn remove_in_opt_unboxed(slot: &mut Option<pb::UiNode>, target_id: &str) -> bool {
    if slot.as_ref().is_some_and(|c| c.id == target_id) {
        *slot = None;
        return true;
    }
    if let Some(child) = slot.as_mut() {
        return remove_child_by_id(child, target_id);
    }
    false
}

fn remove_in_opt(slot: &mut Option<Box<pb::UiNode>>, target_id: &str) -> bool {
    if slot.as_deref().is_some_and(|c| c.id == target_id) {
        *slot = None;
        return true;
    }
    if let Some(child) = slot.as_deref_mut() {
        return remove_child_by_id(child, target_id);
    }
    false
}
