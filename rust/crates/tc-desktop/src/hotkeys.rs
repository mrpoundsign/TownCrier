//! System-wide OS global hotkey registration (Win32 `RegisterHotKey` on Windows).
//!
//! All `unsafe` FFI calls are strictly scoped to the Windows submodule here.

use std::sync::Arc;

#[cfg(not(target_os = "windows"))]
use tc_ui_kit::NullHotkeyRegistrar;
use tc_ui_kit::{HotkeyRegistrar, UiBus};

/// Creates the platform-native global hotkey registrar wired to `bus`.
pub fn create_platform_hotkey_registrar(bus: UiBus) -> Arc<dyn HotkeyRegistrar> {
    #[cfg(target_os = "windows")]
    {
        Arc::new(win_hotkeys::WinHotkeyRegistrar::new(bus))
    }
    #[cfg(not(target_os = "windows"))]
    {
        let _ = bus;
        Arc::new(NullHotkeyRegistrar::new())
    }
}

#[cfg(target_os = "windows")]
mod win_hotkeys {
    #![allow(unsafe_code)]

    use std::mem::MaybeUninit;
    use std::sync::mpsc;
    use std::thread::{self, JoinHandle};

    use parking_lot::Mutex;
    use tc_ui_kit::{parse_hotkey, HotkeyRegistrar, UiBus, UiEvent};
    use windows_sys::Win32::System::Threading::GetCurrentThreadId;
    use windows_sys::Win32::UI::Input::KeyboardAndMouse::{RegisterHotKey, UnregisterHotKey};
    use windows_sys::Win32::UI::WindowsAndMessaging::{
        GetMessageW, PostThreadMessageW, MSG, WM_HOTKEY, WM_QUIT,
    };

    const HOTKEY_ID_PANIC: i32 = 1;
    const HOTKEY_ID_MODE_TOGGLE: i32 = 2;

    struct HotkeySlot {
        id: i32,
        current_str: String,
        thread_id: u32,
        handle: Option<JoinHandle<()>>,
    }

    impl HotkeySlot {
        fn new(id: i32) -> Self {
            Self {
                id,
                current_str: String::new(),
                thread_id: 0,
                handle: None,
            }
        }

        fn stop(&mut self) {
            let tid = self.thread_id;
            self.thread_id = 0;
            if tid != 0 {
                // SAFETY: Posting WM_QUIT wakes the dedicated GetMessageW loop cleanly.
                unsafe {
                    let _ = PostThreadMessageW(tid, WM_QUIT, 0, 0);
                }
            }
            if let Some(h) = self.handle.take() {
                let _ = h.join();
            }
            self.current_str.clear();
        }

        fn register(
            &mut self,
            raw: &str,
            bus: UiBus,
            event_kind: HotkeyEventKind,
        ) -> Result<(), String> {
            let clean = raw.trim();
            if clean.is_empty() {
                self.stop();
                return Ok(());
            }
            let spec = parse_hotkey(clean)?;
            let canonical = spec.to_string();
            if canonical == self.current_str && self.handle.is_some() {
                return Ok(());
            }
            self.stop();

            let (ready_tx, ready_rx) = mpsc::channel::<Result<u32, String>>();
            let id = self.id;
            let mod_bits = spec.win_mod;
            let vk = spec.win_vk;
            let label = canonical.clone();

            let handle = thread::Builder::new()
                .name(format!("tc-hotkey-{id}"))
                .spawn(move || {
                    // SAFETY: GetCurrentThreadId has no preconditions.
                    let tid = unsafe { GetCurrentThreadId() };
                    // SAFETY: hwnd=0 registers a thread-scoped hotkey received by GetMessageW.
                    let ok = unsafe { RegisterHotKey(std::ptr::null_mut(), id, mod_bits, vk) };
                    if ok == 0 {
                        let _ = ready_tx.send(Err(format!(
                            "RegisterHotKey({label:?}, id={id}) failed (may already be in use)"
                        )));
                        return;
                    }
                    let _ = ready_tx.send(Ok(tid));
                    tc_logging::log_message(&format!(
                        "[Hotkey] Registered system-wide Windows hotkey: {label} (id={id})"
                    ));

                    let mut msg = MaybeUninit::<MSG>::zeroed();
                    loop {
                        // SAFETY: Valid writable MSG pointer on the owning thread.
                        let ret =
                            unsafe { GetMessageW(msg.as_mut_ptr(), std::ptr::null_mut(), 0, 0) };
                        if ret <= 0 {
                            break;
                        }
                        // SAFETY: GetMessageW returned > 0, so msg is initialized.
                        let m = unsafe { msg.assume_init() };
                        if m.message == WM_HOTKEY && m.wParam == id as usize {
                            match event_kind {
                                HotkeyEventKind::Panic => bus.send(UiEvent::GlobalHotkeyPanic),
                                HotkeyEventKind::ModeToggle => {
                                    bus.send(UiEvent::GlobalHotkeyModeToggle)
                                }
                            }
                        }
                    }

                    // SAFETY: Unregister the hotkey registered on this same thread before exiting.
                    unsafe {
                        let _ = UnregisterHotKey(std::ptr::null_mut(), id);
                    }
                })
                .map_err(|e| format!("spawn hotkey thread: {e}"))?;

            match ready_rx.recv() {
                Ok(Ok(tid)) => {
                    self.thread_id = tid;
                    self.current_str = canonical;
                    self.handle = Some(handle);
                    Ok(())
                }
                Ok(Err(err)) => {
                    let _ = handle.join();
                    Err(err)
                }
                Err(_) => {
                    let _ = handle.join();
                    Err("hotkey thread exited unexpectedly".into())
                }
            }
        }
    }

    #[derive(Clone, Copy)]
    enum HotkeyEventKind {
        Panic,
        ModeToggle,
    }

    pub struct WinHotkeyRegistrar {
        bus: UiBus,
        panic_slot: Mutex<HotkeySlot>,
        mode_slot: Mutex<HotkeySlot>,
    }

    impl WinHotkeyRegistrar {
        pub fn new(bus: UiBus) -> Self {
            Self {
                bus,
                panic_slot: Mutex::new(HotkeySlot::new(HOTKEY_ID_PANIC)),
                mode_slot: Mutex::new(HotkeySlot::new(HOTKEY_ID_MODE_TOGGLE)),
            }
        }
    }

    impl HotkeyRegistrar for WinHotkeyRegistrar {
        fn sync_hotkeys(&self, panic_hotkey: &str, mode_toggle_hotkey: &str) -> Result<(), String> {
            let mut errs = Vec::new();
            if let Err(e) = self.panic_slot.lock().register(
                panic_hotkey,
                self.bus.clone(),
                HotkeyEventKind::Panic,
            ) {
                errs.push(e);
            }
            if let Err(e) = self.mode_slot.lock().register(
                mode_toggle_hotkey,
                self.bus.clone(),
                HotkeyEventKind::ModeToggle,
            ) {
                errs.push(e);
            }
            if errs.is_empty() {
                Ok(())
            } else {
                Err(errs.join("; "))
            }
        }

        fn close(&self) {
            self.panic_slot.lock().stop();
            self.mode_slot.lock().stop();
        }
    }

    impl Drop for WinHotkeyRegistrar {
        fn drop(&mut self) {
            self.close();
        }
    }
}
