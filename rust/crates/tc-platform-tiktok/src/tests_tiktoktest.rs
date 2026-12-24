use std::sync::Arc;
use std::time::{Duration, Instant};

use parking_lot::Mutex;
use tc_chat::Event;

use crate::connector::Connector;
use crate::events::{ChatEvent, TikTokEvent, User};
use crate::tiktoktest::Server;

#[tokio::test]
async fn server_live_tracker_and_events() {
    let srv = Server::new();

    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let events_cb = Arc::clone(&events);

    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            events_cb.lock().push(ev);
        })),
        None,
    );
    conn.set_wait_interval(Duration::from_millis(20));
    srv.bind(&conn);

    let live = conn
        .check_live_user("@testtt")
        .await
        .expect("check_live_user");
    assert!(!live, "expected offline initially");

    srv.set_live("@testtt", true);
    conn.start("@testtt").expect("start failed");

    let deadline = Instant::now() + Duration::from_secs(2);
    let mut sent = false;
    while Instant::now() < deadline {
        if srv.send_event(
            "@testtt",
            TikTokEvent::Chat(ChatEvent {
                comment: "hello tiktoktest".to_string(),
                user: Some(User {
                    id: 7,
                    username: "ttuser".to_string(),
                    nickname: "TT User".to_string(),
                    ..User::default()
                }),
                ..ChatEvent::default()
            }),
        ) {
            sent = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert!(sent, "expected mock stream to accept event");

    let deadline = Instant::now() + Duration::from_secs(2);
    while Instant::now() < deadline {
        if !events.lock().is_empty() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }

    conn.stop().await;
    srv.close();

    let got = events.lock();
    assert_eq!(got.len(), 1);
    assert_eq!(got[0].text, "hello tiktoktest");
}
