//! Host normalization, loopback/origin checks, SSRF IP/URL guards, path containment,
//! and download HTTP client timeout defaults.
//!
//! Port of Go package `internal/netguard`.
//!
//! # Go `Test*` Checklist (`internal/netguard/netguard_test.go`)
//! - [x] `TestNormalizeAndHostHelpers`
//! - [x] `TestIsAllowedLocalOrigin`
//! - [x] `TestIsSubpath`
//! - [x] `TestNewDownloadHTTPClient`
#![forbid(unsafe_code)]

use std::collections::VecDeque;
use std::io;
use std::net::{IpAddr, Ipv4Addr};
use std::path::{Component, Path, PathBuf};
use std::sync::LazyLock;
use std::time::Duration;

use ipnet::{Ipv4Net, Ipv6Net};
use thiserror::Error;
use url::Url;

const MAX_SYMLINK_HOPS: usize = 40;

static BLOCKED_V4_NETS: LazyLock<Vec<Ipv4Net>> = LazyLock::new(|| {
    [
        "0.0.0.0/8",
        "10.0.0.0/8",
        "100.64.0.0/10",
        "127.0.0.0/8",
        "169.254.0.0/16",
        "172.16.0.0/12",
        "192.0.0.0/24",
        "192.168.0.0/16",
        "198.18.0.0/15",
        "224.0.0.0/4",
        "240.0.0.0/4",
    ]
    .into_iter()
    .map(|cidr| cidr.parse().expect("valid static IPv4 CIDR"))
    .collect()
});

static BLOCKED_V6_NETS: LazyLock<Vec<Ipv6Net>> = LazyLock::new(|| {
    [
        "::/96",
        "::/128",
        "::1/128",
        "fc00::/7",
        "fe80::/10",
        "fec0::/10",
        "ff00::/8",
    ]
    .into_iter()
    .map(|cidr| cidr.parse().expect("valid static IPv6 CIDR"))
    .collect()
});

static NAT64_NET: LazyLock<Ipv6Net> =
    LazyLock::new(|| "64:ff9b::/96".parse().expect("valid NAT64 CIDR"));
static SIX_TO_FOUR_NET: LazyLock<Ipv6Net> =
    LazyLock::new(|| "2002::/16".parse().expect("valid 6to4 CIDR"));

/// Default TCP connect/dial timeout for large download HTTP clients.
pub const DOWNLOAD_CONNECT_TIMEOUT: Duration = Duration::from_secs(15);

/// Default TCP keepalive interval for large download HTTP clients.
pub const DOWNLOAD_KEEPALIVE: Duration = Duration::from_secs(30);

/// Default TLS handshake timeout for large download HTTP clients.
pub const DOWNLOAD_TLS_HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(15);

/// Default response header timeout for large download HTTP clients.
pub const DOWNLOAD_RESPONSE_HEADER_TIMEOUT: Duration = Duration::from_secs(30);

/// Timeout configuration matching Go `netguard.NewDownloadHTTPClient`.
///
/// `total_timeout` is `None` so large model or plugin archive streams are not aborted.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct DownloadClientConfig {
    pub connect_timeout: Duration,
    pub keepalive: Duration,
    pub tls_handshake_timeout: Duration,
    pub response_header_timeout: Duration,
    pub total_timeout: Option<Duration>,
}

impl Default for DownloadClientConfig {
    fn default() -> Self {
        Self::new()
    }
}

impl DownloadClientConfig {
    /// Returns the default download HTTP client configuration.
    pub fn new() -> Self {
        Self {
            connect_timeout: DOWNLOAD_CONNECT_TIMEOUT,
            keepalive: DOWNLOAD_KEEPALIVE,
            tls_handshake_timeout: DOWNLOAD_TLS_HANDSHAKE_TIMEOUT,
            response_header_timeout: DOWNLOAD_RESPONSE_HEADER_TIMEOUT,
            total_timeout: None,
        }
    }
}

/// Errors produced by SSRF URL validation.
#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum NetGuardError {
    /// Input could not be parsed as a URL.
    #[error("invalid URL: {0}")]
    InvalidUrl(String),
    /// URL scheme is not `http` or `https`.
    #[error("disallowed URL scheme {0:?} (only http and https are allowed)")]
    DisallowedScheme(String),
    /// URL has no host component.
    #[error("URL is missing a host")]
    MissingHost,
    /// Host or resolved IP address is private, loopback, link-local, or otherwise non-public.
    #[error("blocked host or IP address: {0}")]
    BlockedHost(String),
    /// DNS resolution failed or returned no addresses.
    #[error("DNS lookup failed for {host:?}: {message}")]
    DnsLookup { host: String, message: String },
}

/// Trims whitespace and strips surrounding brackets on IPv6 literals.
pub fn normalize_host(host: &str) -> String {
    let h = host.trim();
    if h.len() >= 2 && h.starts_with('[') && h.ends_with(']') {
        let inner = h[1..h.len() - 1].trim();
        if inner.parse::<IpAddr>().is_ok() {
            return inner.to_string();
        }
    }
    h.to_string()
}

/// Reports whether `host` refers to the local loopback interface.
///
/// An empty host is treated as loopback (matching local default host resolution).
pub fn is_loopback_host(host: &str) -> bool {
    let h = normalize_host(host);
    if h.is_empty() || h.eq_ignore_ascii_case("localhost") {
        return true;
    }
    if let Ok(ip) = h.parse::<IpAddr>() {
        return ip.to_canonical().is_loopback();
    }
    false
}

/// Reports whether `host` is an unspecified/all-interfaces bind address.
pub fn is_wildcard_host(host: &str) -> bool {
    let h = normalize_host(host);
    if h == "0.0.0.0" || h == "::" || h == "*" {
        return true;
    }
    if let Ok(ip) = h.parse::<IpAddr>() {
        return ip.to_canonical().is_unspecified();
    }
    false
}

fn split_host_port(raw: &str) -> Option<(&str, &str)> {
    if raw.starts_with('[') {
        let end = raw.find(']')?;
        let rest = &raw[end + 1..];
        let port = rest.strip_prefix(':')?;
        return Some((&raw[..=end], port));
    }
    let (host, port) = raw.rsplit_once(':')?;
    if host.contains(':') {
        return None;
    }
    Some((host, port))
}

/// Reports whether a `host` or `host:port` network address refers to loopback.
///
/// Unlike [`is_loopback_host`], an empty address or empty host (such as `":8765"`) returns `false`.
pub fn is_loopback_addr(addr: &str) -> bool {
    let raw = addr.trim();
    if raw.is_empty() {
        return false;
    }
    let host_part = match split_host_port(raw) {
        Some((h, _)) => h,
        None => raw,
    };
    let host = normalize_host(host_part);
    if host.is_empty() {
        return false;
    }
    is_loopback_host(&host)
}

/// Reports whether an HTTP/WebSocket `Origin` header is permitted when no authentication
/// token/password is configured (empty, `"null"`, `file://`, loopback, or matching a
/// non-wildcard `server_host`).
pub fn is_allowed_local_origin(origin: &str, server_host: &str) -> bool {
    let trimmed = origin.trim();
    if trimmed.is_empty()
        || trimmed.eq_ignore_ascii_case("null")
        || trimmed
            .get(..7)
            .is_some_and(|prefix| prefix.eq_ignore_ascii_case("file://"))
    {
        return true;
    }
    let Ok(parsed) = Url::parse(trimmed) else {
        return false;
    };
    let scheme = parsed.scheme();
    if scheme != "http" && scheme != "https" {
        return false;
    }
    let Some(host_str) = parsed.host_str() else {
        return false;
    };
    let h = normalize_host(host_str);
    if h.is_empty() {
        return false;
    }
    if is_loopback_host(&h) {
        return true;
    }
    let clean_server_host = normalize_host(server_host);
    !clean_server_host.is_empty()
        && !is_wildcard_host(&clean_server_host)
        && h.eq_ignore_ascii_case(&clean_server_host)
}

/// Reports whether `ip` is private, loopback, link-local, unspecified, multicast,
/// reserved, or otherwise non-public (including IPv4-mapped IPv6 and embedded NAT64/6to4).
pub fn is_private_or_loopback_ip(ip: IpAddr) -> bool {
    match ip.to_canonical() {
        IpAddr::V4(v4) => BLOCKED_V4_NETS.iter().any(|net| net.contains(&v4)),
        IpAddr::V6(v6) => {
            if BLOCKED_V6_NETS.iter().any(|net| net.contains(&v6)) {
                return true;
            }
            if NAT64_NET.contains(&v6) {
                let octets = v6.octets();
                let embedded = Ipv4Addr::new(octets[12], octets[13], octets[14], octets[15]);
                return is_private_or_loopback_ip(IpAddr::V4(embedded));
            }
            if SIX_TO_FOUR_NET.contains(&v6) {
                let octets = v6.octets();
                let embedded = Ipv4Addr::new(octets[2], octets[3], octets[4], octets[5]);
                return is_private_or_loopback_ip(IpAddr::V4(embedded));
            }
            false
        }
    }
}

/// Validates URL syntax and rejects non-HTTP(S) schemes, loopback/wildcard hosts,
/// and private/loopback IP literals without performing DNS resolution.
pub fn validate_public_url_syntax(raw_url: &str) -> Result<Url, NetGuardError> {
    let trimmed = raw_url.trim();
    let parsed = Url::parse(trimmed).map_err(|e| NetGuardError::InvalidUrl(e.to_string()))?;

    let scheme = parsed.scheme();
    if scheme != "http" && scheme != "https" {
        return Err(NetGuardError::DisallowedScheme(scheme.to_string()));
    }

    let host_raw = parsed.host_str().ok_or(NetGuardError::MissingHost)?;
    let host = normalize_host(host_raw);
    if host.is_empty() {
        return Err(NetGuardError::MissingHost);
    }

    let lower = host.to_ascii_lowercase();
    if is_loopback_host(&host) || is_wildcard_host(&host) || lower.ends_with(".localhost") {
        return Err(NetGuardError::BlockedHost(host));
    }

    if let Ok(ip) = host.parse::<IpAddr>() {
        if is_private_or_loopback_ip(ip) {
            return Err(NetGuardError::BlockedHost(ip.to_string()));
        }
    }

    Ok(parsed)
}

/// Validates that `raw_url` is an HTTP(S) URL whose host and all DNS-resolved IP
/// addresses are public (not private, loopback, link-local, multicast, or reserved).
pub async fn validate_public_url(raw_url: &str) -> Result<Url, NetGuardError> {
    let parsed = validate_public_url_syntax(raw_url)?;
    let host_raw = parsed.host_str().ok_or(NetGuardError::MissingHost)?;
    let host = normalize_host(host_raw);

    if host.parse::<IpAddr>().is_ok() {
        return Ok(parsed);
    }

    let port = parsed.port_or_known_default().unwrap_or(80);
    let addrs: Vec<_> = tokio::net::lookup_host((host.as_str(), port))
        .await
        .map_err(|e| NetGuardError::DnsLookup {
            host: host.clone(),
            message: e.to_string(),
        })?
        .collect();

    if addrs.is_empty() {
        return Err(NetGuardError::DnsLookup {
            host,
            message: "no addresses returned".to_string(),
        });
    }

    for addr in addrs {
        if is_private_or_loopback_ip(addr.ip()) {
            return Err(NetGuardError::BlockedHost(format!(
                "{host} -> {}",
                addr.ip()
            )));
        }
    }

    Ok(parsed)
}

fn contains_null_byte(path: &Path) -> bool {
    path.to_string_lossy().contains('\0')
}

fn normalize_lexical(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for comp in path.components() {
        match comp {
            Component::Prefix(p) => out.push(p.as_os_str()),
            Component::RootDir => out.push(comp.as_os_str()),
            Component::CurDir => {}
            Component::ParentDir => match out.components().next_back() {
                Some(Component::Normal(_)) => {
                    out.pop();
                }
                Some(Component::RootDir) | Some(Component::Prefix(_)) => {}
                None | Some(Component::ParentDir) | Some(Component::CurDir) => {
                    out.push(Component::ParentDir);
                }
            },
            Component::Normal(s) => out.push(s),
        }
    }
    out
}

fn strictly_inside(base: &Path, target: &Path) -> bool {
    let Ok(rel) = target.strip_prefix(base) else {
        return false;
    };
    if rel.as_os_str().is_empty() {
        return false;
    }
    !rel.components().any(|c| matches!(c, Component::ParentDir))
}

fn resolve_with_symlinks(path: &Path) -> Option<PathBuf> {
    let mut cur = PathBuf::new();
    let mut queue: VecDeque<PathBuf> = path
        .components()
        .map(|c| PathBuf::from(c.as_os_str()))
        .collect();
    let mut hops = 0usize;

    while let Some(part) = queue.pop_front() {
        let Some(comp) = part.components().next() else {
            continue;
        };
        match comp {
            Component::Prefix(p) => cur.push(p.as_os_str()),
            Component::RootDir => cur.push(Component::RootDir),
            Component::CurDir => {}
            Component::ParentDir => match cur.components().next_back() {
                Some(Component::Normal(_)) => {
                    cur.pop();
                }
                Some(Component::RootDir) | Some(Component::Prefix(_)) => {}
                None | Some(Component::ParentDir) | Some(Component::CurDir) => {
                    cur.push(Component::ParentDir);
                }
            },
            Component::Normal(seg) => {
                let candidate = cur.join(seg);
                match std::fs::symlink_metadata(&candidate) {
                    Ok(meta) if meta.file_type().is_symlink() => {
                        hops += 1;
                        if hops > MAX_SYMLINK_HOPS {
                            return None;
                        }
                        let link_target = std::fs::read_link(&candidate).ok()?;
                        if link_target.is_absolute() {
                            cur.clear();
                        }
                        let expanded: Vec<PathBuf> = link_target
                            .components()
                            .map(|c| PathBuf::from(c.as_os_str()))
                            .collect();
                        for seg in expanded.into_iter().rev() {
                            queue.push_front(seg);
                        }
                    }
                    Ok(_) => cur = candidate,
                    Err(e) if e.kind() == io::ErrorKind::NotFound => cur = candidate,
                    Err(_) => return None,
                }
            }
        }
    }

    Some(cur)
}

/// Reports whether `target` resolves strictly inside `base_dir` (excluding `base_dir` itself).
///
/// Defends against both lexical path traversal (`..`) and symlink escapes when `base_dir`
/// exists on disk.
pub fn is_subpath(base_dir: impl AsRef<Path>, target: impl AsRef<Path>) -> bool {
    let base = base_dir.as_ref();
    let tgt = target.as_ref();

    if base.as_os_str().is_empty()
        || tgt.as_os_str().is_empty()
        || contains_null_byte(base)
        || contains_null_byte(tgt)
    {
        return false;
    }

    if base.is_absolute() != tgt.is_absolute() {
        return false;
    }

    let clean_base = normalize_lexical(base);
    let clean_target = normalize_lexical(tgt);
    if !strictly_inside(&clean_base, &clean_target) {
        return false;
    }

    // If base_dir exists on disk, also verify symlink-resolved containment.
    if std::fs::symlink_metadata(base).is_ok() {
        let Some(resolved_base) = resolve_with_symlinks(base) else {
            return false;
        };
        let Some(resolved_target) = resolve_with_symlinks(tgt) else {
            return false;
        };
        return strictly_inside(&resolved_base, &resolved_target);
    }

    true
}

#[cfg(test)]
mod tests {
    use std::net::{Ipv4Addr, Ipv6Addr};
    use std::str::FromStr;

    use super::*;

    #[test]
    fn normalize_and_host_helpers() {
        assert_eq!(normalize_host(" [::1] "), "::1");
        assert_eq!(normalize_host(" example.com "), "example.com");
        assert_eq!(normalize_host("[not-an-ip]"), "[not-an-ip]");

        assert!(is_loopback_host(""));
        assert!(is_loopback_host("localhost"));
        assert!(is_loopback_host("LOCALHOST"));
        assert!(is_loopback_host("127.0.0.1"));
        assert!(is_loopback_host("[::1]"));
        assert!(is_loopback_host("::ffff:127.0.0.1"));
        assert!(!is_loopback_host("192.168.1.10"));

        assert!(is_wildcard_host("0.0.0.0"));
        assert!(is_wildcard_host("[::]"));
        assert!(is_wildcard_host("::ffff:0.0.0.0"));
        assert!(is_wildcard_host("*"));
        assert!(!is_wildcard_host("127.0.0.1"));

        assert!(!is_loopback_addr(""));
        assert!(!is_loopback_addr(":8765"));
        assert!(is_loopback_addr("127.0.0.1:8765"));
        assert!(is_loopback_addr("[::1]:8765"));
        assert!(is_loopback_addr("::1"));
        assert!(is_loopback_addr("localhost"));
        assert!(is_loopback_addr("localhost:8765"));
        assert!(!is_loopback_addr("192.168.1.50:8765"));
    }

    #[test]
    fn allowed_local_origin() {
        assert!(is_allowed_local_origin("", "127.0.0.1"));
        assert!(is_allowed_local_origin("null", "127.0.0.1"));
        assert!(is_allowed_local_origin(
            "file:///C:/overlay.html",
            "127.0.0.1"
        ));
        assert!(is_allowed_local_origin(
            "http://localhost:3000",
            "127.0.0.1"
        ));
        assert!(is_allowed_local_origin(
            "https://127.0.0.1:8765",
            "127.0.0.1"
        ));
        assert!(is_allowed_local_origin("http://[::1]:8765", "127.0.0.1"));
        assert!(is_allowed_local_origin(
            "http://192.168.1.42:8765",
            "192.168.1.42"
        ));

        assert!(!is_allowed_local_origin(
            "https://evil.example.com",
            "127.0.0.1"
        ));
        assert!(!is_allowed_local_origin("https://0.0.0.0:8765", "0.0.0.0"));
        assert!(!is_allowed_local_origin("javascript:alert(1)", "127.0.0.1"));
    }

    #[test]
    fn subpath_lexical_and_traversal() {
        let tmp = tempfile::tempdir().expect("tempdir should succeed");
        let base = tmp.path();

        assert!(is_subpath(base, base.join("sub").join("file.txt")));
        assert!(!is_subpath(base, base));
        assert!(!is_subpath(base, base.parent().expect("has parent")));
        assert!(!is_subpath(base, base.join("..").join("escape.txt")));
        assert!(!is_subpath(
            base,
            format!("{}_sibling/file.txt", base.display())
        ));
        assert!(!is_subpath(base, base.join("bad\0name.txt")));
        assert!(!is_subpath(base, "relative/file.txt"));
    }

    #[cfg(unix)]
    #[test]
    fn subpath_symlink_containment() {
        use std::os::unix::fs::symlink;

        let base = tempfile::tempdir().expect("base tempdir");
        let outside = tempfile::tempdir().expect("outside tempdir");

        let secret = outside.path().join("secret.txt");
        std::fs::write(&secret, b"nope").expect("write secret");

        let inside_dir = base.path().join("inside");
        std::fs::create_dir(&inside_dir).expect("mkdir inside");
        let inside_file = inside_dir.join("ok.txt");
        std::fs::write(&inside_file, b"ok").expect("write inside");

        // Symlink to outside file.
        let escape_file = base.path().join("escape_file");
        symlink(&secret, &escape_file).expect("symlink file");
        assert!(!is_subpath(base.path(), &escape_file));

        // Symlink to outside directory with non-existent child.
        let escape_dir = base.path().join("escape_dir");
        symlink(outside.path(), &escape_dir).expect("symlink dir");
        assert!(!is_subpath(base.path(), escape_dir.join("new.txt")));

        // Dangling symlink pointing outside base.
        let dangling_out = base.path().join("dangling_out");
        symlink(outside.path().join("future.txt"), &dangling_out).expect("dangling symlink");
        assert!(!is_subpath(base.path(), &dangling_out));

        // Relative dangling symlink escaping base.
        let dangling_rel = base.path().join("dangling_rel");
        symlink("../outside_future.txt", &dangling_rel).expect("relative dangling symlink");
        assert!(!is_subpath(base.path(), &dangling_rel));

        // Symlink resolving strictly inside base.
        let ok_link = base.path().join("ok_link");
        symlink(&inside_file, &ok_link).expect("ok symlink");
        assert!(is_subpath(base.path(), &ok_link));

        // Self-referential symlink loop must not hang or pass.
        let loop_a = base.path().join("loop_a");
        let loop_b = base.path().join("loop_b");
        symlink(&loop_b, &loop_a).expect("loop_a");
        symlink(&loop_a, &loop_b).expect("loop_b");
        assert!(!is_subpath(base.path(), &loop_a));
    }

    #[test]
    fn download_http_client_config() {
        let cfg = DownloadClientConfig::new();
        assert_eq!(cfg.total_timeout, None);
        assert_eq!(cfg.connect_timeout, Duration::from_secs(15));
        assert_eq!(cfg.keepalive, Duration::from_secs(30));
        assert_eq!(cfg.tls_handshake_timeout, Duration::from_secs(15));
        assert_eq!(cfg.response_header_timeout, Duration::from_secs(30));
        assert_eq!(cfg, DownloadClientConfig::default());
    }

    #[test]
    fn private_or_loopback_ip_checks() {
        let blocked_v4 = [
            "0.0.0.0",
            "10.0.0.1",
            "100.64.0.1",
            "127.0.0.1",
            "127.255.255.254",
            "169.254.169.254",
            "172.16.0.1",
            "172.31.255.255",
            "192.0.0.1",
            "192.168.1.1",
            "198.18.0.1",
            "224.0.0.1",
            "240.0.0.1",
            "255.255.255.255",
        ];
        for raw in blocked_v4 {
            let ip = IpAddr::V4(Ipv4Addr::from_str(raw).expect("valid v4"));
            assert!(is_private_or_loopback_ip(ip), "expected blocked: {raw}");
        }

        let allowed_v4 = [
            "1.1.1.1",
            "8.8.8.8",
            "93.184.216.34",
            "172.15.255.255",
            "172.32.0.0",
        ];
        for raw in allowed_v4 {
            let ip = IpAddr::V4(Ipv4Addr::from_str(raw).expect("valid v4"));
            assert!(!is_private_or_loopback_ip(ip), "expected allowed: {raw}");
        }

        let blocked_v6 = [
            "::",
            "::1",
            "::ffff:127.0.0.1",
            "::ffff:10.0.0.5",
            "::ffff:169.254.169.254",
            "fc00::1",
            "fd12:3456::1",
            "fe80::1",
            "ff02::1",
            "64:ff9b::127.0.0.1",
            "2002:7f00:0001::1",
        ];
        for raw in blocked_v6 {
            let ip = IpAddr::V6(Ipv6Addr::from_str(raw).expect("valid v6"));
            assert!(is_private_or_loopback_ip(ip), "expected blocked: {raw}");
        }

        let allowed_v6 = ["2606:2800:220:1:248:1893:25c8:1946", "::ffff:8.8.8.8"];
        for raw in allowed_v6 {
            let ip = IpAddr::V6(Ipv6Addr::from_str(raw).expect("valid v6"));
            assert!(!is_private_or_loopback_ip(ip), "expected allowed: {raw}");
        }
    }

    #[test]
    fn validate_public_url_syntax_checks() {
        assert!(validate_public_url_syntax("https://example.com/hook").is_ok());
        assert!(validate_public_url_syntax("http://93.184.216.34:8080/api").is_ok());

        assert!(matches!(
            validate_public_url_syntax("file:///etc/passwd"),
            Err(NetGuardError::DisallowedScheme(_))
        ));
        assert!(matches!(
            validate_public_url_syntax("http://localhost:8080"),
            Err(NetGuardError::BlockedHost(_))
        ));
        assert!(matches!(
            validate_public_url_syntax("http://sub.localhost/test"),
            Err(NetGuardError::BlockedHost(_))
        ));
        assert!(matches!(
            validate_public_url_syntax("http://127.0.0.1/admin"),
            Err(NetGuardError::BlockedHost(_))
        ));
        assert!(matches!(
            validate_public_url_syntax("http://169.254.169.254/latest/meta-data/"),
            Err(NetGuardError::BlockedHost(_))
        ));
        assert!(matches!(
            validate_public_url_syntax("http://[::1]:9000/"),
            Err(NetGuardError::BlockedHost(_))
        ));
        assert!(matches!(
            validate_public_url_syntax("not a url"),
            Err(NetGuardError::InvalidUrl(_))
        ));
    }

    #[tokio::test]
    async fn validate_public_url_blocks_loopback_without_network() {
        assert!(matches!(
            validate_public_url("http://127.0.0.1:8080/x").await,
            Err(NetGuardError::BlockedHost(_))
        ));
        assert!(matches!(
            validate_public_url("http://localhost/x").await,
            Err(NetGuardError::BlockedHost(_))
        ));
        assert!(validate_public_url("https://8.8.8.8/").await.is_ok());
    }
}
