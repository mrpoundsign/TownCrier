use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::extract::Query;
use axum::http::StatusCode;
use axum::routing::{delete, get, post};
use axum::{Json, Router};
use chrono::{TimeDelta, Utc};
use parking_lot::Mutex;
use serde::Deserialize;
use tc_chat::Event;
use tc_secrets::MemoryStore;
use tokio::net::TcpListener;

use crate::connector::Connector;
use crate::moderation::{
    base64_url_encode_no_pad, normalize_data_api_message_id, select_active_broadcasts,
    LiveBroadcastItem, LiveBroadcastSnippet, LiveBroadcastStatus, YouTubeLiveChatBanRequest,
};
use crate::oauth::{OAuthManager, TokenData};
use crate::parser::{
    extract_active_live_video_ids, extract_watch_page_metadata, GetLiveChatRequest, StreamInfo,
    StreamOrientation,
};

/// Go parity: `multistream_test.go::TestExtractActiveLiveVideoIDs`
#[test]
fn extract_active_live_video_ids_cases() {
    let html = r#"<html><script>var ytInitialData = {
		"contents": {
			"items": [
				{"richItemRenderer": {"content": {"videoRenderer": {
					"videoId": "HORIZ_VID01",
					"thumbnailOverlays": [{"thumbnailOverlayTimeStatusRenderer": {"style": "LIVE", "text": {"simpleText": "LIVE"}}}]
				}}}},
				{"richItemRenderer": {"content": {"videoRenderer": {
					"videoId": "VERT_VID002",
					"badges": [{"metadataBadgeRenderer": {"style": "BADGE_STYLE_TYPE_LIVE_NOW", "label": "LIVE"}}]
				}}}},
				{"richItemRenderer": {"content": {"videoRenderer": {
					"videoId": "UPCOMING003",
					"upcomingEventData": {"startTime": "1999999999"},
					"badges": [{"metadataBadgeRenderer": {"style": "BADGE_STYLE_TYPE_LIVE_NOW"}}]
				}}}},
				{"richItemRenderer": {"content": {"videoRenderer": {
					"videoId": "PAST_VOD004",
					"thumbnailOverlays": [{"thumbnailOverlayTimeStatusRenderer": {"style": "DEFAULT", "text": {"simpleText": "1:12:00"}}}]
				}}}},
				{"reelItemRenderer": {
					"videoId": "VERT_VID002",
					"badge": {"iconType": "LIVE"}
				}}
			]
		}
	};</script></html>"#;

    let ids = extract_active_live_video_ids(html);
    assert_eq!(ids, vec!["HORIZ_VID01", "VERT_VID002"]);
}

/// Go parity: `multistream_test.go::TestExtractWatchPageMetadata_Orientation`
#[test]
fn extract_watch_page_metadata_orientation() {
    // horizontal via streamingData
    let html = r#"{"videoDetails":{"videoId":"HORIZ123456","title":"Main 16:9 Stream","isLive":true},"streamingData":{"adaptiveFormats":[{"width":1920,"height":1080}]}}"#;
    let (info, live) = extract_watch_page_metadata(html).expect("expected live video");
    assert!(live);
    assert_eq!(info.video_id, "HORIZ123456");
    assert_eq!(info.title, "Main 16:9 Stream");
    assert_eq!(info.orientation, StreamOrientation::Horizontal);

    // vertical via streamingData
    let html = r#"{"videoDetails":{"videoId":"VERT1234567","title":"Vertical Shorts Live","isLive":true},"streamingData":{"adaptiveFormats":[{"width":1080,"height":1920}]}}"#;
    let (info, live) = extract_watch_page_metadata(html).expect("expected live video");
    assert!(live);
    assert_eq!(info.video_id, "VERT1234567");
    assert_eq!(info.title, "Vertical Shorts Live");
    assert_eq!(info.orientation, StreamOrientation::Vertical);

    // vertical via microformat embed fallback
    let html = r#"{"videoDetails":{"videoId":"VERT_MF_001","title":"Shorts Stream","isLive":true},"microformat":{"playerMicroformatRenderer":{"embed":{"width":720,"height":1280}}}}"#;
    let (info, live) = extract_watch_page_metadata(html).expect("expected live video");
    assert!(live);
    assert_eq!(info.orientation, StreamOrientation::Vertical);
}

/// Go parity: `multistream_test.go::TestSelectActiveBroadcasts_MultiAndDualFormatDedup`
#[test]
fn select_active_broadcasts_multi_and_dual_format_dedup() {
    let items = vec![
        LiveBroadcastItem {
            id: "VID_HORIZ".into(),
            snippet: Some(LiveBroadcastSnippet {
                title: "Horizontal Main".into(),
                live_chat_id: "CHAT_H".into(),
                ..Default::default()
            }),
            status: Some(LiveBroadcastStatus {
                life_cycle_status: "live".into(),
            }),
        },
        LiveBroadcastItem {
            id: "VID_VERT".into(),
            snippet: Some(LiveBroadcastSnippet {
                title: "Vertical Shorts".into(),
                live_chat_id: "CHAT_V".into(),
                ..Default::default()
            }),
            status: Some(LiveBroadcastStatus {
                life_cycle_status: "live".into(),
            }),
        },
        // Dual-format alias sharing CHAT_H must be deduplicated
        LiveBroadcastItem {
            id: "VID_DUAL_DUP".into(),
            snippet: Some(LiveBroadcastSnippet {
                title: "Duplicate Dual".into(),
                live_chat_id: "CHAT_H".into(),
                ..Default::default()
            }),
            status: Some(LiveBroadcastStatus {
                life_cycle_status: "live".into(),
            }),
        },
    ];

    let got = select_active_broadcasts(&items);
    assert_eq!(got.len(), 2);
    assert_eq!(got[0].video_id, "VID_HORIZ");
    assert_eq!(got[0].title, "Horizontal Main");
    assert_eq!(got[0].live_chat_id, "CHAT_H");
    assert_eq!(got[1].video_id, "VID_VERT");
    assert_eq!(got[1].title, "Vertical Shorts");
    assert_eq!(got[1].live_chat_id, "CHAT_V");
}

/// Go parity: `multistream_test.go::TestConnector_MultiStreamDiscoveryAndMidStreamPickup`
#[tokio::test]
async fn connector_multi_stream_discovery_and_mid_stream_pickup() {
    let vertical_live = Arc::new(AtomicBool::new(false));
    let vl = Arc::clone(&vertical_live);

    let app = Router::new()
        .route(
            "/dualcreator/streams",
            get(move || {
                let vl = Arc::clone(&vl);
                async move {
                    let mut items = r#"{"videoRenderer":{"videoId":"VID_HORIZ01","thumbnailOverlays":[{"thumbnailOverlayTimeStatusRenderer":{"style":"LIVE"}}]}}"#.to_string();
                    if vl.load(Ordering::SeqCst) {
                        items.push_str(r#",{"videoRenderer":{"videoId":"VID_VERT002","badges":[{"metadataBadgeRenderer":{"style":"BADGE_STYLE_TYPE_LIVE_NOW"}}]}}"#);
                    }
                    format!(r#"<html><script>var ytInitialData = {{"items":[{items}]}};</script></html>"#)
                }
            }),
        )
        .route(
            "/watch",
            get(|Query(q): Query<HashMap<String, String>>| async move {
                match q.get("v").map(String::as_str) {
                    Some("VID_HORIZ01") => (
                        StatusCode::OK,
                        r#"<html><script>var ytInitialPlayerResponse = {"videoDetails":{"videoId":"VID_HORIZ01","title":"Main Desktop Stream","isLive":true},"streamingData":{"adaptiveFormats":[{"width":1920,"height":1080}]}}; "INNERTUBE_API_KEY":"KEY_H","liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"CONT_H_1"}}]}</script></html>"#,
                    ),
                    Some("VID_VERT002") => (
                        StatusCode::OK,
                        r#"<html><script>var ytInitialPlayerResponse = {"videoDetails":{"videoId":"VID_VERT002","title":"Vertical Shorts Stream","isLive":true},"streamingData":{"adaptiveFormats":[{"width":1080,"height":1920}]}}; "INNERTUBE_API_KEY":"KEY_V","liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"CONT_V_1"}}]}</script></html>"#,
                    ),
                    _ => (StatusCode::NOT_FOUND, ""),
                }
            }),
        )
        .route(
            "/youtubei/v1/live_chat/get_live_chat",
            post(|Json(req): Json<GetLiveChatRequest>| async move {
                let now_usec = Utc::now().timestamp_micros();
                match req.continuation.as_str() {
                    "CONT_H_1" => format!(
                        r#"{{"continuationContents":{{"liveChatContinuation":{{"continuations":[{{"timedContinuationData":{{"continuation":"CONT_H_2","timeoutMs":50}}}}],"actions":[{{"addChatItemAction":{{"item":{{"liveChatTextMessageRenderer":{{"id":"MSG_H_1","timestampUsec":"{now_usec}","authorName":{{"simpleText":"DesktopViewer"}},"authorExternalChannelId":"UC_H","message":{{"runs":[{{"text":"Hello horizontal!"}}]}}}}}}}}}}]}}}}}}"#
                    ),
                    "CONT_V_1" => format!(
                        r#"{{"continuationContents":{{"liveChatContinuation":{{"continuations":[{{"timedContinuationData":{{"continuation":"CONT_V_2","timeoutMs":50}}}}],"actions":[{{"addChatItemAction":{{"item":{{"liveChatTextMessageRenderer":{{"id":"MSG_V_1","timestampUsec":"{now_usec}","authorName":{{"simpleText":"ShortsViewer"}},"authorExternalChannelId":"UC_V","message":{{"runs":[{{"text":"Hello vertical!"}}]}}}}}}}}}}]}}}}}}"#
                    ),
                    other => format!(
                        r#"{{"continuationContents":{{"liveChatContinuation":{{"continuations":[{{"timedContinuationData":{{"continuation":"{other}","timeoutMs":50}}}}]}}}}}}"#
                    ),
                }
            }),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let base_url = format!("http://{}", listener.local_addr().unwrap());
    let srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let received: Arc<Mutex<HashMap<String, Event>>> = Arc::new(Mutex::new(HashMap::new()));
    let rec = Arc::clone(&received);
    let conn = Connector::new(
        Some(Arc::new(move |ev: Event| {
            rec.lock().insert(ev.id.clone(), ev);
        })),
        None,
        None,
    );
    conn.set_base_url(&base_url);
    conn.set_wait_interval(Duration::from_millis(30));

    conn.start("@dualcreator").expect("Start failed");

    // Wait for horizontal stream to connect and deliver its message
    let deadline = tokio::time::Instant::now() + Duration::from_secs(3);
    while tokio::time::Instant::now() < deadline {
        if received.lock().contains_key("MSG_H_1") && conn.active_stream_count() == 1 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(15)).await;
    }
    assert_eq!(
        conn.active_stream_count(),
        1,
        "expected 1 active stream before vertical starts"
    );

    // Now bring vertical stream live mid-session!
    vertical_live.store(true, Ordering::SeqCst);

    let deadline = tokio::time::Instant::now() + Duration::from_secs(3);
    while tokio::time::Instant::now() < deadline {
        if received.lock().contains_key("MSG_V_1") && conn.active_stream_count() == 2 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(15)).await;
    }

    let streams = conn.active_streams();
    assert_eq!(
        streams.len(),
        2,
        "expected 2 active streams after mid-stream pickup"
    );
    assert_eq!(streams[0].orientation, StreamOrientation::Horizontal);
    assert_eq!(streams[0].video_id, "VID_HORIZ01");
    assert_eq!(streams[1].orientation, StreamOrientation::Vertical);
    assert_eq!(streams[1].video_id, "VID_VERT002");

    {
        let map = received.lock();
        let ev_h = map.get("MSG_H_1").expect("missing MSG_H_1");
        assert_eq!(ev_h.stream_id, "VID_HORIZ01");
        assert_eq!(ev_h.stream_title, "Main Desktop Stream");
        assert_eq!(ev_h.stream_orientation, "horizontal");

        let ev_v = map.get("MSG_V_1").expect("missing MSG_V_1");
        assert_eq!(ev_v.stream_id, "VID_VERT002");
        assert_eq!(ev_v.stream_title, "Vertical Shorts Stream");
        assert_eq!(ev_v.stream_orientation, "vertical");
    }

    conn.stop().await;
    srv.abort();
}

#[derive(Deserialize)]
struct MsgDelQuery {
    id: String,
}

/// Go parity: `multistream_test.go::TestModeration_MultiStreamDeleteAndBanAll`
#[tokio::test]
async fn moderation_multi_stream_delete_and_ban_all() {
    let chat_id_h = base64_url_encode_no_pad(b"chat-horizontal");
    let chat_id_v = base64_url_encode_no_pad(b"chat-vertical");

    // InnerTube short message ID (Field 2 tag 0x12, len 4, nested Field 1 tag 0x0a, len 2, "hi")
    let short_bytes = [0x12u8, 0x04, 0x0a, 0x02, b'h', b'i'];
    let short_msg_id = format!("LCC.{}", base64_url_encode_no_pad(&short_bytes));
    let expected_full_vert_id = normalize_data_api_message_id(&short_msg_id, &chat_id_v);

    let deleted_id = Arc::new(Mutex::new(String::new()));
    let banned_chat_ids: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));

    let did = Arc::clone(&deleted_id);
    let bcids = Arc::clone(&banned_chat_ids);

    let app = Router::new()
        .route(
            "/liveChat/messages",
            delete(move |Query(q): Query<MsgDelQuery>| {
                let did = Arc::clone(&did);
                async move {
                    *did.lock() = q.id;
                    StatusCode::NO_CONTENT
                }
            }),
        )
        .route(
            "/liveChat/bans",
            post(move |Json(req): Json<YouTubeLiveChatBanRequest>| {
                let bcids = Arc::clone(&bcids);
                async move {
                    bcids.lock().push(req.snippet.live_chat_id);
                    StatusCode::OK
                }
            }),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let api_base = format!("http://{}", listener.local_addr().unwrap());
    let srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let store = Arc::new(MemoryStore::new());
    let oauth = OAuthManager::new("cid", "csec", store);
    oauth
        .save_token(&TokenData {
            access_token: "tok".into(),
            expires_at: Some(Utc::now() + TimeDelta::hours(1)),
            ..Default::default()
        })
        .unwrap();

    let conn = Connector::new(None, None, None);
    conn.set_oauth_manager(Some(oauth));
    conn.set_api_base_url(&api_base);

    // Simulate two active broadcasts and a message that came from the vertical stream
    conn.insert_worker_for_test(
        "VID_H",
        StreamInfo {
            video_id: "VID_H".into(),
            live_chat_id: chat_id_h.clone(),
            title: String::new(),
            orientation: StreamOrientation::Horizontal,
        },
    );
    conn.insert_worker_for_test(
        "VID_V",
        StreamInfo {
            video_id: "VID_V".into(),
            live_chat_id: chat_id_v.clone(),
            title: String::new(),
            orientation: StreamOrientation::Vertical,
        },
    );
    conn.insert_msg_video_id_for_test(&short_msg_id, "VID_V");

    conn.delete_chat_message(&short_msg_id)
        .await
        .expect("delete_chat_message failed");
    assert_eq!(*deleted_id.lock(), expected_full_vert_id);

    conn.ban_or_timeout_user("UC_TROLL", 300)
        .await
        .expect("ban_or_timeout_user failed");
    let bans = banned_chat_ids.lock();
    assert_eq!(
        bans.len(),
        2,
        "expected ban to apply to both active live chats"
    );
    assert!(bans.contains(&chat_id_h));
    assert!(bans.contains(&chat_id_v));

    srv.abort();
}
