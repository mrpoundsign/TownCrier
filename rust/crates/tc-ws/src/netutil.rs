//! Host normalization, LAN interface sorting, overlay URL masking, and auth token generation.
//!
//! Ported from Go `internal/ws/netutil.go`.

use std::collections::HashSet;
use std::net::{IpAddr, Ipv4Addr, UdpSocket};

use rand::rngs::OsRng;
use rand::RngCore;
use tc_netguard as netguard;

/// Default character length for generated OBS-style alphanumeric API tokens.
pub const DEFAULT_AUTH_TOKEN_LENGTH: usize = 32;

const AUTH_TOKEN_ALPHABET: &[u8] =
    b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";

const VIRTUAL_ADAPTER_KEYWORDS: &[&str] = &[
    "vethernet",
    "wsl",
    "hyper-v",
    "virtualbox",
    "vmware",
    "docker",
    "br-",
    "veth",
    "virbr",
    "loopback",
    "npcap",
];

/// Describes an active local IPv4 network adapter suitable for LAN binding.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct NetworkInterface {
    pub name: String,
    pub ip: String,
    pub is_virtual: bool,
    pub is_primary: bool,
}

/// Selectable host address for generated OBS overlay URLs.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct OverlayHostOption {
    pub host: String,
    pub label: String,
    pub is_loopback: bool,
    pub is_primary: bool,
    pub is_custom: bool,
}

/// Trims whitespace and strips surrounding brackets on IPv6 literals.
pub fn normalize_host(host: &str) -> String {
    netguard::normalize_host(host)
}

/// Reports whether `host` refers to the local loopback interface.
pub fn is_loopback_host(host: &str) -> bool {
    netguard::is_loopback_host(host)
}

/// Reports whether `host` is an unspecified/all-interfaces bind address.
pub fn is_wildcard_host(host: &str) -> bool {
    netguard::is_wildcard_host(host)
}

/// Formats host and port cleanly (bracketing IPv6 literals).
pub fn join_host_port(host: &str, port: u16) -> String {
    let norm = normalize_host(host);
    if norm.contains(':') {
        format!("[{norm}]:{port}")
    } else {
        format!("{norm}:{port}")
    }
}

/// Reports whether a remote address string (`host:port` or `host`) refers to loopback.
pub fn is_loopback_remote_addr(remote_addr: &str) -> bool {
    netguard::is_loopback_addr(remote_addr)
}

/// Reports whether an adapter name matches common virtual/bridge interface keywords.
pub fn is_virtual_adapter_name(name: &str) -> bool {
    let lower = name.trim().to_ascii_lowercase();
    VIRTUAL_ADAPTER_KEYWORDS.iter().any(|kw| lower.contains(kw))
}

fn ip_priority_rank(ip_str: &str) -> u8 {
    let Ok(ip) = ip_str.parse::<Ipv4Addr>() else {
        return 3;
    };
    let o = ip.octets();
    // RFC1918 private networks: 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16
    if o[0] == 10 || (o[0] == 172 && (16..=31).contains(&o[1])) || (o[0] == 192 && o[1] == 168) {
        return 0;
    }
    // CGNAT / Tailscale: 100.64.0.0/10
    if o[0] == 100 && (64..=127).contains(&o[1]) {
        return 1;
    }
    2
}

fn default_primary_lan_ip() -> Option<String> {
    let sock = UdpSocket::bind("0.0.0.0:0").ok()?;
    sock.connect("1.1.1.1:80").ok()?;
    let IpAddr::V4(ip4) = sock.local_addr().ok()?.ip() else {
        return None;
    };
    if ip4.is_loopback() || ip4.is_link_local() || ip4.is_unspecified() {
        return None;
    }
    Some(ip4.to_string())
}

/// Returns active non-loopback IPv4 network interfaces discovered safely without unsafe OS calls.
///
/// Falls back to the primary outbound UDP route IP when available.
pub fn list_lan_interfaces() -> Vec<NetworkInterface> {
    let mut out = Vec::new();
    let mut seen = HashSet::new();
    if let Some(ip) = default_primary_lan_ip() {
        if seen.insert(ip.clone()) {
            out.push(NetworkInterface {
                name: "LAN".to_string(),
                ip,
                is_virtual: false,
                is_primary: true,
            });
        }
    }
    sort_network_interfaces(&mut out);
    out
}

/// Sorts LAN interfaces deterministically:
/// `is_primary` first, non-virtual before virtual, RFC1918 before CGNAT before other, then name, then IP.
pub fn sort_network_interfaces(ifaces: &mut [NetworkInterface]) {
    ifaces.sort_by(|a, b| {
        b.is_primary
            .cmp(&a.is_primary)
            .then_with(|| a.is_virtual.cmp(&b.is_virtual))
            .then_with(|| ip_priority_rank(&a.ip).cmp(&ip_priority_rank(&b.ip)))
            .then_with(|| a.name.to_lowercase().cmp(&b.name.to_lowercase()))
            .then_with(|| a.ip.cmp(&b.ip))
    });
}

/// Returns the ordered list of reachable hosts for OBS overlay URLs given the server bind host,
/// whether loopback is bound alongside it, and active LAN interfaces.
pub fn reachable_overlay_hosts(
    bind_host: &str,
    loopback_bound: bool,
    ifaces: &[NetworkInterface],
) -> Vec<OverlayHostOption> {
    let mut h = normalize_host(bind_host);
    if h.is_empty() {
        h = "127.0.0.1".to_string();
    }

    if is_loopback_host(&h) {
        return vec![OverlayHostOption {
            host: h,
            label: "Localhost".to_string(),
            is_loopback: true,
            is_primary: true,
            is_custom: false,
        }];
    }

    if is_wildcard_host(&h) {
        let mut opts = Vec::with_capacity(ifaces.len() + 1);
        for iface in ifaces {
            let ip = normalize_host(&iface.ip);
            if ip.is_empty() {
                continue;
            }
            let label = iface.name.trim();
            let label = if label.is_empty() { "LAN" } else { label };
            opts.push(OverlayHostOption {
                host: ip,
                label: label.to_string(),
                is_loopback: false,
                is_primary: iface.is_primary,
                is_custom: false,
            });
        }
        let is_primary = opts.is_empty();
        opts.push(OverlayHostOption {
            host: "127.0.0.1".to_string(),
            label: "Localhost".to_string(),
            is_loopback: true,
            is_primary,
            is_custom: false,
        });
        return opts;
    }

    let mut label = "LAN".to_string();
    for iface in ifaces {
        if normalize_host(&iface.ip).eq_ignore_ascii_case(&h) && !iface.name.trim().is_empty() {
            label = iface.name.trim().to_string();
            break;
        }
    }
    let mut opts = vec![OverlayHostOption {
        host: h,
        label,
        is_loopback: false,
        is_primary: true,
        is_custom: false,
    }];
    if loopback_bound {
        opts.push(OverlayHostOption {
            host: "127.0.0.1".to_string(),
            label: "Localhost".to_string(),
            is_loopback: true,
            is_primary: false,
            is_custom: false,
        });
    }
    opts
}

/// Picks the concrete host option for overlay URLs based on the server bind host,
/// user preference, loopback status, and active LAN interfaces.
pub fn resolve_overlay_host(
    bind_host: &str,
    preferred_host: &str,
    loopback_bound: bool,
    ifaces: &[NetworkInterface],
) -> OverlayHostOption {
    let opts = reachable_overlay_hosts(bind_host, loopback_bound, ifaces);
    if is_loopback_host(bind_host) {
        return opts[0].clone();
    }

    let pref = normalize_host(preferred_host);
    if !pref.is_empty() && !is_wildcard_host(&pref) {
        for opt in &opts {
            if opt.host.eq_ignore_ascii_case(&pref) {
                return opt.clone();
            }
        }
        let is_pref_loopback = is_loopback_host(&pref);
        if (!is_pref_loopback || loopback_bound)
            && (is_wildcard_host(bind_host) || is_pref_loopback || pref.parse::<IpAddr>().is_err())
        {
            let label = if is_pref_loopback {
                "Localhost"
            } else {
                "Custom LAN"
            };
            return OverlayHostOption {
                host: pref,
                label: label.to_string(),
                is_loopback: is_pref_loopback,
                is_primary: false,
                is_custom: !is_pref_loopback,
            };
        }
    }

    opts[0].clone()
}

/// Formats an `OverlayHostOption` for UI dropdowns, hiding raw LAN IPs unless `reveal_ip` is true.
pub fn format_option_label(opt: &OverlayHostOption, reveal_ip: bool) -> String {
    if opt.is_loopback {
        return format!("Localhost ({})", opt.host);
    }
    let label = opt.label.trim();
    let label = if label.is_empty() { "LAN" } else { label };
    if reveal_ip {
        return format!("{label} ({})", opt.host);
    }
    let lower = label.to_ascii_lowercase();
    if lower.ends_with(" lan") || lower == "lan" {
        return label.to_string();
    }
    format!("{label} (LAN)")
}

/// Percent-decodes a URL query component (treating `+` as space).
pub(crate) fn form_percent_decode(input: &str) -> String {
    let bytes = input.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        match bytes[i] {
            b'+' => {
                out.push(b' ');
                i += 1;
            }
            b'%' if i + 2 < bytes.len() => {
                if let (Some(hi), Some(lo)) = (hex_val(bytes[i + 1]), hex_val(bytes[i + 2])) {
                    out.push((hi << 4) | lo);
                    i += 3;
                } else {
                    out.push(b'%');
                    i += 1;
                }
            }
            b => {
                out.push(b);
                i += 1;
            }
        }
    }
    String::from_utf8_lossy(&out).into_owned()
}

/// Percent-decodes a URL path segment (preserving `+`).
pub(crate) fn path_percent_decode(input: &str) -> String {
    let bytes = input.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%' && i + 2 < bytes.len() {
            if let (Some(hi), Some(lo)) = (hex_val(bytes[i + 1]), hex_val(bytes[i + 2])) {
                out.push((hi << 4) | lo);
                i += 3;
                continue;
            }
        }
        out.push(bytes[i]);
        i += 1;
    }
    String::from_utf8_lossy(&out).into_owned()
}

fn hex_val(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

fn form_percent_encode(input: &str) -> String {
    let mut out = String::with_capacity(input.len());
    for b in input.bytes() {
        match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                out.push(b as char);
            }
            b' ' => out.push('+'),
            _ => {
                out.push('%');
                out.push(HEX_UPPER[(b >> 4) as usize] as char);
                out.push(HEX_UPPER[(b & 0x0f) as usize] as char);
            }
        }
    }
    out
}

const HEX_UPPER: &[u8; 16] = b"0123456789ABCDEF";

/// Parses query string pairs in order, matching `url.ParseQuery` semantics for simple keys.
pub(crate) fn parse_query_pairs(query: &str) -> Vec<(String, String)> {
    if query.is_empty() {
        return Vec::new();
    }
    query
        .split('&')
        .filter(|part| !part.is_empty())
        .map(|part| match part.split_once('=') {
            Some((k, v)) => (form_percent_decode(k), form_percent_decode(v)),
            None => (form_percent_decode(part), String::new()),
        })
        .collect()
}

/// Looks up the first query parameter matching `key`.
pub(crate) fn query_param(query: &str, key: &str) -> Option<String> {
    parse_query_pairs(query)
        .into_iter()
        .find_map(|(k, v)| (k == key).then_some(v))
}

fn split_authority_host_port(authority: &str) -> (&str, Option<&str>) {
    if let Some(rest) = authority.strip_prefix('[') {
        if let Some(end) = rest.find(']') {
            let host = &rest[..end];
            let port = rest[end + 1..].strip_prefix(':');
            return (host, port);
        }
    }
    if let Some((host, port)) = authority.rsplit_once(':') {
        if !host.contains(':') {
            return (host, Some(port));
        }
    }
    (authority, None)
}

/// Formats `raw_url` for on-screen display or status bar messages.
///
/// Auth tokens (`?token=...`) are always redacted as `token=••••`, and non-loopback hosts are
/// masked as `[hostAlias LAN]` unless `reveal_ip` is true.
pub fn format_masked_url(raw_url: &str, host_alias: &str, reveal_ip: bool) -> String {
    let Some((scheme, after_scheme)) = raw_url.split_once("://") else {
        return raw_url.to_string();
    };
    let (before_frag, _) = after_scheme.split_once('#').unwrap_or((after_scheme, ""));
    let (before_query, raw_query) = before_frag.split_once('?').unwrap_or((before_frag, ""));
    let (authority, escaped_path) = match before_query.find('/') {
        Some(idx) => (&before_query[..idx], &before_query[idx..]),
        None => (before_query, ""),
    };
    if authority.is_empty() {
        return raw_url.to_string();
    }

    let query_suffix = if raw_query.is_empty() {
        String::new()
    } else {
        let mut pairs = parse_query_pairs(raw_query);
        let has_token = pairs.iter().any(|(k, v)| k == "token" && !v.is_empty());
        if has_token {
            pairs.retain(|(k, _)| k != "token");
        }
        pairs.sort_by(|a, b| a.0.cmp(&b.0));
        let encoded = pairs
            .into_iter()
            .map(|(k, v)| format!("{}={}", form_percent_encode(&k), form_percent_encode(&v)))
            .collect::<Vec<_>>()
            .join("&");
        match (has_token, encoded.is_empty()) {
            (true, false) => format!("?{encoded}&token=••••"),
            (true, true) => "?token=••••".to_string(),
            (false, false) => format!("?{encoded}"),
            (false, true) => String::new(),
        }
    };

    let (hostname, port_opt) = split_authority_host_port(authority);
    if !reveal_ip && !is_loopback_host(hostname) {
        let trimmed = host_alias.trim();
        let lower = trimmed.to_ascii_lowercase();
        let alias = if trimmed.is_empty() {
            "LAN IP hidden".to_string()
        } else if lower == "lan" {
            "LAN IP".to_string()
        } else if !lower.ends_with(" lan") {
            format!("{trimmed} LAN")
        } else {
            trimmed.to_string()
        };
        let port_suffix = match port_opt {
            Some(p) if !p.is_empty() => format!(":{p}"),
            _ => String::new(),
        };
        return format!("{scheme}://[{alias}]{port_suffix}{escaped_path}{query_suffix}");
    }

    format!("{scheme}://{authority}{escaped_path}{query_suffix}")
}

/// Generates a cryptographically random, URL-safe alphanumeric token (`[A-Za-z0-9]`).
pub fn generate_auth_token(length: Option<usize>) -> Result<String, String> {
    let n = length
        .filter(|&len| len > 0)
        .unwrap_or(DEFAULT_AUTH_TOKEN_LENGTH);
    const MAX_UNIFORM_BYTE: u8 = 248; // 62 * 4: reject >= 248 to eliminate modulo bias.
    let mut out = String::with_capacity(n);
    let mut buf = vec![0u8; n * 2];
    while out.len() < n {
        OsRng.fill_bytes(&mut buf);
        for &b in &buf {
            if b >= MAX_UNIFORM_BYTE {
                continue;
            }
            out.push(AUTH_TOKEN_ALPHABET[(b as usize) % AUTH_TOKEN_ALPHABET.len()] as char);
            if out.len() == n {
                break;
            }
        }
    }
    Ok(out)
}
