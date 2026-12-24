//! Stream bot matcher, ignore/allow override evaluation, and broadcaster detection.
//!
//! Ported from Go `pkg/bots/matcher.go`.

use std::collections::{HashMap, HashSet};
use std::fmt;
use std::fs;
use std::path::Path;
use std::sync::OnceLock;

use parking_lot::{Mutex, RwLock};
use serde::Deserialize;
use tc_chat::{Event, EventKind};
use tc_config::{lookup_viewer, Config};

pub(crate) const DEFAULT_KNOWN_BOTS_JSON: &str = include_str!("known_bots.json");

#[derive(Debug, Default, Deserialize)]
#[serde(default)]
struct KnownBotsFile {
    version: i32,
    global: Vec<String>,
    platforms: HashMap<String, Vec<String>>,
}

/// Errors returned while loading or parsing a known-bots list.
#[derive(Debug)]
pub enum BotError {
    /// Failed to parse known-bots JSON.
    Parse(String),
    /// Structured known-bots JSON had no platform or global entries.
    EmptyVersionedList { version: i32 },
    /// Filesystem I/O error reading or writing the cache file.
    Io(std::io::Error),
}

impl fmt::Display for BotError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Parse(msg) => write!(f, "unmarshal known bots: {msg}"),
            Self::EmptyVersionedList { version } => {
                write!(
                    f,
                    "known bots version {version} has no platforms or global entries"
                )
            }
            Self::Io(err) => write!(f, "{err}"),
        }
    }
}

impl std::error::Error for BotError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Io(err) => Some(err),
            _ => None,
        }
    }
}

impl From<std::io::Error> for BotError {
    fn from(err: std::io::Error) -> Self {
        Self::Io(err)
    }
}

pub(crate) struct MatcherState {
    pub(crate) version: i32,
    pub(crate) cached_version: i32,
    pub(crate) global_known: HashSet<String>,
    pub(crate) known_by_platform: HashMap<String, HashSet<String>>,
}

/// Identifies stream bots and evaluates ignore/allow rules for chat messages.
///
/// Lock ordering: always acquire `persist_mu` before `state`.
pub struct Matcher {
    pub(crate) state: RwLock<MatcherState>,
    pub(crate) persist_mu: Mutex<()>,
}

impl fmt::Debug for Matcher {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let st = self.state.read();
        f.debug_struct("Matcher")
            .field("version", &st.version)
            .field("cached_version", &st.cached_version)
            .field("global_count", &st.global_known.len())
            .field("platform_count", &st.known_by_platform.len())
            .finish()
    }
}

impl Default for Matcher {
    fn default() -> Self {
        Self::new().expect("embedded known_bots.json must be valid")
    }
}

static DEFAULT_MATCHER: OnceLock<Option<Matcher>> = OnceLock::new();

fn get_default_matcher() -> Option<&'static Matcher> {
    DEFAULT_MATCHER.get_or_init(|| Matcher::new().ok()).as_ref()
}

pub(crate) fn normalize_bot_name(name: &str) -> String {
    let trimmed = name.trim();
    trimmed.strip_prefix('@').unwrap_or(trimmed).to_lowercase()
}

pub(crate) fn normalize_platform(platform: &str) -> String {
    let p = platform.trim().to_lowercase();
    match p.as_str() {
        "" | "*" | "all" | "all platforms" => "all".to_string(),
        _ => p,
    }
}

fn is_recognized_bot_platform(p: &str) -> bool {
    matches!(
        p.trim().to_lowercase().as_str(),
        "all" | "all platforms" | "*" | "twitch" | "youtube" | "kick" | "tiktok"
    )
}

/// Parses a custom bot entry in either `"platform:username"` or `"username"` format.
/// Plain usernames without a recognized platform prefix default to `"all"`.
pub fn parse_custom_bot_entry(raw: &str) -> (String, String) {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return ("all".to_string(), String::new());
    }
    if let Some((plat, name)) = trimmed.split_once(':') {
        if is_recognized_bot_platform(plat) {
            return (normalize_platform(plat), normalize_bot_name(name));
        }
    }
    ("all".to_string(), normalize_bot_name(trimmed))
}

/// Formats a platform and username into a canonical custom bot config entry.
/// Entries for `"all"` platforms omit the prefix for backwards compatibility.
pub fn format_custom_bot_entry(platform: &str, username: &str) -> String {
    let plat = normalize_platform(platform);
    let name = normalize_bot_name(username);
    if name.is_empty() {
        return String::new();
    }
    if plat == "all" {
        return name;
    }
    format!("{plat}:{name}")
}

pub(crate) type ParsedKnownBots = (i32, HashSet<String>, HashMap<String, HashSet<String>>);

pub(crate) fn parse_known_bots_json(data: &[u8]) -> Result<ParsedKnownBots, BotError> {
    let mut global = HashSet::new();
    let mut by_platform: HashMap<String, HashSet<String>> = HashMap::new();

    if let Ok(structured) = serde_json::from_slice::<KnownBotsFile>(data) {
        if structured.version > 0
            || !structured.platforms.is_empty()
            || !structured.global.is_empty()
        {
            if structured.platforms.is_empty() && structured.global.is_empty() {
                return Err(BotError::EmptyVersionedList {
                    version: structured.version,
                });
            }
            for b in structured.global {
                let n = normalize_bot_name(&b);
                if !n.is_empty() {
                    global.insert(n);
                }
            }
            for (plat, list) in structured.platforms {
                let p = normalize_platform(&plat);
                if p == "all" {
                    for b in list {
                        let n = normalize_bot_name(&b);
                        if !n.is_empty() {
                            global.insert(n);
                        }
                    }
                    continue;
                }
                let set = by_platform.entry(p).or_default();
                for b in list {
                    let n = normalize_bot_name(&b);
                    if !n.is_empty() {
                        set.insert(n);
                    }
                }
            }
            return Ok((structured.version, global, by_platform));
        }
    }

    let legacy: Vec<String> =
        serde_json::from_slice(data).map_err(|e| BotError::Parse(e.to_string()))?;
    for b in legacy {
        let n = normalize_bot_name(&b);
        if !n.is_empty() {
            global.insert(n);
        }
    }
    Ok((0, global, by_platform))
}

impl Matcher {
    /// Creates a new bot matcher initialized with the embedded `known_bots.json`.
    pub fn new() -> Result<Self, BotError> {
        let (version, global_known, known_by_platform) =
            parse_known_bots_json(DEFAULT_KNOWN_BOTS_JSON.as_bytes())?;
        Ok(Self {
            state: RwLock::new(MatcherState {
                version,
                cached_version: 0,
                global_known,
                known_by_platform,
            }),
            persist_mu: Mutex::new(()),
        })
    }

    /// Returns the active known-bots list version.
    pub fn version(&self) -> i32 {
        self.state.read().version
    }

    /// Loads a cached `known_bots.json` file from disk if it exists and is newer than
    /// the current list.
    pub fn load_cache(&self, cache_path: &Path) -> Result<(), BotError> {
        if cache_path.to_str().is_some_and(|s| s.trim().is_empty())
            || cache_path.as_os_str().is_empty()
        {
            return Ok(());
        }
        let _persist_guard = self.persist_mu.lock();

        let data = match fs::read(cache_path) {
            Ok(bytes) => bytes,
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => return Ok(()),
            Err(err) => return Err(BotError::Io(err)),
        };

        let (ver, global, by_platform) = parse_known_bots_json(&data)?;
        let mut st = self.state.write();
        if ver > st.cached_version {
            st.cached_version = ver;
        }
        if ver > st.version {
            st.version = ver;
            st.global_known = global;
            st.known_by_platform = by_platform;
        }
        Ok(())
    }

    /// Determines whether a chat message should be discarded due to bot filtering.
    pub fn should_ignore(&self, event: &Event, cfg: &Config) -> bool {
        let user_name_lower = event.user_name.trim().to_lowercase();
        let u_name_clean = normalize_bot_name(&event.user_name);
        let u_id_lower = normalize_bot_name(&event.user_id);
        let event_plat = event.platform.trim().to_lowercase();

        // 1. Viewer Table Overrides (Allowed vs Ignored)
        if !cfg.viewers.is_empty() {
            if let Some(v) = lookup_viewer(
                &cfg.viewers,
                &event.platform,
                &event.user_id,
                &event.user_name,
            ) {
                if v.allowed {
                    return false;
                }
                if v.ignored {
                    return true;
                }
            }
        }

        // 2. Platform Bot Signal
        if event.is_bot_signal {
            return true;
        }

        // 3. User-Configured Custom Bots List ("platform:username" or plain "username" -> "all")
        for cb in &cfg.bots.custom_bots {
            let (cb_plat, cb_name) = parse_custom_bot_entry(cb);
            if cb_name.is_empty() {
                continue;
            }
            if cb_plat != "all" && !event_plat.is_empty() && cb_plat != event_plat {
                continue;
            }
            if cb_plat != "all" && event_plat.is_empty() {
                continue;
            }
            if cb_name == u_name_clean
                || cb_name == user_name_lower
                || (!u_id_lower.is_empty() && cb_name == u_id_lower)
            {
                return true;
            }
        }

        // 4. Known Bots List (per-platform + global)
        cfg.bots.ignore_known_bots
            && self.is_known_bot_locked(&event_plat, &u_name_clean, &user_name_lower)
    }

    fn is_known_bot_locked(
        &self,
        platform: &str,
        u_name_clean: &str,
        user_name_lower: &str,
    ) -> bool {
        let st = self.state.read();
        if st.global_known.contains(u_name_clean)
            || (user_name_lower != u_name_clean && st.global_known.contains(user_name_lower))
        {
            return true;
        }

        if !platform.is_empty() {
            if let Some(set) = st.known_by_platform.get(platform) {
                return set.contains(u_name_clean)
                    || (user_name_lower != u_name_clean && set.contains(user_name_lower));
            }
            return false;
        }

        // When no platform is specified on the event, check across all platform lists.
        for set in st.known_by_platform.values() {
            if set.contains(u_name_clean)
                || (user_name_lower != u_name_clean && set.contains(user_name_lower))
            {
                return true;
            }
        }
        false
    }

    /// Returns the deduplicated, sorted list of lowercased bot and ignored entries using
    /// this matcher's active known-bots list.
    ///
    /// Platform-scoped entries use `"platform:username"` format, while global entries use
    /// plain `"username"`.
    pub fn excluded_user_names(&self, cfg: Option<&Config>) -> Vec<String> {
        let mut allowed_global: HashSet<String> = HashSet::new();
        let mut allowed_by_plat: HashSet<String> = HashSet::new();
        let mut seen: HashSet<String> = HashSet::new();
        let mut result: Vec<String> = Vec::new();

        if let Some(cfg) = cfg {
            for v in cfg.viewers.values() {
                if v.allowed {
                    for acc in v.effective_accounts() {
                        let n = normalize_bot_name(&acc.user_id);
                        if n.is_empty() {
                            continue;
                        }
                        let p = normalize_platform(&acc.platform);
                        if p == "all" {
                            allowed_global.insert(n);
                        } else {
                            allowed_by_plat.insert(format!("{p}:{n}"));
                        }
                    }
                }
            }
        }

        let mut add_entry = |plat: &str, name: &str| {
            let n = normalize_bot_name(name);
            if n.is_empty() {
                return;
            }
            let p = normalize_platform(plat);
            if allowed_global.contains(&n) {
                return;
            }
            let key = if p != "all" {
                let k = format!("{p}:{n}");
                if allowed_by_plat.contains(&k) {
                    return;
                }
                k
            } else {
                n
            };
            if seen.insert(key.clone()) {
                result.push(key);
            }
        };

        if let Some(cfg) = cfg {
            for v in cfg.viewers.values() {
                if v.ignored && !v.allowed {
                    for acc in v.effective_accounts() {
                        add_entry(&acc.platform, &acc.user_id);
                    }
                }
            }
            for cb in &cfg.bots.custom_bots {
                let (plat, name) = parse_custom_bot_entry(cb);
                add_entry(&plat, &name);
            }
        }

        if cfg.is_none_or(|c| c.bots.ignore_known_bots) {
            let st = self.state.read();
            for kb in &st.global_known {
                add_entry("all", kb);
            }
            for (plat, set) in &st.known_by_platform {
                for kb in set {
                    add_entry(plat, kb);
                }
            }
        }

        result.sort();
        result
    }

    /// Reports whether the given name is in the known-bots set on any platform.
    pub fn is_known_bot(&self, name: &str) -> bool {
        let n = normalize_bot_name(name);
        if n.is_empty() {
            return false;
        }
        let st = self.state.read();
        if st.global_known.contains(&n) {
            return true;
        }
        st.known_by_platform.values().any(|set| set.contains(&n))
    }

    /// Reports whether the given name is a known bot on the specified platform.
    pub fn is_known_bot_for_platform(&self, platform: &str, name: &str) -> bool {
        let n = normalize_bot_name(name);
        if n.is_empty() {
            return false;
        }
        let p = normalize_platform(platform);
        let st = self.state.read();
        if st.global_known.contains(&n) {
            return true;
        }
        if p == "all" {
            return st.known_by_platform.values().any(|set| set.contains(&n));
        }
        st.known_by_platform
            .get(&p)
            .is_some_and(|set| set.contains(&n))
    }

    /// Adds a bot username to the global known-bots set.
    pub fn add_bot(&self, name: &str) {
        self.add_bot_for_platform("all", name);
    }

    /// Adds a bot username to the specified platform (or global if `"all"`).
    pub fn add_bot_for_platform(&self, platform: &str, name: &str) {
        let n = normalize_bot_name(name);
        if n.is_empty() {
            return;
        }
        let p = normalize_platform(platform);
        let mut st = self.state.write();
        if p == "all" {
            st.global_known.insert(n);
            return;
        }
        st.known_by_platform.entry(p).or_default().insert(n);
    }

    /// Removes a bot username from the global and all platform-specific known-bots sets.
    pub fn remove_bot(&self, name: &str) {
        let n = normalize_bot_name(name);
        if n.is_empty() {
            return;
        }
        let mut st = self.state.write();
        st.global_known.remove(&n);
        for set in st.known_by_platform.values_mut() {
            set.remove(&n);
        }
    }

    /// Removes a bot username from the specified platform (or global if `"all"`).
    pub fn remove_bot_for_platform(&self, platform: &str, name: &str) {
        let n = normalize_bot_name(name);
        if n.is_empty() {
            return;
        }
        let p = normalize_platform(platform);
        let mut st = self.state.write();
        if p == "all" {
            st.global_known.remove(&n);
            return;
        }
        if let Some(set) = st.known_by_platform.get_mut(&p) {
            set.remove(&n);
        }
    }
}

/// Returns the deduplicated, sorted list of lowercased bot and ignored entries using
/// the default embedded known-bots matcher.
pub fn excluded_user_names(cfg: Option<&Config>) -> Vec<String> {
    get_default_matcher()
        .map(|m| m.excluded_user_names(cfg))
        .unwrap_or_default()
}

/// Reports whether the given chat event was authored by the channel's broadcaster,
/// based on event roles, configured platform `account_name`, or `event.channel`.
pub fn is_broadcaster(event: &Event, cfg: Option<&Config>) -> bool {
    for r in &event.roles {
        if matches!(
            r.trim().to_lowercase().as_str(),
            "broadcaster" | "owner" | "streamer" | "host"
        ) {
            return true;
        }
    }

    let u_name_clean = normalize_bot_name(&event.user_name);
    let u_id_clean = normalize_bot_name(&event.user_id);
    if u_name_clean.is_empty() && u_id_clean.is_empty() {
        return false;
    }

    if let Some(cfg) = cfg {
        if !cfg.platforms.is_empty() {
            let plat_key = event.platform.trim().to_lowercase();
            let p_cfg = cfg
                .platforms
                .get(&plat_key)
                .or_else(|| cfg.platforms.get(&event.platform));
            if let Some(p_cfg) = p_cfg {
                let acc_clean = normalize_bot_name(&p_cfg.account_name);
                if !acc_clean.is_empty()
                    && ((!u_name_clean.is_empty() && u_name_clean == acc_clean)
                        || (!u_id_clean.is_empty() && u_id_clean == acc_clean))
                {
                    return true;
                }
            }
        }
    }

    let ch_clean = normalize_bot_name(&event.channel);
    !ch_clean.is_empty() && !u_name_clean.is_empty() && u_name_clean == ch_clean
}

/// Determines whether a chat message should be skipped from TTS because
/// `ignore_broadcaster` is enabled and the author is the broadcaster (unless explicitly allowed).
pub fn should_ignore_broadcaster(event: &Event, cfg: &Config) -> bool {
    if !cfg.bots.ignore_broadcaster {
        return false;
    }
    if event.kind != EventKind::Message {
        return false;
    }
    if !cfg.viewers.is_empty()
        && lookup_viewer(
            &cfg.viewers,
            &event.platform,
            &event.user_id,
            &event.user_name,
        )
        .is_some_and(|v| v.allowed)
    {
        return false;
    }
    is_broadcaster(event, Some(cfg))
}
