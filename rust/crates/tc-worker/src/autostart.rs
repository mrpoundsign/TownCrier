//! Platform start-at-login registration (safe Windows HKCU Run via `reg.exe` when
//! `cfg(windows)` and not under unit tests; no-op stub on other platforms).
//!
//! Ported from Go `internal/worker/autostart_windows.go` and `autostart_other.go`.

/// Reports whether start-at-login registration is supported on this OS.
pub const fn autostart_supported() -> bool {
    cfg!(windows)
}

#[cfg(windows)]
const WINDOWS_RUN_KEY_PATH: &str = r"HKCU\Software\Microsoft\Windows\CurrentVersion\Run";
#[cfg(windows)]
const WINDOWS_RUN_VALUE_NAME: &str = "TownCrierWorker";
#[cfg(windows)]
const CREATE_NO_WINDOW: u32 = 0x0800_0000;

/// Applies `CREATE_NO_WINDOW` to a subprocess on Windows; no-op elsewhere.
pub fn configure_subprocess(cmd: &mut std::process::Command) {
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        cmd.creation_flags(CREATE_NO_WINDOW);
    }
    #[cfg(not(windows))]
    {
        let _ = cmd;
    }
}

/// Applies `CREATE_NO_WINDOW` to a `tokio::process::Command` on Windows; no-op elsewhere.
pub fn configure_tokio_subprocess(cmd: &mut tokio::process::Command) {
    #[cfg(windows)]
    {
        cmd.creation_flags(CREATE_NO_WINDOW);
    }
    #[cfg(not(windows))]
    {
        let _ = cmd;
    }
}

/// Reports whether TownCrier Worker is registered in HKCU Run.
/// Always returns `Ok(false)` on non-Windows platforms and during unit tests.
pub fn is_start_at_login_enabled() -> Result<bool, String> {
    #[cfg(all(windows, not(test)))]
    {
        let mut cmd = std::process::Command::new("reg.exe");
        cmd.args(["query", WINDOWS_RUN_KEY_PATH, "/v", WINDOWS_RUN_VALUE_NAME]);
        configure_subprocess(&mut cmd);
        let out = cmd
            .output()
            .map_err(|e| format!("query registry run key: {e}"))?;
        if !out.status.success() {
            return Ok(false);
        }
        let stdout = String::from_utf8_lossy(&out.stdout);
        return Ok(stdout.contains(WINDOWS_RUN_VALUE_NAME));
    }
    #[cfg(not(all(windows, not(test))))]
    {
        Ok(false)
    }
}

/// Creates or removes the HKCU Run entry for TownCrier Worker.
/// No-op on non-Windows platforms and during unit tests.
pub fn set_start_at_login(
    enabled: bool,
    exe_path: &str,
    start_minimized: bool,
) -> Result<(), String> {
    #[cfg(all(windows, not(test)))]
    {
        if !enabled {
            let mut cmd = std::process::Command::new("reg.exe");
            cmd.args([
                "delete",
                WINDOWS_RUN_KEY_PATH,
                "/v",
                WINDOWS_RUN_VALUE_NAME,
                "/f",
            ]);
            configure_subprocess(&mut cmd);
            let _ = cmd.output();
            return Ok(());
        }

        let target = if exe_path.trim().is_empty() {
            std::env::current_exe()
                .map_err(|e| format!("resolve executable path: {e}"))?
                .to_string_lossy()
                .into_owned()
        } else {
            exe_path.trim().to_string()
        };

        let mut cmd_line = format!("\"{target}\"");
        if start_minimized {
            cmd_line.push_str(" --minimized");
        }

        let mut cmd = std::process::Command::new("reg.exe");
        cmd.args([
            "add",
            WINDOWS_RUN_KEY_PATH,
            "/v",
            WINDOWS_RUN_VALUE_NAME,
            "/t",
            "REG_SZ",
            "/d",
            &cmd_line,
            "/f",
        ]);
        configure_subprocess(&mut cmd);
        let out = cmd
            .output()
            .map_err(|e| format!("write registry run key: {e}"))?;
        if !out.status.success() {
            let stderr = String::from_utf8_lossy(&out.stderr);
            return Err(format!("reg add failed: {}", stderr.trim()));
        }
        return Ok(());
    }
    #[cfg(not(all(windows, not(test))))]
    {
        let _ = (enabled, exe_path, start_minimized);
        Ok(())
    }
}
