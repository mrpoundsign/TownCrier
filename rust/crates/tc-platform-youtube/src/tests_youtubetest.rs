use std::sync::Arc;
use std::time::Duration;

use parking_lot::Mutex;
use tc_chat::Event;

use crate::connector::Connector;
use crate::youtubetest;

/// Go parity: `youtubetest/server_test.go::TestServerLiveChatAndLiveCheck`
#[tokio::test]
async fn server_live_chat_and_live_check() {
    let srv = youtubetest::Server::start().await;

    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let evs = Arc::clone(&events);

    let conn = Connector::new(
        Some(Arc::new(move |ev: Event| {
            evs.lock().push(ev);
        })),
        None,
        None,
    );
    srv.bind(&conn);

    let live = conn
        .check_live_target("@testyt")
        .await
        .expect("check_live_target failed");
    assert!(!live, "expected offline initially");

    srv.set_live("@testyt", true);
    srv.send_chat_message("YTChatter", "hello youtubetest");

    conn.start("@testyt").expect("Start failed");

    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if !events.lock().is_empty() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(15)).await;
    }

    {
        let got = events.lock();
        assert_eq!(got.len(), 1, "expected 1 delivered youtube chat message");
        assert_eq!(got[0].text, "hello youtubetest");
        assert_eq!(got[0].user_name, "YTChatter");
    }

    let live = conn.check_live().await.expect("check_live failed");
    assert!(live, "expected check_live == true");

    conn.stop().await;
    srv.close();
}
