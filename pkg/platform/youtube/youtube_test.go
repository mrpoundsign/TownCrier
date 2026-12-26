package youtube

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

func TestNormalizeTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input       string
		wantLiveURL string
		wantDisplay string
	}{
		{
			input:       "@mrpoundsign",
			wantLiveURL: "https://www.youtube.com/@mrpoundsign/live",
			wantDisplay: "mrpoundsign",
		},
		{
			input:       "mrpoundsign",
			wantLiveURL: "https://www.youtube.com/@mrpoundsign/live",
			wantDisplay: "mrpoundsign",
		},
		{
			input:       "streamer_01",
			wantLiveURL: "https://www.youtube.com/@streamer_01/live",
			wantDisplay: "streamer_01",
		},
		{
			input:       "UC1234567890abcdefghijkl",
			wantLiveURL: "https://www.youtube.com/channel/UC1234567890abcdefghijkl/live",
			wantDisplay: "UC1234567890abcdefghijkl",
		},
		{
			input:       "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
			wantLiveURL: "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
			wantDisplay: "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		},
	}

	for _, tc := range tests {
		gotURL, gotDisp := NormalizeTarget(tc.input)
		if gotURL != tc.wantLiveURL {
			t.Errorf("NormalizeTarget(%q) url = %q, want %q", tc.input, gotURL, tc.wantLiveURL)
		}
		if gotDisp != tc.wantDisplay {
			t.Errorf("NormalizeTarget(%q) display = %q, want %q", tc.input, gotDisp, tc.wantDisplay)
		}
	}
}

func TestExtractBootstrapTokens(t *testing.T) {
	t.Parallel()
	// 1. Valid active live stream with nested structures in videoDetails
	liveHTML := `<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"abc123xyz","title":"My Live Stream","thumbnail":{"thumbnails":[{"url":"https://example.com/thumb.jpg"}]},"isLive":true,"isLiveContent":true}}; var ytInitialData = {"contents":{"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"0ofMyAModTestContToken","timeoutMs":2000}}]}}};</script></html>`
	key, cont, ok := ExtractBootstrapTokens(liveHTML)
	if !ok {
		t.Fatal("expected ExtractBootstrapTokens to succeed for active live stream")
	}
	if key != "AIzaSyTestKey123" {
		t.Errorf("got key %q, want AIzaSyTestKey123", key)
	}
	if cont != "0ofMyAModTestContToken" {
		t.Errorf("got continuation %q, want 0ofMyAModTestContToken", cont)
	}

	// 2. Scheduled stream / waiting room (isLiveContent: true, but isLive: false)
	upcomingHTML := `<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"abc123xyz","isLive":false,"isLiveContent":true}}; var ytInitialData = {"contents":{"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"waitingRoomCont","timeoutMs":2000}}]}}};</script></html>`
	_, _, ok = ExtractBootstrapTokens(upcomingHTML)
	if ok {
		t.Error("expected ExtractBootstrapTokens to fail for upcoming/scheduled waiting room")
	}

	// 3. Scheduled stream with isLive omitted
	omittedLiveHTML := `<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"abc123xyz","isLiveContent":true}}; var ytInitialData = {"contents":{"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"waitingRoomCont","timeoutMs":2000}}]}}};</script></html>`
	_, _, ok = ExtractBootstrapTokens(omittedLiveHTML)
	if ok {
		t.Error("expected ExtractBootstrapTokens to fail when isLive is omitted")
	}

	// 4. Ended stream / VOD replay with reloadContinuationData but isLive: false
	endedHTML := `<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"abc123xyz","isLive":false}}; var ytInitialData = {"contents":{"liveChatRenderer":{"continuations":[{"reloadContinuationData":{"continuation":"0ofMyAReplayCont"}}]}}};</script></html>`
	_, _, ok = ExtractBootstrapTokens(endedHTML)
	if ok {
		t.Error("expected ExtractBootstrapTokens to fail for ended stream / VOD chat replay")
	}

	// 5. Offline channel page (no videoDetails at all)
	offlineChannelHTML := `<html><script>var ytcfg = {"INNERTUBE_API_KEY":"AIzaSyTestKey123"}; var ytInitialData = {"browseEndpoint":{"browseId":"UC123"}};</script></html>`
	_, _, ok = ExtractBootstrapTokens(offlineChannelHTML)
	if ok {
		t.Error("expected ExtractBootstrapTokens to fail for offline channel page without videoDetails")
	}
}

func TestParseLiveChatResponse(t *testing.T) {
	t.Parallel()
	nowUsec := strconv.FormatInt(time.Now().UnixMicro(), 10)
	sampleJSON := fmt.Sprintf(`{
		"continuationContents": {
			"liveChatContinuation": {
				"continuations": [
					{
						"timedContinuationData": {
							"continuation": "next-token-456",
							"timeoutMs": 1500
						}
					}
				],
				"actions": [
					{
						"addChatItemAction": {
							"item": {
								"liveChatTextMessageRenderer": {
									"id": "msg-1",
									"timestampUsec": "%s",
									"authorName": {"simpleText": "@Alice"},
									"authorPhoto": {
										"thumbnails": [
											{"url": "//yt3.ggpht.com/alice_32.jpg"},
											{"url": "//yt3.ggpht.com/alice_64.jpg"}
										]
									},
									"authorExternalChannelId": "UC_alice",
									"authorBadges": [
										{"liveChatAuthorBadgeRenderer": {"icon": {"iconType": "MODERATOR"}, "tooltip": "Moderator"}},
										{"liveChatAuthorBadgeRenderer": {"customThumbnail": {}, "tooltip": "Member (6 months)"}}
									],
									"message": {
										"runs": [
											{"text": "@Bob_Viewer Hello YouTube "},
											{"text": ":wave:", "emoji": {"emojiId": "em1", "shortcuts": [":wave:"]}}
										]
									}
								}
							}
						}
					},
					{
						"addChatItemAction": {
							"item": {
								"liveChatPaidMessageRenderer": {
									"id": "sc-1",
									"timestampUsec": "%s",
									"authorName": {"simpleText": "Bob"},
									"authorExternalChannelId": "UC_bob",
									"purchaseAmountText": {"simpleText": "$5.00"},
									"message": {"simpleText": "Great stream!"}
								}
							}
						}
					},
					{
						"addChatItemAction": {
							"item": {
								"liveChatPaidStickerRenderer": {
									"id": "ss-1",
									"timestampUsec": "%s",
									"authorName": {"simpleText": "Charlie"},
									"authorExternalChannelId": "UC_charlie",
									"purchaseAmountText": {"simpleText": "€10.00"},
									"sticker": {
										"thumbnails": [
											{"url": "https://lh3.googleusercontent.com/sticker_thumb_1x.png"},
											{"url": "https://lh3.googleusercontent.com/sticker_thumb_2x.png"}
										],
										"accessibility": {
											"accessibilityData": {
												"label": "Pear character cheering"
											}
										}
									}
								}
							}
						}
					},
					{
						"addChatItemAction": {
							"item": {
								"liveChatMembershipItemRenderer": {
									"id": "mem-1",
									"timestampUsec": "%s",
									"authorName": {"simpleText": "Dana"},
									"authorExternalChannelId": "UC_dana",
									"headerPrimaryText": {"simpleText": "Member for 12 months"},
									"message": {"simpleText": "Happy anniversary!"}
								}
							}
						}
					},
					{
						"addChatItemAction": {
							"item": {
								"liveChatSponsorshipsGiftPurchaseAnnouncementRenderer": {
									"id": "gift-1",
									"timestampUsec": "%s",
									"authorExternalChannelId": "UC_gifter",
									"header": {
										"liveChatSponsorshipsHeaderRenderer": {
											"authorName": {"simpleText": "GenerousViewer"},
											"primaryText": {"simpleText": "Gifted 5 TownCrier memberships"}
										}
									}
								}
							}
						}
					},
					{
						"markChatItemAsDeletedAction": {
							"targetItemId": "msg-bad"
						}
					},
					{
						"markChatItemsByAuthorAsDeletedAction": {
							"externalChannelId": "UC_banned"
						}
					}
				]
			}
		}
	}`, nowUsec, nowUsec, nowUsec, nowUsec, nowUsec)

	events, modEvents, nextCont, delay, err := ParseLiveChatResponse([]byte(sampleJSON))
	if err != nil {
		t.Fatalf("ParseLiveChatResponse failed: %v", err)
	}
	if nextCont != "next-token-456" {
		t.Errorf("expected nextCont 'next-token-456', got %q", nextCont)
	}
	if delay != 1500*time.Millisecond {
		t.Errorf("expected delay 1.5s, got %v", delay)
	}
	if len(events) != 5 {
		t.Fatalf("expected 5 chat events, got %d", len(events))
	}

	// 1. Text message with mod + subscriber roles, @mention, and emoji span
	e0 := events[0]
	if e0.Kind != chat.EventKindMessage || e0.UserName != "Alice" || e0.Text != "@Bob_Viewer Hello YouTube :wave:" {
		t.Errorf("unexpected text event: %+v", e0)
	}
	if len(e0.Mentions) != 1 || e0.Mentions[0] != "Bob_Viewer" {
		t.Errorf("expected Mentions=['Bob_Viewer'], got %v", e0.Mentions)
	}
	if !slices.Contains(e0.Roles, "mod") || !slices.Contains(e0.Roles, "subscriber") {
		t.Errorf("expected mod and subscriber roles, got %v", e0.Roles)
	}
	if len(e0.EmoteSpans) != 1 || e0.EmoteSpans[0].Name != ":wave:" {
		t.Errorf("expected 1 emoji span, got %+v", e0.EmoteSpans)
	}
	if e0.AvatarURL != "https://yt3.ggpht.com/alice_64.jpg" {
		t.Errorf("expected AvatarURL 'https://yt3.ggpht.com/alice_64.jpg', got %q", e0.AvatarURL)
	}

	// 2. Super Chat
	e1 := events[1]
	if e1.Kind != chat.EventKindSuperChat || e1.Amount != 5 || e1.Currency != "dollars" || e1.Text != "Great stream!" {
		t.Errorf("unexpected super chat event: %+v", e1)
	}

	// 3. Super Sticker with inline thumbnail EmoteSpan and accessibility label
	e2 := events[2]
	if e2.Kind != chat.EventKindSuperSticker || e2.Amount != 10 || e2.Currency != "euros" {
		t.Errorf("unexpected super sticker event: %+v", e2)
	}
	if e2.ItemName != "Pear character cheering" || len(e2.EmoteSpans) != 1 || e2.EmoteSpans[0].URL != "https://lh3.googleusercontent.com/sticker_thumb_2x.png" {
		t.Errorf("expected sticker ItemName and high-res EmoteSpan, got ItemName=%q EmoteSpans=%+v", e2.ItemName, e2.EmoteSpans)
	}

	// 4. Membership Resub
	e3 := events[3]
	if e3.Kind != chat.EventKindResub || e3.Months != 12 || e3.Text != "Happy anniversary!" {
		t.Errorf("unexpected membership resub event: %+v", e3)
	}

	// 5. Gifted Memberships
	e4 := events[4]
	if e4.Kind != chat.EventKindGiftSub || e4.Count != 5 || e4.UserName != "GenerousViewer" {
		t.Errorf("unexpected gift sub event: %+v", e4)
	}

	// Moderation events
	if len(modEvents) != 2 {
		t.Fatalf("expected 2 moderation events, got %d", len(modEvents))
	}
	if modEvents[0].Action != chat.ModActionDeleteMessage || modEvents[0].TargetMessageID != "msg-bad" {
		t.Errorf("unexpected mod event 0: %+v", modEvents[0])
	}
	if modEvents[1].Action != chat.ModActionBanUser || modEvents[1].TargetUserID != "UC_banned" {
		t.Errorf("unexpected mod event 1: %+v", modEvents[1])
	}
}

func TestConnectorLifecycleAndStream(t *testing.T) {
	t.Parallel()
	nowUsec := strconv.FormatInt(time.Now().UnixMicro(), 10)

	mux := http.NewServeMux()
	mux.HandleFunc("/testchannel/live", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><script>var ytcfg = {"INNERTUBE_API_KEY":"testKey"}; var ytInitialPlayerResponse = {"videoDetails":{"videoId":"testVid","isLive":true}}; var ytInitialData = {"liveChatRenderer":{"continuations":[{"timedContinuationData":{"continuation":"cont1","timeoutMs":1000}}]}};</script></html>`)
	})
	mux.HandleFunc("/youtubei/v1/live_chat/get_live_chat", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{
			"continuationContents": {
				"liveChatContinuation": {
					"continuations": [],
					"actions": [
						{
							"addChatItemAction": {
								"item": {
									"liveChatTextMessageRenderer": {
										"id": "live-1",
										"timestampUsec": "%s",
										"authorName": {"simpleText": "LiveChatter"},
										"authorExternalChannelId": "UC_live1",
										"message": {"simpleText": "Testing live connector!"}
									}
								}
							}
						}
					]
				}
			}
		}`, nowUsec)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	receivedCh := make(chan *chat.Event, 1)
	var once sync.Once

	conn := NewConnector(
		func(ev *chat.Event) {
			once.Do(func() {
				receivedCh <- ev
			})
		},
		nil,
		nil,
	)
	conn.baseURL = srv.URL
	conn.waitInterval = 50 * time.Millisecond

	if err := conn.Start("@testchannel"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = conn.Stop() }()

	select {
	case ev := <-receivedCh:
		if ev.UserName != "LiveChatter" || ev.Text != "Testing live connector!" {
			t.Errorf("unexpected event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for YouTube live chat event")
	}

	// Verify CheckLive returns true when connected
	isLive, err := conn.CheckLive(context.Background())
	if err != nil || !isLive {
		t.Fatalf("expected CheckLive=true, got isLive=%v err=%v", isLive, err)
	}
}

func TestParseYouTubeGiftRedemptionDonationAndRaid(t *testing.T) {
	t.Parallel()
	payload := []byte(`{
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
	}`)

	events, _, _, _, err := ParseLiveChatResponse(payload)
	if err != nil {
		t.Fatalf("ParseLiveChatResponse: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}

	if events[0].Kind != chat.EventKindGiftRedemption || events[0].UserName != "LuckyViewer" || events[0].Recipient != "GenerousGifter" {
		t.Errorf("unexpected gift redemption event: %+v", events[0])
	}
	if events[1].Kind != chat.EventKindCharityDonation || events[1].Amount != 20 || events[1].Currency != "dollars" || events[1].Text != "Keep it up!" {
		t.Errorf("unexpected charity donation event: %+v", events[1])
	}
	if events[2].Kind != chat.EventKindRaid || events[2].UserName != "RaidingCreator" {
		t.Errorf("unexpected raid redirect event: %+v", events[2])
	}
}

func TestParseYouTubeGiftMessageViewModel(t *testing.T) {
	t.Parallel()
	payload := []byte(`{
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
	}`)

	events, _, _, _, err := ParseLiveChatResponse(payload)
	if err != nil {
		t.Fatalf("ParseLiveChatResponse: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 gift events, got %d", len(events))
	}

	// 1. Standard "sent 100" with fallback lookup (2 Jewels) and protocol-relative image URL
	ev0 := events[0]
	if ev0.Kind != chat.EventKindGift || ev0.Platform != "youtube" {
		t.Errorf("unexpected event[0] kind/platform: %+v", ev0)
	}
	if ev0.UserName != "IgorB-x8u" || ev0.UserID != "UC6391gIzzyKbri_pkMzFcoQ" {
		t.Errorf("unexpected event[0] user fields: UserName=%q UserID=%q", ev0.UserName, ev0.UserID)
	}
	if ev0.ItemName != "100" || ev0.Amount != 2 || ev0.Currency != "Jewels" || ev0.Count != 1 {
		t.Errorf("unexpected event[0] gift metadata: ItemName=%q Amount=%v Currency=%q Count=%d", ev0.ItemName, ev0.Amount, ev0.Currency, ev0.Count)
	}
	if len(ev0.EmoteSpans) != 1 || ev0.EmoteSpans[0].URL != "https://www.gstatic.com/youtube/img/pdg/gift/assets/100.png=w640-h640" {
		t.Errorf("unexpected event[0] EmoteSpans: %+v", ev0.EmoteSpans)
	}

	// 2. Explicit "sent Gold coin for 15 Jewels"
	ev1 := events[1]
	if ev1.UserName != "GoldFan" || ev1.ItemName != "Gold coin" || ev1.Amount != 15 || ev1.Currency != "Jewels" {
		t.Errorf("unexpected event[1]: %+v", ev1)
	}

	// 3. Fallback from giftImageA11yLabel
	ev2 := events[2]
	if ev2.UserName != "A11ySender" || ev2.ItemName != "Mystery Box" || ev2.Amount != 0 {
		t.Errorf("unexpected event[2]: %+v", ev2)
	}
}

func TestParseLiveChatResponse_GiftMessageAvatarVariants(t *testing.T) {
	t.Parallel()
	payload := []byte(`{
		"continuationContents": {
			"liveChatContinuation": {
				"continuations": [],
				"actions": [
					{
						"addChatItemAction": {
							"item": {
								"giftMessageViewModel": {
									"id": "yt-avatar-vm-reversed",
									"authorName": {"content": "@JakirSk-c1c "},
									"text": {"content": "sent Vice City heart"},
									"authorAvatar": {
										"avatarViewModel": {
											"image": {
												"sources": [
													{"url": "//yt4.ggpht.com/ytc/avatar=s64", "width": 64, "height": 64},
													{"url": "//yt4.ggpht.com/ytc/avatar=s32", "width": 32, "height": 32}
												]
											}
										}
									}
								}
							}
						}
					},
					{
						"addChatItemAction": {
							"item": {
								"giftMessageViewModel": {
									"id": "yt-avatar-decorated",
									"authorName": {"content": "@DecoratedFan"},
									"text": {"content": "sent Rose"},
									"decoratedAvatarViewModel": {
										"avatar": {
											"avatarViewModel": {
												"image": {
													"sources": [
														{"url": "https://yt4.ggpht.com/ytc/dec=s32", "width": 32, "height": 32},
														{"url": "https://yt4.ggpht.com/ytc/dec=s64", "width": 64, "height": 64}
													]
												}
											}
										}
									}
								}
							}
						}
					},
					{
						"addChatItemAction": {
							"item": {
								"giftMessageViewModel": {
									"id": "yt-avatar-flat",
									"authorName": {"content": "@FlatFan"},
									"text": {"content": "sent Star"},
									"authorAvatar": {
										"sources": [
											{"url": "//yt4.ggpht.com/ytc/flat=s32"},
											{"url": "//yt4.ggpht.com/ytc/flat=s64"}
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
									"id": "yt-avatar-photo",
									"authorName": {"content": "@PhotoFan"},
									"text": {"content": "sent Fire"},
									"authorPhoto": {
										"thumbnails": [
											{"url": "//yt3.ggpht.com/photo=s32"},
											{"url": "//yt3.ggpht.com/photo=s64"}
										]
									},
									"authorAvatar": {
										"avatarViewModel": {
											"image": {
												"sources": [
													{"url": "https://yt4.ggpht.com/ytc/ignored=s64", "width": 64, "height": 64}
												]
											}
										}
									}
								}
							}
						}
					}
				]
			}
		}
	}`)

	events, _, _, _, err := ParseLiveChatResponse(payload)
	if err != nil {
		t.Fatalf("ParseLiveChatResponse: %v", err)
	}
	if len(events) != 4 {
		t.Fatalf("expected 4 gift events, got %d", len(events))
	}

	want := []string{
		"https://yt4.ggpht.com/ytc/avatar=s64",
		"https://yt4.ggpht.com/ytc/dec=s64",
		"https://yt4.ggpht.com/ytc/flat=s64",
		"https://yt3.ggpht.com/photo=s64",
	}
	for i, w := range want {
		if events[i].AvatarURL != w {
			t.Errorf("events[%d].AvatarURL = %q, want %q", i, events[i].AvatarURL, w)
		}
	}
}

func TestExtractTextAndEmotesHighResAndEmojiIDFallback(t *testing.T) {
	t.Parallel()
	tr := textRuns{
		Runs: []textRun{
			{Text: "Nice "},
			{
				Emoji: &struct {
					EmojiID       string   `json:"emojiId"`
					Shortcuts     []string `json:"shortcuts"`
					IsCustomEmoji bool     `json:"isCustomEmoji"`
					Image         *struct {
						Thumbnails []struct {
							URL string `json:"url"`
						} `json:"thumbnails"`
					} `json:"image"`
				}{
					EmojiID: "🔥",
					Image: &struct {
						Thumbnails []struct {
							URL string `json:"url"`
						} `json:"thumbnails"`
					}{
						Thumbnails: []struct {
							URL string `json:"url"`
						}{
							{URL: "//yt3.ggpht.com/fire_24.png"},
							{URL: "//yt3.ggpht.com/fire_48.png"},
						},
					},
				},
			},
		},
	}

	text, spans := extractTextAndEmotes(tr)
	if text != "Nice 🔥" {
		t.Fatalf("expected 'Nice 🔥', got %q", text)
	}
	if len(spans) != 1 || spans[0].Name != "🔥" || spans[0].Start != 5 || spans[0].End != 6 || spans[0].URL != "https://yt3.ggpht.com/fire_48.png" {
		t.Fatalf("unexpected emoji span: %+v", spans)
	}
}

func TestParseLiveChatResponse_ContinuationPollDelays(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		contJSON  string
		wantCont  string
		wantDelay time.Duration
	}{
		{
			name:      "invalidation 10s fallback capped to 1.5s",
			contJSON:  `{"invalidationContinuationData":{"continuation":"inv-10s","timeoutMs":10000}}`,
			wantCont:  "inv-10s",
			wantDelay: maxInvalidationPollDelay,
		},
		{
			name:      "invalidation 1.2s preserved",
			contJSON:  `{"invalidationContinuationData":{"continuation":"inv-1200","timeoutMs":1200}}`,
			wantCont:  "inv-1200",
			wantDelay: 1200 * time.Millisecond,
		},
		{
			name:      "invalidation sub-second clamped to 1s",
			contJSON:  `{"invalidationContinuationData":{"continuation":"inv-300","timeoutMs":300}}`,
			wantCont:  "inv-300",
			wantDelay: minInnerTubePollDelay,
		},
		{
			name:      "timed 3s preserved",
			contJSON:  `{"timedContinuationData":{"continuation":"timed-3s","timeoutMs":3000}}`,
			wantCont:  "timed-3s",
			wantDelay: 3 * time.Second,
		},
		{
			name:      "timed 10s capped to 5s",
			contJSON:  `{"timedContinuationData":{"continuation":"timed-10s","timeoutMs":10000}}`,
			wantCont:  "timed-10s",
			wantDelay: maxTimedPollDelay,
		},
		{
			name:      "reload defaults to 1.5s",
			contJSON:  `{"reloadContinuationData":{"continuation":"reload-1"}}`,
			wantCont:  "reload-1",
			wantDelay: defaultInnerTubePollDelay,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := fmt.Sprintf(`{"continuationContents":{"liveChatContinuation":{"continuations":[%s],"actions":[]}}}`, tc.contJSON)
			_, _, nextCont, delay, err := ParseLiveChatResponse([]byte(payload))
			if err != nil {
				t.Fatalf("ParseLiveChatResponse failed: %v", err)
			}
			if nextCont != tc.wantCont {
				t.Errorf("nextCont = %q, want %q", nextCont, tc.wantCont)
			}
			if delay != tc.wantDelay {
				t.Errorf("pollDelay = %v, want %v", delay, tc.wantDelay)
			}
		})
	}
}

func TestExtractLiveChatViewContinuation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		json string
		want string
	}{
		{
			name: "top chat selected switches to live chat",
			json: `{
				"continuationContents": {
					"liveChatContinuation": {
						"header": {
							"liveChatHeaderRenderer": {
								"viewSelector": {
									"sortFilterSubMenuRenderer": {
										"subMenuItems": [
											{"title": "Top chat", "selected": true, "continuation": {"reloadContinuationData": {"continuation": "TOP_CONT"}}},
											{"title": "Live chat", "selected": false, "continuation": {"reloadContinuationData": {"continuation": "LIVE_CONT"}}}
										]
									}
								}
							}
						}
					}
				}
			}`,
			want: "LIVE_CONT",
		},
		{
			name: "live chat already selected returns empty",
			json: `{
				"continuationContents": {
					"liveChatContinuation": {
						"header": {
							"liveChatHeaderRenderer": {
								"viewSelector": {
									"sortFilterSubMenuRenderer": {
										"subMenuItems": [
											{"title": "Top chat", "selected": false, "continuation": {"reloadContinuationData": {"continuation": "TOP_CONT"}}},
											{"title": "Live chat", "selected": true, "continuation": {"reloadContinuationData": {"continuation": "LIVE_CONT"}}}
										]
									}
								}
							}
						}
					}
				}
			}`,
			want: "",
		},
		{
			name: "isSelected and reloadContinuationItemsCommand supported",
			json: `{
				"continuationContents": {
					"liveChatContinuation": {
						"header": {
							"liveChatHeaderRenderer": {
								"viewSelector": {
									"sortFilterSubMenuRenderer": {
										"subMenuItems": [
											{"title": "Top chat", "isSelected": true, "continuation": {"reloadContinuationItemsCommand": {"continuation": "TOP_ALT"}}},
											{"title": "Live chat", "isSelected": false, "continuation": {"reloadContinuationItemsCommand": {"continuation": "LIVE_ALT"}}}
										]
									}
								}
							}
						}
					}
				}
			}`,
			want: "LIVE_ALT",
		},
		{
			name: "localized two-item switcher falls back to second item",
			json: `{
				"continuationContents": {
					"liveChatContinuation": {
						"header": {
							"liveChatHeaderRenderer": {
								"viewSelector": {
									"sortFilterSubMenuRenderer": {
										"subMenuItems": [
											{"title": "Principaux messages", "selected": true, "continuation": {"reloadContinuationData": {"continuation": "FR_TOP"}}},
											{"title": "Chat en direct", "selected": false, "continuation": {"reloadContinuationData": {"continuation": "FR_LIVE"}}}
										]
									}
								}
							}
						}
					}
				}
			}`,
			want: "FR_LIVE",
		},
		{
			name: "missing header returns empty",
			json: `{"continuationContents":{"liveChatContinuation":{"continuations":[]}}}`,
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			page, err := parseLiveChatResponseFull([]byte(tc.json))
			if err != nil {
				t.Fatalf("parseLiveChatResponseFull failed: %v", err)
			}
			if page.liveChatReloadCont != tc.want {
				t.Errorf("liveChatReloadCont = %q, want %q", page.liveChatReloadCont, tc.want)
			}
		})
	}
}

func TestConnector_SwitchesTopChatToLiveChatWithoutReplay(t *testing.T) {
	t.Parallel()

	nowUsec := strconv.FormatInt(time.Now().UnixMicro(), 10)
	oldUsec := strconv.FormatInt(time.Now().Add(-2*time.Minute).UnixMicro(), 10)

	var sawLiveReload atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req getLiveChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Continuation {
		case "INITIAL_TOP_CONT":
			_, _ = fmt.Fprintf(w, `{
				"continuationContents": {
					"liveChatContinuation": {
						"header": {
							"liveChatHeaderRenderer": {
								"viewSelector": {
									"sortFilterSubMenuRenderer": {
										"subMenuItems": [
											{"title": "Top chat", "selected": true, "continuation": {"reloadContinuationData": {"continuation": "TOP_RELOAD"}}},
											{"title": "Live chat", "selected": false, "continuation": {"reloadContinuationData": {"continuation": "LIVE_RELOAD"}}}
										]
									}
								}
							}
						},
						"continuations": [{"invalidationContinuationData": {"continuation": "TOP_NEXT", "timeoutMs": 10000}}],
						"actions": [
							{"addChatItemAction": {"item": {"liveChatTextMessageRenderer": {"id": "top-only-msg", "timestampUsec": %q, "authorName": {"simpleText": "TopUser"}, "message": {"simpleText": "Should be replaced by live chat reload"}}}}}
						]
					}
				}
			}`, nowUsec)
		case "LIVE_RELOAD":
			sawLiveReload.Store(true)
			_, _ = fmt.Fprintf(w, `{
				"continuationContents": {
					"liveChatContinuation": {
						"header": {
							"liveChatHeaderRenderer": {
								"viewSelector": {
									"sortFilterSubMenuRenderer": {
										"subMenuItems": [
											{"title": "Top chat", "selected": false, "continuation": {"reloadContinuationData": {"continuation": "TOP_RELOAD"}}},
											{"title": "Live chat", "selected": true, "continuation": {"reloadContinuationData": {"continuation": "LIVE_RELOAD"}}}
										]
									}
								}
							}
						},
						"continuations": [],
						"actions": [
							{"addChatItemAction": {"item": {"liveChatTextMessageRenderer": {"id": "old-history-msg", "timestampUsec": %q, "authorName": {"simpleText": "HistoryUser"}, "message": {"simpleText": "Old backlog message"}}}}},
							{"addChatItemAction": {"item": {"liveChatTextMessageRenderer": {"id": "fresh-live-msg", "timestampUsec": %q, "authorName": {"simpleText": "LiveUser"}, "message": {"simpleText": "Fresh unfiltered message"}}}}}
						]
					}
				}
			}`, oldUsec, nowUsec)
		default:
			http.Error(w, "unexpected continuation: "+req.Continuation, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	var mu sync.Mutex
	var got []*chat.Event
	conn := NewConnector(func(ev *chat.Event) {
		mu.Lock()
		got = append(got, ev)
		mu.Unlock()
	}, nil, nil)
	conn.baseURL = srv.URL

	conn.streamLiveChat(context.Background(), StreamInfo{VideoID: "vid-live-switch"}, "apiKey", "INITIAL_TOP_CONT")

	if !sawLiveReload.Load() {
		t.Fatal("expected streamLiveChat to switch to LIVE_RELOAD continuation")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 fresh Live chat event (no Top chat dup, no historical replay), got %d: %+v", len(got), got)
	}
	if got[0].ID != "fresh-live-msg" || got[0].UserName != "LiveUser" {
		t.Errorf("unexpected event: %+v", got[0])
	}
}

func TestConnector_LiveChatSwitchFailureFallsBackToDefaultView(t *testing.T) {
	t.Parallel()

	nowUsec := strconv.FormatInt(time.Now().UnixMicro(), 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req getLiveChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Continuation {
		case "INITIAL_TOP_CONT":
			_, _ = fmt.Fprintf(w, `{
				"continuationContents": {
					"liveChatContinuation": {
						"header": {
							"liveChatHeaderRenderer": {
								"viewSelector": {
									"sortFilterSubMenuRenderer": {
										"subMenuItems": [
											{"title": "Top chat", "selected": true, "continuation": {"reloadContinuationData": {"continuation": "TOP_RELOAD"}}},
											{"title": "Live chat", "selected": false, "continuation": {"reloadContinuationData": {"continuation": "BROKEN_LIVE_RELOAD"}}}
										]
									}
								}
							}
						},
						"continuations": [],
						"actions": [
							{"addChatItemAction": {"item": {"liveChatTextMessageRenderer": {"id": "fallback-msg", "timestampUsec": %q, "authorName": {"simpleText": "FallbackUser"}, "message": {"simpleText": "Still delivered"}}}}}
						]
					}
				}
			}`, nowUsec)
		case "BROKEN_LIVE_RELOAD":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	var got []*chat.Event
	conn := NewConnector(func(ev *chat.Event) {
		got = append(got, ev)
	}, nil, nil)
	conn.baseURL = srv.URL

	conn.streamLiveChat(context.Background(), StreamInfo{VideoID: "vid-fallback"}, "apiKey", "INITIAL_TOP_CONT")

	if len(got) != 1 || got[0].ID != "fallback-msg" {
		t.Fatalf("expected fallback to default Top chat page on reload error, got %+v", got)
	}
}

func TestConnector_TransientPollErrorsRetryAndFatalErrorsExit(t *testing.T) {
	t.Parallel()

	t.Run("retries 429 and 503 then recovers", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		nowUsec := strconv.FormatInt(time.Now().UnixMicro(), 10)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := attempts.Add(1)
			switch n {
			case 1:
				w.WriteHeader(http.StatusTooManyRequests)
			case 2:
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				_, _ = fmt.Fprintf(w, `{
					"continuationContents": {
						"liveChatContinuation": {
							"continuations": [],
							"actions": [
								{"addChatItemAction": {"item": {"liveChatTextMessageRenderer": {"id": "recovered-msg", "timestampUsec": %q, "authorName": {"simpleText": "Survivor"}, "message": {"simpleText": "Back online"}}}}}
							]
						}
					}
				}`, nowUsec)
			}
		}))
		defer srv.Close()

		var got []*chat.Event
		conn := NewConnector(func(ev *chat.Event) {
			got = append(got, ev)
		}, nil, nil)
		conn.baseURL = srv.URL
		conn.transientBackoffBase = 5 * time.Millisecond

		conn.streamLiveChat(context.Background(), StreamInfo{VideoID: "vid-retry"}, "apiKey", "CONT_1")

		if attempts.Load() != 3 {
			t.Fatalf("expected 3 attempts (429 -> 503 -> 200), got %d", attempts.Load())
		}
		if len(got) != 1 || got[0].ID != "recovered-msg" {
			t.Fatalf("expected recovered message after transient errors, got %+v", got)
		}
	})

	t.Run("exits immediately on HTTP 400", func(t *testing.T) {
		t.Parallel()
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		}))
		defer srv.Close()

		conn := NewConnector(nil, nil, nil)
		conn.baseURL = srv.URL
		conn.transientBackoffBase = 5 * time.Millisecond

		conn.streamLiveChat(context.Background(), StreamInfo{VideoID: "vid-400"}, "apiKey", "BAD_CONT")

		if attempts.Load() != 1 {
			t.Fatalf("expected HTTP 400 to exit without retry (1 attempt), got %d", attempts.Load())
		}
	})
}

func TestComputePollSleepRateLimitAndRetryAfter(t *testing.T) {
	t.Parallel()

	if got := computePollSleep(1500*time.Millisecond, 0, 300*time.Millisecond, 250*time.Millisecond); got != 1200*time.Millisecond {
		t.Errorf("computePollSleep with RTT subtraction = %v, want 1.2s", got)
	}
	if got := computePollSleep(1500*time.Millisecond, 0, 1800*time.Millisecond, 250*time.Millisecond); got != 250*time.Millisecond {
		t.Errorf("computePollSleep minGap clamp = %v, want 250ms", got)
	}
	if got := computePollSleep(1500*time.Millisecond, 3500*time.Millisecond, 200*time.Millisecond, 250*time.Millisecond); got != 3300*time.Millisecond {
		t.Errorf("computePollSleep with rateLimitFloor = %v, want 3.3s", got)
	}

	floor := nextRateLimitFloor(0)
	if floor != 2500*time.Millisecond {
		t.Errorf("first rateLimitFloor = %v, want 2.5s", floor)
	}
	floor = nextRateLimitFloor(floor)
	if floor != 3500*time.Millisecond {
		t.Errorf("second rateLimitFloor = %v, want 3.5s", floor)
	}
	for range 5 {
		floor = nextRateLimitFloor(floor)
	}
	if floor != maxTimedPollDelay {
		t.Errorf("capped rateLimitFloor = %v, want %v", floor, maxTimedPollDelay)
	}

	if got := parseRetryAfterHeader("4"); got != 4*time.Second {
		t.Errorf("parseRetryAfterHeader(4) = %v, want 4s", got)
	}
	if got := parseRetryAfterHeader("120"); got != maxRetryAfterWait {
		t.Errorf("parseRetryAfterHeader(120) = %v, want %v", got, maxRetryAfterWait)
	}
	if got := parseRetryAfterHeader("invalid"); got != 0 {
		t.Errorf("parseRetryAfterHeader(invalid) = %v, want 0", got)
	}
	futureDate := time.Now().UTC().Add(5 * time.Second).Format(http.TimeFormat)
	if got := parseRetryAfterHeader(futureDate); got <= 0 || got > 6*time.Second {
		t.Errorf("parseRetryAfterHeader(HTTP-date) = %v, expected in (0, 6s]", got)
	}
}

func TestConnectorStatusCallbacksAreStrictlyOrdered(t *testing.T) {
	t.Parallel()
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	var mu sync.Mutex
	var got []ConnectionStatus
	done := make(chan struct{})
	var doneOnce sync.Once

	conn := NewConnector(nil, nil, func(st ConnectionStatus, _ string) {
		if st == StatusWaitingForStream {
			firstOnce.Do(func() { close(firstEntered) })
			<-releaseFirst
		}
		mu.Lock()
		got = append(got, st)
		n := len(got)
		mu.Unlock()
		if n == 2 {
			doneOnce.Do(func() { close(done) })
		}
	})

	conn.mu.Lock()
	conn.updateStatusLocked(StatusWaitingForStream, "@creator")
	conn.updateStatusLocked(StatusConnected, "@creator")
	conn.mu.Unlock()

	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		close(releaseFirst)
		t.Fatal("timed out waiting for StatusWaitingForStream callback")
	}
	time.Sleep(25 * time.Millisecond)
	close(releaseFirst)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for both status callbacks")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != StatusWaitingForStream || got[1] != StatusConnected {
		t.Fatalf("status callback order = %v, want [%s %s]", got, StatusWaitingForStream, StatusConnected)
	}
}
