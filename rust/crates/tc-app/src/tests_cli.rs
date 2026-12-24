//! Unit tests mirroring `cmd/towncrier/main_test.go` (5) and `singleinstance_test.go` (2).

use tempfile::TempDir;

use crate::cli::{legacy_instance_mutex_name, parse_cli_flags_with_env, resolve_instance_lock_dir};
use crate::singleinstance::{
    is_town_crier_exe_path, town_crier_window_priority, DEFAULT_INSTANCE_MUTEX_NAME,
};

#[test]
fn parse_log_cwd_flag_early() {
    assert!(!tc_logging::parse_log_cwd_flag(&["towncrier".to_string()]));
    assert!(tc_logging::parse_log_cwd_flag(&[
        "towncrier".to_string(),
        "-log-cwd".to_string(),
    ]));
    assert!(tc_logging::parse_log_cwd_flag(&[
        "towncrier".to_string(),
        "--log-cwd".to_string(),
    ]));
    assert!(!tc_logging::parse_log_cwd_flag(&[
        "towncrier".to_string(),
        "-log-cwd=false".to_string(),
    ]));
}

#[test]
fn parse_cli_flags_config_dir() {
    let empty: Vec<String> = Vec::new();
    let opts = parse_cli_flags_with_env(&empty, None).unwrap();
    assert_eq!(opts.config_dir, "");

    let opts = parse_cli_flags_with_env(
        &["--config-dir".to_string(), "/tmp/tc-iso".to_string()],
        None,
    )
    .unwrap();
    assert_eq!(opts.config_dir, "/tmp/tc-iso");

    let opts = parse_cli_flags_with_env(&["-config-dir=/tmp/tc-eq".to_string()], None).unwrap();
    assert_eq!(opts.config_dir, "/tmp/tc-eq");

    let opts = parse_cli_flags_with_env(&empty, Some("/tmp/tc-env")).unwrap();
    assert_eq!(opts.config_dir, "/tmp/tc-env");

    let opts = parse_cli_flags_with_env(
        &["--config-dir=/tmp/tc-override".to_string()],
        Some("/tmp/tc-env"),
    )
    .unwrap();
    assert_eq!(opts.config_dir, "/tmp/tc-override");
}

#[test]
fn parse_cli_flags_minimized() {
    let cases: &[(&str, &[&str], bool)] = &[
        ("absent", &["--twitch-channel", "foo"], false),
        ("single dash", &["-minimized"], true),
        ("double dash", &["--minimized"], true),
        ("equals 1", &["--minimized=1"], true),
        ("equals TRUE", &["--minimized=TRUE"], true),
        ("equals false", &["--minimized=false"], false),
        ("after terminator", &["--", "--minimized"], false),
        ("consumed as log value", &["-log", "--minimized"], false),
    ];
    for (name, args, want) in cases {
        let owned: Vec<String> = args.iter().map(|s| (*s).to_string()).collect();
        let opts = parse_cli_flags_with_env(&owned, None).unwrap();
        assert_eq!(opts.minimized, *want, "case {name}");
    }
}

#[test]
fn resolve_instance_lock_dir_test() {
    let tmp = TempDir::new().unwrap();
    let iso = tmp.path().join("profile-a");
    let iso_str = iso.to_string_lossy().to_string();
    assert_eq!(resolve_instance_lock_dir(&iso_str), iso_str);
}

#[test]
fn legacy_instance_mutex_name_test() {
    assert_eq!(legacy_instance_mutex_name(""), DEFAULT_INSTANCE_MUTEX_NAME);

    let tmp = TempDir::new().unwrap();
    let dir_a = tmp.path().join("profile-a").to_string_lossy().to_string();
    let dir_b = tmp.path().join("profile-b").to_string_lossy().to_string();
    let lock_a = legacy_instance_mutex_name(&dir_a);
    let lock_b = legacy_instance_mutex_name(&dir_b);

    assert_ne!(lock_a, DEFAULT_INSTANCE_MUTEX_NAME);
    assert!(lock_a.starts_with(&format!("{DEFAULT_INSTANCE_MUTEX_NAME}_")));
    assert_ne!(lock_a, lock_b);
}

#[test]
fn is_town_crier_exe_path_test() {
    let cases = [
        ("TownCrier.exe", true),
        ("towncrier-core.exe", true),
        (
            r"C:\Users\mrpou\AppData\Local\Programs\TownCrier\TownCrier.exe",
            true,
        ),
        (
            r"C:\Users\mrpou\AppData\Local\com.github.mrpoundsign.towncrier\app\0.4.3-dev\towncrier-core.exe",
            true,
        ),
        ("C:/Projects/TownCrier/build/bin/TownCrier.exe", true),
        ("  c:/bin/TOWNCRIER-CORE.EXE  ", true),
        (r"C:\Users\mrpou\Downloads\TownCrier-Setup.exe", false),
        (
            r"C:\Users\mrpou\AppData\Local\Programs\TownCrier\towncrier-whisper.exe",
            false,
        ),
        (r"C:\Program Files\Microsoft VS Code\Code.exe", false),
        (
            r"C:\Program Files\BraveSoftware\Brave-Browser\Application\brave.exe",
            false,
        ),
        ("", false),
        ("   ", false),
    ];
    for (path, want) in cases {
        assert_eq!(is_town_crier_exe_path(path), want, "path={path:?}");
    }
}

#[test]
fn town_crier_window_priority_test() {
    let cases = [
        ("TownCrier", 3),
        ("TownCrier v0.4.3-dev — Streamer Neural TTS", 3),
        ("TownCrier v0.4.3-dev — Launching", 2),
        ("TownCrier — Main Chat", 1),
        ("TownCrier v0.4.3-dev — Setup", 0),
        ("TownCrier v0.4.3-dev — Uninstall", 0),
        ("TownCrier — Visual Studio Code", 1),
        ("Google Chrome", 0),
        ("", 0),
    ];
    for (title, want) in cases {
        assert_eq!(town_crier_window_priority(title), want, "title={title:?}");
    }
    let main_p = town_crier_window_priority("TownCrier");
    let launch_p = town_crier_window_priority("TownCrier v0.5.0-beta2 — Launching");
    let popout_p = town_crier_window_priority("TownCrier — Main Chat");
    assert!(main_p > launch_p && launch_p > popout_p && popout_p > 0);
}
