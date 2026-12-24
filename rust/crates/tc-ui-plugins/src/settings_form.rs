//! Dynamic schema-driven plugin settings form rendering all `SettingFieldType` variants
//! (`string`, `multiline`, `secret`, `number`, `bool`, `select`, `color`, `file`, `hotkey`,
//! `info`, `link`, `button`) and saving through `PluginManager` / `Session::update_config`.
//!
//! Ported from Go `internal/ui/plugin_settings_form.go`.

use std::collections::{BTreeMap, HashMap, HashSet};
use std::sync::Arc;

use egui::{Align, Layout, RichText, Ui};
use serde_json::{Map, Number, Value};
use tc_app::Session;
use tc_pluginhost::CancelToken;
use tc_proto::plugin::v1 as pb;
use tc_ui_kit::{
    color_picker_row, open_external_url, primary_button, subgroup_box, subsection_header,
    toggle_switch, UiContext, COLOR_CHROME_WHITE, COLOR_DISABLED_SLATE, COLOR_SKY_BLUE,
    COLOR_SLATE_MUTED,
};
use url::Url;

/// Converts a Protobuf `SettingValue` into a `serde_json::Value`.
pub fn setting_value_to_json(sv: Option<&pb::SettingValue>) -> Value {
    let Some(sv) = sv else {
        return Value::String(String::new());
    };
    match &sv.kind {
        Some(pb::setting_value::Kind::BoolVal(b)) => Value::Bool(*b),
        Some(pb::setting_value::Kind::NumberVal(n)) => Number::from_f64(*n)
            .map(Value::Number)
            .unwrap_or_else(|| Value::Number(Number::from(0))),
        Some(pb::setting_value::Kind::StringVal(s)) => Value::String(s.clone()),
        Some(pb::setting_value::Kind::InfoVal(iv)) => {
            let mut m = Map::new();
            m.insert("text".into(), Value::String(iv.text.clone()));
            m.insert("copyable".into(), Value::Bool(iv.copyable));
            Value::Object(m)
        }
        Some(pb::setting_value::Kind::LinkVal(lv)) => {
            let mut m = Map::new();
            m.insert("url".into(), Value::String(lv.url.clone()));
            m.insert("label".into(), Value::String(lv.label.clone()));
            Value::Object(m)
        }
        Some(pb::setting_value::Kind::ButtonVal(bv)) => {
            let mut m = Map::new();
            m.insert("label".into(), Value::String(bv.label.clone()));
            m.insert("disabled".into(), Value::Bool(bv.disabled));
            Value::Object(m)
        }
        None => Value::String(String::new()),
    }
}

fn setting_string_value(sv: Option<&pb::SettingValue>) -> String {
    let Some(sv) = sv else {
        return String::new();
    };
    match &sv.kind {
        Some(pb::setting_value::Kind::StringVal(s)) => s.clone(),
        Some(pb::setting_value::Kind::InfoVal(iv)) => iv.text.clone(),
        Some(pb::setting_value::Kind::LinkVal(lv)) => lv.url.clone(),
        Some(pb::setting_value::Kind::ButtonVal(bv)) => bv.label.clone(),
        Some(pb::setting_value::Kind::NumberVal(n)) => format!("{n}"),
        Some(pb::setting_value::Kind::BoolVal(b)) => b.to_string(),
        None => String::new(),
    }
}

fn field_type(sf: &pb::SettingField) -> pb::SettingFieldType {
    pb::SettingFieldType::try_from(sf.r#type).unwrap_or(pb::SettingFieldType::Text)
}

#[derive(Debug, Clone)]
enum FieldState {
    Text(String),
    Secret { text: String, clear: bool },
    Bool(bool),
    Number(String),
    Select(String),
    Info { text: String, copyable: bool },
    Link { url: String, label: String },
    Button { label: String, disabled: bool },
}

/// Renders and persists a dynamic plugin settings schema.
pub struct PluginSettingsForm {
    session: Arc<Session>,
    plugin_uuid: String,
    schema: Vec<pb::SettingField>,
    states: HashMap<String, FieldState>,
    last_status: Option<String>,
    advanced_open: bool,
}

impl PluginSettingsForm {
    /// Creates a new settings form hydrated from the plugin manager or config store.
    pub fn new(
        session: Arc<Session>,
        plugin_uuid: impl Into<String>,
        schema: Vec<pb::SettingField>,
    ) -> Self {
        let mut form = Self {
            session,
            plugin_uuid: plugin_uuid.into(),
            schema,
            states: HashMap::new(),
            last_status: None,
            advanced_open: false,
        };
        form.refresh_from_host();
        form
    }

    pub fn plugin_uuid(&self) -> &str {
        &self.plugin_uuid
    }

    pub fn schema(&self) -> &[pb::SettingField] {
        &self.schema
    }

    pub fn last_status(&self) -> Option<&str> {
        self.last_status.as_deref()
    }

    /// Reads current field value as a string (handy for tests and inspection).
    pub fn get_text(&self, key: &str) -> Option<&str> {
        match self.states.get(key) {
            Some(FieldState::Text(s))
            | Some(FieldState::Number(s))
            | Some(FieldState::Select(s)) => Some(s.as_str()),
            Some(FieldState::Secret { text, .. }) => Some(text.as_str()),
            Some(FieldState::Info { text, .. }) => Some(text.as_str()),
            _ => None,
        }
    }

    pub fn get_bool(&self, key: &str) -> Option<bool> {
        match self.states.get(key) {
            Some(FieldState::Bool(b)) => Some(*b),
            _ => None,
        }
    }

    pub fn set_text(&mut self, key: &str, value: impl Into<String>) {
        let v = value.into();
        if let Some(st) = self.states.get_mut(key) {
            match st {
                FieldState::Text(s) | FieldState::Number(s) | FieldState::Select(s) => *s = v,
                FieldState::Secret { text, .. } => *text = v,
                _ => {}
            }
        }
    }

    pub fn set_bool(&mut self, key: &str, value: bool) {
        if let Some(FieldState::Bool(b)) = self.states.get_mut(key) {
            *b = value;
        }
    }

    pub fn set_clear_secret(&mut self, key: &str, clear: bool) {
        if let Some(FieldState::Secret { clear: c, .. }) = self.states.get_mut(key) {
            *c = clear;
        }
    }

    /// Reloads field states from `PluginManager::get_global_settings` or `Session::config()`.
    pub fn refresh_from_host(&mut self) {
        let proto_map = self
            .session
            .plugin_manager()
            .map(|m| m.get_global_settings(&self.plugin_uuid));
        let cfg_map = self
            .session
            .config()
            .plugins
            .plugin_settings
            .get(&self.plugin_uuid)
            .cloned()
            .unwrap_or_default();

        self.states.clear();
        for sf in &self.schema {
            if sf.key.is_empty() {
                continue;
            }
            let cur_proto = proto_map
                .as_ref()
                .and_then(|m| m.values.get(&sf.key))
                .or(sf.default_value.as_ref());
            let cur_json = cfg_map.get(&sf.key);

            let state = match field_type(sf) {
                pb::SettingFieldType::Bool => {
                    let b = cur_proto
                        .and_then(|sv| match sv.kind {
                            Some(pb::setting_value::Kind::BoolVal(b)) => Some(b),
                            _ => None,
                        })
                        .or_else(|| cur_json.and_then(Value::as_bool))
                        .unwrap_or(false);
                    FieldState::Bool(b)
                }
                pb::SettingFieldType::Password => FieldState::Secret {
                    text: String::new(),
                    clear: false,
                },
                pb::SettingFieldType::Number => {
                    let n = cur_proto
                        .and_then(|sv| match sv.kind {
                            Some(pb::setting_value::Kind::NumberVal(n)) => Some(format!("{n}")),
                            Some(pb::setting_value::Kind::StringVal(ref s)) => Some(s.clone()),
                            _ => None,
                        })
                        .or_else(|| cur_json.and_then(Value::as_f64).map(|n| format!("{n}")))
                        .unwrap_or_default();
                    FieldState::Number(n)
                }
                pb::SettingFieldType::Select => {
                    let mut selected = cur_proto
                        .map(|sv| setting_string_value(Some(sv)))
                        .filter(|s| !s.is_empty())
                        .or_else(|| cur_json.and_then(Value::as_str).map(String::from))
                        .unwrap_or_default();
                    if selected.is_empty() {
                        if let Some(first) = sf.options.first() {
                            selected = first.value.clone();
                        }
                    }
                    FieldState::Select(selected)
                }
                pb::SettingFieldType::Info => {
                    let (text, copyable) = match cur_proto.and_then(|sv| sv.kind.as_ref()) {
                        Some(pb::setting_value::Kind::InfoVal(iv)) => {
                            (iv.text.clone(), iv.copyable)
                        }
                        _ => (setting_string_value(cur_proto), false),
                    };
                    FieldState::Info { text, copyable }
                }
                pb::SettingFieldType::Link => {
                    let (url, label) = match cur_proto.and_then(|sv| sv.kind.as_ref()) {
                        Some(pb::setting_value::Kind::LinkVal(lv)) => {
                            let lbl = if lv.label.is_empty() {
                                if sf.placeholder.is_empty() {
                                    lv.url.clone()
                                } else {
                                    sf.placeholder.clone()
                                }
                            } else {
                                lv.label.clone()
                            };
                            (lv.url.clone(), lbl)
                        }
                        _ => {
                            let u = setting_string_value(cur_proto);
                            let lbl = if sf.placeholder.is_empty() {
                                u.clone()
                            } else {
                                sf.placeholder.clone()
                            };
                            (u, lbl)
                        }
                    };
                    FieldState::Link { url, label }
                }
                pb::SettingFieldType::Button => {
                    let fallback = if sf.label.is_empty() {
                        sf.key.clone()
                    } else {
                        sf.label.clone()
                    };
                    let (label, disabled) = match cur_proto.and_then(|sv| sv.kind.as_ref()) {
                        Some(pb::setting_value::Kind::ButtonVal(bv)) => (
                            if bv.label.is_empty() {
                                fallback
                            } else {
                                bv.label.clone()
                            },
                            bv.disabled,
                        ),
                        _ => (fallback, false),
                    };
                    FieldState::Button { label, disabled }
                }
                _ => {
                    let s = cur_proto
                        .map(|sv| setting_string_value(Some(sv)))
                        .or_else(|| cur_json.and_then(Value::as_str).map(String::from))
                        .unwrap_or_default();
                    FieldState::Text(s)
                }
            };
            self.states.insert(sf.key.clone(), state);
        }
    }

    /// Collects editable values and password-secret keys marked for deletion.
    pub fn collect(&self) -> (BTreeMap<String, Value>, Vec<String>) {
        let mut values = BTreeMap::new();
        let mut clears = Vec::new();
        for sf in &self.schema {
            if sf.key.is_empty() {
                continue;
            }
            let Some(st) = self.states.get(&sf.key) else {
                continue;
            };
            match st {
                FieldState::Secret { text, clear } => {
                    if *clear {
                        clears.push(sf.key.clone());
                    } else if !text.trim().is_empty() {
                        values.insert(sf.key.clone(), Value::String(text.clone()));
                    }
                }
                FieldState::Bool(b) => {
                    values.insert(sf.key.clone(), Value::Bool(*b));
                }
                FieldState::Number(raw) => {
                    let parsed = raw.trim().parse::<f64>().unwrap_or(0.0);
                    let num = Number::from_f64(parsed).unwrap_or_else(|| Number::from(0));
                    values.insert(sf.key.clone(), Value::Number(num));
                }
                FieldState::Text(s) | FieldState::Select(s) => {
                    values.insert(sf.key.clone(), Value::String(s.clone()));
                }
                FieldState::Info { .. } | FieldState::Link { .. } | FieldState::Button { .. } => {}
            }
        }
        clears.sort();
        (values, clears)
    }

    /// Saves current values via `PluginManager` (when available) or directly via `session.update_config`.
    pub fn save(&mut self, ctx: &mut UiContext) -> Result<(), String> {
        let (values, clears) = self.collect();
        self.persist_values(&values, &clears, ctx)?;
        let msg = format!("Saved settings for {}", self.plugin_uuid);
        self.last_status = Some(msg.clone());
        ctx.set_status(msg.clone());
        ctx.toast_success(msg);
        self.refresh_from_host();
        Ok(())
    }

    /// Resets plugin settings to schema defaults (always clearing `Password` secrets and `File` paths).
    pub fn reset_defaults(&mut self, ctx: &mut UiContext) -> Result<(), String> {
        let mut values = BTreeMap::new();
        let mut clears = Vec::new();
        for sf in &self.schema {
            if sf.key.is_empty() {
                continue;
            }
            match field_type(sf) {
                pb::SettingFieldType::Password => {
                    clears.push(sf.key.clone());
                }
                pb::SettingFieldType::File => {
                    // Never trust a manifest-supplied default destination path for FILE fields.
                    values.insert(sf.key.clone(), Value::String(String::new()));
                }
                pb::SettingFieldType::Info
                | pb::SettingFieldType::Link
                | pb::SettingFieldType::Button => {}
                _ => {
                    if let Some(dv) = sf.default_value.as_ref() {
                        values.insert(sf.key.clone(), setting_value_to_json(Some(dv)));
                    }
                }
            }
        }
        self.persist_values(&values, &clears, ctx)?;
        let msg = "Reset plugin settings to defaults".to_string();
        self.last_status = Some(msg.clone());
        ctx.set_status(msg.clone());
        ctx.toast_info(msg);
        self.refresh_from_host();
        Ok(())
    }

    fn persist_values(
        &self,
        values: &BTreeMap<String, Value>,
        clears: &[String],
        ctx: &UiContext,
    ) -> Result<(), String> {
        if let Some(mgr) = ctx.session.plugin_manager() {
            return mgr
                .save_global_settings_with_schema_from_ui(
                    &self.plugin_uuid,
                    &self.schema,
                    values,
                    clears,
                )
                .map_err(|e| e.to_string());
        }

        // Fallback direct persistence via Session::update_config when no PluginManager is attached.
        let file_keys: HashSet<&str> = self
            .schema
            .iter()
            .filter(|f| field_type(f) == pb::SettingFieldType::File)
            .map(|f| f.key.as_str())
            .collect();
        let skip_keys: HashSet<&str> = self
            .schema
            .iter()
            .filter(|f| {
                matches!(
                    field_type(f),
                    pb::SettingFieldType::Password
                        | pb::SettingFieldType::Info
                        | pb::SettingFieldType::Link
                        | pb::SettingFieldType::Button
                )
            })
            .map(|f| f.key.as_str())
            .collect();
        let uuid = self.plugin_uuid.clone();
        let values_clone = values.clone();
        ctx.session.update_config(|c| {
            let entry = c.plugins.plugin_settings.entry(uuid.clone()).or_default();
            for (k, v) in &values_clone {
                if skip_keys.contains(k.as_str()) {
                    continue;
                }
                if file_keys.contains(k.as_str()) {
                    let trimmed = v.as_str().unwrap_or_default().trim().to_string();
                    entry.insert(k.clone(), Value::String(trimmed.clone()));
                    if trimmed.is_empty() {
                        if let Some(ap) = c.plugins.approved_export_paths.get_mut(&uuid) {
                            ap.remove(k);
                            if ap.is_empty() {
                                c.plugins.approved_export_paths.remove(&uuid);
                            }
                        }
                    } else {
                        c.plugins
                            .approved_export_paths
                            .entry(uuid.clone())
                            .or_default()
                            .insert(k.clone(), trimmed);
                    }
                    continue;
                }
                entry.insert(k.clone(), v.clone());
            }
        })
    }

    /// Renders the full settings form and Save / Reset Defaults action bar.
    pub fn ui(&mut self, ui: &mut Ui, ctx: &mut UiContext) {
        let mut general = Vec::new();
        let mut advanced = Vec::new();
        let mut custom_order: Vec<String> = Vec::new();
        let mut custom: HashMap<String, Vec<pb::SettingField>> = HashMap::new();

        for sf in &self.schema {
            if sf.key.is_empty() {
                continue;
            }
            let sec = sf.section.trim();
            match sec.to_ascii_lowercase().as_str() {
                "" | "general" => general.push(sf.clone()),
                "advanced" => advanced.push(sf.clone()),
                _ => {
                    if !custom.contains_key(sec) {
                        custom_order.push(sec.to_string());
                    }
                    custom.entry(sec.to_string()).or_default().push(sf.clone());
                }
            }
        }

        egui::ScrollArea::vertical()
            .id_salt(("plugin_settings_scroll", &self.plugin_uuid))
            .max_height(520.0)
            .show(ui, |ui| {
                for sf in &general {
                    self.render_field(ui, ctx, sf);
                    ui.add_space(6.0);
                }

                for sec in &custom_order {
                    if let Some(fields) = custom.get(sec) {
                        ui.add_space(4.0);
                        subgroup_box(ui, |ui| {
                            subsection_header(ui, sec);
                            ui.add_space(4.0);
                            for sf in fields {
                                self.render_field(ui, ctx, sf);
                                ui.add_space(4.0);
                            }
                        });
                        ui.add_space(4.0);
                    }
                }

                if !advanced.is_empty() {
                    ui.add_space(4.0);
                    let resp = egui::CollapsingHeader::new("Advanced")
                        .default_open(self.advanced_open)
                        .show(ui, |ui| {
                            for sf in &advanced {
                                self.render_field(ui, ctx, sf);
                                ui.add_space(4.0);
                            }
                        });
                    self.advanced_open = resp.fully_open();
                }
            });

        ui.separator();
        ui.horizontal(|ui| {
            ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                if primary_button(ui, "Save Settings").clicked() {
                    if let Err(err) = self.save(ctx) {
                        self.last_status = Some(format!("Save failed: {err}"));
                        ctx.toast_error(format!("Save failed: {err}"));
                    }
                }
                if ui.button("Reset Defaults").clicked() {
                    if let Err(err) = self.reset_defaults(ctx) {
                        self.last_status = Some(format!("Reset failed: {err}"));
                        ctx.toast_error(format!("Reset failed: {err}"));
                    }
                }
            });
        });
    }

    fn render_field(&mut self, ui: &mut Ui, ctx: &mut UiContext, sf: &pb::SettingField) {
        let label = if sf.label.is_empty() {
            sf.key.as_str()
        } else {
            sf.label.as_str()
        };
        let has_secret = ctx
            .session
            .plugin_manager()
            .is_some_and(|m| m.has_secret(&self.plugin_uuid, &sf.key));

        let Some(state) = self.states.get_mut(&sf.key) else {
            return;
        };

        match field_type(sf) {
            pb::SettingFieldType::Bool => {
                if let FieldState::Bool(val) = state {
                    ui.horizontal(|ui| {
                        toggle_switch(ui, val);
                        ui.label(RichText::new(label).color(COLOR_CHROME_WHITE));
                    });
                }
            }
            pb::SettingFieldType::Multiline => {
                ui.label(RichText::new(label).strong().color(COLOR_CHROME_WHITE));
                if let FieldState::Text(text) = state {
                    ui.add(
                        egui::TextEdit::multiline(text)
                            .desired_rows(4)
                            .desired_width(ui.available_width())
                            .hint_text(&sf.placeholder),
                    );
                }
            }
            pb::SettingFieldType::Password => {
                ui.label(RichText::new(label).strong().color(COLOR_CHROME_WHITE));
                if let FieldState::Secret { text, clear } = state {
                    let hint = if has_secret {
                        "•••••••• (saved in OS keyring — enter to replace)"
                    } else {
                        sf.placeholder.as_str()
                    };
                    ui.add(
                        egui::TextEdit::singleline(text)
                            .password(true)
                            .desired_width(ui.available_width())
                            .hint_text(hint),
                    );
                    ui.checkbox(clear, "Clear stored secret on save");
                }
            }
            pb::SettingFieldType::Number => {
                ui.label(RichText::new(label).strong().color(COLOR_CHROME_WHITE));
                if let FieldState::Number(raw) = state {
                    ui.add(
                        egui::TextEdit::singleline(raw)
                            .desired_width(ui.available_width())
                            .hint_text(&sf.placeholder),
                    );
                }
            }
            pb::SettingFieldType::Select => {
                ui.label(RichText::new(label).strong().color(COLOR_CHROME_WHITE));
                if let FieldState::Select(selected) = state {
                    let selected_label = sf
                        .options
                        .iter()
                        .find(|o| o.value == *selected)
                        .map(|o| {
                            if o.label.is_empty() {
                                o.value.as_str()
                            } else {
                                o.label.as_str()
                            }
                        })
                        .unwrap_or(selected.as_str());
                    egui::ComboBox::from_id_salt((
                        "plugin_setting_select",
                        &self.plugin_uuid,
                        &sf.key,
                    ))
                    .selected_text(selected_label)
                    .width(ui.available_width().clamp(160.0, 460.0))
                    .show_ui(ui, |ui| {
                        for opt in &sf.options {
                            let opt_lbl = if opt.label.is_empty() {
                                opt.value.as_str()
                            } else {
                                opt.label.as_str()
                            };
                            ui.selectable_value(selected, opt.value.clone(), opt_lbl);
                        }
                    });
                }
            }
            pb::SettingFieldType::Color => {
                if let FieldState::Text(hex) = state {
                    color_picker_row(
                        ui,
                        label,
                        hex,
                        &["#38BDF8", "#22C55E", "#F59E0B", "#EF4444", "#F8FAFC"],
                    );
                }
            }
            pb::SettingFieldType::File => {
                ui.label(RichText::new(label).strong().color(COLOR_CHROME_WHITE));
                if let FieldState::Text(path) = state {
                    ui.horizontal(|ui| {
                        let entry_w = (ui.available_width() - 96.0).max(140.0);
                        ui.add(
                            egui::TextEdit::singleline(path)
                                .desired_width(entry_w)
                                .hint_text(&sf.placeholder),
                        );
                        if ui.button("Browse…").clicked() {
                            let picked = if sf.file_extensions.is_empty() {
                                ctx.dialogs.pick_folder(label)
                            } else {
                                let exts: Vec<&str> = sf
                                    .file_extensions
                                    .iter()
                                    .map(|e| e.trim_start_matches('.'))
                                    .collect();
                                ctx.dialogs.pick_file(label, &exts)
                            };
                            if let Some(p) = picked {
                                *path = p.to_string_lossy().to_string();
                            }
                        }
                    });
                }
            }
            pb::SettingFieldType::Info => {
                ui.label(RichText::new(label).strong().color(COLOR_CHROME_WHITE));
                if let FieldState::Info { text, copyable } = state {
                    if !text.trim().is_empty() {
                        ui.horizontal(|ui| {
                            ui.label(RichText::new(text.as_str()).color(COLOR_SLATE_MUTED));
                            if *copyable && ui.small_button("Copy").clicked() {
                                ui.ctx().copy_text(text.clone());
                                ctx.toast_info("Copied to clipboard");
                            }
                        });
                    }
                }
            }
            pb::SettingFieldType::Link => {
                ui.label(RichText::new(label).strong().color(COLOR_CHROME_WHITE));
                if let FieldState::Link {
                    url,
                    label: link_lbl,
                } = state
                {
                    if let Ok(parsed) = Url::parse(url.trim()) {
                        let scheme = parsed.scheme();
                        if (scheme == "http" || scheme == "https")
                            && parsed.host_str().is_some()
                            && ui
                                .link(RichText::new(link_lbl.as_str()).color(COLOR_SKY_BLUE))
                                .clicked()
                        {
                            let _ = open_external_url(url.trim());
                        }
                    }
                }
            }
            pb::SettingFieldType::Button => {
                if let FieldState::Button {
                    label: btn_label,
                    disabled,
                } = state
                {
                    if ui
                        .add_enabled(!*disabled, egui::Button::new(btn_label.as_str()))
                        .clicked()
                    {
                        if let Some(mgr) = ctx.session.plugin_manager() {
                            let uuid = self.plugin_uuid.clone();
                            let key = sf.key.clone();
                            let action_name = btn_label.clone();
                            let cancel = CancelToken::new();
                            let settings = Some(mgr.get_global_settings(&uuid));
                            ctx.set_status(format!("Running {action_name}..."));
                            let res = mgr.invoke_config_action(&cancel, &uuid, &key, settings);
                            match res {
                                Ok(()) => {
                                    ctx.toast_success(format!("{action_name} completed"));
                                    ctx.set_status(format!("{action_name} completed"));
                                }
                                Err(err) => {
                                    ctx.toast_error(format!("Action failed: {err}"));
                                    ctx.set_status(format!("Action failed: {err}"));
                                }
                            }
                        }
                    }
                }
            }
            _ => {
                ui.label(RichText::new(label).strong().color(COLOR_CHROME_WHITE));
                if let FieldState::Text(text) = state {
                    ui.add(
                        egui::TextEdit::singleline(text)
                            .desired_width(ui.available_width())
                            .hint_text(&sf.placeholder),
                    );
                }
            }
        }

        let help = sf.help.trim();
        if !help.is_empty() {
            ui.label(RichText::new(help).size(11.5).color(COLOR_DISABLED_SLATE));
        }
    }
}
