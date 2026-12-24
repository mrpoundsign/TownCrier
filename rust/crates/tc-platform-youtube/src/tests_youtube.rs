use std::sync::{Arc, Once};
use std::time::Duration;

use axum::routing::{get, post};
use axum::Router;
use chrono::Utc;
use tc_chat::{Event, EventKind, ModerationAction};
use tokio::net::TcpListener;
use tokio::sync::oneshot;

use crate::connector::Connector;
use crate::parser::{
    extract_bootstrap_tokens, extract_text_and_emotes_for_test, parse_live_chat_response, TextRun,
    TextRunEmoji, TextRunEmojiImage, TextRunThumbnail, TextRuns,
};

/// Go parity: `youtube_test.go::TestNormalizeTarget`
#[test]
fn normalize_target() {
    let cases = [
        (
            "@mrpoundsign",
            "https://www.youtube.com/@mrpoundsign/live",
            "mrpoundsign",
        ),
        (
            "mrpoundsign",
            "https://www.youtube.com/@mrpoundsign/live",
            "mrpoundsign",
        ),
        (
            "streamer_01",
            "https://www.youtube.com/@streamer_01/live",
            "streamer_01",
        ),
        (
            "UC1234567890abcdefghijkl",
            "https://www.youtube.com/channel/UC1234567890abcdefghijkl/live",
            "UC1234567890abcdefghijkl",
        ),
        (
            "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
            "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
            "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
        ),
    ];

    for (input, want_url, want_display) in cases {
        let (got_url, got_disp) = crate::parser::normalize_target(input);
        assert_eq!(got_url, want_url, "normalize_target({input:?}) url");
        assert_eq!(
            got_disp, want_display,
            "normalize_target({input:?}) display"
        );
    }
}

/// Go parity: `youtube_test.go::TestExtractBootstrapTokens`
#[test]
fn extract_bootstrap_tokens_cases() {
    // 1. Valid active live stream with nested structures in videoDetails
    let live_html = r#"<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"abc123xyz","title":"My Live Stream","thumbnail":{"thumbnails":[{"url":"https://example.com/thumb.jpg"}]},"isLive":true,"isLiveContent":true}}; var ytInitialData = {"contents":{"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"0ofMyAModTestContToken","timeoutMs":2000}}]}}};</script></html>"#;
    let (key, cont) =
        extract_bootstrap_tokens(live_html).expect("expected tokens for active live stream");
    assert_eq!(key, "AIzaSyTestKey123");
    assert_eq!(cont, "0ofMyAModTestContToken");

    // 2. Scheduled stream / waiting room (isLiveContent: true, but isLive: false)
    let upcoming_html = r#"<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"abc123xyz","isLive":false,"isLiveContent":true}}; var ytInitialData = {"contents":{"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"waitingRoomCont","timeoutMs":2000}}]}}};</script></html>"#;
    assert!(
        extract_bootstrap_tokens(upcoming_html).is_none(),
        "expected failure for upcoming/scheduled waiting room"
    );

    // 3. Scheduled stream with isLive omitted
    let omitted_live_html = r#"<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"abc123xyz","isLiveContent":true}}; var ytInitialData = {"contents":{"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"waitingRoomCont","timeoutMs":2000}}]}}};</script></html>"#;
    assert!(
        extract_bootstrap_tokens(omitted_live_html).is_none(),
        "expected failure when isLive is omitted"
    );

    // 4. Ended stream / VOD replay with reloadContinuationData but isLive: false
    let ended_html = r#"<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"abc123xyz","isLive":false}}; var ytInitialData = {"contents":{"liveChatRenderer":{"continuations":[{"reloadContinuationData":{"continuation":"0ofMyAReplayCont"}}]}}};</script></html>"#;
    assert!(
        extract_bootstrap_tokens(ended_html).is_none(),
        "expected failure for ended stream / VOD chat replay"
    );

    // 5. Offline channel page (no videoDetails at all)
    let offline_channel_html = r#"<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialData = {"browseEndpoint":{"browseId":"UC123"}};</script></html>"#;
    assert!(
        extract_bootstrap_tokens(offline_channel_html).is_none(),
        "expected failure for offline channel page without videoDetails"
    );
}

/// Go parity: `youtube_test.go::TestParseLiveChatResponse`
#[test]
fn parse_live_chat_response_all_items() {
    let now_usec = Utc::now().timestamp_micros();
    let sample_json = format!(
        r#"{{
		"continuationContents": {{
			"liveChatContinuation": {{
				"continuations": [
					{{
						"timedContinuationData": {{
							"continuation": "next-token-456",
							"timeoutMs": 1500
						}}
					}}
				],
				"actions": [
					{{
						"addChatItemAction": {{
							"item": {{
								"liveChatTextMessageRenderer": {{
									"id": "msg-1",
									"timestampUsec": "{now_usec}",
									"authorName": {{"simpleText": "@Alice"}},
									"authorPhoto": {{
										"thumbnails": [
											{{"url": "//yt3.ggpht.com/alice_32.jpg"}},
											{{"url": "//yt3.ggpht.com/alice_64.jpg"}}
										]
									}},
									"authorExternalChannelId": "UC_alice",
									"authorBadges": [
										{{"liveChatAuthorBadgeRenderer": {{"icon": {{"iconType": "MODERATOR"}}, "tooltip": "Moderator"}}}},
										{{"liveChatAuthorBadgeRenderer": {{"customThumbnail": {{}}, "tooltip": "Member (6 months)"}}}}
									],
									"message": {{
										"runs": [
											{{"text": "@Bob_Viewer Hello YouTube "}},
											{{"text": ":wave:", "emoji": {{"emojiId": "em1", "shortcuts": [":wave:"]}}}}
										]
									}}
								}}
							}}
						}}
					}},
					{{
						"addChatItemAction": {{
							"item": {{
								"liveChatPaidMessageRenderer": {{
									"id": "sc-1",
									"timestampUsec": "{now_usec}",
									"authorName": {{"simpleText": "Bob"}},
									"authorExternalChannelId": "UC_bob",
									"purchaseAmountText": {{"simpleText": "$5.00"}},
									"message": {{"simpleText": "Great stream!"}}
								}}
							}}
						}}
					}},
					{{
						"addChatItemAction": {{
							"item": {{
								"liveChatPaidStickerRenderer": {{
									"id": "ss-1",
									"timestampUsec": "{now_usec}",
									"authorName": {{"simpleText": "Charlie"}},
									"authorExternalChannelId": "UC_charlie",
									"purchaseAmountText": {{"simpleText": "€10.00"}},
									"sticker": {{
										"thumbnails": [
											{{"url": "https://lh3.googleusercontent.com/sticker_thumb_1x.png"}},
											{{"url": "https://lh3.googleusercontent.com/sticker_thumb_2x.png"}}
										],
										"accessibility": {{
											"accessibilityData": {{
												"label": "Pear character cheering"
											}}
										}}
									}}
								}}
							}}
						}}
					}},
					{{
						"addChatItemAction": {{
							"item": {{
								"liveChatMembershipItemRenderer": {{
									"id": "mem-1",
									"timestampUsec": "{now_usec}",
									"authorName": {{"simpleText": "Dana"}},
									"authorExternalChannelId": "UC_dana",
									"headerPrimaryText": {{"simpleText": "Member for 12 months"}},
									"message": {{"simpleText": "Happy anniversary!"}}
								}}
							}}
						}}
					}},
					{{
						"addChatItemAction": {{
							"item": {{
								"liveChatSponsorshipsGiftPurchaseAnnouncementRenderer": {{
									"id": "gift-1",
									"timestampUsec": "{now_usec}",
									"authorExternalChannelId": "UC_gifter",
									"header": {{
										"liveChatSponsorshipsHeaderRenderer": {{
											"authorName": {{"simpleText": "GenerousViewer"}},
											"primaryText": {{"simpleText": "Gifted 5 TownCrier memberships"}}
										}}
									}}
								}}
							}}
						}}
					}},
					{{
						"markChatItemAsDeletedAction": {{
							"targetItemId": "msg-bad"
						}}
					}},
					{{
						"markChatItemsByAuthorAsDeletedAction": {{
							"externalChannelId": "UC_banned"
						}}
					}}
				]
			}}
		}}
	}}"#
    );

    let batch =
        parse_live_chat_response(sample_json.as_bytes()).expect("parse_live_chat_response failed");
    assert_eq!(batch.next_continuation, "next-token-456");
    assert_eq!(batch.poll_delay, Duration::from_millis(1500));
    assert_eq!(batch.events.len(), 5);

    // 1. Text message with mod + subscriber roles, @mention, and emoji span
    let e0 = &batch.events[0];
    assert_eq!(e0.kind, EventKind::Message);
    assert_eq!(e0.user_name, "Alice");
    assert_eq!(e0.text, "@Bob_Viewer Hello YouTube :wave:");
    assert_eq!(e0.mentions, vec!["Bob_Viewer"]);
    assert!(e0.roles.contains(&"mod".to_string()));
    assert!(e0.roles.contains(&"subscriber".to_string()));
    assert_eq!(e0.emote_spans.len(), 1);
    assert_eq!(e0.emote_spans[0].name, ":wave:");
    assert_eq!(e0.avatar_url, "https://yt3.ggpht.com/alice_64.jpg");

    // 2. Super Chat
    let e1 = &batch.events[1];
    assert_eq!(e1.kind, EventKind::SuperChat);
    assert_eq!(e1.amount, 5.0);
    assert_eq!(e1.currency, "dollars");
    assert_eq!(e1.text, "Great stream!");

    // 3. Super Sticker with inline thumbnail EmoteSpan and accessibility label
    let e2 = &batch.events[2];
    assert_eq!(e2.kind, EventKind::SuperSticker);
    assert_eq!(e2.amount, 10.0);
    assert_eq!(e2.currency, "euros");
    assert_eq!(e2.item_name, "Pear character cheering");
    assert_eq!(e2.emote_spans.len(), 1);
    assert_eq!(
        e2.emote_spans[0].url,
        "https://lh3.googleusercontent.com/sticker_thumb_2x.png"
    );

    // 4. Membership Resub
    let e3 = &batch.events[3];
    assert_eq!(e3.kind, EventKind::Resub);
    assert_eq!(e3.months, 12);
    assert_eq!(e3.text, "Happy anniversary!");

    // 5. Gifted Memberships
    let e4 = &batch.events[4];
    assert_eq!(e4.kind, EventKind::GiftSub);
    assert_eq!(e4.count, 5);
    assert_eq!(e4.user_name, "GenerousViewer");

    // Moderation events
    assert_eq!(batch.mod_events.len(), 2);
    assert_eq!(batch.mod_events[0].action, ModerationAction::DeleteMessage);
    assert_eq!(batch.mod_events[0].target_message_id, "msg-bad");
    assert_eq!(batch.mod_events[1].action, ModerationAction::BanUser);
    assert_eq!(batch.mod_events[1].target_user_id, "UC_banned");
}

/// Go parity: `youtube_test.go::TestConnectorLifecycleAndStream`
#[tokio::test]
async fn connector_lifecycle_and_stream() {
    let now_usec = Utc::now().timestamp_micros();

    let app = Router::new()
        .route(
            "/testchannel/live",
            get(|| async {
                r#"<html><script>var ytcfg = {"INNERTUBE_API_KEY":"testKey"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"testVid","isLive":true}}; var ytInitialData = {"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"cont1","timeoutMs":1000}}]}};</script></html>"#
            }),
        )
        .route(
            "/youtubei/v1/live_chat/get_live_chat",
            post(move || async move {
                format!(
                    r#"{{
				"continuationContents": {{
					"liveChatContinuation": {{
						"continuations": [],
						"actions": [
							{{
								"addChatItemAction": {{
									"item": {{
										"liveChatTextMessageRenderer": {{
											"id": "live-1",
											"timestampUsec": "{now_usec}",
											"authorName": {{"simpleText": "LiveChatter"}},
											"authorExternalChannelId": "UC_live1",
											"message": {{"simpleText": "Testing live connector!"}}
										}}
									}}
								}}
							}}
						]
					}}
				}}
			}}"#
                )
            }),
        );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let base_url = format!("http://{addr}");
    let srv = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let (tx, rx) = oneshot::channel::<Event>();
    let tx = Arc::new(parking_lot::Mutex::new(Some(tx)));
    let once = Arc::new(Once::new());

    let conn = Connector::new(
        Some(Arc::new(move |ev: Event| {
            let tx = Arc::clone(&tx);
            once.call_once(move || {
                if let Some(sender) = tx.lock().take() {
                    let _ = sender.send(ev);
                }
            });
        })),
        None,
        None,
    );
    conn.set_base_url(&base_url);
    conn.set_wait_interval(Duration::from_millis(50));

    conn.start("@testchannel").expect("Start failed");

    let ev = tokio::time::timeout(Duration::from_secs(2), rx)
        .await
        .expect("timed out waiting for YouTube live chat event")
        .expect("sender dropped");
    assert_eq!(ev.user_name, "LiveChatter");
    assert_eq!(ev.text, "Testing live connector!");

    let is_live = conn.check_live().await.expect("check_live failed");
    assert!(is_live, "expected CheckLive=true when connected");

    conn.stop().await;
    srv.abort();
}

/// Go parity: `youtube_test.go::TestParseYouTubeGiftRedemptionDonationAndRaid`
#[test]
fn parse_youtube_gift_redemption_donation_and_raid() {
    let payload = br#"{
		"continuationContents": {
			"liveChatContinuation": {
				"continuations": [],
				"actions": [
					{
						"addChatItemAction": {
							"item": {
								"liveChatSponsorshipsGiftRedemptionAnnouncementRenderer": {
									"id": "yt-gift-redemp-1",
									"timestampUsec": "1710000000000000",
									"authorName": {"simpleText": "@LuckyViewer"},
									"authorExternalChannelId": "UC_lucky",
									"message": {"simpleText": "received a gift membership by @GenerousGifter"}
								}
							}
						}
					},
					{
						"addChatItemAction": {
							"item": {
								"liveChatDonationAnnouncementRenderer": {
									"id": "yt-donation-1",
									"timestampUsec": "1710000001000000",
									"authorName": {"simpleText": "CharityHero"},
									"authorExternalChannelId": "UC_hero",
									"purchaseAmountText": {"simpleText": "$20.00"},
									"message": {"simpleText": "Keep it up!"}
								}
							}
						}
					},
					{
						"addBannerToLiveChatCommand": {
							"bannerRenderer": {
								"liveChatBannerRedirectRenderer": {
									"id": "yt-raid-1",
									"authorName": {"simpleText": "RaidingCreator"},
									"bannerMessage": {"simpleText": "RaidingCreator and their viewers just joined!"}
								}
							}
						}
					}
				]
			}
		}
	}"#;

    let batch = parse_live_chat_response(payload).expect("parse_live_chat_response failed");
    assert_eq!(batch.events.len(), 3);

    assert_eq!(batch.events[0].kind, EventKind::GiftRedemption);
    assert_eq!(batch.events[0].user_name, "LuckyViewer");
    assert_eq!(batch.events[0].recipient, "GenerousGifter");

    assert_eq!(batch.events[1].kind, EventKind::CharityDonation);
    assert_eq!(batch.events[1].amount, 20.0);
    assert_eq!(batch.events[1].currency, "dollars");
    assert_eq!(batch.events[1].text, "Keep it up!");

    assert_eq!(batch.events[2].kind, EventKind::Raid);
    assert_eq!(batch.events[2].user_name, "RaidingCreator");
}

/// Go parity: `youtube_test.go::TestParseYouTubeGiftMessageViewModel`
#[test]
fn parse_youtube_gift_message_view_model() {
    let payload = br#"{
		"continuationContents": {
			"liveChatContinuation": {
				"continuations": [],
				"actions": [
					{
						"addChatItemAction": {
							"item": {
								"giftMessageViewModel": {
									"id": "yt-jewel-gift-100",
									"authorName": {
										"content": "@IgorB-x8u ",
										"styleRuns": [{"startIndex": 0, "length": 11}]
									},
									"authorExternalChannelId": "UC6391gIzzyKbri_pkMzFcoQ",
									"text": {
										"content": "sent 100",
										"styleRuns": [{"startIndex": 0, "length": 8}]
									},
									"giftImage": {
										"sources": [
											{"url": "//www.gstatic.com/youtube/img/pdg/gift/assets/100.png=w480-h480", "width": 480, "height": 480},
											{"url": "//www.gstatic.com/youtube/img/pdg/gift/assets/100.png=w640-h640", "width": 640, "height": 640}
										]
									},
									"giftImageA11yLabel": "@IgorB-x8u sent a gift, 100"
								}
							}
						}
					},
					{
						"addChatItemAction": {
							"item": {
								"giftMessageViewModel": {
									"id": "yt-jewel-gift-explicit",
									"authorName": {
										"content": "@GoldFan"
									},
									"text": {
										"content": "sent Gold coin for 15 Jewels"
									},
									"giftImage": {
										"sources": [
											{"url": "https://www.gstatic.com/youtube/img/pdg/gift/assets/gold_coin.png"}
										]
									}
								}
							}
						}
					},
					{
						"addChatItemAction": {
							"item": {
								"giftMessageViewModel": {
									"id": "yt-jewel-gift-a11y",
									"giftImageA11yLabel": "@A11ySender sent a gift, Mystery Box"
								}
							}
						}
					}
				]
			}
		}
	}"#;

    let batch = parse_live_chat_response(payload).expect("parse_live_chat_response failed");
    assert_eq!(batch.events.len(), 3);

    // 1. Standard "sent 100" with fallback lookup (2 Jewels) and protocol-relative image URL
    let ev0 = &batch.events[0];
    assert_eq!(ev0.kind, EventKind::Gift);
    assert_eq!(ev0.platform, "youtube");
    assert_eq!(ev0.user_name, "IgorB-x8u");
    assert_eq!(ev0.user_id, "UC6391gIzzyKbri_pkMzFcoQ");
    assert_eq!(ev0.item_name, "100");
    assert_eq!(ev0.amount, 2.0);
    assert_eq!(ev0.currency, "Jewels");
    assert_eq!(ev0.count, 1);
    assert_eq!(ev0.emote_spans.len(), 1);
    assert_eq!(
        ev0.emote_spans[0].url,
        "https://www.gstatic.com/youtube/img/pdg/gift/assets/100.png=w640-h640"
    );

    // 2. Explicit "sent Gold coin for 15 Jewels"
    let ev1 = &batch.events[1];
    assert_eq!(ev1.user_name, "GoldFan");
    assert_eq!(ev1.item_name, "Gold coin");
    assert_eq!(ev1.amount, 15.0);
    assert_eq!(ev1.currency, "Jewels");

    // 3. Fallback from giftImageA11yLabel
    let ev2 = &batch.events[2];
    assert_eq!(ev2.user_name, "A11ySender");
    assert_eq!(ev2.item_name, "Mystery Box");
    assert_eq!(ev2.amount, 0.0);
}

/// Go parity: `youtube_test.go::TestExtractTextAndEmotesHighResAndEmojiIDFallback`
#[test]
fn extract_text_and_emotes_high_res_and_emoji_id_fallback() {
    let tr = TextRuns {
        simple_text: String::new(),
        runs: vec![
            TextRun {
                text: "Nice ".into(),
                emoji: None,
            },
            TextRun {
                text: String::new(),
                emoji: Some(TextRunEmoji {
                    emoji_id: "🔥".into(),
                    shortcuts: Vec::new(),
                    is_custom_emoji: false,
                    image: Some(TextRunEmojiImage {
                        thumbnails: vec![
                            TextRunThumbnail {
                                url: "//yt3.ggpht.com/fire_24.png".into(),
                            },
                            TextRunThumbnail {
                                url: "//yt3.ggpht.com/fire_48.png".into(),
                            },
                        ],
                    }),
                }),
            },
        ],
    };

    let (text, spans) = extract_text_and_emotes_for_test(&tr);
    assert_eq!(text, "Nice 🔥");
    assert_eq!(spans.len(), 1);
    assert_eq!(spans[0].name, "🔥");
    assert_eq!(spans[0].start, 5);
    assert_eq!(spans[0].end, 6);
    assert_eq!(spans[0].url, "https://yt3.ggpht.com/fire_48.png");
}
