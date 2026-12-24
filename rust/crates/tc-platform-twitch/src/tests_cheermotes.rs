use std::collections::HashMap;
use std::sync::Arc;

use axum::extract::Query;
use axum::http::StatusCode;
use axum::response::IntoResponse;
use axum::routing::get;
use axum::Router;
use chrono::Utc;
use parking_lot::Mutex;
use tc_chat::{EmoteSpan, Event};
use tc_secrets::MemoryStore;
use tokio::net::TcpListener;

use crate::cheermotes::{
    extract_irc_cheermote_spans, parse_helix_cheermotes, resolve_cheermote, CheermoteCatalog,
};
use crate::connector::Connector;
use crate::eventsub::parse_event_sub_notification;
use crate::irc::{IrcEmote, IrcEmotePosition, IrcUser, PrivateMessage};
use crate::oauth::{OAuthManager, TokenResponse};

#[test]
fn parse_helix_cheermotes_and_resolve() {
    let payload = r##"{
		"data": [
			{
				"prefix": "Cheer",
				"tiers": [
					{
						"min_bits": 100,
						"id": "100",
						"color": "#9c3ee8",
						"images": {
							"dark": {
								"animated": {"1": "https://cdn.test/cheer/100/1.gif", "2": "https://cdn.test/cheer/100/2.gif"},
								"static": {"2": "https://cdn.test/cheer/100/2.png"}
							}
						}
					},
					{
						"min_bits": 1,
						"id": "1",
						"color": "#979797",
						"images": {
							"dark": {
								"animated": {"1": "https://cdn.test/cheer/1/1.gif"},
								"static": {"2": "https://cdn.test/cheer/1/2.png"}
							}
						}
					}
				]
			},
			{
				"prefix": "CustomGem",
				"tiers": [
					{
						"min_bits": 50,
						"id": "50",
						"color": "#12ab34",
						"images": {
							"dark": {
								"static": {"2": "https://cdn.test/customgem/50/2.png"}
							}
						}
					}
				]
			}
		]
	}"##;

    let cat: CheermoteCatalog = parse_helix_cheermotes(payload.as_bytes()).unwrap();

    let res = cat.resolve("cheer", 250).unwrap();
    assert_eq!(res.0, "https://cdn.test/cheer/100/2.gif");
    assert_eq!(res.1, "#9c3ee8");

    // Static fallback when animated URL is absent
    let res = cat.resolve("CustomGem", 50).unwrap();
    assert_eq!(res.0, "https://cdn.test/customgem/50/2.png");
    assert_eq!(res.1, "#12ab34");

    // Built-in global fallback when catalog is None
    let res = resolve_cheermote(None, "Kappa", 1000).unwrap();
    assert_eq!(
        res.0,
        "https://d3aqoihi2n8ty8.cloudfront.net/actions/kappa/dark/animated/1000/2.gif"
    );
    assert_eq!(res.1, "#1db2a5");
}

#[test]
fn extract_irc_cheermote_spans_and_connector() {
    let text = "🔥 Kappa Cheer100! 4Head500";
    let existing = vec![EmoteSpan {
        start: 2,
        end: 7,
        id: "25".into(),
        name: "Kappa".into(),
        ..Default::default()
    }];

    let spans = extract_irc_cheermote_spans(text, &existing, None);
    assert_eq!(spans.len(), 2, "got {spans:?}");
    assert_eq!(spans[0].name, "Cheer100");
    assert_eq!(spans[0].bits, 100);
    assert_eq!(spans[0].start, 8);
    assert_eq!(spans[0].end, 16);
    assert_eq!(spans[0].color, "#9c3ee8");

    assert_eq!(spans[1].name, "4Head500");
    assert_eq!(spans[1].bits, 500);
    assert_eq!(spans[1].start, 18);
    assert_eq!(spans[1].end, 26);
    assert_eq!(spans[1].color, "#9c3ee8");

    let dispatched: Arc<Mutex<Option<Event>>> = Arc::new(Mutex::new(None));
    let cap = dispatched.clone();
    let conn = Connector::new(
        Some(Arc::new(move |ev| {
            *cap.lock() = Some(ev);
        })),
        None,
        None,
    );
    conn.handle_private_message(PrivateMessage {
        id: "irc-cheer-1".into(),
        channel: "mrpoundsign".into(),
        user: IrcUser {
            id: "1".into(),
            name: "donor".into(),
            display_name: "Donor".into(),
            ..Default::default()
        },
        message: "Cheer100 Kappa".into(),
        bits: 100,
        time: Utc::now(),
        emotes: vec![IrcEmote {
            name: "Kappa".into(),
            id: "25".into(),
            positions: vec![IrcEmotePosition { start: 9, end: 13 }],
        }],
        ..Default::default()
    });

    let ev = dispatched.lock().clone().expect("expected event");
    assert_eq!(ev.emote_spans.len(), 2);
    assert_eq!(ev.emote_spans[0].bits, 100);
    assert_eq!(ev.emote_spans[0].name, "Cheer100");
    assert_eq!(ev.emote_spans[1].name, "Kappa");
}

#[test]
fn event_sub_cheermote_and_notification_fragments() {
    let cheer_raw = serde_json::json!({
        "broadcaster_user_id": "1001",
        "broadcaster_user_login": "mrpoundsign",
        "chatter_user_id": "4004",
        "chatter_user_login": "alice",
        "chatter_user_name": "Alice",
        "message_id": "msg-cheer-frag",
        "message_type": "text",
        "message": {
            "text": "Hype! Cheer500 Kappa",
            "fragments": [
                {"type": "text", "text": "Hype! "},
                {"type": "cheermote", "text": "Cheer500", "cheermote": {"prefix": "Cheer", "bits": 500, "tier": 100}},
                {"type": "text", "text": " "},
                {"type": "emote", "text": "Kappa", "emote": {"id": "25"}}
            ]
        },
        "cheer": {"bits": 500}
    });
    let ev =
        parse_event_sub_notification("channel.chat.message", "env-c1", &cheer_raw, "mrpoundsign")
            .unwrap()
            .expect("event");
    assert_eq!(ev.emote_spans.len(), 2);
    assert_eq!(ev.emote_spans[0].bits, 500);
    assert_eq!(ev.emote_spans[0].start, 6);
    assert_eq!(ev.emote_spans[0].end, 14);
    assert_eq!(ev.emote_spans[0].color, "#9c3ee8");
    assert_eq!(ev.emote_spans[1].name, "Kappa");
    assert_eq!(ev.emote_spans[1].start, 15);
    assert_eq!(ev.emote_spans[1].end, 20);

    let resub_raw = serde_json::json!({
        "broadcaster_user_login": "mrpoundsign",
        "chatter_user_id": "5005",
        "chatter_user_login": "bob",
        "chatter_user_name": "Bob",
        "message_id": "notif-resub-1",
        "notice_type": "resub",
        "message": {
            "text": "  Love the stream! PogChamp ",
            "fragments": [
                {"type": "text", "text": "  Love the stream! "},
                {"type": "emote", "text": "PogChamp", "emote": {"id": "305954156"}},
                {"type": "text", "text": " "}
            ]
        },
        "resub": {"cumulative_months": 6, "sub_tier": "1000"}
    });
    let rev = parse_event_sub_notification(
        "channel.chat.notification",
        "env-r1",
        &resub_raw,
        "mrpoundsign",
    )
    .unwrap()
    .expect("resub event");
    assert_eq!(rev.text, "Love the stream! PogChamp");
    assert_eq!(rev.emote_spans.len(), 1);
    assert_eq!(rev.emote_spans[0].name, "PogChamp");
    assert_eq!(rev.emote_spans[0].start, 17);
    assert_eq!(rev.emote_spans[0].end, 25);
}

#[tokio::test]
async fn fetch_cheermotes_from_helix() {
    let app = Router::new().route(
        "/helix/bits/cheermotes",
        get(|Query(q): Query<HashMap<String, String>>| async move {
            assert_eq!(q.get("broadcaster_id").map(String::as_str), Some("9999"));
            (
                StatusCode::OK,
                r##"{"data":[{"prefix":"ChannelBit","tiers":[{"min_bits":1,"id":"1","color":"#ff5500","images":{"dark":{"animated":{"2":"https://cdn.test/cb/1/2.gif"}}}}]}]}"##,
            )
                .into_response()
        }),
    );
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    let base = format!("http://{addr}");

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("test-client-id", store);
    oauth
        .save_tokens(&TokenResponse {
            access_token: "tok-123".into(),
            expires_in: 3600,
            ..Default::default()
        })
        .unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_event_sub_endpoints(
        "",
        &format!("{base}/helix"),
        &format!("{base}/validate"),
        None,
    );
    conn.set_channel_and_broadcaster_for_test("mrpoundsign", "");

    conn.fetch_cheermotes("tok-123", "9999").await;

    let cat = conn.cheermote_catalog();
    let res = resolve_cheermote(cat.as_deref(), "ChannelBit", 10).unwrap();
    assert_eq!(res.0, "https://cdn.test/cb/1/2.gif");
    assert_eq!(res.1, "#ff5500");
}
