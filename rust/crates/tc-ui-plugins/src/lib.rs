#![forbid(unsafe_code)]
//! TownCrier Plugins manager, Ed25519-verified curated catalog dialog, dynamic plugin
//! settings form, keyed declarative UI reconciler, and isolated plugin tab host.
//!
//! Ported from Go `internal/ui/{plugins_tab,curated_plugins,plugin_host_tab,plugin_ui_reconciler,plugin_settings_form}.go`.

pub mod curated;
pub mod host_tab;
pub mod plugins_tab;
pub mod reconciler;
pub mod settings_form;

pub use curated::{
    curated_action_state, is_valid_https_url, CuratedActionState, CuratedCatalogFetcher,
    CuratedPluginsDialog,
};
pub use host_tab::PluginTabHost;
pub use plugins_tab::{
    compute_wasm_cache_info, format_grouped_sha256, format_permissions_summary,
    format_plugin_display_path, format_plugin_state_label, plugin_startup_error, PluginsTabView,
    WasmCacheInfo, AWAITING_TRUST_NOTICE, TRUST_CONFIRM_PHRASE,
};
pub use reconciler::{
    sanitize_plugin_export_filename, PluginUiReconciler, ReconcilerCallbacks, UiEventSink,
};
pub use settings_form::{setting_value_to_json, PluginSettingsForm};

/// OS-agnostic security notice shown for unsandboxed native plugins in the Browse Plugins dialog.
pub const CURATED_NATIVE_SECURITY_NOTICE: &str = "Runs unsandboxed with your user permissions.";

#[cfg(test)]
mod tests;
