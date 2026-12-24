//! Cross-platform OS bridge helpers: hotkey parsing/validation, shell URL/path opening,
//! tray abstraction, and window geometry clamping.
//!
//! Mirrors Go `internal/ui/hotkey.go`, `openurl.go`, `tray.go`, and `window_*.go`.

use std::fmt;
use std::sync::Arc;

use egui::{Key, Modifiers, Pos2, Rect, Vec2};
use parking_lot::Mutex;
use url::Url;

pub const MOD_ALT: u32 = 0x0001;
pub const MOD_CONTROL: u32 = 0x0002;
pub const MOD_SHIFT: u32 = 0x0004;
pub const MOD_NO_REPEAT: u32 = 0x4000;

/// Canonical key names selectable in Settings.
pub const SUPPORTED_HOTKEY_KEYS: &[&str] = &[
    "M",
    "A",
    "B",
    "C",
    "D",
    "E",
    "F",
    "G",
    "H",
    "I",
    "J",
    "K",
    "L",
    "N",
    "O",
    "P",
    "Q",
    "R",
    "S",
    "T",
    "U",
    "V",
    "W",
    "X",
    "Y",
    "Z",
    "0",
    "1",
    "2",
    "3",
    "4",
    "5",
    "6",
    "7",
    "8",
    "9",
    "F1",
    "F2",
    "F3",
    "F4",
    "F5",
    "F6",
    "F7",
    "F8",
    "F9",
    "F10",
    "F11",
    "F12",
    "Space",
    "Tab",
    "Backspace",
    "Insert",
    "Delete",
    "Home",
    "End",
    "PageUp",
    "PageDown",
    "Pause",
];

/// Parsed global hotkey combination.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HotkeySpec {
    pub ctrl: bool,
    pub shift: bool,
    pub alt: bool,
    pub key: String,
    pub win_mod: u32,
    pub win_vk: u32,
}

impl fmt::Display for HotkeySpec {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let mut parts = Vec::with_capacity(4);
        if self.ctrl {
            parts.push("Ctrl");
        }
        if self.shift {
            parts.push("Shift");
        }
        if self.alt {
            parts.push("Alt");
        }
        if !self.key.is_empty() {
            parts.push(&self.key);
        }
        write!(f, "{}", parts.join("+"))
    }
}

impl HotkeySpec {
    /// Converts this hotkey into `egui` modifiers and key for in-window shortcut handling.
    pub fn to_egui_shortcut(&self) -> Option<egui::KeyboardShortcut> {
        let key = egui_key_from_name(&self.key)?;
        let modifiers = Modifiers {
            ctrl: self.ctrl,
            shift: self.shift,
            alt: self.alt,
            command: self.ctrl,
            mac_cmd: false,
        };
        Some(egui::KeyboardShortcut::new(modifiers, key))
    }
}

fn egui_key_from_name(name: &str) -> Option<Key> {
    match name {
        "Space" => Some(Key::Space),
        "Tab" => Some(Key::Tab),
        "Backspace" => Some(Key::Backspace),
        "Insert" => Some(Key::Insert),
        "Delete" => Some(Key::Delete),
        "Home" => Some(Key::Home),
        "End" => Some(Key::End),
        "PageUp" => Some(Key::PageUp),
        "PageDown" => Some(Key::PageDown),
        _ => Key::from_name(name),
    }
}

fn resolve_key_name_and_vk(raw: &str) -> Option<(String, u32)> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return None;
    }
    let upper = trimmed.to_ascii_uppercase();
    if upper.len() == 1 {
        let b = upper.as_bytes()[0];
        if b.is_ascii_uppercase() || b.is_ascii_digit() {
            return Some((upper, b as u32));
        }
    }
    if let Some(rest) = upper.strip_prefix('F') {
        if let Ok(n) = rest.parse::<u32>() {
            if (1..=12).contains(&n) {
                return Some((format!("F{n}"), 0x70 + (n - 1)));
            }
        }
    }
    match upper.as_str() {
        "SPACE" => Some(("Space".into(), 0x20)),
        "TAB" => Some(("Tab".into(), 0x09)),
        "BACKSPACE" | "BS" => Some(("Backspace".into(), 0x08)),
        "INSERT" | "INS" => Some(("Insert".into(), 0x2D)),
        "DELETE" | "DEL" => Some(("Delete".into(), 0x2E)),
        "HOME" => Some(("Home".into(), 0x24)),
        "END" => Some(("End".into(), 0x23)),
        "PAGEUP" | "PGUP" => Some(("PageUp".into(), 0x21)),
        "PAGEDOWN" | "PGDN" => Some(("PageDown".into(), 0x22)),
        "PAUSE" | "BREAK" => Some(("Pause".into(), 0x13)),
        _ => None,
    }
}

/// Parses a hotkey string like `"Ctrl+Shift+M"` or `"F9"` into a [`HotkeySpec`].
pub fn parse_hotkey(raw: &str) -> Result<HotkeySpec, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("hotkey cannot be empty".into());
    }
    let mut ctrl = false;
    let mut shift = false;
    let mut alt = false;
    let mut key = String::new();
    let mut win_vk = 0u32;

    for token in trimmed.split('+') {
        let tok = token.trim();
        if tok.is_empty() {
            continue;
        }
        match tok.to_ascii_lowercase().as_str() {
            "ctrl" | "control" => ctrl = true,
            "shift" => shift = true,
            "alt" => alt = true,
            _ => {
                if !key.is_empty() {
                    return Err(format!("multiple non-modifier keys in {raw:?}"));
                }
                let (canonical, vk) = resolve_key_name_and_vk(tok)
                    .ok_or_else(|| format!("unsupported hotkey key {tok:?}"))?;
                key = canonical;
                win_vk = vk;
            }
        }
    }

    if key.is_empty() {
        return Err(format!("hotkey {raw:?} has no trigger key"));
    }

    let is_fn_key = key.starts_with('F') && key[1..].parse::<u32>().is_ok();
    if !ctrl && !shift && !alt && !is_fn_key && key != "Pause" {
        return Err("hotkey must include Ctrl, Shift, or Alt (or be a function key)".into());
    }

    let mut win_mod = MOD_NO_REPEAT;
    if ctrl {
        win_mod |= MOD_CONTROL;
    }
    if shift {
        win_mod |= MOD_SHIFT;
    }
    if alt {
        win_mod |= MOD_ALT;
    }

    Ok(HotkeySpec {
        ctrl,
        shift,
        alt,
        key,
        win_mod,
        win_vk,
    })
}

/// Converts a parsed URL into a target string suitable for Win32 `ShellExecuteW`,
/// converting `file://` URIs into native Windows backslash paths.
pub fn resolve_windows_shell_target(url_str: &str) -> Result<String, String> {
    let trimmed = url_str.trim();
    if trimmed.is_empty() {
        return Err("external URL is empty".into());
    }
    let parsed = Url::parse(trimmed).map_err(|e| format!("invalid URL: {e}"))?;
    if parsed.scheme().eq_ignore_ascii_case("file") {
        let host = parsed.host_str().unwrap_or("");
        let path = parsed.path();
        let raw_path = if host.len() == 2 && host.as_bytes()[1] == b':' {
            format!("{host}{path}")
        } else if host.is_empty()
            && path.len() >= 3
            && path.starts_with('/')
            && path.as_bytes()[2] == b':'
        {
            path[1..].to_string()
        } else {
            path.to_string()
        };
        let win_path = raw_path.trim().replace('/', "\\");
        if win_path.is_empty() {
            return Err("file URL resolved to empty path".into());
        }
        return Ok(win_path);
    }
    Ok(parsed.to_string())
}

type OpenUrlFn = Arc<dyn Fn(&str) -> Result<(), String> + Send + Sync>;

static OPEN_URL_OVERRIDE: once_cell::sync::Lazy<Mutex<Option<OpenUrlFn>>> =
    once_cell::sync::Lazy::new(|| Mutex::new(None));
static OPEN_PATH_OVERRIDE: once_cell::sync::Lazy<Mutex<Option<OpenUrlFn>>> =
    once_cell::sync::Lazy::new(|| Mutex::new(None));

/// Installs a test override for [`open_external_url`] (pass `None` to restore).
pub fn set_open_url_override(f: Option<OpenUrlFn>) {
    *OPEN_URL_OVERRIDE.lock() = f;
}

/// Installs a test override for [`open_local_path`] (pass `None` to restore).
pub fn set_open_path_override(f: Option<OpenUrlFn>) {
    *OPEN_PATH_OVERRIDE.lock() = f;
}

/// Opens an external URL in the OS default browser/handler.
pub fn open_external_url(url_str: &str) -> Result<(), String> {
    let trimmed = url_str.trim();
    if trimmed.is_empty() {
        return Err("external URL is empty".into());
    }
    if let Some(f) = OPEN_URL_OVERRIDE.lock().clone() {
        return f(trimmed);
    }
    platform_open_target(trimmed, true)
}

/// Opens a local file or directory path in the OS shell/file manager.
pub fn open_local_path(path: &str) -> Result<(), String> {
    let trimmed = path.trim();
    if trimmed.is_empty() {
        return Err("local path is empty".into());
    }
    if let Some(f) = OPEN_PATH_OVERRIDE.lock().clone() {
        return f(trimmed);
    }
    platform_open_target(trimmed, false)
}

#[cfg(not(target_os = "windows"))]
fn platform_open_target(target: &str, _is_url: bool) -> Result<(), String> {
    if cfg!(test) {
        return Ok(());
    }
    let cmd = if cfg!(target_os = "macos") {
        "open"
    } else {
        "xdg-open"
    };
    std::process::Command::new(cmd)
        .arg(target)
        .spawn()
        .map(|_| ())
        .map_err(|e| format!("failed to launch {cmd}: {e}"))
}

#[cfg(target_os = "windows")]
fn platform_open_target(target: &str, is_url: bool) -> Result<(), String> {
    use std::os::windows::process::CommandExt;
    const CREATE_NO_WINDOW: u32 = 0x0800_0000;

    let resolved = if is_url {
        resolve_windows_shell_target(target)?
    } else {
        target.to_string()
    };

    if is_url {
        std::process::Command::new("rundll32")
            .args(["url.dll,FileProtocolHandler", &resolved])
            .creation_flags(CREATE_NO_WINDOW)
            .spawn()
            .map(|_| ())
            .map_err(|e| format!("failed to open URL: {e}"))
    } else {
        std::process::Command::new("explorer.exe")
            .arg(&resolved)
            .creation_flags(CREATE_NO_WINDOW)
            .spawn()
            .map(|_| ())
            .map_err(|e| format!("failed to open path: {e}"))
    }
}

/// System tray state synchronized from `MainWindow`.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct TrayState {
    pub tooltip: String,
    pub panicked: bool,
    pub paused: bool,
    pub tts_enabled: bool,
    pub hidden_in_tray: bool,
}

/// Actions dispatched when the user interacts with the system tray menu.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum TrayAction {
    ShowWindow,
    TogglePanic,
    CycleTtsMode,
    ToggleTtsEnabled,
    Quit,
}

/// Cross-platform system tray abstraction (real icon on Windows, no-op in headless tests).
pub trait TrayController: Send + Sync {
    fn is_available(&self) -> bool;
    fn update_state(&self, state: &TrayState);
    fn poll_action(&self) -> Option<TrayAction>;
    fn set_visible(&self, visible: bool);
}

/// Default no-op tray controller used on headless Linux/WSL and unit tests.
#[derive(Debug, Default)]
pub struct NullTrayController {
    pub last_state: Mutex<TrayState>,
    pub visible: Mutex<bool>,
}

impl NullTrayController {
    pub fn new() -> Self {
        Self::default()
    }
}

impl TrayController for NullTrayController {
    fn is_available(&self) -> bool {
        false
    }

    fn update_state(&self, state: &TrayState) {
        *self.last_state.lock() = state.clone();
    }

    fn poll_action(&self) -> Option<TrayAction> {
        None
    }

    fn set_visible(&self, visible: bool) {
        *self.visible.lock() = visible;
    }
}

/// Cross-platform OS-wide global hotkey registrar (Win32 `RegisterHotKey` on Windows,
/// no-op on non-Windows/headless platforms).
pub trait HotkeyRegistrar: Send + Sync {
    fn sync_hotkeys(&self, panic_hotkey: &str, mode_toggle_hotkey: &str) -> Result<(), String>;
    fn close(&self);
}

/// Default no-op global hotkey registrar for headless platforms and unit tests.
#[derive(Debug, Default)]
pub struct NullHotkeyRegistrar;

impl NullHotkeyRegistrar {
    pub fn new() -> Self {
        Self
    }
}

impl HotkeyRegistrar for NullHotkeyRegistrar {
    fn sync_hotkeys(&self, _panic_hotkey: &str, _mode_toggle_hotkey: &str) -> Result<(), String> {
        Ok(())
    }

    fn close(&self) {}
}

/// Normalized main window geometry matching Go `config.NormalizeWindowSize`.
#[derive(Debug, Clone, Copy, PartialEq)]
pub struct WindowGeometry {
    pub width: f32,
    pub height: f32,
    pub maximized: bool,
}

pub const DEFAULT_WINDOW_WIDTH: f32 = 1280.0;
pub const DEFAULT_WINDOW_HEIGHT: f32 = 820.0;
pub const MIN_WINDOW_WIDTH: f32 = 960.0;
pub const MIN_WINDOW_HEIGHT: f32 = 640.0;

pub fn normalize_window_size(width: i32, height: i32) -> (f32, f32) {
    let w = if width <= 0 {
        DEFAULT_WINDOW_WIDTH
    } else {
        (width as f32).clamp(MIN_WINDOW_WIDTH, 7680.0)
    };
    let h = if height <= 0 {
        DEFAULT_WINDOW_HEIGHT
    } else {
        (height as f32).clamp(MIN_WINDOW_HEIGHT, 4320.0)
    };
    (w, h)
}

/// Clamps a child/pop-out window rect to remain visible within `bounds`.
pub fn clamp_window_rect(rect: Rect, bounds: Rect) -> Rect {
    let w = rect.width().min(bounds.width()).max(200.0);
    let h = rect.height().min(bounds.height()).max(120.0);
    let min_x = bounds.left();
    let max_x = (bounds.right() - w).max(min_x);
    let min_y = bounds.top();
    let max_y = (bounds.bottom() - h).max(min_y);
    let pos = Pos2::new(
        rect.left().clamp(min_x, max_x),
        rect.top().clamp(min_y, max_y),
    );
    Rect::from_min_size(pos, Vec2::new(w, h))
}
