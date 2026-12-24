//! Platform system tray integration for `tc-desktop`.
//!
//! Uses `tray-icon` on Windows (pure safe Rust, `#![forbid(unsafe_code)]`) stored in
//! main-thread-local storage so it stays pinned to the `eframe`/`winit` Win32 event loop
//! while exposing a `Send + Sync` [`TrayController`] handle.

use std::sync::Arc;

use tc_ui_kit::{NullTrayController, TrayController};

#[cfg(target_os = "windows")]
mod win_tray {
    use std::cell::RefCell;
    use std::sync::atomic::{AtomicBool, Ordering};
    use std::sync::Arc;

    use parking_lot::Mutex;
    use tc_ui_kit::{TrayAction, TrayController, TrayState};
    use tray_icon::menu::{Menu, MenuEvent, MenuItem, PredefinedMenuItem};
    use tray_icon::{
        Icon, MouseButton, MouseButtonState, TrayIcon, TrayIconBuilder, TrayIconEvent,
    };

    struct LocalTrayHandle {
        tray: TrayIcon,
        panic_item: MenuItem,
    }

    thread_local! {
        static LOCAL_TRAY: RefCell<Option<LocalTrayHandle>> = const { RefCell::new(None) };
    }

    pub struct WinTrayController {
        available: AtomicBool,
        visible: AtomicBool,
        last_tooltip: Mutex<String>,
        last_panicked: AtomicBool,
        id_show: String,
        id_panic: String,
        id_mode: String,
        id_quit: String,
    }

    impl WinTrayController {
        /// Must be called on the main UI thread where the `winit`/`eframe` event loop runs.
        pub fn new(icon_png: &[u8]) -> Option<Arc<Self>> {
            let img = image::load_from_memory(icon_png).ok()?.into_rgba8();
            let (width, height) = img.dimensions();
            if width == 0 || height == 0 {
                return None;
            }
            let icon = Icon::from_rgba(img.into_raw(), width, height).ok()?;

            let menu = Menu::new();
            let show_item = MenuItem::new("Show TownCrier", true, None);
            let panic_item = MenuItem::new("Panic Mute", true, None);
            let mode_item = MenuItem::new("Cycle TTS Mode", true, None);
            let quit_item = MenuItem::new("Quit", true, None);

            let id_show = show_item.id().0.clone();
            let id_panic = panic_item.id().0.clone();
            let id_mode = mode_item.id().0.clone();
            let id_quit = quit_item.id().0.clone();

            let _ = menu.append(&show_item);
            let _ = menu.append(&PredefinedMenuItem::separator());
            let _ = menu.append(&panic_item);
            let _ = menu.append(&mode_item);
            let _ = menu.append(&PredefinedMenuItem::separator());
            let _ = menu.append(&quit_item);

            let tray = TrayIconBuilder::new()
                .with_menu(Box::new(menu))
                .with_tooltip("TownCrier — Livestream Chat TTS")
                .with_icon(icon)
                .build()
                .ok()?;

            LOCAL_TRAY.with(|slot| {
                *slot.borrow_mut() = Some(LocalTrayHandle { tray, panic_item });
            });

            Some(Arc::new(Self {
                available: AtomicBool::new(true),
                visible: AtomicBool::new(true),
                last_tooltip: Mutex::new("TownCrier — Livestream Chat TTS".to_string()),
                last_panicked: AtomicBool::new(false),
                id_show,
                id_panic,
                id_mode,
                id_quit,
            }))
        }
    }

    impl TrayController for WinTrayController {
        fn is_available(&self) -> bool {
            self.available.load(Ordering::Acquire)
        }

        fn update_state(&self, state: &TrayState) {
            if !state.tooltip.is_empty() {
                let mut last = self.last_tooltip.lock();
                if *last != state.tooltip {
                    let tip = state.tooltip.clone();
                    LOCAL_TRAY.with(|slot| {
                        if let Some(ref handle) = *slot.borrow() {
                            let _ = handle.tray.set_tooltip(Some(&tip));
                        }
                    });
                    *last = tip;
                }
            }

            if self.last_panicked.swap(state.panicked, Ordering::AcqRel) != state.panicked {
                let label = if state.panicked {
                    "Unmute Speech (Panic)"
                } else {
                    "Panic Mute"
                };
                LOCAL_TRAY.with(|slot| {
                    if let Some(ref handle) = *slot.borrow() {
                        handle.panic_item.set_text(label);
                    }
                });
            }
        }

        fn poll_action(&self) -> Option<TrayAction> {
            while let Ok(ev) = TrayIconEvent::receiver().try_recv() {
                if let TrayIconEvent::Click {
                    button: MouseButton::Left,
                    button_state: MouseButtonState::Up,
                    ..
                } = ev
                {
                    return Some(TrayAction::ShowWindow);
                }
            }

            if let Ok(ev) = MenuEvent::receiver().try_recv() {
                let id = ev.id.0.as_str();
                if id == self.id_show {
                    return Some(TrayAction::ShowWindow);
                }
                if id == self.id_panic {
                    return Some(TrayAction::TogglePanic);
                }
                if id == self.id_mode {
                    return Some(TrayAction::CycleTtsMode);
                }
                if id == self.id_quit {
                    return Some(TrayAction::Quit);
                }
            }
            None
        }

        fn set_visible(&self, visible: bool) {
            if self.visible.swap(visible, Ordering::AcqRel) != visible {
                LOCAL_TRAY.with(|slot| {
                    if let Some(ref handle) = *slot.borrow() {
                        let _ = handle.tray.set_visible(visible);
                    }
                });
            }
        }
    }

    impl Drop for WinTrayController {
        fn drop(&mut self) {
            LOCAL_TRAY.with(|slot| {
                slot.borrow_mut().take();
            });
        }
    }
}

/// Creates the platform's system tray controller, falling back cleanly to `NullTrayController`.
pub fn create_platform_tray(icon_png: &[u8]) -> Arc<dyn TrayController> {
    #[cfg(target_os = "windows")]
    {
        if let Some(tray) = win_tray::WinTrayController::new(icon_png) {
            return tray;
        }
    }
    let _ = icon_png;
    Arc::new(NullTrayController::new())
}
