//! Ported from Go `internal/pluginhost/curated_test.go`.

use std::fs::{self, File};
use std::io::Write;
use std::path::Path;
use std::sync::Arc;

use axum::{routing::get, Router};
use sha2::{Digest, Sha256};
use tc_config::{
    Config, MemoryStore as ConfigMemoryStore, Store as ConfigStore, TrustedNativePlugin,
};
use tc_proto::plugin::v1 as pb;
use tc_secrets::MemoryStore as SecretMemoryStore;

use crate::curated::{
    check_curated_manifest_match, download_verified_curated, package_digest, unpack_curated,
    verify_catalog_with_key, CuratedRelease, CURATED_PLATFORM_WASM,
};
use crate::ed25519::{base64_std_encode, base64_url_encode_nopad, ed25519_keypair, ed25519_sign};
use crate::manager::{discover_plugins, Manager};
use crate::types::{HostCallbacks, Options, RunState};

const WASM_GREETER_FIXTURE: &str = "/home/mrp/.cache/towncrier-rust-fixtures/wasm-greeter.wasm";

fn sign_entries(sk: &[u8; 64], entries: &[CuratedRelease]) -> Vec<u8> {
    let payload = serde_json::to_vec(entries).expect("marshal entries");
    let sig = ed25519_sign(sk, &payload);
    serde_json::to_vec(&serde_json::json!({
        "payload": base64_std_encode(&payload),
        "signature": base64_std_encode(&sig),
    }))
    .expect("marshal signed envelope")
}

#[test]
fn curated_catalog_signature() {
    let (pk, sk) = ed25519_keypair(&[7u8; 32]);
    let pk_b64 = base64_url_encode_nopad(&pk);

    let entry = CuratedRelease {
        uuid: "com.example.demo".into(),
        name: "Demo".into(),
        version: "1.0.0".into(),
        platform: CURATED_PLATFORM_WASM.into(),
        url: "https://github.com/mrpoundsign/Demo/releases/download/v1.0.0/demo.wasm".into(),
        sha256: "ab".repeat(32),
        description: String::new(),
        author: String::new(),
        icon_url: String::new(),
        homepage: String::new(),
    };
    let signed = sign_entries(&sk, &[entry]);
    let got = verify_catalog_with_key(&signed, &pk_b64).expect("valid catalog signature");
    assert_eq!(got.len(), 1);

    // Tamper with payload
    let mut env: serde_json::Value = serde_json::from_slice(&signed).unwrap();
    let payload_bytes =
        crate::ed25519::base64_std_decode(env["payload"].as_str().unwrap()).unwrap();
    let mut modified_payload = payload_bytes;
    modified_payload.push(b' ');
    env["payload"] = serde_json::Value::String(base64_std_encode(&modified_payload));
    let tampered = serde_json::to_vec(&env).unwrap();
    let err = verify_catalog_with_key(&tampered, &pk_b64).unwrap_err();
    assert!(err.to_string().contains("signature"), "err={err}");

    assert!(verify_catalog_with_key(b"{", &pk_b64).is_err());
}

#[test]
fn curated_catalog_optional_metadata_validation() {
    let (pk, sk) = ed25519_keypair(&[11u8; 32]);
    let pk_b64 = base64_url_encode_nopad(&pk);
    let valid_sha = "ab".repeat(32);

    let entries = verify_catalog_with_key(
        &sign_entries(
            &sk,
            &[
                CuratedRelease {
                    uuid: "com.example.full".into(),
                    name: "Full Plugin".into(),
                    version: "1.0.0".into(),
                    platform: "wasm".into(),
                    url: "https://example.com/plugin.wasm".into(),
                    sha256: valid_sha.clone(),
                    description: "Helpful plugin description.".into(),
                    author: "mrpoundsign".into(),
                    icon_url: "https://example.com/icon.svg".into(),
                    homepage: "https://example.com/project".into(),
                },
                CuratedRelease {
                    uuid: "com.example.minimal".into(),
                    name: "Minimal Plugin".into(),
                    version: "0.1.0".into(),
                    platform: "wasm".into(),
                    url: "https://example.com/min.wasm".into(),
                    sha256: valid_sha.clone(),
                    description: String::new(),
                    author: String::new(),
                    icon_url: String::new(),
                    homepage: String::new(),
                },
            ],
        ),
        &pk_b64,
    )
    .expect("valid metadata entries");
    assert_eq!(entries.len(), 2);
    assert_eq!(entries[0].description, "Helpful plugin description.");
    assert_eq!(entries[0].author, "mrpoundsign");
    assert_eq!(entries[0].icon_url, "https://example.com/icon.svg");
    assert_eq!(entries[0].homepage, "https://example.com/project");

    let bad_entries = [
        CuratedRelease {
            uuid: "com.example.badicon".into(),
            name: "Bad Icon Scheme".into(),
            version: "1.0.0".into(),
            platform: "wasm".into(),
            url: "https://example.com/plugin.wasm".into(),
            sha256: valid_sha.clone(),
            description: String::new(),
            author: String::new(),
            icon_url: "http://example.com/icon.png".into(),
            homepage: String::new(),
        },
        CuratedRelease {
            uuid: "com.example.badauth".into(),
            name: "Bad Icon Userinfo".into(),
            version: "1.0.0".into(),
            platform: "wasm".into(),
            url: "https://example.com/plugin.wasm".into(),
            sha256: valid_sha.clone(),
            description: String::new(),
            author: String::new(),
            icon_url: "https://user:pass@example.com/icon.png".into(),
            homepage: String::new(),
        },
        CuratedRelease {
            uuid: "com.example.badhome".into(),
            name: "Bad Homepage Scheme".into(),
            version: "1.0.0".into(),
            platform: "wasm".into(),
            url: "https://example.com/plugin.wasm".into(),
            sha256: valid_sha,
            description: String::new(),
            author: String::new(),
            icon_url: String::new(),
            homepage: "javascript:alert(1)".into(),
        },
    ];
    for bad in bad_entries {
        let err = verify_catalog_with_key(&sign_entries(&sk, &[bad]), &pk_b64).unwrap_err();
        assert!(
            err.to_string().contains("invalid catalog entry"),
            "err={err}"
        );
    }
}

#[test]
fn curated_package_includes_libraries_and_names() {
    let dir = tempfile::tempdir().unwrap();
    let lib = dir.path().join("sidecar.dll");
    fs::write(&lib, b"release").unwrap();
    let original = package_digest(dir.path()).unwrap();

    fs::write(&lib, b"changed").unwrap();
    let changed = package_digest(dir.path()).unwrap();
    assert_ne!(original, changed);

    fs::rename(&lib, dir.path().join("other.dll")).unwrap();
    let renamed = package_digest(dir.path()).unwrap();
    assert_ne!(changed, renamed);
}

#[test]
fn curated_archive_rejects_parent_path() {
    let dir = tempfile::tempdir().unwrap();
    let archive = dir.path().join("release.zip");
    {
        let f = File::create(&archive).unwrap();
        let mut z = zip::ZipWriter::new(f);
        z.start_file("../outside", zip::write::SimpleFileOptions::default())
            .unwrap();
        z.write_all(b"evil").unwrap();
        z.finish().unwrap();
    }
    assert!(unpack_curated(&archive, dir.path().join("stage")).is_err());
    assert!(!dir.path().join("outside").exists());
}

#[test]
fn curated_manual_migration() {
    const UUID: &str = "com.example.sidecar";
    for (name, folder, fail_save) in [
        ("custom folder", "streamerbot-csharp", false),
        ("canonical folder", UUID, false),
        ("save failure", "streamerbot-csharp", true),
    ] {
        let tmp = tempfile::tempdir().unwrap();
        let base = tmp.path();
        let store = Arc::new(ConfigMemoryStore::new(None));
        let mut cfg = store.load().unwrap();
        cfg.plugins.enabled = false;
        let old = TrustedNativePlugin {
            sha256: "manual".into(),
            ..Default::default()
        };
        cfg.plugins.trusted_native.insert(UUID.into(), old.clone());
        store.save(&cfg).unwrap();

        let pin = TrustedNativePlugin {
            sha256: "new".into(),
            package_sha256: "new package".into(),
            ..Default::default()
        };
        let pin_cmp = pin.clone();
        let store_get = Arc::clone(&store);
        let store_upd = Arc::clone(&store);
        let mgr = Manager::new(Options {
            base_dir: base.to_string_lossy().to_string(),
            callbacks: HostCallbacks {
                get_config: Some(Arc::new(move || store_get.load().unwrap())),
                update_config: Some(Arc::new(move |f: &mut dyn FnMut(&mut Config)| {
                    let mut c = store_upd.load().unwrap();
                    f(&mut c);
                    store_upd.save(&c).unwrap();
                    if fail_save && c.plugins.trusted_native.get(UUID) == Some(&pin_cmp) {
                        return Err("save failed".into());
                    }
                    Ok(())
                })),
                ..Default::default()
            },
            ..Default::default()
        });

        let old_dir = base.join("native").join(folder);
        let dest = base.join("native").join(UUID);
        let stage = base.join("stage");
        let manifest = br#"{"uuid":"com.example.sidecar"}"#;
        for d in [&old_dir, &stage] {
            fs::create_dir_all(d).unwrap();
            fs::write(d.join("plugin.json"), manifest).unwrap();
        }
        fs::write(old_dir.join("local-settings"), b"original").unwrap();

        let dir = mgr.manual_curated_install(UUID).expect(name);
        assert_eq!(dir, old_dir.to_string_lossy().to_string(), "{name}");
        let err = mgr
            .activate_curated(UUID, &stage, &dest, pin.clone(), "")
            .unwrap_err();
        assert!(err.to_string().contains("changed"), "{name}: {err}");
        assert!(old_dir.join("local-settings").exists());

        let res = mgr.activate_curated(UUID, &stage, &dest, pin.clone(), &dir);
        let saved = store.load().unwrap();
        let backups_root = base.join("manual-backups");
        let mut found_backups = 0usize;
        if backups_root.exists() {
            for ent in fs::read_dir(&backups_root).unwrap().flatten() {
                if ent.path().join(folder).join("local-settings").exists() {
                    found_backups += 1;
                }
            }
        }
        if fail_save {
            let err = res.unwrap_err();
            assert!(err.to_string().contains("save failed"), "{name}: {err}");
            assert!(old_dir.join("local-settings").exists());
            assert!(!dest.exists());
            assert_eq!(found_backups, 0);
            assert_eq!(saved.plugins.trusted_native.get(UUID), Some(&old));
        } else {
            res.expect(name);
            assert_eq!(found_backups, 1, "{name}");
            assert_eq!(saved.plugins.trusted_native.get(UUID), Some(&pin));
            let (_, paths) = discover_plugins(&base.to_string_lossy(), &[]);
            assert_eq!(
                paths,
                vec![dest
                    .join("plugin.json")
                    .canonicalize()
                    .unwrap()
                    .to_string_lossy()
                    .to_string()]
            );
            assert!(!dest.join("local-settings").exists());
        }
        mgr.close().unwrap();
    }
}

#[test]
fn curated_wasm_digest_verification() {
    const PAYLOAD: &[u8] = b"fake-wasm-module-bytes";
    let hex_sum = hex::encode(Sha256::digest(PAYLOAD));

    let rt = crate::http::io_runtime();
    let (addr, shutdown_tx, handle) = rt.block_on(async {
        let app = Router::new().route("/p.wasm", get(|| async move { PAYLOAD }));
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let (tx, rx) = tokio::sync::oneshot::channel::<()>();
        let handle = tokio::spawn(async move {
            let _ = axum::serve(listener, app)
                .with_graceful_shutdown(async {
                    let _ = rx.await;
                })
                .await;
        });
        (addr, tx, handle)
    });

    let url = format!("http://{addr}/p.wasm");
    let tmp = tempfile::tempdir().unwrap();
    let dst = tmp.path().join("plugin.wasm");
    download_verified_curated(&url, &dst, &hex_sum, 1 << 20).expect("valid sha download");
    assert_eq!(fs::read(&dst).unwrap(), PAYLOAD);

    let bad_dst = tmp.path().join("bad.wasm");
    let err = download_verified_curated(&url, &bad_dst, &"0".repeat(64), 1 << 20).unwrap_err();
    assert!(err.to_string().contains("SHA-256"), "err={err}");

    let _ = shutdown_tx.send(());
    let _ = rt.block_on(handle);
}

#[test]
fn curated_wasm_migration_and_verification() {
    if !Path::new(WASM_GREETER_FIXTURE).exists() {
        eprintln!("skipping curated_wasm_migration_and_verification: fixture missing");
        return;
    }
    let wasm_bytes = fs::read(WASM_GREETER_FIXTURE).unwrap();
    const UUID: &str = "com.github.mrpoundsign.towncrier.examples.wasm-greeter";
    let tmp = tempfile::tempdir().unwrap();
    let base = tmp.path();
    let store = Arc::new(ConfigMemoryStore::new(None));
    let mut cfg = store.load().unwrap();
    cfg.plugins.enabled = true;
    store.save(&cfg).unwrap();

    let s_get = Arc::clone(&store);
    let s_upd = Arc::clone(&store);
    let mgr = Manager::new(Options {
        base_dir: base.to_string_lossy().to_string(),
        kv_db_path: ":memory:".into(),
        secrets: Some(Arc::new(SecretMemoryStore::new())),
        callbacks: HostCallbacks {
            get_config: Some(Arc::new(move || s_get.load().unwrap())),
            update_config: Some(Arc::new(move |f: &mut dyn FnMut(&mut Config)| {
                let mut c = s_upd.load().unwrap();
                f(&mut c);
                store_save(&s_upd, &c)
            })),
            ..Default::default()
        },
        ..Default::default()
    });

    if let Err(err) = mgr.verify_wasm_stage(Path::new(WASM_GREETER_FIXTURE), UUID, "1.0.0") {
        let msg = err.to_string();
        if msg.contains("WASI command _start instead of reactor _initialize") {
            eprintln!("skipping curated_wasm_migration_and_verification: fixture built without -buildmode=c-shared ({msg})");
            mgr.close().unwrap();
            return;
        }
        panic!("verify wasm stage failed: {msg}");
    }
    let sample_man = pb::Manifest {
        uuid: UUID.into(),
        version: "1.0.0".into(),
        ..Default::default()
    };
    assert!(
        check_curated_manifest_match(Some(&sample_man), "com.example.wrong", "1.0.0")
            .unwrap_err()
            .to_string()
            .contains("differs")
    );
    assert!(
        check_curated_manifest_match(Some(&sample_man), UUID, "9.9.9")
            .unwrap_err()
            .to_string()
            .contains("differs")
    );

    // Simulate manual installation under a non-canonical filename.
    let manual_path = base.join("wasm").join("greeter-manual.wasm");
    fs::create_dir_all(manual_path.parent().unwrap()).unwrap();
    fs::write(&manual_path, &wasm_bytes).unwrap();
    mgr.start().unwrap();

    let found_manual = mgr.manual_curated_install(UUID).unwrap();
    assert_eq!(
        Path::new(&found_manual).canonicalize().unwrap(),
        manual_path.canonicalize().unwrap()
    );

    let stage_dir = tempfile::tempdir().unwrap();
    let dest = base.join("wasm").join(format!("{UUID}.wasm"));
    let stage1 = stage_dir.path().join("stage1.wasm");
    fs::write(&stage1, &wasm_bytes).unwrap();

    assert!(mgr
        .activate_curated_wasm(UUID, &stage1, &dest, "")
        .unwrap_err()
        .to_string()
        .contains("changed"));
    mgr.activate_curated_wasm(UUID, &stage1, &dest, &found_manual)
        .unwrap();

    assert!(dest.exists());
    assert!(!manual_path.exists());

    let next_manual = mgr.manual_curated_install(UUID).unwrap();
    assert!(next_manual.is_empty());

    let stage2 = stage_dir.path().join("stage2.wasm");
    fs::write(&stage2, &wasm_bytes).unwrap();
    mgr.activate_curated_wasm(UUID, &stage2, &dest, "").unwrap();
    assert!(dest.exists());
    assert!(mgr
        .plugins()
        .iter()
        .any(|s| s.uuid == UUID && s.state == RunState::Running));

    mgr.close().unwrap();
}

fn store_save(store: &ConfigMemoryStore, cfg: &Config) -> Result<(), String> {
    store.save(cfg).map_err(|e| e.to_string())
}
