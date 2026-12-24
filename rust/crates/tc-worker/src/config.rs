//! Worker configuration schema, defaults, atomic JSON load/save, URL parsing,
//! interface classification, and bearer token generation.
//!
//! Ported from Go `internal/worker/config.go`.

use std::collections::HashSet;
use std::io::Write;
use std::net::{IpAddr, Ipv4Addr, UdpSocket};
use std::path::{Path, PathBuf};
use std::time::Duration;

use rand::RngCore;
use serde::{Deserialize, Serialize};
use tc_config::{DEFAULT_OLLAMA_MODEL, DEFAULT_OLLAMA_URL};
use tc_remote::{DEFAULT_DISCOVERY_PORT, DEFAULT_MAX_CUSTOM_BLENDS, DEFAULT_PORT};
use tc_stt::{default_stt_model_dir, normalize_model_family, DEFAULT_MODEL_FAMILY};
use tc_tts::{default_model_dir, DEFAULT_MAX_CLAUSE_WORDS};

/// Canonical application identifier used for worker data/config directories.
pub const APP_ID: &str = "com.github.mrpoundsign.towncrier-worker";

fn is_false(b: &bool) -> bool {
    !*b
}

/// Persisted and CLI-overridable configuration for the remote processing worker.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct Config {
    pub listen: String,
    pub discovery_port: u16,
    pub name: String,
    pub model_dir: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub tts_models: Vec<String>,
    pub stt_model_dir: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub stt_model: String,
    pub use_gpu: bool,
    #[serde(rename = "tts_gpu", skip_serializing_if = "Option::is_none")]
    pub tts_use_gpu: Option<bool>,
    pub threads: i32,
    pub max_clause_words: i32,
    pub idle_unload_minutes: i32,
    pub ollama_url: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub ollama_urls: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub llm_ollama_urls: Vec<String>,
    pub translate_model: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub translate_prompt_file: String,
    pub whisper_url: String,
    pub update_check_interval: String,
    pub update_idle_duration: String,
    pub blend_idle_duration: String,
    pub max_custom_blends: usize,
    pub token: String,
    #[serde(skip_serializing_if = "is_false")]
    pub peer_only: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub tts_peer_urls: Vec<String>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub tts_peer_token: String,
    #[serde(skip_serializing_if = "is_false")]
    pub discover_tts_peers: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub disable_stt: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub disable_translate: bool,
    pub auto_start_server: bool,
    pub minimize_to_tray_on_close: bool,
    pub auto_start_ollama: bool,
    pub start_at_login: bool,
    pub start_minimized: bool,
}

impl Default for Config {
    fn default() -> Self {
        default_config()
    }
}

/// Network interface and HTTP URL exposed by the worker.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct BoundAddress {
    pub interface: String,
    pub url: String,
    #[serde(rename = "virtual", skip_serializing_if = "is_false")]
    pub virtual_iface: bool,
}

/// Candidate bound address paired with its sorting tier (0 = physical RFC1918, 1 = physical public, 2 = virtual/VPN).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BoundCandidate {
    pub addr: BoundAddress,
    pub tier: i32,
}

impl Config {
    /// Returns whether TTS should use GPU acceleration, honoring the explicit
    /// `tts_use_gpu` override when set and falling back to `use_gpu`.
    pub fn effective_tts_use_gpu(&self) -> bool {
        self.tts_use_gpu.unwrap_or(self.use_gpu)
    }

    /// Returns the normalized list of Ollama endpoint URLs for translation
    /// (and general LLM chat unless `llm_ollama_urls` is set), falling back to `DEFAULT_OLLAMA_URL`.
    pub fn effective_ollama_urls(&self) -> Vec<String> {
        let from_list = parse_ollama_url_list(&self.ollama_urls);
        if !from_list.is_empty() {
            return from_list;
        }
        let from_single = parse_ollama_url_list(&[&self.ollama_url]);
        if !from_single.is_empty() {
            return from_single;
        }
        vec![DEFAULT_OLLAMA_URL.to_string()]
    }

    /// Returns the normalized list of dedicated Ollama endpoint URLs for `/v1/llm/chat`,
    /// or empty when `/v1/llm/chat` should share the main Ollama pool.
    pub fn effective_llm_ollama_urls(&self) -> Vec<String> {
        parse_ollama_url_list(&self.llm_ollama_urls)
    }

    /// Returns the normalized list of remote peer worker URLs for non-local TTS requests.
    pub fn effective_tts_peer_urls(&self) -> Vec<String> {
        parse_ollama_url_list(&self.tts_peer_urls)
    }

    /// Returns the bearer token used when connecting to peer TTS workers,
    /// falling back to `token` when `tts_peer_token` is empty.
    pub fn effective_tts_peer_token(&self) -> String {
        let t = self.tts_peer_token.trim();
        if !t.is_empty() {
            t.to_string()
        } else {
            self.token.trim().to_string()
        }
    }

    /// Returns the normalized list of server-allowed TTS model families,
    /// or empty when all installed/requested TTS families are permitted.
    pub fn effective_tts_models(&self) -> Vec<String> {
        parse_tts_models(&self.tts_models)
    }
}

fn parse_env_bool(name: &str) -> bool {
    let raw = std::env::var(name).unwrap_or_default();
    parse_bool_str(&raw).unwrap_or(false)
}

fn parse_bool_str(raw: &str) -> Option<bool> {
    match raw.trim().to_ascii_lowercase().as_str() {
        "1" | "t" | "true" => Some(true),
        "0" | "f" | "false" => Some(false),
        _ => None,
    }
}

fn resolve_hostname() -> String {
    std::env::var("COMPUTERNAME")
        .or_else(|_| std::env::var("HOSTNAME"))
        .ok()
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| "towncrier-worker".to_string())
}

/// Returns the default worker configuration, incorporating `TOWNCRIER_*` environment variables.
pub fn default_config() -> Config {
    let host = resolve_hostname();
    let cpus = std::thread::available_parallelism()
        .map(|n| n.get() as i32)
        .unwrap_or(4);
    let threads = (cpus / 2).clamp(4, 8);

    let stt_model = match std::env::var("TOWNCRIER_STT_MODEL") {
        Ok(val) if !val.trim().is_empty() => normalize_model_family(val.trim()).to_string(),
        _ => DEFAULT_MODEL_FAMILY.to_string(),
    };
    let translate_model = match std::env::var("TOWNCRIER_TRANSLATE_MODEL") {
        Ok(val) if !val.trim().is_empty() => val.trim().to_string(),
        _ => DEFAULT_OLLAMA_MODEL.to_string(),
    };
    let tts_use_gpu = std::env::var("TOWNCRIER_TTS_GPU")
        .ok()
        .and_then(|v| parse_bool_str(&v));

    let mut ollama_url = DEFAULT_OLLAMA_URL.to_string();
    let mut ollama_urls = Vec::new();
    if let Ok(env_urls) = std::env::var("TOWNCRIER_OLLAMA_URLS") {
        let parsed = parse_ollama_url_list(&[env_urls]);
        if !parsed.is_empty() {
            ollama_url = parsed[0].clone();
            ollama_urls = parsed;
        }
    }

    let llm_ollama_urls = parse_ollama_url_list(&[
        std::env::var("TOWNCRIER_LLM_OLLAMA_URLS").unwrap_or_default(),
        std::env::var("TOWNCRIER_LLM_OLLAMA_URL").unwrap_or_default(),
    ]);
    let tts_models = parse_tts_models(&[std::env::var("TOWNCRIER_TTS_MODELS").unwrap_or_default()]);
    let tts_peer_urls = parse_ollama_url_list(&[
        std::env::var("TOWNCRIER_TTS_PEER_URLS").unwrap_or_default(),
        std::env::var("TOWNCRIER_TTS_PEER_URL").unwrap_or_default(),
    ]);

    Config {
        listen: format_listen_addr(DEFAULT_PORT),
        discovery_port: DEFAULT_DISCOVERY_PORT,
        name: host,
        model_dir: default_model_dir().to_string_lossy().into_owned(),
        tts_models,
        stt_model_dir: default_stt_model_dir().to_string_lossy().into_owned(),
        stt_model,
        use_gpu: true,
        tts_use_gpu,
        threads,
        max_clause_words: DEFAULT_MAX_CLAUSE_WORDS,
        idle_unload_minutes: 0,
        ollama_url,
        ollama_urls,
        llm_ollama_urls,
        translate_model,
        translate_prompt_file: std::env::var("TOWNCRIER_TRANSLATE_PROMPT_FILE").unwrap_or_default(),
        whisper_url: std::env::var("TOWNCRIER_WHISPER_URL").unwrap_or_default(),
        update_check_interval: "30m".to_string(),
        update_idle_duration: "1h".to_string(),
        blend_idle_duration: "24h".to_string(),
        max_custom_blends: DEFAULT_MAX_CUSTOM_BLENDS,
        token: std::env::var("TOWNCRIER_REMOTE_TOKEN").unwrap_or_default(),
        peer_only: parse_env_bool("TOWNCRIER_PEER_ONLY"),
        tts_peer_urls,
        tts_peer_token: std::env::var("TOWNCRIER_TTS_PEER_TOKEN").unwrap_or_default(),
        discover_tts_peers: parse_env_bool("TOWNCRIER_DISCOVER_TTS_PEERS"),
        disable_stt: parse_env_bool("TOWNCRIER_DISABLE_STT"),
        disable_translate: parse_env_bool("TOWNCRIER_DISABLE_TRANSLATE"),
        auto_start_server: true,
        minimize_to_tray_on_close: true,
        auto_start_ollama: false,
        start_at_login: false,
        start_minimized: false,
    }
}

/// Returns the default per-user JSON configuration path for the worker.
pub fn default_config_path() -> PathBuf {
    if let Some(dir) = dirs::config_dir() {
        return dir.join(APP_ID).join("worker.json");
    }
    PathBuf::from(".").join(APP_ID).join("worker.json")
}

/// Reads a JSON worker config file merged on top of [`default_config`].
/// If the file does not exist, returns `default_config()`.
pub fn load_config(path: impl AsRef<Path>) -> Result<Config, String> {
    let mut cfg = default_config();
    let p = path.as_ref();
    if p.as_os_str().is_empty() || p.to_string_lossy().trim().is_empty() {
        return Ok(cfg);
    }
    let data = match std::fs::read_to_string(p) {
        Ok(d) => d,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(cfg),
        Err(e) => return Err(format!("read config {}: {e}", p.display())),
    };
    if data.trim().is_empty() {
        return Ok(cfg);
    }

    let overlay: serde_json::Value =
        serde_json::from_str(&data).map_err(|e| format!("parse config {}: {e}", p.display()))?;

    let mut clear_legacy_ollama_urls = false;
    if let Some(obj) = overlay.as_object() {
        if obj.contains_key("ollama_url") && !obj.contains_key("ollama_urls") {
            clear_legacy_ollama_urls = true;
            cfg.ollama_urls.clear();
        }
    }

    let mut base =
        serde_json::to_value(&cfg).map_err(|e| format!("serialize default config: {e}"))?;
    merge_json(&mut base, overlay);
    if clear_legacy_ollama_urls {
        if let Some(obj) = base.as_object_mut() {
            obj.insert(
                "ollama_urls".to_string(),
                serde_json::Value::Array(Vec::new()),
            );
        }
    }
    let mut merged: Config = serde_json::from_value(base)
        .map_err(|e| format!("deserialize merged config {}: {e}", p.display()))?;
    if clear_legacy_ollama_urls {
        merged.ollama_urls.clear();
    }

    if merged.stt_model.trim().is_empty() {
        merged.stt_model = DEFAULT_MODEL_FAMILY.to_string();
    } else {
        merged.stt_model = normalize_model_family(&merged.stt_model).to_string();
    }
    if merged.translate_model.trim().is_empty() {
        merged.translate_model = DEFAULT_OLLAMA_MODEL.to_string();
    }
    Ok(merged)
}

fn merge_json(base: &mut serde_json::Value, overlay: serde_json::Value) {
    match (base, overlay) {
        (serde_json::Value::Object(base_map), serde_json::Value::Object(over_map)) => {
            for (k, v) in over_map {
                if v.is_null() {
                    base_map.remove(&k);
                    continue;
                }
                match base_map.get_mut(&k) {
                    Some(existing) if existing.is_object() && v.is_object() => {
                        merge_json(existing, v);
                    }
                    _ => {
                        base_map.insert(k, v);
                    }
                }
            }
        }
        (base_slot, over) => {
            *base_slot = over;
        }
    }
}

/// Atomically writes `cfg` as indented JSON to `path`.
pub fn save_config(path: impl AsRef<Path>, cfg: &Config) -> Result<(), String> {
    let p = path.as_ref();
    let dir = p
        .parent()
        .filter(|d| !d.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));
    std::fs::create_dir_all(dir)
        .map_err(|e| format!("create config dir {}: {e}", dir.display()))?;

    let mut payload =
        serde_json::to_vec_pretty(cfg).map_err(|e| format!("marshal worker config: {e}"))?;
    payload.push(b'\n');

    let tmp_name = format!(".worker-config-{}.tmp", generate_token());
    let tmp_path = dir.join(tmp_name);
    let write_res = (|| -> std::io::Result<()> {
        let mut f = std::fs::File::create(&tmp_path)?;
        f.write_all(&payload)?;
        f.sync_all()?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = std::fs::set_permissions(&tmp_path, std::fs::Permissions::from_mode(0o600));
        }
        drop(f);
        std::fs::rename(&tmp_path, p)?;
        Ok(())
    })();

    if let Err(e) = write_res {
        let _ = std::fs::remove_file(&tmp_path);
        return Err(format!("save config {}: {e}", p.display()));
    }
    Ok(())
}

/// Splits raw endpoint strings on commas, semicolons, or newlines, trims whitespace and
/// trailing slashes, and deduplicates while preserving order.
pub fn parse_ollama_url_list<S: AsRef<str>>(raw: &[S]) -> Vec<String> {
    let mut out = Vec::new();
    let mut seen = HashSet::new();
    for item in raw {
        for part in item.as_ref().split([',', ';', '\n', '\r']) {
            let u = part.trim().trim_end_matches('/');
            if u.is_empty() {
                continue;
            }
            if seen.insert(u.to_string()) {
                out.push(u.to_string());
            }
        }
    }
    out
}

/// Normalizes TTS model family allowlist entries (maps legacy `kokoro_intl` to `kokoro`).
pub fn parse_tts_models<S: AsRef<str>>(raw: &[S]) -> Vec<String> {
    let mut out = Vec::new();
    let mut seen = HashSet::new();
    for item in raw {
        for part in item.as_ref().split([',', ';', '\n', '\r']) {
            let mut fam = part.trim().to_ascii_lowercase();
            if fam == "kokoro_intl" {
                fam = "kokoro".to_string();
            }
            if fam.is_empty() {
                continue;
            }
            if seen.insert(fam.clone()) {
                out.push(fam);
            }
        }
    }
    out
}

/// Extracts the TCP port from a listen address such as `":8770"` or `"0.0.0.0:8770"`.
pub fn parse_port(listen: &str) -> u16 {
    let trimmed = listen.trim();
    if trimmed.is_empty() {
        return DEFAULT_PORT;
    }
    if let Ok(p) = trimmed.parse::<u16>() {
        if p > 0 {
            return p;
        }
    }
    let port_str = if trimmed.starts_with('[') {
        trimmed
            .find(']')
            .and_then(|idx| trimmed[idx + 1..].strip_prefix(':'))
    } else {
        trimmed.rsplit_once(':').map(|(_, p)| p)
    };
    match port_str.and_then(|s| s.parse::<u16>().ok()) {
        Some(p) if p > 0 => p,
        _ => DEFAULT_PORT,
    }
}

/// Normalizes a Go-style listen address (e.g. `":8770"`) to a Rust `SocketAddr`-parsable
/// bind string (e.g. `"0.0.0.0:8770"`).
pub fn normalize_bind_addr(listen: &str) -> String {
    let trimmed = listen.trim();
    if trimmed.is_empty() {
        return format!("0.0.0.0:{DEFAULT_PORT}");
    }
    if let Some(port) = trimmed.strip_prefix(':') {
        return format!("0.0.0.0:{port}");
    }
    if let Ok(p) = trimmed.parse::<u16>() {
        return format!("0.0.0.0:{p}");
    }
    trimmed.to_string()
}

/// Returns `":<port>"`, falling back to `DEFAULT_PORT` if `port == 0`.
pub fn format_listen_addr(port: u16) -> String {
    let p = if port == 0 { DEFAULT_PORT } else { port };
    format!(":{p}")
}

const VIRTUAL_ADAPTER_HINTS: &[&str] = &[
    "vethernet",
    "wsl",
    "hyper-v",
    "docker",
    "tailscale",
    "zerotier",
    "vmware",
    "virtualbox",
    "vbox",
    "wireguard",
    "nordlynx",
    "tun",
    "tap",
    "utun",
    "br-",
    "veth",
];

fn is_virtual_or_vpn_interface(iface_name: &str, ipv4: Ipv4Addr) -> bool {
    let lower = iface_name.trim().to_ascii_lowercase();
    if VIRTUAL_ADAPTER_HINTS.iter().any(|h| lower.contains(h)) {
        return true;
    }
    let oct = ipv4.octets();
    // CGNAT 100.64.0.0/10 (used by Tailscale and similar overlays).
    oct[0] == 100 && (64..=127).contains(&oct[1])
}

/// Sorts candidate bound addresses with physical RFC1918 LAN adapters first and virtual/VPN last.
pub fn sort_bound_candidates(mut cands: Vec<BoundCandidate>) -> Vec<BoundAddress> {
    cands.sort_by(|a, b| {
        a.tier
            .cmp(&b.tier)
            .then_with(|| {
                a.addr
                    .interface
                    .to_ascii_lowercase()
                    .cmp(&b.addr.interface.to_ascii_lowercase())
            })
            .then_with(|| a.addr.url.cmp(&b.addr.url))
    });
    cands.into_iter().map(|c| c.addr).collect()
}

/// Classifies an interface name and IP address into a sortable [`BoundCandidate`].
pub fn classify_bound_address(
    iface_name: &str,
    ip: IpAddr,
    port_str: &str,
) -> Option<BoundCandidate> {
    let v4 = match ip.to_canonical() {
        IpAddr::V4(addr) => addr,
        IpAddr::V6(_) => return None,
    };
    if v4.is_loopback() || v4.is_link_local() || v4.is_unspecified() {
        return None;
    }
    let virtual_iface = is_virtual_or_vpn_interface(iface_name, v4);
    let tier = if !virtual_iface && v4.is_private() {
        0
    } else if !virtual_iface {
        1
    } else {
        2
    };
    let name = {
        let t = iface_name.trim();
        if t.is_empty() {
            "Interface".to_string()
        } else {
            t.to_string()
        }
    };
    Some(BoundCandidate {
        addr: BoundAddress {
            interface: name,
            url: format!("http://{v4}:{port_str}"),
            virtual_iface,
        },
        tier,
    })
}

/// Discovers candidate non-loopback IPv4 `http://<ip>:<port>` URLs using safe std UDP routing
/// (no unsafe FFI interface enumeration). Falls back to `127.0.0.1` when offline.
pub fn local_bound_addresses(port: u16) -> Vec<BoundAddress> {
    let p = if port == 0 { DEFAULT_PORT } else { port };
    let port_str = p.to_string();
    let mut cands = Vec::new();
    let mut seen = HashSet::new();

    for probe in ["192.168.1.1:80", "10.0.0.1:80", "8.8.8.8:80"] {
        if let Ok(sock) = UdpSocket::bind("0.0.0.0:0") {
            if sock.connect(probe).is_ok() {
                if let Ok(local_addr) = sock.local_addr() {
                    if let Some(cand) = classify_bound_address("LAN", local_addr.ip(), &port_str) {
                        if seen.insert(cand.addr.url.clone()) {
                            cands.push(cand);
                        }
                    }
                }
            }
        }
    }

    if cands.is_empty() {
        return vec![BoundAddress {
            interface: "Localhost".to_string(),
            url: format!("http://127.0.0.1:{port_str}"),
            virtual_iface: false,
        }];
    }
    sort_bound_candidates(cands)
}

/// Returns candidate `http://<ip>:<port>` LAN URLs sorted with physical RFC1918 first.
pub fn local_lan_urls(port: u16) -> Vec<String> {
    local_bound_addresses(port)
        .into_iter()
        .map(|b| b.url)
        .collect()
}

/// Returns the best LAN URL for connecting clients to this worker.
pub fn primary_lan_url(port: u16) -> String {
    local_lan_urls(port)
        .into_iter()
        .next()
        .unwrap_or_else(|| format!("http://127.0.0.1:{}", port.max(1)))
}

/// Generates a cryptographically random 32-character hex bearer token.
pub fn generate_token() -> String {
    let mut buf = [0u8; 16];
    rand::rngs::OsRng.fill_bytes(&mut buf);
    hex::encode(buf)
}

/// Parses a Go-style duration string (e.g. `"30m"`, `"1h"`, `"24h"`, `"1h30m"`, `"500ms"`).
pub fn parse_go_duration(raw: &str) -> Option<Duration> {
    let s = raw.trim();
    if s.is_empty() || s.starts_with('-') {
        return None;
    }
    if s == "0" {
        return Some(Duration::ZERO);
    }
    let bytes = s.as_bytes();
    let mut i = 0;
    let mut total_nanos: u128 = 0;
    while i < bytes.len() {
        let num_start = i;
        while i < bytes.len() && (bytes[i].is_ascii_digit() || bytes[i] == b'.') {
            i += 1;
        }
        if i == num_start {
            return None;
        }
        let val: f64 = s[num_start..i].parse().ok()?;
        let unit_start = i;
        while i < bytes.len() && !bytes[i].is_ascii_digit() && bytes[i] != b'.' {
            i += 1;
        }
        let mult_ns: f64 = match &s[unit_start..i] {
            "ns" => 1.0,
            "us" | "µs" | "μs" => 1_000.0,
            "ms" => 1_000_000.0,
            "s" => 1_000_000_000.0,
            "m" => 60.0 * 1_000_000_000.0,
            "h" => 3600.0 * 1_000_000_000.0,
            _ => return None,
        };
        total_nanos = total_nanos.saturating_add((val * mult_ns) as u128);
    }
    let secs = (total_nanos / 1_000_000_000) as u64;
    let subsec = (total_nanos % 1_000_000_000) as u32;
    Some(Duration::new(secs, subsec))
}
