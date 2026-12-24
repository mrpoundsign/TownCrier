//! Tests ported from Go `pkg/config/store_test.go`.
//!
//! Go `Test*` checklist (7/7):
//! - [x] `TestProductionLocations_RefusesInTests`
//! - [x] `TestTestLocations_ValidatesPath`
//! - [x] `TestCustomLocations_ValidatesPath`
//! - [x] `TestMemoryStore_Lifecycle`
//! - [x] `TestFileStore_Lifecycle`
//! - [x] `TestFileStore_RejectsInvalidLocations`
//! - [x] `TestLoadAndSave_RejectEmptyPath`

use crate::*;
use std::path::Path;

#[test]
fn test_production_locations_refuses_in_tests() {
    let err = Locations::production().expect_err("expected production() to fail during unit tests");
    assert!(
        err.to_string().contains("unit tests"),
        "unexpected error: {err}"
    );
}

#[test]
fn test_test_locations_validates_path() {
    let dir = tempfile::tempdir().unwrap();
    let loc = Locations::test(dir.path());
    assert!(!loc.is_memory());
    assert_eq!(
        loc.config_path(),
        Some(dir.path().join("config.json").as_path())
    );

    let res = std::panic::catch_unwind(|| Locations::test(Path::new("")));
    assert!(
        res.is_err(),
        "expected panic when test location directory is empty"
    );
}

#[test]
fn test_custom_locations_validates_path() {
    assert!(Locations::custom("").is_err());
    assert!(Locations::custom("   ").is_err());

    let dir = tempfile::tempdir().unwrap();
    let loc = Locations::custom(dir.path()).unwrap();
    assert!(!loc.is_memory());
    assert_eq!(
        loc.config_path(),
        Some(dir.path().join("config.json").as_path())
    );
}

#[test]
fn test_memory_store_lifecycle() {
    let mut initial = Config::default();
    initial.global_chat_rules.default_voice = "af_bella".to_string();

    let store = MemoryStore::new(Some(initial));
    assert_eq!(store.location(), "memory");

    let mut loaded = store.load().unwrap();
    assert_eq!(loaded.global_chat_rules.default_voice, "af_bella");

    loaded.global_chat_rules.default_voice = "am_adam".to_string();
    store.save(&loaded).unwrap();

    let reloaded = store.load().unwrap();
    assert_eq!(reloaded.global_chat_rules.default_voice, "am_adam");

    // Mutating returned clone must not affect stored config
    let mut mutated = reloaded;
    mutated.global_chat_rules.default_voice = "mutated".to_string();
    assert_eq!(
        store.load().unwrap().global_chat_rules.default_voice,
        "am_adam"
    );
}

#[test]
fn test_file_store_lifecycle() {
    let dir = tempfile::tempdir().unwrap();
    let loc = Locations::test(dir.path());
    let store = FileStore::new(loc.clone()).unwrap();
    assert_eq!(
        store.location(),
        loc.config_path().unwrap().to_string_lossy()
    );

    // Loading non-existent file returns defaults
    let mut cfg = store.load().unwrap();
    assert_eq!(cfg.version, CURRENT_VERSION);

    cfg.global_chat_rules.default_voice = "custom_voice".to_string();
    store.save(&cfg).unwrap();
    assert!(loc.config_path().unwrap().exists());

    let reloaded = store.load().unwrap();
    assert_eq!(reloaded.global_chat_rules.default_voice, "custom_voice");
}

#[test]
fn test_file_store_rejects_invalid_locations() {
    assert!(FileStore::new(Locations::memory()).is_err());
    assert!(FileStore::new(Locations::empty_for_test()).is_err());
}

#[test]
fn test_load_and_save_reject_empty_path() {
    let cfg = Config::default();
    assert!(save(Path::new(""), &cfg).is_err());
    assert!(load(Path::new("")).is_err());
}

#[test]
fn test_save_refuses_outside_temp_dir_in_tests() {
    let cfg = Config::default();
    let outside = if cfg!(windows) {
        Path::new(r"C:\nonexistent_towncrier_guard\config.json")
    } else {
        Path::new("/nonexistent_towncrier_guard/config.json")
    };
    let err =
        save(outside, &cfg).expect_err("expected save outside temp dir to be refused in tests");
    assert!(
        err.to_string().contains("temporary directory"),
        "unexpected error: {err}"
    );
}
