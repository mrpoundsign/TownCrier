//! Plugin settings persistence and keyring password-field routing.
//!
//! Ported from Go `internal/pluginhost/settings.go`.

use std::collections::{BTreeMap, HashMap, HashSet};

use serde_json::{Map, Value};
use tc_proto::plugin::v1 as pb;

use crate::manager::{Manager, PluginError};

/// Returns the OS keyring key used for a plugin password setting field.
pub fn plugin_secret_key(plugin_uuid: &str, field_key: &str) -> String {
    format!("plugin:{}:{}", plugin_uuid.trim(), field_key.trim())
}

pub(crate) fn schema_password_keys(schema: &[pb::SettingField]) -> HashSet<String> {
    schema
        .iter()
        .filter(|f| {
            pb::SettingFieldType::try_from(f.r#type).ok() == Some(pb::SettingFieldType::Password)
                && !f.key.is_empty()
        })
        .map(|f| f.key.clone())
        .collect()
}

pub(crate) fn schema_file_keys(schema: &[pb::SettingField]) -> HashSet<String> {
    schema
        .iter()
        .filter(|f| {
            pb::SettingFieldType::try_from(f.r#type).ok() == Some(pb::SettingFieldType::File)
                && !f.key.is_empty()
        })
        .map(|f| f.key.clone())
        .collect()
}

pub(crate) fn schema_field_types(
    schema: &[pb::SettingField],
) -> HashMap<String, pb::SettingFieldType> {
    let mut out = HashMap::with_capacity(schema.len());
    for f in schema {
        if !f.key.is_empty() {
            let ft = pb::SettingFieldType::try_from(f.r#type)
                .unwrap_or(pb::SettingFieldType::Unspecified);
            out.insert(f.key.clone(), ft);
        }
    }
    out
}

impl Manager {
    /// Reads a plugin's persisted settings merged with keyring password fields.
    pub fn get_global_settings(&self, plugin_uuid: &str) -> pb::SettingsMap {
        let uuid = plugin_uuid.trim();
        if uuid.is_empty() {
            return pb::SettingsMap {
                values: HashMap::new(),
            };
        }

        let mut raw_map: BTreeMap<String, Value> = self
            .current_config()
            .and_then(|c| c.plugins.plugin_settings.get(uuid).cloned())
            .unwrap_or_default();

        let schema = self.manifest_schema(uuid);
        if let Some(secrets) = &self.opts.secrets {
            for f in &schema {
                if pb::SettingFieldType::try_from(f.r#type).ok()
                    != Some(pb::SettingFieldType::Password)
                {
                    continue;
                }
                if let Ok(sec) = secrets.get(&plugin_secret_key(uuid, &f.key)) {
                    if !sec.is_empty() {
                        raw_map.insert(f.key.clone(), Value::String(sec));
                    }
                }
            }
        }

        map_to_settings_proto(&raw_map, &schema)
    }

    /// Atomically persists plugin settings, routing password fields to `SecretStore`.
    pub fn save_global_settings(
        &self,
        plugin_uuid: &str,
        settings: Option<&pb::SettingsMap>,
    ) -> Result<(), PluginError> {
        self.save_global_settings_with_schema(plugin_uuid, settings, None)
    }

    pub(crate) fn save_global_settings_with_schema(
        &self,
        plugin_uuid: &str,
        settings: Option<&pb::SettingsMap>,
        schema_override: Option<&[pb::SettingField]>,
    ) -> Result<(), PluginError> {
        let uuid = plugin_uuid.trim();
        if uuid.is_empty() {
            return Err(PluginError::Message("plugin UUID cannot be empty".into()));
        }

        let schema_owned;
        let schema: &[pb::SettingField] = match schema_override {
            Some(s) => s,
            None => {
                schema_owned = self.manifest_schema(uuid);
                &schema_owned
            }
        };

        let pass_keys = schema_password_keys(schema);
        let file_keys = schema_file_keys(schema);
        let incoming = settings_proto_to_map(settings);
        let mut persisted = BTreeMap::new();

        for (k, v) in incoming {
            if pass_keys.contains(&k) {
                let str_val = json_scalar_to_string(&v).trim().to_string();
                if let Some(secrets) = &self.opts.secrets {
                    if str_val.is_empty() {
                        let _ = secrets.delete(&plugin_secret_key(uuid, &k));
                    } else {
                        secrets
                            .set(&plugin_secret_key(uuid, &k), &str_val)
                            .map_err(|e| {
                                PluginError::Message(format!("store plugin secret {k:?}: {e}"))
                            })?;
                    }
                }
                continue;
            }
            if file_keys.contains(&k) {
                // File destination paths may only be modified by the user via save_global_settings_from_ui.
                continue;
            }
            persisted.insert(k, v);
        }

        if let Some(update_cfg) = &self.opts.callbacks.update_config {
            let uuid_s = uuid.to_string();
            let file_keys_ref = &file_keys;
            let persisted_ref = &persisted;
            update_cfg(&mut |c| {
                let mut next = persisted_ref.clone();
                if let Some(existing) = c.plugins.plugin_settings.get(&uuid_s) {
                    for fk in file_keys_ref {
                        if let Some(prev) = existing.get(fk) {
                            next.insert(fk.clone(), prev.clone());
                        }
                    }
                }
                c.plugins.plugin_settings.insert(uuid_s.clone(), next);
            })
            .map_err(PluginError::Message)?;
        }

        self.notify_status_change();
        Ok(())
    }

    /// Updates settings from the UI form (preserving untouched password fields when omitted
    /// and preserving plugin-managed info/link/button metadata keys) and notifies the running plugin.
    pub fn save_global_settings_from_ui(
        &self,
        plugin_uuid: &str,
        form_values: &BTreeMap<String, Value>,
        clear_secrets: &[String],
    ) -> Result<(), PluginError> {
        self.save_global_settings_from_ui_inner(plugin_uuid, None, form_values, clear_secrets)
    }

    /// Same as [`Self::save_global_settings_from_ui`], falling back to `fallback_schema` when no
    /// loaded entry exists for `plugin_uuid`.
    pub fn save_global_settings_with_schema_from_ui(
        &self,
        plugin_uuid: &str,
        fallback_schema: &[pb::SettingField],
        form_values: &BTreeMap<String, Value>,
        clear_secrets: &[String],
    ) -> Result<(), PluginError> {
        self.save_global_settings_from_ui_inner(
            plugin_uuid,
            Some(fallback_schema),
            form_values,
            clear_secrets,
        )
    }

    fn save_global_settings_from_ui_inner(
        &self,
        plugin_uuid: &str,
        fallback_schema: Option<&[pb::SettingField]>,
        form_values: &BTreeMap<String, Value>,
        clear_secrets: &[String],
    ) -> Result<(), PluginError> {
        let uuid = plugin_uuid.trim();
        if uuid.is_empty() {
            return Err(PluginError::Message("plugin UUID cannot be empty".into()));
        }

        let mut schema = self.manifest_schema(uuid);
        if schema.is_empty() {
            if let Some(fb) = fallback_schema {
                schema = fb.to_vec();
            }
        }

        let field_types = schema_field_types(&schema);
        let clear_set: HashSet<&str> = clear_secrets.iter().map(String::as_str).collect();

        if let Some(secrets) = &self.opts.secrets {
            for (k, ft) in &field_types {
                if *ft != pb::SettingFieldType::Password {
                    continue;
                }
                if clear_set.contains(k.as_str()) {
                    let _ = secrets.delete(&plugin_secret_key(uuid, k));
                    continue;
                }
                if let Some(raw) = form_values.get(k) {
                    let s = json_scalar_to_string(raw).trim().to_string();
                    if !s.is_empty() {
                        secrets
                            .set(&plugin_secret_key(uuid, k), &s)
                            .map_err(|e| PluginError::Message(format!("save secret {k:?}: {e}")))?;
                    }
                }
            }
        }

        if let Some(update_cfg) = &self.opts.callbacks.update_config {
            let uuid_s = uuid.to_string();
            update_cfg(&mut |c| {
                let mut existing = c
                    .plugins
                    .plugin_settings
                    .get(&uuid_s)
                    .cloned()
                    .unwrap_or_default();
                for (k, v) in form_values {
                    let ft = field_types
                        .get(k)
                        .copied()
                        .unwrap_or(pb::SettingFieldType::Unspecified);
                    if matches!(
                        ft,
                        pb::SettingFieldType::Password
                            | pb::SettingFieldType::Info
                            | pb::SettingFieldType::Link
                            | pb::SettingFieldType::Button
                    ) {
                        continue;
                    }
                    if ft == pb::SettingFieldType::File {
                        let trimmed = json_scalar_to_string(v).trim().to_string();
                        existing.insert(k.clone(), Value::String(trimmed.clone()));
                        if trimmed.is_empty() {
                            if let Some(ap) = c.plugins.approved_export_paths.get_mut(&uuid_s) {
                                ap.remove(k);
                                if ap.is_empty() {
                                    c.plugins.approved_export_paths.remove(&uuid_s);
                                }
                            }
                        } else {
                            c.plugins
                                .approved_export_paths
                                .entry(uuid_s.clone())
                                .or_default()
                                .insert(k.clone(), trimmed);
                        }
                        continue;
                    }
                    existing.insert(k.clone(), v.clone());
                }
                c.plugins.plugin_settings.insert(uuid_s.clone(), existing);
            })
            .map_err(PluginError::Message)?;
        }

        let merged = self.get_global_settings(uuid);
        self.notify_global_settings(uuid, merged)
    }

    /// Reports whether a password field currently has a non-empty value stored in `SecretStore`.
    pub fn has_secret(&self, plugin_uuid: &str, field_key: &str) -> bool {
        let Some(secrets) = &self.opts.secrets else {
            return false;
        };
        secrets
            .get(&plugin_secret_key(plugin_uuid, field_key))
            .is_ok_and(|v| !v.is_empty())
    }
}

/// Converts a JSON settings map to a Protobuf `SettingsMap`, using `schema` to coerce typed fields.
pub fn map_to_settings_proto(
    raw: &BTreeMap<String, Value>,
    schema: &[pb::SettingField],
) -> pb::SettingsMap {
    let types = schema_field_types(schema);
    let mut values = HashMap::with_capacity(raw.len());
    for (k, v) in raw {
        if v.is_null() {
            continue;
        }
        let ft = types
            .get(k)
            .copied()
            .unwrap_or(pb::SettingFieldType::Unspecified);
        if let Some(sv) = json_to_setting_value(v, ft) {
            values.insert(k.clone(), sv);
        }
    }
    pb::SettingsMap { values }
}

fn json_to_setting_value(v: &Value, ft: pb::SettingFieldType) -> Option<pb::SettingValue> {
    match v {
        Value::Null => None,
        Value::String(s) => match ft {
            pb::SettingFieldType::Info => Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::InfoVal(pb::InfoValue {
                    text: s.clone(),
                    copyable: false,
                })),
            }),
            pb::SettingFieldType::Link => Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::LinkVal(pb::LinkValue {
                    url: s.clone(),
                    label: String::new(),
                })),
            }),
            pb::SettingFieldType::Button => Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::ButtonVal(pb::ButtonValue {
                    label: s.clone(),
                    disabled: false,
                })),
            }),
            pb::SettingFieldType::Number => s
                .trim()
                .parse::<f64>()
                .ok()
                .map(|f| pb::SettingValue {
                    kind: Some(pb::setting_value::Kind::NumberVal(f)),
                })
                .or_else(|| {
                    Some(pb::SettingValue {
                        kind: Some(pb::setting_value::Kind::StringVal(s.clone())),
                    })
                }),
            pb::SettingFieldType::Bool => match s.trim().to_ascii_lowercase().as_str() {
                "true" | "1" | "t" => Some(pb::SettingValue {
                    kind: Some(pb::setting_value::Kind::BoolVal(true)),
                }),
                "false" | "0" | "f" => Some(pb::SettingValue {
                    kind: Some(pb::setting_value::Kind::BoolVal(false)),
                }),
                _ => Some(pb::SettingValue {
                    kind: Some(pb::setting_value::Kind::StringVal(s.clone())),
                }),
            },
            _ => Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::StringVal(s.clone())),
            }),
        },
        Value::Bool(b) => Some(pb::SettingValue {
            kind: Some(pb::setting_value::Kind::BoolVal(*b)),
        }),
        Value::Number(n) => n.as_f64().map(|f| pb::SettingValue {
            kind: Some(pb::setting_value::Kind::NumberVal(f)),
        }),
        Value::Object(obj) => match ft {
            pb::SettingFieldType::Info => Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::InfoVal(pb::InfoValue {
                    text: obj
                        .get("text")
                        .filter(|x| !x.is_null())
                        .map(json_scalar_to_string)
                        .unwrap_or_default(),
                    copyable: obj
                        .get("copyable")
                        .and_then(Value::as_bool)
                        .unwrap_or(false),
                })),
            }),
            pb::SettingFieldType::Link => Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::LinkVal(pb::LinkValue {
                    url: obj
                        .get("url")
                        .and_then(Value::as_str)
                        .unwrap_or_default()
                        .to_string(),
                    label: obj
                        .get("label")
                        .and_then(Value::as_str)
                        .unwrap_or_default()
                        .to_string(),
                })),
            }),
            pb::SettingFieldType::Button => Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::ButtonVal(pb::ButtonValue {
                    label: obj
                        .get("label")
                        .and_then(Value::as_str)
                        .unwrap_or_default()
                        .to_string(),
                    disabled: obj
                        .get("disabled")
                        .and_then(Value::as_bool)
                        .unwrap_or(false),
                })),
            }),
            _ => Some(pb::SettingValue {
                kind: Some(pb::setting_value::Kind::StringVal(v.to_string())),
            }),
        },
        Value::Array(_) => Some(pb::SettingValue {
            kind: Some(pb::setting_value::Kind::StringVal(v.to_string())),
        }),
    }
}

/// Converts a Protobuf `SettingsMap` into a JSON value map suitable for `config.json`.
pub fn settings_proto_to_map(m: Option<&pb::SettingsMap>) -> BTreeMap<String, Value> {
    let Some(m) = m else {
        return BTreeMap::new();
    };
    let mut out = BTreeMap::new();
    for (k, sv) in &m.values {
        match &sv.kind {
            Some(pb::setting_value::Kind::StringVal(s)) => {
                out.insert(k.clone(), Value::String(s.clone()));
            }
            Some(pb::setting_value::Kind::NumberVal(n)) => {
                if let Some(num) = serde_json::Number::from_f64(*n) {
                    out.insert(k.clone(), Value::Number(num));
                }
            }
            Some(pb::setting_value::Kind::BoolVal(b)) => {
                out.insert(k.clone(), Value::Bool(*b));
            }
            Some(pb::setting_value::Kind::InfoVal(iv)) => {
                let mut obj = Map::new();
                obj.insert("text".into(), Value::String(iv.text.clone()));
                obj.insert("copyable".into(), Value::Bool(iv.copyable));
                out.insert(k.clone(), Value::Object(obj));
            }
            Some(pb::setting_value::Kind::LinkVal(lv)) => {
                let mut obj = Map::new();
                obj.insert("url".into(), Value::String(lv.url.clone()));
                obj.insert("label".into(), Value::String(lv.label.clone()));
                out.insert(k.clone(), Value::Object(obj));
            }
            Some(pb::setting_value::Kind::ButtonVal(bv)) => {
                let mut obj = Map::new();
                obj.insert("label".into(), Value::String(bv.label.clone()));
                obj.insert("disabled".into(), Value::Bool(bv.disabled));
                out.insert(k.clone(), Value::Object(obj));
            }
            None => {}
        }
    }
    out
}

fn json_scalar_to_string(v: &Value) -> String {
    match v {
        Value::String(s) => s.clone(),
        Value::Null => String::new(),
        other => other.to_string(),
    }
}
