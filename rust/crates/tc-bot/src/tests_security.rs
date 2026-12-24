use std::collections::HashMap;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;

use axum::extract::{Path, Query, State};
use axum::routing::get;
use axum::Router;
use tc_config::{default_config, BotActionDef, BotSubActionDef};
use tokio::net::TcpListener;

use crate::engine::{Engine, HostBridge};
use crate::store::Store;
use crate::subactions::split_and_interpolate_program_args;
use crate::trace::StepStatus;

#[tokio::test]
async fn file_io_security_boundaries() {
    let st = Store::open(":memory:").unwrap();
    let root = tempfile::tempdir().unwrap();
    let bot_data_dir = root.path().join("bot-data");
    let notes_dir = root.path().join("notes");
    std::fs::create_dir_all(&bot_data_dir).unwrap();
    std::fs::create_dir_all(&notes_dir).unwrap();

    let secret_file = root.path().join("secret.txt");
    std::fs::write(&secret_file, b"top-secret").unwrap();
    let inside_file = bot_data_dir.join("safe.txt");
    std::fs::write(&inside_file, b"hello-safe").unwrap();

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "file-sec".into(),
        name: "File Security".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "rel-escape".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "read_text".into(),
                file_path: std::path::Path::new("..")
                    .join("secret.txt")
                    .to_string_lossy()
                    .into_owned(),
                save_var: "leakedRel".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "rel-abs".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "read_text".into(),
                file_path: "%userInput%".into(),
                save_var: "leakedAbs".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "abs-escape".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "read_text".into(),
                file_path: notes_dir
                    .join("%evilName%.txt")
                    .to_string_lossy()
                    .into_owned(),
                save_var: "leakedTpl".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "rel-ok".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "read_text".into(),
                file_path: "safe.txt".into(),
                save_var: "safeRel".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "abs-ok".into(),
                kind: "file_io".into(),
                enabled: true,
                operation: "read_text".into(),
                file_path: secret_file.to_string_lossy().into_owned(),
                save_var: "literalAbs".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];

    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            bot_data_dir: bot_data_dir.to_string_lossy().into_owned(),
            ..Default::default()
        },
    );

    let mut input = HashMap::new();
    input.insert(
        "userInput".into(),
        secret_file.to_string_lossy().into_owned(),
    );
    input.insert(
        "evilName".into(),
        std::path::Path::new("..")
            .join("secret")
            .to_string_lossy()
            .into_owned(),
    );

    let res = eng.test_action_by_id("file-sec", input).await.unwrap();
    assert!(!res.final_args.contains_key("leakedRel"));
    assert!(!res.final_args.contains_key("leakedAbs"));
    assert!(!res.final_args.contains_key("leakedTpl"));
    assert_eq!(
        res.final_args.get("safeRel").map(String::as_str),
        Some("hello-safe")
    );
    assert_eq!(
        res.final_args.get("literalAbs").map(String::as_str),
        Some("top-secret")
    );

    assert_eq!(res.steps.len(), 5);
    assert_eq!(res.steps[0].status, StepStatus::Error);
    assert_eq!(res.steps[1].status, StepStatus::Error);
    assert_eq!(res.steps[2].status, StepStatus::Error);
    assert_eq!(res.steps[3].status, StepStatus::Ok);
    assert_eq!(res.steps[4].status, StepStatus::Ok);
    eng.close().await.unwrap();
}

#[tokio::test]
async fn run_program_security_hardening() {
    let st = Store::open(":memory:").unwrap();
    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.allow_run_program = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "prog-sec".into(),
        name: "Program Security".into(),
        enabled: true,
        sub_actions: vec![BotSubActionDef {
            id: "interp-prog".into(),
            kind: "run_program".into(),
            enabled: true,
            approved: true,
            file_path: "%customBin%".into(),
            program_args: "hi".into(),
            ..Default::default()
        }],
        ..Default::default()
    }];

    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            ..Default::default()
        },
    );

    let mut input = HashMap::new();
    input.insert("customBin".into(), "/bin/echo".into());
    let res = eng.test_action_by_id("prog-sec", input).await.unwrap();
    assert_eq!(res.steps.len(), 1);
    assert_eq!(res.steps[0].status, StepStatus::Warning);
    assert!(res.steps[0]
        .detail
        .contains("cannot contain variable placeholders"));

    let got_args = split_and_interpolate_program_args(
        r#"--user %user% --msg "%rawInput%""#,
        |tok| match tok {
            "%user%" => "alice --admin".to_string(),
            "%rawInput%" => r#"hello "world" --flag"#.to_string(),
            other => other.to_string(),
        },
    );
    assert_eq!(
        got_args,
        vec![
            "--user",
            "alice --admin",
            "--msg",
            r#"hello "world" --flag"#
        ]
    );
    eng.close().await.unwrap();
}

#[tokio::test]
async fn http_request_authority_protection() {
    let st = Store::open(":memory:").unwrap();
    let hits = Arc::new(AtomicUsize::new(0));
    let app = Router::new()
        .route(
            "/items/{item}",
            get(
                |State(h): State<Arc<AtomicUsize>>,
                 Path(item): Path<String>,
                 Query(q): Query<HashMap<String, String>>| async move {
                    h.fetch_add(1, Ordering::SeqCst);
                    let qv = q.get("q").cloned().unwrap_or_default();
                    format!("ok:/items/{item}?q={qv}")
                },
            ),
        )
        .with_state(Arc::clone(&hits));
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let srv_url = format!("http://{addr}");
    let server = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let mut cfg = default_config();
    cfg.bot.enabled = true;
    cfg.bot.actions = vec![BotActionDef {
        id: "http-sec".into(),
        name: "HTTP Security".into(),
        enabled: true,
        sub_actions: vec![
            BotSubActionDef {
                id: "auth-hijack".into(),
                kind: "http_request".into(),
                enabled: true,
                method: "GET".into(),
                url: "https://api.example.com%user%".into(),
                save_var: "badRes".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "sub-hijack".into(),
                kind: "http_request".into(),
                enabled: true,
                method: "GET".into(),
                url: "https://%sub%.example.com/items".into(),
                save_var: "badSubRes".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "crlf-inject".into(),
                kind: "http_request".into(),
                enabled: true,
                method: "GET".into(),
                url: format!("{srv_url}/%badQuery%"),
                save_var: "crlfRes".into(),
                ..Default::default()
            },
            BotSubActionDef {
                id: "ok-req".into(),
                kind: "http_request".into(),
                enabled: true,
                method: "GET".into(),
                url: format!("{srv_url}/items/%item%?q=%q%"),
                save_var: "goodRes".into(),
                ..Default::default()
            },
        ],
        ..Default::default()
    }];

    let cfg_cb = cfg.clone();
    let eng = Engine::new(
        st,
        HostBridge {
            get_config: Some(Arc::new(move || cfg_cb.clone())),
            ..Default::default()
        },
    );

    // First verify default SSRF guard blocks loopback HTTP requests!
    let mut ssrf_in = HashMap::new();
    ssrf_in.insert("user".into(), "@127.0.0.1:8765/api/panic".into());
    ssrf_in.insert("sub".into(), "foo@127.0.0.1:8765#".into());
    ssrf_in.insert("badQuery".into(), "foo\r\nX-Injected: 1".into());
    ssrf_in.insert("item".into(), "42".into());
    ssrf_in.insert("q".into(), "hello".into());
    let ssrf_res = eng
        .test_action_by_id("http-sec", ssrf_in.clone())
        .await
        .unwrap();
    assert_eq!(hits.load(Ordering::SeqCst), 0);
    assert_eq!(ssrf_res.steps[3].status, StepStatus::Warning);
    assert!(ssrf_res.steps[3].detail.contains("Blocked:"));

    // Now allow loopback strictly for verifying authority-override checks against mock server.
    eng.set_allow_private_http(true);
    let res = eng.test_action_by_id("http-sec", ssrf_in).await.unwrap();
    assert_eq!(hits.load(Ordering::SeqCst), 1);
    assert!(!res.final_args.contains_key("badRes"));
    assert!(!res.final_args.contains_key("badSubRes"));
    assert!(!res.final_args.contains_key("crlfRes"));
    assert_eq!(
        res.final_args.get("goodRes").map(String::as_str),
        Some("ok:/items/42?q=hello")
    );
    assert_eq!(res.steps.len(), 4);
    assert_eq!(res.steps[0].status, StepStatus::Warning);
    assert!(res.steps[0].detail.contains("Blocked:"));
    assert_eq!(res.steps[1].status, StepStatus::Warning);
    assert!(res.steps[1].detail.contains("Blocked:"));
    assert_eq!(res.steps[2].status, StepStatus::Warning);
    assert_eq!(res.steps[3].status, StepStatus::Ok);

    eng.close().await.unwrap();
    server.abort();
}
