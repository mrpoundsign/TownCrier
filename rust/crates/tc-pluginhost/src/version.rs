//! Plugin ABI version negotiation, SemVer comparison, capability checking, and manifest validation.
//!
//! Ported from Go `internal/pluginhost/version.go`.

use std::cmp::Ordering;
use std::collections::HashSet;

use tc_proto::plugin::v1 as pb;

/// Plugin protocol major version supported by this TownCrier build.
pub const HOST_API_MAJOR: u32 = 1;
/// Plugin protocol minor version supported by this TownCrier build.
pub const HOST_API_MINOR: u32 = 6;
/// Plugin protocol patch version supported by this TownCrier build.
pub const HOST_API_PATCH: u32 = 0;

/// Capability identifiers provided by this TownCrier build (v1.6.0).
pub const SUPPORTED_CAPABILITIES: &[&str] = &[
    "core.v1",
    "events.v1",
    "eventlog.v1",
    "exports.v1",
    "exports.custom_path.v1",
    "stt.v1",
    "kv.v1",
    "http.v1",
    "ws.v1",
    "tts.v1",
    "overlay.v1",
    "overlay.theme.v1",
    "ui.v1",
    "overlay.routes.v1",
    "overlay.widgets.v1",
    "bot.events.v1",
    "bot.before_tts.v1",
    "bot.chat.v1",
    "bot.moderate.v1",
    "bot.variables.v1",
    "bot.actions.v1",
    "compat.streamerbot.v1",
    "bot.obs.v1",
    "bot.groups.v1",
    "bot.sound.v1",
    "bot.platform.v1",
    "bot.control.v1",
    "llm.chat.v1",
];

/// Returns the formatted host plugin API version (e.g. `"1.6.0"`).
pub fn host_version_string() -> String {
    format!("{HOST_API_MAJOR}.{HOST_API_MINOR}.{HOST_API_PATCH}")
}

/// Formats a `ProtocolVersion` for UI display.
pub fn format_version(v: Option<&pb::ProtocolVersion>) -> String {
    match v {
        Some(ver) if ver.major != 0 => format!("v{}.{}.{}", ver.major, ver.minor, ver.patch),
        _ => "unspecified".to_string(),
    }
}

/// Validates a plugin's `(plugin_major, min_host_minor)` against the host's supported ABI.
pub fn check_version(plugin_major: u32, min_host_minor: u32) -> Option<pb::ApiError> {
    if plugin_major == 0 {
        return Some(pb::ApiError {
            code: pb::ErrorCode::UnsupportedApiVersion as i32,
            message: format!(
                "Plugin reported invalid API major version 0; TownCrier requires API v{HOST_API_MAJOR}.x"
            ),
            required_major: HOST_API_MAJOR,
            required_minor: HOST_API_MINOR,
            ..Default::default()
        });
    }
    if plugin_major < HOST_API_MAJOR {
        return Some(pb::ApiError {
            code: pb::ErrorCode::UnsupportedApiVersion as i32,
            message: format!(
                "Plugin targets legacy API v{plugin_major} (current host is v{}) — please update the plugin",
                host_version_string()
            ),
            required_major: HOST_API_MAJOR,
            required_minor: HOST_API_MINOR,
            ..Default::default()
        });
    }
    if plugin_major > HOST_API_MAJOR {
        return Some(pb::ApiError {
            code: pb::ErrorCode::UnsupportedApiVersion as i32,
            message: format!(
                "Plugin requires newer TownCrier API v{plugin_major} (current host is v{}) — please update TownCrier",
                host_version_string()
            ),
            required_major: plugin_major,
            required_minor: min_host_minor,
            ..Default::default()
        });
    }
    if min_host_minor > HOST_API_MINOR {
        return Some(pb::ApiError {
            code: pb::ErrorCode::UnsupportedApiVersion as i32,
            message: format!(
                "Plugin requires TownCrier API v{plugin_major}.{min_host_minor}+ (current host is v{}) — please update TownCrier",
                host_version_string()
            ),
            required_major: plugin_major,
            required_minor: min_host_minor,
            ..Default::default()
        });
    }
    None
}

#[derive(Debug, Clone, PartialEq, Eq)]
struct ParsedSemVer {
    major: i64,
    minor: i64,
    patch: i64,
    pre: Vec<String>,
}

fn parse_semver(raw: &str) -> Option<ParsedSemVer> {
    let mut s = raw.trim();
    if let Some(rest) = s.strip_prefix('v').or_else(|| s.strip_prefix('V')) {
        s = rest;
    }
    if s.is_empty() {
        return None;
    }
    if let Some(idx) = s.find('+') {
        s = &s[..idx];
    }
    let mut pre_part = "";
    if let Some(idx) = s.find('-') {
        pre_part = &s[idx + 1..];
        s = &s[..idx];
        if pre_part.is_empty() {
            return None;
        }
    }
    let parts: Vec<&str> = s.split('.').collect();
    if parts.len() < 2 || parts.len() > 3 {
        return None;
    }
    let major: i64 = parts[0].parse().ok()?;
    if major < 0 {
        return None;
    }
    let minor: i64 = parts[1].parse().ok()?;
    if minor < 0 {
        return None;
    }
    let patch: i64 = if parts.len() == 3 {
        let p: i64 = parts[2].parse().ok()?;
        if p < 0 {
            return None;
        }
        p
    } else {
        0
    };
    let pre = if !pre_part.is_empty() {
        let segs: Vec<String> = pre_part.split('.').map(str::to_string).collect();
        if segs.iter().any(String::is_empty) {
            return None;
        }
        segs
    } else {
        Vec::new()
    };
    Some(ParsedSemVer {
        major,
        minor,
        patch,
        pre,
    })
}

fn is_all_digits(s: &str) -> bool {
    !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit())
}

fn compare_semver(a: &ParsedSemVer, b: &ParsedSemVer) -> Ordering {
    a.major
        .cmp(&b.major)
        .then_with(|| a.minor.cmp(&b.minor))
        .then_with(|| a.patch.cmp(&b.patch))
        .then_with(|| match (a.pre.is_empty(), b.pre.is_empty()) {
            (true, true) => Ordering::Equal,
            (true, false) => Ordering::Greater,
            (false, true) => Ordering::Less,
            (false, false) => {
                for (ai, bi) in a.pre.iter().zip(b.pre.iter()) {
                    let a_num = is_all_digits(ai);
                    let b_num = is_all_digits(bi);
                    let ord = match (a_num, b_num) {
                        (true, true) => {
                            let av: i64 = ai.parse().unwrap_or(0);
                            let bv: i64 = bi.parse().unwrap_or(0);
                            av.cmp(&bv)
                        }
                        (true, false) => Ordering::Less,
                        (false, true) => Ordering::Greater,
                        (false, false) => ai.cmp(bi),
                    };
                    if ord != Ordering::Equal {
                        return ord;
                    }
                }
                a.pre.len().cmp(&b.pre.len())
            }
        })
}

/// Validates an optional minimum TownCrier app version (SemVer) against the running host version.
pub fn check_min_towncrier_version(
    min_required: &str,
    host_app_version: &str,
) -> Option<pb::ApiError> {
    let req_trimmed = min_required.trim();
    if req_trimmed.is_empty() {
        return None;
    }
    let Some(req_ver) = parse_semver(req_trimmed) else {
        return Some(pb::ApiError {
            code: pb::ErrorCode::InvalidArgument as i32,
            message: format!("Plugin declared invalid min_towncrier_version {req_trimmed:?}"),
            ..Default::default()
        });
    };
    let host_trimmed = host_app_version.trim();
    if host_trimmed.is_empty() || host_trimmed.eq_ignore_ascii_case("dev") {
        return None;
    }
    let host_ver = parse_semver(host_trimmed)?;
    if compare_semver(&host_ver, &req_ver) == Ordering::Less {
        return Some(pb::ApiError {
            code: pb::ErrorCode::UnsupportedApiVersion as i32,
            message: format!(
                "Plugin requires TownCrier {req_trimmed} or newer (installed: {host_trimmed}) — please update TownCrier"
            ),
            ..Default::default()
        });
    }
    None
}

/// Verifies all capabilities requested by a plugin manifest are supported by this host.
pub fn check_capabilities(required: &[String]) -> Option<pb::ApiError> {
    for raw_cap in required {
        let cap_name = raw_cap.trim();
        if cap_name.is_empty() {
            continue;
        }
        if !SUPPORTED_CAPABILITIES.contains(&cap_name) {
            return Some(pb::ApiError {
                code: pb::ErrorCode::UnsupportedCapability as i32,
                message: format!(
                    "Plugin requires capability {cap_name:?} which is not supported by TownCrier API v{}",
                    host_version_string()
                ),
                detail: format!(
                    "Supported capabilities: {}",
                    SUPPORTED_CAPABILITIES.join(", ")
                ),
                required_major: HOST_API_MAJOR,
                required_minor: HOST_API_MINOR,
                missing_capability: cap_name.to_string(),
            });
        }
    }
    None
}

fn is_valid_overlay_widget_id(id: &str) -> bool {
    !id.is_empty()
        && id.len() <= 64
        && id
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
}

/// Checks manifest invariants and declared permission consistency.
pub fn validate_manifest(manifest: Option<&pb::Manifest>) -> Option<pb::ApiError> {
    let Some(manifest) = manifest else {
        return Some(pb::ApiError {
            code: pb::ErrorCode::InvalidArgument as i32,
            message: "Plugin returned nil manifest".to_string(),
            ..Default::default()
        });
    };
    let perms = manifest.permissions.as_ref();
    if !manifest.views.is_empty() && !perms.is_some_and(|p| p.ui_views) {
        return Some(pb::ApiError {
            code: pb::ErrorCode::PermissionDenied as i32,
            message: "Plugin declares declarative UI views without permissions.ui_views"
                .to_string(),
            missing_capability: "ui.v1".to_string(),
            ..Default::default()
        });
    }
    if !manifest.overlay_widgets.is_empty() {
        let has_perm = perms.is_some_and(|p| p.overlay_broadcast)
            || manifest
                .required_capabilities
                .iter()
                .any(|c| c == "overlay.routes.v1" || c == "overlay.widgets.v1");
        if !has_perm {
            return Some(pb::ApiError {
                code: pb::ErrorCode::PermissionDenied as i32,
                message: "Plugin declares overlay_widgets without overlay_broadcast permission or overlay.widgets.v1/overlay.routes.v1 capability".to_string(),
                missing_capability: "overlay.widgets.v1".to_string(),
                ..Default::default()
            });
        }
        let mut seen = HashSet::with_capacity(manifest.overlay_widgets.len());
        for w in &manifest.overlay_widgets {
            let id = w.id.trim();
            if !is_valid_overlay_widget_id(id) || id != w.id {
                return Some(pb::ApiError {
                    code: pb::ErrorCode::InvalidArgument as i32,
                    message: format!(
                        "Plugin declares invalid overlay widget id {:?} (must match [A-Za-z0-9_-]+)",
                        w.id
                    ),
                    ..Default::default()
                });
            }
            if !seen.insert(id.to_string()) {
                return Some(pb::ApiError {
                    code: pb::ErrorCode::InvalidArgument as i32,
                    message: format!("Plugin declares duplicate overlay widget id {id:?}"),
                    ..Default::default()
                });
            }
        }
    }
    None
}

/// Builds a `HandshakeResponse` after validating the `TCRP` preamble.
pub fn new_handshake_response(api_err: Option<pb::ApiError>) -> pb::HandshakeResponse {
    pb::HandshakeResponse {
        ok: api_err.is_none(),
        error: api_err,
        host_major: HOST_API_MAJOR,
        host_minor: HOST_API_MINOR,
        host_patch: HOST_API_PATCH,
        supported_capabilities: SUPPORTED_CAPABILITIES
            .iter()
            .map(|s| (*s).to_string())
            .collect(),
    }
}
