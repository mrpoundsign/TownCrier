//! Unit tests mirroring `internal/app/ws_lan_test.go` (3).

use std::collections::HashMap;
use std::time::Duration;

use tc_config::{Config, SECRET_WEBSOCKET_AUTH_TOKEN};
use tc_secrets::SecretStore;
use tc_ws::NetworkInterface;

use crate::test_helpers::new_test_session;

#[tokio::test]
async fn sync_ws_server_wildcard_does_not_restart_on_config_update() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.logging.enabled = false;
    cfg.bot.enabled = false;
    cfg.websocket.enabled = true;
    cfg.websocket.host = "0.0.0.0".into();
    cfg.websocket.port = 0;

    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();

    let srv = s.ws_server().expect("ws server should be running");
    assert!(srv.is_running());
    let initial_port = srv.port();
    assert!(initial_port > 0);
    assert_eq!(srv.addr(), format!("0.0.0.0:{initial_port}"));

    s.update_config(|c| {
        c.websocket.tts_overlay_position = "top".into();
    })
    .unwrap();

    let srv2 = s.ws_server().expect("ws server should still be running");
    assert!(srv2.is_running());
    assert_eq!(srv2.port(), initial_port);

    s.close();
}

#[tokio::test]
async fn overlay_url_and_local_overlay_url() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.logging.enabled = false;
    cfg.bot.enabled = false;
    cfg.websocket.enabled = true;
    cfg.websocket.host = "0.0.0.0".into();
    cfg.websocket.overlay_host = "gaming-pc.local".into();
    cfg.websocket.auth_token = "tok123".into();
    cfg.websocket.port = 0;

    let (s, _, _) = new_test_session(cfg);
    s.start().unwrap();

    let port = s.ws_server().unwrap().port();
    assert!(port > 0);

    let mut q = HashMap::new();
    q.insert("preset".to_string(), "all".to_string());
    let overlay_raw = s.overlay_url("/overlay", Some(&q));
    assert!(!overlay_raw.contains("0.0.0.0"));
    assert!(!overlay_raw.contains("[::]"));
    let u = reqwest::Url::parse(&overlay_raw).unwrap();
    assert_eq!(u.host_str().unwrap(), "gaming-pc.local");
    assert_eq!(u.port().unwrap(), port);
    assert!(overlay_raw.contains("token=tok123"));
    assert!(overlay_raw.contains("preset=all"));

    let mut lq = HashMap::new();
    lq.insert("tab".to_string(), "layout".to_string());
    let local_raw = s.local_overlay_url("/overlay/designer", Some(&lq));
    let lu = reqwest::Url::parse(&local_raw).unwrap();
    assert_eq!(lu.host_str().unwrap(), "127.0.0.1");
    assert_eq!(lu.port().unwrap(), port);
    assert!(local_raw.contains("token=tok123"));
    assert!(local_raw.contains("tab=layout"));

    s.update_config(|c| {
        c.websocket.host = "127.0.0.1".into();
    })
    .unwrap();
    let clamped_raw = s.overlay_url("/overlay/chat", None);
    let cu = reqwest::Url::parse(&clamped_raw).unwrap();
    assert_eq!(cu.host_str().unwrap(), "127.0.0.1");

    s.update_config(|c| {
        c.websocket.host = "0.0.0.0".into();
        c.websocket.overlay_host.clear();
    })
    .unwrap();
    let ifaces = vec![
        NetworkInterface {
            name: "Ethernet".into(),
            ip: "192.168.1.42".into(),
            is_primary: true,
            is_virtual: false,
        },
        NetworkInterface {
            name: "Wi-Fi".into(),
            ip: "192.168.1.88".into(),
            is_primary: false,
            is_virtual: false,
        },
    ];
    let opt = s.resolve_overlay_host_with(&ifaces);
    assert_eq!(opt.host, "192.168.1.42");
    assert_eq!(opt.label, "Ethernet");

    s.close();
}

#[tokio::test]
async fn websocket_auth_token_keyring_and_migration() {
    let mut cfg = Config::default();
    cfg.tts.enabled = false;
    cfg.logging.enabled = false;
    cfg.bot.enabled = false;
    cfg.websocket.enabled = true;
    cfg.websocket.host = "127.0.0.1".into();
    cfg.websocket.port = 0;
    cfg.websocket.auth_token = "legacy123".into();

    let (s, sec, _) = new_test_session(cfg);
    s.start().unwrap();

    assert_eq!(s.config().websocket.auth_token, "");
    assert_eq!(sec.get(SECRET_WEBSOCKET_AUTH_TOKEN).unwrap(), "legacy123");
    assert_eq!(s.websocket_auth_token(), "legacy123");
    assert!(s.overlay_url("/overlay", None).contains("token=legacy123"));

    s.set_websocket_auth_token("NewAlphaNumToken99").unwrap();
    assert_eq!(
        sec.get(SECRET_WEBSOCKET_AUTH_TOKEN).unwrap(),
        "NewAlphaNumToken99"
    );
    assert_eq!(s.websocket_auth_token(), "NewAlphaNumToken99");
    assert_eq!(s.config().websocket.auth_token, "");
    assert!(s
        .overlay_url("/overlay", None)
        .contains("token=NewAlphaNumToken99"));

    let port = s.ws_server().unwrap().port();
    let client = reqwest::Client::builder()
        .timeout(Duration::from_secs(3))
        .build()
        .unwrap();

    let r_old = client
        .get(format!(
            "http://127.0.0.1:{port}/api/status?token=legacy123"
        ))
        .send()
        .await
        .unwrap();
    assert_eq!(r_old.status(), reqwest::StatusCode::UNAUTHORIZED);

    let r_new = client
        .get(format!(
            "http://127.0.0.1:{port}/api/status?token=NewAlphaNumToken99"
        ))
        .send()
        .await
        .unwrap();
    assert_eq!(r_new.status(), reqwest::StatusCode::OK);

    s.set_websocket_auth_token("").unwrap();
    assert!(sec.get(SECRET_WEBSOCKET_AUTH_TOKEN).is_err());
    assert_eq!(s.websocket_auth_token(), "");

    let r_open = client
        .get(format!("http://127.0.0.1:{port}/api/status"))
        .send()
        .await
        .unwrap();
    assert_eq!(r_open.status(), reqwest::StatusCode::OK);

    s.close();
}
