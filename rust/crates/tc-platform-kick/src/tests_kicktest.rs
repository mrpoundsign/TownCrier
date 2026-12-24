//! Port of Go `pkg/platform/kick/kicktest/server_test.go`.

use std::sync::Arc;
use std::time::Duration;

use parking_lot::Mutex;
use tc_chat::Event;

use crate::connector::Connector;
use crate::kicktest::Server;

#[tokio::test]
async fn server_pusher_and_live_check() {
    let srv = Server::start().await;

    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let ev_cb = Arc::clone(&events);

    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            ev_cb.lock().push(ev);
        })),
        None,
        None,
    );
    srv.bind(&conn);

    conn.start("testkick").await.expect("start");

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if srv
            .subscribed_channels()
            .iter()
            .any(|c| c == "chatrooms.200500.v2")
        {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert!(
        srv.subscribed_channels()
            .iter()
            .any(|c| c == "chatrooms.200500.v2"),
        "expected chatrooms.200500.v2 subscription, got {:?}",
        srv.subscribed_channels()
    );

    srv.send_chat_message(200500, "k-msg-1", "kickchatter", "hello kicktest");
    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if !events.lock().is_empty() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    {
        let evs = events.lock();
        assert_eq!(
            evs.len(),
            1,
            "expected 1 delivered kick message, got {evs:?}"
        );
        assert_eq!(evs[0].text, "hello kicktest");
    }

    let live = conn.check_live().await.expect("check_live offline");
    assert!(!live, "expected offline initially");

    srv.set_live("testkick", true);
    let live = conn.check_live().await.expect("check_live online");
    assert!(live, "expected live=true after set_live");

    conn.stop().await.expect("stop");
    srv.close().await;
}
