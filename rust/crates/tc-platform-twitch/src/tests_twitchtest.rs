use std::sync::Arc;
use std::time::{Duration, Instant};

use chrono::Utc;
use parking_lot::Mutex;
use tc_chat::Event;

use crate::connector::{ConnectionStatus, Connector};
use crate::irc::{IrcUser, PrivateMessage};
use crate::twitchtest::Server;

#[tokio::test]
async fn server_anonymous_irc_and_live_transition() {
    let srv = Server::start().await;

    let events: Arc<Mutex<Vec<Event>>> = Arc::new(Mutex::new(Vec::new()));
    let live_states: Arc<Mutex<Vec<bool>>> = Arc::new(Mutex::new(Vec::new()));

    let e_cap = events.clone();
    let l_cap = live_states.clone();
    let conn = Connector::new(Some(Arc::new(move |ev| e_cap.lock().push(ev))), None, None);
    conn.set_live_poll_interval(Duration::from_millis(25));
    conn.set_on_stream_state_change(Some(Arc::new(move |live| l_cap.lock().push(live))));
    srv.bind(&conn);

    conn.start("mrpoundsign").unwrap();

    let deadline = Instant::now() + Duration::from_secs(2);
    while Instant::now() < deadline {
        if srv.joined_channels().contains(&"mrpoundsign".to_string())
            && conn.status() == ConnectionStatus::WaitingForStream
        {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert!(
        srv.joined_channels().contains(&"mrpoundsign".to_string()),
        "got {:?}",
        srv.joined_channels()
    );
    assert_eq!(conn.status(), ConnectionStatus::WaitingForStream);

    srv.send_private_message(PrivateMessage {
        id: "irc-msg-1".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "u1".into(),
            name: "alice".into(),
            display_name: "Alice".into(),
            ..Default::default()
        },
        message: "hello from twitchtest".into(),
        time: Utc::now(),
        ..Default::default()
    });

    let deadline = Instant::now() + Duration::from_secs(2);
    while Instant::now() < deadline && events.lock().is_empty() {
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    {
        let evs = events.lock();
        assert_eq!(evs.len(), 1);
        assert_eq!(evs[0].text, "hello from twitchtest");
    }

    srv.set_live("mrpoundsign", true);
    let deadline = Instant::now() + Duration::from_secs(2);
    while Instant::now() < deadline {
        if conn.is_live() && conn.status() == ConnectionStatus::Connected {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert!(conn.is_live());
    assert_eq!(conn.status(), ConnectionStatus::Connected);

    assert!(conn.check_live().await.unwrap());
    assert!(live_states.lock().contains(&true));

    conn.stop();
    srv.close();
}
