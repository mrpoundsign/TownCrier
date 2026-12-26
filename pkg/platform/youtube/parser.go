package youtube

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
)

var (
	reInnertubeKey      = regexp.MustCompile(`"INNERTUBE_API_KEY"\s*:\s*"([^"]+)"`)
	reContinuation      = regexp.MustCompile(`"liveChatRenderer"\s*:\s*\{.*?"continuations"\s*:\s*\[\s*\{\s*"(?:timedContinuationData|invalidationContinuationData|reloadContinuationData)"\s*:\s*\{[^}]*?"continuation"\s*:\s*"([^"]+)"`)
	reReloadCont        = regexp.MustCompile(`"continuation"\s*:\s*"(0ofMyA[^"]+)"`)
	reAmountNumbers     = regexp.MustCompile(`([0-9]+(?:[.,][0-9]+)?)`)
	reMonthsCount       = regexp.MustCompile(`([0-9]+)\s*(?:month|months|mo\b)`)
	reGiftsCount        = regexp.MustCompile(`([0-9]+)`)
	reGiftSentForJewels = regexp.MustCompile(`(?i)^sent\s+(?:a\s+gift:?\s*)?(.+?)\s+for\s+([0-9,]+)\s+jewels?$`)
	reGiftSentSimple    = regexp.MustCompile(`(?i)^sent\s+(?:a\s+gift:?\s*|a\s+)?(.+)$`)
	reGiftA11y          = regexp.MustCompile(`(?i)^(?:@?([^\s]+)\s+)?sent\s+a\s+gift,\s*(.+)$`)
)

// knownYouTubeGiftJewels provides fallback Jewel valuations for standard YouTube Gifts
// when InnerTube's giftMessageViewModel omits the explicit "for N Jewels" suffix.
var knownYouTubeGiftJewels = map[string]float64{
	"100":           2,
	"heart":         2,
	"party popper":  2,
	"thumbs up":     2,
	"smile":         2,
	"clap":          2,
	"fire":          2,
	"star":          5,
	"rose":          5,
	"donut":         10,
	"doughnut":      10,
	"gold coin":     10,
	"coffee":        10,
	"stay hydrated": 10,
	"ramen":         20,
	"boba":          20,
	"pizza":         20,
	"trophy":        50,
	"crown":         100,
	"diamond":       100,
	"rocket":        200,
}

// StreamOrientation indicates whether a YouTube Live broadcast is horizontal or vertical.
type StreamOrientation string

const (
	OrientationUnknown    StreamOrientation = ""
	OrientationHorizontal StreamOrientation = "horizontal"
	OrientationVertical   StreamOrientation = "vertical"
)

// StreamInfo describes an active YouTube Live broadcast connected by Connector.
type StreamInfo struct {
	VideoID     string            `json:"video_id"`
	LiveChatID  string            `json:"live_chat_id,omitempty"`
	Title       string            `json:"title,omitempty"`
	Orientation StreamOrientation `json:"orientation,omitempty"`
}

// NormalizeTarget converts a YouTube channel name/handle, channel ID (UC...),
// or full URL into a canonical live page URL and a clean display label.
func NormalizeTarget(input string) (liveURL string, display string) {
	s := strings.TrimSpace(input)
	if s == "" {
		return "", ""
	}

	// Full URL handling
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if strings.Contains(lower, "watch?v=") || strings.Contains(lower, "/live/") || strings.Contains(lower, "youtu.be/") || strings.Contains(lower, "/shorts/") {
			return s, s
		}
		trimmed := strings.TrimRight(s, "/")
		if !strings.HasSuffix(strings.ToLower(trimmed), "/live") {
			return trimmed + "/live", s
		}
		return trimmed, s
	}

	if strings.HasPrefix(lower, "youtube.com/") || strings.HasPrefix(lower, "www.youtube.com/") || strings.HasPrefix(lower, "youtu.be/") {
		return NormalizeTarget("https://" + s)
	}

	if strings.HasPrefix(s, "UC") && len(s) >= 20 && !strings.Contains(s, " ") {
		return "https://www.youtube.com/channel/" + s + "/live", s
	}

	clean := strings.TrimLeft(s, "@")
	if clean == "" {
		return "", ""
	}
	return "https://www.youtube.com/@" + clean + "/live", clean
}

// NormalizeStreamsTabURL returns the channel's /streams tab URL when input targets a channel
// (handle, channel ID, or channel URL), or ("", false) when input targets a specific video URL.
func NormalizeStreamsTabURL(input string) (streamsURL string, isChannelTarget bool) {
	liveURL, _ := NormalizeTarget(input)
	if liveURL == "" {
		return "", false
	}
	lower := strings.ToLower(liveURL)
	if strings.Contains(lower, "watch?v=") || strings.Contains(lower, "/live/") || strings.Contains(lower, "youtu.be/") || strings.Contains(lower, "/shorts/") {
		return "", false
	}
	if strings.HasSuffix(lower, "/live") {
		return liveURL[:len(liveURL)-len("/live")] + "/streams", true
	}
	return strings.TrimRight(liveURL, "/") + "/streams", true
}

// extractBalancedJSONObject locates the first '{' in s and returns the brace-balanced JSON object slice
// along with the remainder of s after the closing '}'.
func extractBalancedJSONObject(s string) (obj string, after string, ok bool) {
	braceIdx := strings.IndexByte(s, '{')
	if braceIdx == -1 {
		return "", "", false
	}

	depth := 0
	inString := false
	escape := false
	for i := braceIdx; i < len(s); i++ {
		b := s[i]
		if escape {
			escape = false
			continue
		}
		if b == '\\' {
			escape = true
			continue
		}
		if b == '"' {
			inString = !inString
			continue
		}
		if inString {
			continue
		}
		switch b {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[braceIdx : i+1], s[i+1:], true
			}
		}
	}
	return "", "", false
}

// ExtractVideoDetails parses the videoDetails JSON object from YouTube HTML if present,
// returning whether the stream is actively live and whether videoDetails was found.
func ExtractVideoDetails(html string) (isLive bool, found bool) {
	_, isLive, found = ExtractVideoIDAndDetails(html)
	return isLive, found
}

// ExtractVideoIDAndDetails parses the videoDetails JSON object from YouTube HTML if present,
// returning the videoId, whether the stream is actively live, and whether videoDetails was found.
func ExtractVideoIDAndDetails(html string) (videoID string, isLive bool, found bool) {
	info, live, ok := ExtractWatchPageMetadata(html)
	return info.VideoID, live, ok
}

// ExtractWatchPageMetadata parses videoDetails, streamingData, and playerMicroformatRenderer
// from a YouTube watch page HTML to return the video ID, title, orientation (vertical vs horizontal),
// and whether the stream is actively live.
func ExtractWatchPageMetadata(html string) (info StreamInfo, isLive bool, found bool) {
	search := html
	for {
		idx := strings.Index(search, `"videoDetails"`)
		if idx == -1 {
			break
		}
		rest := search[idx+len(`"videoDetails"`):]
		obj, after, ok := extractBalancedJSONObject(rest)
		if !ok {
			break
		}
		var details struct {
			VideoID       string `json:"videoId"`
			Title         string `json:"title"`
			IsLive        bool   `json:"isLive"`
			IsLiveContent bool   `json:"isLiveContent"`
		}
		if err := json.Unmarshal([]byte(obj), &details); err == nil {
			info.VideoID = strings.TrimSpace(details.VideoID)
			info.Title = strings.TrimSpace(details.Title)
			isLive = details.IsLive
			found = true
			break
		}
		search = after
	}
	if !found {
		return StreamInfo{}, false, false
	}

	info.Orientation = extractWatchPageOrientation(html)
	return info, isLive, true
}

func orientationFromDimensions(width, height int) StreamOrientation {
	if width <= 0 || height <= 0 {
		return OrientationUnknown
	}
	if height > width {
		return OrientationVertical
	}
	return OrientationHorizontal
}

func extractWatchPageOrientation(html string) StreamOrientation {
	// Primary: streamingData.adaptiveFormats / streamingData.formats width & height
	if _, after, ok := strings.Cut(html, `"streamingData"`); ok {
		if obj, _, ok := extractBalancedJSONObject(after); ok {
			var sd struct {
				Formats []struct {
					Width  int `json:"width"`
					Height int `json:"height"`
				} `json:"formats"`
				AdaptiveFormats []struct {
					Width  int `json:"width"`
					Height int `json:"height"`
				} `json:"adaptiveFormats"`
			}
			if err := json.Unmarshal([]byte(obj), &sd); err == nil {
				for _, f := range sd.AdaptiveFormats {
					if o := orientationFromDimensions(f.Width, f.Height); o != OrientationUnknown {
						return o
					}
				}
				for _, f := range sd.Formats {
					if o := orientationFromDimensions(f.Width, f.Height); o != OrientationUnknown {
						return o
					}
				}
			}
		}
	}

	// Fallback: playerMicroformatRenderer.embed width & height
	if _, after, ok := strings.Cut(html, `"playerMicroformatRenderer"`); ok {
		if obj, _, ok := extractBalancedJSONObject(after); ok {
			var mf struct {
				Embed *struct {
					Width  int `json:"width"`
					Height int `json:"height"`
				} `json:"embed"`
			}
			if err := json.Unmarshal([]byte(obj), &mf); err == nil && mf.Embed != nil {
				if o := orientationFromDimensions(mf.Embed.Width, mf.Embed.Height); o != OrientationUnknown {
					return o
				}
			}
		}
	}

	return OrientationUnknown
}

var (
	reLiveVideoID     = regexp.MustCompile(`"videoId"\s*:\s*"([A-Za-z0-9_-]{6,20})"`)
	reLiveStyleMarker = regexp.MustCompile(`"(?:style|iconType)"\s*:\s*"(?:LIVE|BADGE_STYLE_TYPE_LIVE_NOW)"`)
)

// ExtractActiveLiveVideoIDs scans a YouTube channel /streams tab HTML page (ytInitialData)
// and returns all distinct video IDs currently marked as actively live (both horizontal and vertical).
func ExtractActiveLiveVideoIDs(html string) []string {
	rendererKeys := []string{
		`"videoRenderer"`,
		`"gridVideoRenderer"`,
		`"reelItemRenderer"`,
		`"shortsLockupViewModel"`,
	}

	seen := make(map[string]struct{})
	var ids []string

	for _, key := range rendererKeys {
		search := html
		for {
			idx := strings.Index(search, key)
			if idx == -1 {
				break
			}
			rest := search[idx+len(key):]
			obj, after, ok := extractBalancedJSONObject(rest)
			if !ok {
				break
			}
			search = after

			// Skip scheduled/upcoming broadcasts
			if strings.Contains(obj, `"upcomingEventData"`) {
				continue
			}
			// Require an explicit LIVE marker inside this renderer item
			if !reLiveStyleMarker.MatchString(obj) {
				continue
			}
			if m := reLiveVideoID.FindStringSubmatch(obj); len(m) > 1 {
				vid := strings.TrimSpace(m[1])
				if vid != "" {
					if _, dup := seen[vid]; !dup {
						seen[vid] = struct{}{}
						ids = append(ids, vid)
					}
				}
			}
		}
	}

	return ids
}

// ExtractBootstrapTokens extracts the INNERTUBE_API_KEY and initial liveChat continuation token from a YouTube HTML page.
// It verifies that the target video is actively transmitting live (videoDetails.isLive == true).
func ExtractBootstrapTokens(html string) (apiKey string, continuation string, ok bool) {
	isLive, found := ExtractVideoDetails(html)
	if !found || !isLive {
		return "", "", false
	}

	if m := reInnertubeKey.FindStringSubmatch(html); len(m) > 1 {
		apiKey = m[1]
	}
	if m := reContinuation.FindStringSubmatch(html); len(m) > 1 {
		continuation = m[1]
	} else if m := reReloadCont.FindStringSubmatch(html); len(m) > 1 {
		continuation = m[1]
	}
	return apiKey, continuation, apiKey != "" && continuation != ""
}

// InnerTube request & response models

type getLiveChatRequest struct {
	Context      innerTubeContext `json:"context"`
	Continuation string           `json:"continuation"`
}

type innerTubeContext struct {
	Client innerTubeClient `json:"client"`
}

type innerTubeClient struct {
	ClientName    string `json:"clientName"`
	ClientVersion string `json:"clientVersion"`
	Hl            string `json:"hl"`
	Gl            string `json:"gl"`
}

type getLiveChatResponse struct {
	ContinuationContents *struct {
		LiveChatContinuation *liveChatContinuation `json:"liveChatContinuation"`
	} `json:"continuationContents"`
}

const (
	minInnerTubePollDelay     = 1 * time.Second
	defaultInnerTubePollDelay = 1500 * time.Millisecond
	maxInvalidationPollDelay  = 1500 * time.Millisecond
	maxTimedPollDelay         = 5 * time.Second
)

type liveChatContinuation struct {
	Continuations []continuationEntry `json:"continuations"`
	Actions       []json.RawMessage   `json:"actions"`
	Header        *liveChatHeader     `json:"header"`
}

type liveChatHeader struct {
	LiveChatHeaderRenderer *struct {
		ViewSelector *struct {
			SortFilterSubMenuRenderer *struct {
				SubMenuItems []liveChatSortMenuItem `json:"subMenuItems"`
			} `json:"sortFilterSubMenuRenderer"`
		} `json:"viewSelector"`
	} `json:"liveChatHeaderRenderer"`
}

type liveChatSortMenuItem struct {
	Title        string `json:"title"`
	Selected     bool   `json:"selected"`
	IsSelected   bool   `json:"isSelected"`
	Continuation *struct {
		ReloadContinuationData *struct {
			Continuation string `json:"continuation"`
		} `json:"reloadContinuationData"`
		ReloadContinuationItemsCommand *struct {
			Continuation string `json:"continuation"`
		} `json:"reloadContinuationItemsCommand"`
	} `json:"continuation"`
}

func (m liveChatSortMenuItem) isSelected() bool {
	return m.Selected || m.IsSelected
}

func (m liveChatSortMenuItem) reloadContinuation() string {
	if m.Continuation == nil {
		return ""
	}
	if m.Continuation.ReloadContinuationData != nil {
		if c := strings.TrimSpace(m.Continuation.ReloadContinuationData.Continuation); c != "" {
			return c
		}
	}
	if m.Continuation.ReloadContinuationItemsCommand != nil {
		if c := strings.TrimSpace(m.Continuation.ReloadContinuationItemsCommand.Continuation); c != "" {
			return c
		}
	}
	return ""
}

func extractLiveChatViewContinuation(header *liveChatHeader) string {
	if header == nil ||
		header.LiveChatHeaderRenderer == nil ||
		header.LiveChatHeaderRenderer.ViewSelector == nil ||
		header.LiveChatHeaderRenderer.ViewSelector.SortFilterSubMenuRenderer == nil {
		return ""
	}
	items := header.LiveChatHeaderRenderer.ViewSelector.SortFilterSubMenuRenderer.SubMenuItems
	if len(items) == 0 {
		return ""
	}

	// Prefer the explicit "Live chat" (all messages) view when not already selected.
	for _, item := range items {
		title := strings.ToLower(strings.TrimSpace(item.Title))
		if strings.Contains(title, "live chat") && !strings.Contains(title, "replay") {
			if item.isSelected() {
				return ""
			}
			return item.reloadContinuation()
		}
	}

	// Locale-agnostic fallback: YouTube's standard 2-item switcher lists [Top chat, Live chat].
	if len(items) == 2 && items[0].isSelected() && !items[1].isSelected() {
		return items[1].reloadContinuation()
	}
	return ""
}

type parsedLiveChatPage struct {
	events             []*chat.Event
	modEvents          []*chat.ModerationEvent
	nextContinuation   string
	liveChatReloadCont string
	pollDelay          time.Duration
}

type continuationEntry struct {
	TimedContinuationData *struct {
		Continuation string `json:"continuation"`
		TimeoutMs    int    `json:"timeoutMs"`
	} `json:"timedContinuationData"`
	InvalidationContinuationData *struct {
		Continuation string `json:"continuation"`
		TimeoutMs    int    `json:"timeoutMs"`
	} `json:"invalidationContinuationData"`
	ReloadContinuationData *struct {
		Continuation string `json:"continuation"`
	} `json:"reloadContinuationData"`
}

type textRuns struct {
	SimpleText string    `json:"simpleText"`
	Runs       []textRun `json:"runs"`
}

type textRun struct {
	Text  string `json:"text"`
	Emoji *struct {
		EmojiID       string   `json:"emojiId"`
		Shortcuts     []string `json:"shortcuts"`
		IsCustomEmoji bool     `json:"isCustomEmoji"`
		Image         *struct {
			Thumbnails []struct {
				URL string `json:"url"`
			} `json:"thumbnails"`
		} `json:"image"`
	} `json:"emoji"`
}

type authorBadge struct {
	LiveChatAuthorBadgeRenderer *struct {
		CustomThumbnail *json.RawMessage `json:"customThumbnail"`
		Icon            *struct {
			IconType string `json:"iconType"`
		} `json:"icon"`
		Tooltip string `json:"tooltip"`
	} `json:"liveChatAuthorBadgeRenderer"`
}

type chatAction struct {
	AddChatItemAction *struct {
		Item struct {
			LiveChatTextMessageRenderer                            *textMessageRenderer       `json:"liveChatTextMessageRenderer"`
			LiveChatPaidMessageRenderer                            *paidMessageRenderer       `json:"liveChatPaidMessageRenderer"`
			LiveChatPaidStickerRenderer                            *paidStickerRenderer       `json:"liveChatPaidStickerRenderer"`
			LiveChatMembershipItemRenderer                         *membershipItemRenderer    `json:"liveChatMembershipItemRenderer"`
			LiveChatSponsorshipsGiftPurchaseAnnouncementRenderer   *giftPurchaseRenderer      `json:"liveChatSponsorshipsGiftPurchaseAnnouncementRenderer"`
			LiveChatSponsorshipsGiftRedemptionAnnouncementRenderer *giftRedemptionRenderer    `json:"liveChatSponsorshipsGiftRedemptionAnnouncementRenderer"`
			LiveChatDonationAnnouncementRenderer                   *donationRenderer          `json:"liveChatDonationAnnouncementRenderer"`
			LiveChatViewerEngagementMessageRenderer                *engagementMessageRenderer `json:"liveChatViewerEngagementMessageRenderer"`
			LiveChatBannerRedirectRenderer                         *bannerRedirectRenderer    `json:"liveChatBannerRedirectRenderer"`
			GiftMessageViewModel                                   *giftMessageViewModel      `json:"giftMessageViewModel"`
		} `json:"item"`
	} `json:"addChatItemAction"`
	AddBannerToLiveChatCommand *struct {
		BannerRenderer struct {
			LiveChatBannerRenderer *struct {
				Contents struct {
					LiveChatBannerRedirectRenderer *bannerRedirectRenderer `json:"liveChatBannerRedirectRenderer"`
				} `json:"contents"`
			} `json:"liveChatBannerRenderer"`
			LiveChatBannerRedirectRenderer *bannerRedirectRenderer `json:"liveChatBannerRedirectRenderer"`
		} `json:"bannerRenderer"`
	} `json:"addBannerToLiveChatCommand"`
	MarkChatItemAsDeletedAction *struct {
		TargetItemID string `json:"targetItemId"`
	} `json:"markChatItemAsDeletedAction"`
	MarkChatItemsByAuthorAsDeletedAction *struct {
		ExternalChannelID string `json:"externalChannelId"`
	} `json:"markChatItemsByAuthorAsDeletedAction"`
}

type ytThumbnailList struct {
	Thumbnails []struct {
		URL string `json:"url"`
	} `json:"thumbnails"`
}

func bestThumbnailURL(tl *ytThumbnailList) string {
	if tl == nil {
		return ""
	}
	for _, v := range slices.Backward(tl.Thumbnails) {
		u := strings.TrimSpace(v.URL)
		if u != "" {
			if strings.HasPrefix(u, "//") {
				return "https:" + u
			}
			return u
		}
	}
	return ""
}

type textMessageRenderer struct {
	ID                      string           `json:"id"`
	TimestampUsec           string           `json:"timestampUsec"`
	AuthorName              textRuns         `json:"authorName"`
	AuthorPhoto             *ytThumbnailList `json:"authorPhoto"`
	AuthorExternalChannelID string           `json:"authorExternalChannelId"`
	AuthorBadges            []authorBadge    `json:"authorBadges"`
	Message                 textRuns         `json:"message"`
}

type paidMessageRenderer struct {
	ID                      string           `json:"id"`
	TimestampUsec           string           `json:"timestampUsec"`
	AuthorName              textRuns         `json:"authorName"`
	AuthorPhoto             *ytThumbnailList `json:"authorPhoto"`
	AuthorExternalChannelID string           `json:"authorExternalChannelId"`
	AuthorBadges            []authorBadge    `json:"authorBadges"`
	PurchaseAmountText      textRuns         `json:"purchaseAmountText"`
	Message                 textRuns         `json:"message"`
}

type paidStickerRenderer struct {
	ID                      string           `json:"id"`
	TimestampUsec           string           `json:"timestampUsec"`
	AuthorName              textRuns         `json:"authorName"`
	AuthorPhoto             *ytThumbnailList `json:"authorPhoto"`
	AuthorExternalChannelID string           `json:"authorExternalChannelId"`
	AuthorBadges            []authorBadge    `json:"authorBadges"`
	PurchaseAmountText      textRuns         `json:"purchaseAmountText"`
	Sticker                 *struct {
		Thumbnails []struct {
			URL string `json:"url"`
		} `json:"thumbnails"`
		Accessibility *struct {
			AccessibilityData *struct {
				Label string `json:"label"`
			} `json:"accessibilityData"`
		} `json:"accessibility"`
	} `json:"sticker"`
}

type membershipItemRenderer struct {
	ID                      string           `json:"id"`
	TimestampUsec           string           `json:"timestampUsec"`
	AuthorName              textRuns         `json:"authorName"`
	AuthorPhoto             *ytThumbnailList `json:"authorPhoto"`
	AuthorExternalChannelID string           `json:"authorExternalChannelId"`
	AuthorBadges            []authorBadge    `json:"authorBadges"`
	HeaderPrimaryText       textRuns         `json:"headerPrimaryText"`
	HeaderSubtext           textRuns         `json:"headerSubtext"`
	Message                 textRuns         `json:"message"`
}

type giftPurchaseRenderer struct {
	ID                      string `json:"id"`
	TimestampUsec           string `json:"timestampUsec"`
	AuthorExternalChannelID string `json:"authorExternalChannelId"`
	Header                  *struct {
		LiveChatSponsorshipsHeaderRenderer *struct {
			AuthorName   textRuns         `json:"authorName"`
			AuthorPhoto  *ytThumbnailList `json:"authorPhoto"`
			PrimaryText  textRuns         `json:"primaryText"`
			AuthorBadges []authorBadge    `json:"authorBadges"`
		} `json:"liveChatSponsorshipsHeaderRenderer"`
	} `json:"header"`
}

type giftRedemptionRenderer struct {
	ID                      string           `json:"id"`
	TimestampUsec           string           `json:"timestampUsec"`
	AuthorName              textRuns         `json:"authorName"`
	AuthorPhoto             *ytThumbnailList `json:"authorPhoto"`
	AuthorExternalChannelID string           `json:"authorExternalChannelId"`
	AuthorBadges            []authorBadge    `json:"authorBadges"`
	Message                 textRuns         `json:"message"`
}

type donationRenderer struct {
	ID                      string           `json:"id"`
	TimestampUsec           string           `json:"timestampUsec"`
	AuthorName              textRuns         `json:"authorName"`
	AuthorPhoto             *ytThumbnailList `json:"authorPhoto"`
	AuthorExternalChannelID string           `json:"authorExternalChannelId"`
	AuthorBadges            []authorBadge    `json:"authorBadges"`
	Subtext                 textRuns         `json:"subtext"`
	Message                 textRuns         `json:"message"`
	PurchaseAmountText      textRuns         `json:"purchaseAmountText"`
}

type engagementMessageRenderer struct {
	ID            string   `json:"id"`
	TimestampUsec string   `json:"timestampUsec"`
	Message       textRuns `json:"message"`
	Icon          *struct {
		IconType string `json:"iconType"`
	} `json:"icon"`
}

type bannerRedirectRenderer struct {
	ID            string   `json:"id"`
	BannerMessage textRuns `json:"bannerMessage"`
	AuthorName    textRuns `json:"authorName"`
}

type viewModelText struct {
	Content    string    `json:"content"`
	SimpleText string    `json:"simpleText"`
	Runs       []textRun `json:"runs"`
}

type viewModelImageSource struct {
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type viewModelImage struct {
	Sources    []viewModelImageSource `json:"sources"`
	Thumbnails []viewModelImageSource `json:"thumbnails"`
}

type viewModelAvatar struct {
	Sources         []viewModelImageSource `json:"sources"`
	Thumbnails      []viewModelImageSource `json:"thumbnails"`
	AvatarViewModel *struct {
		Image *viewModelImage `json:"image"`
	} `json:"avatarViewModel"`
	Avatar *struct {
		AvatarViewModel *struct {
			Image *viewModelImage `json:"image"`
		} `json:"avatarViewModel"`
	} `json:"avatar"`
}

func bestViewModelSourceURL(items []viewModelImageSource) string {
	var bestURL string
	bestWidth := -1
	for _, v := range items {
		u := strings.TrimSpace(v.URL)
		if u == "" {
			continue
		}
		if bestURL == "" || v.Width >= bestWidth {
			bestURL = u
			bestWidth = v.Width
		}
	}
	if strings.HasPrefix(bestURL, "//") {
		return "https:" + bestURL
	}
	return bestURL
}

func bestViewModelImageURL(img *viewModelImage) string {
	if img == nil {
		return ""
	}
	if u := bestViewModelSourceURL(img.Sources); u != "" {
		return u
	}
	return bestViewModelSourceURL(img.Thumbnails)
}

func bestViewModelAvatarURL(av *viewModelAvatar) string {
	if av == nil {
		return ""
	}
	if av.AvatarViewModel != nil {
		if u := bestViewModelImageURL(av.AvatarViewModel.Image); u != "" {
			return u
		}
	}
	if av.Avatar != nil && av.Avatar.AvatarViewModel != nil {
		if u := bestViewModelImageURL(av.Avatar.AvatarViewModel.Image); u != "" {
			return u
		}
	}
	if u := bestViewModelSourceURL(av.Sources); u != "" {
		return u
	}
	return bestViewModelSourceURL(av.Thumbnails)
}

type giftMessageViewModel struct {
	ID                       string           `json:"id"`
	TimestampUsec            string           `json:"timestampUsec"`
	AuthorName               viewModelText    `json:"authorName"`
	AuthorPhoto              *ytThumbnailList `json:"authorPhoto"`
	AuthorAvatar             *viewModelAvatar `json:"authorAvatar"`
	DecoratedAvatarViewModel *viewModelAvatar `json:"decoratedAvatarViewModel"`
	AuthorExternalChannelID  string           `json:"authorExternalChannelId"`
	AuthorBadges             []authorBadge    `json:"authorBadges"`
	Text                     viewModelText    `json:"text"`
	GiftImage                *viewModelImage  `json:"giftImage"`
	GiftImageA11yLabel       string           `json:"giftImageA11yLabel"`
}

// ParseLiveChatResponse parses a raw InnerTube get_live_chat JSON payload into normalized chat events,
// moderation events, the next continuation token, and suggested poll delay.
func ParseLiveChatResponse(data []byte) (events []*chat.Event, modEvents []*chat.ModerationEvent, nextContinuation string, pollDelay time.Duration, err error) {
	page, err := parseLiveChatResponseFull(data)
	if err != nil || page == nil {
		return nil, nil, "", 0, err
	}
	return page.events, page.modEvents, page.nextContinuation, page.pollDelay, nil
}

func parseLiveChatResponseFull(data []byte) (*parsedLiveChatPage, error) {
	var resp getLiveChatResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal get_live_chat response: %w", err)
	}

	if resp.ContinuationContents == nil || resp.ContinuationContents.LiveChatContinuation == nil {
		return &parsedLiveChatPage{}, nil
	}

	lc := resp.ContinuationContents.LiveChatContinuation
	var (
		events           []*chat.Event
		modEvents        []*chat.ModerationEvent
		nextContinuation string
	)

	// 1. Extract next continuation token & timeout.
	// InvalidationContinuationData.TimeoutMs (commonly 5–10s) is YouTube's fallback watchdog
	// behind Google's browser push-invalidation channel, so cap it separately from
	// TimedContinuationData to avoid 5–7s average polling latency on normal streams.
	pollDelay := defaultInnerTubePollDelay
	maxDelay := maxTimedPollDelay
	for _, c := range lc.Continuations {
		if c.TimedContinuationData != nil && c.TimedContinuationData.Continuation != "" {
			nextContinuation = c.TimedContinuationData.Continuation
			if c.TimedContinuationData.TimeoutMs > 0 {
				pollDelay = time.Duration(c.TimedContinuationData.TimeoutMs) * time.Millisecond
			}
			maxDelay = maxTimedPollDelay
			break
		}
		if c.InvalidationContinuationData != nil && c.InvalidationContinuationData.Continuation != "" {
			nextContinuation = c.InvalidationContinuationData.Continuation
			if c.InvalidationContinuationData.TimeoutMs > 0 {
				pollDelay = time.Duration(c.InvalidationContinuationData.TimeoutMs) * time.Millisecond
			}
			maxDelay = maxInvalidationPollDelay
			break
		}
		if c.ReloadContinuationData != nil && c.ReloadContinuationData.Continuation != "" {
			nextContinuation = c.ReloadContinuationData.Continuation
			maxDelay = maxInvalidationPollDelay
			break
		}
	}

	pollDelay = max(minInnerTubePollDelay, min(pollDelay, maxDelay))

	// 2. Parse actions
	for _, rawAction := range lc.Actions {
		var act chatAction
		if err := json.Unmarshal(rawAction, &act); err != nil {
			continue
		}

		if act.MarkChatItemAsDeletedAction != nil && act.MarkChatItemAsDeletedAction.TargetItemID != "" {
			modEvents = append(modEvents, &chat.ModerationEvent{
				Platform:        "youtube",
				Action:          chat.ModActionDeleteMessage,
				TargetMessageID: act.MarkChatItemAsDeletedAction.TargetItemID,
				Timestamp:       time.Now(),
			})
			continue
		}

		if act.MarkChatItemsByAuthorAsDeletedAction != nil && act.MarkChatItemsByAuthorAsDeletedAction.ExternalChannelID != "" {
			modEvents = append(modEvents, &chat.ModerationEvent{
				Platform:     "youtube",
				Action:       chat.ModActionBanUser,
				TargetUserID: act.MarkChatItemsByAuthorAsDeletedAction.ExternalChannelID,
				Timestamp:    time.Now(),
			})
			continue
		}

		if act.AddBannerToLiveChatCommand != nil {
			var br *bannerRedirectRenderer
			if act.AddBannerToLiveChatCommand.BannerRenderer.LiveChatBannerRedirectRenderer != nil {
				br = act.AddBannerToLiveChatCommand.BannerRenderer.LiveChatBannerRedirectRenderer
			} else if act.AddBannerToLiveChatCommand.BannerRenderer.LiveChatBannerRenderer != nil {
				br = act.AddBannerToLiveChatCommand.BannerRenderer.LiveChatBannerRenderer.Contents.LiveChatBannerRedirectRenderer
			}
			if br != nil {
				if ev := parseBannerRedirect(br); ev != nil {
					events = append(events, ev)
				}
			}
			continue
		}

		if act.AddChatItemAction == nil {
			continue
		}

		item := act.AddChatItemAction.Item
		switch {
		case item.LiveChatTextMessageRenderer != nil:
			if ev := parseTextMessage(item.LiveChatTextMessageRenderer); ev != nil {
				events = append(events, ev)
			}
		case item.LiveChatPaidMessageRenderer != nil:
			if ev := parsePaidMessage(item.LiveChatPaidMessageRenderer); ev != nil {
				events = append(events, ev)
			}
		case item.LiveChatPaidStickerRenderer != nil:
			if ev := parsePaidSticker(item.LiveChatPaidStickerRenderer); ev != nil {
				events = append(events, ev)
			}
		case item.LiveChatMembershipItemRenderer != nil:
			if ev := parseMembershipItem(item.LiveChatMembershipItemRenderer); ev != nil {
				events = append(events, ev)
			}
		case item.LiveChatSponsorshipsGiftPurchaseAnnouncementRenderer != nil:
			if ev := parseGiftPurchase(item.LiveChatSponsorshipsGiftPurchaseAnnouncementRenderer); ev != nil {
				events = append(events, ev)
			}
		case item.LiveChatSponsorshipsGiftRedemptionAnnouncementRenderer != nil:
			if ev := parseGiftRedemption(item.LiveChatSponsorshipsGiftRedemptionAnnouncementRenderer); ev != nil {
				events = append(events, ev)
			}
		case item.LiveChatDonationAnnouncementRenderer != nil:
			if ev := parseDonation(item.LiveChatDonationAnnouncementRenderer); ev != nil {
				events = append(events, ev)
			}
		case item.LiveChatBannerRedirectRenderer != nil:
			if ev := parseBannerRedirect(item.LiveChatBannerRedirectRenderer); ev != nil {
				events = append(events, ev)
			}
		case item.LiveChatViewerEngagementMessageRenderer != nil:
			if ev := parseEngagementRedirect(item.LiveChatViewerEngagementMessageRenderer); ev != nil {
				events = append(events, ev)
			}
		case item.GiftMessageViewModel != nil:
			if ev := parseGiftMessage(item.GiftMessageViewModel); ev != nil {
				events = append(events, ev)
			}
		}
	}

	return &parsedLiveChatPage{
		events:             events,
		modEvents:          modEvents,
		nextContinuation:   nextContinuation,
		liveChatReloadCont: extractLiveChatViewContinuation(lc.Header),
		pollDelay:          pollDelay,
	}, nil
}

func parseTextMessage(r *textMessageRenderer) *chat.Event {
	author := strings.TrimLeft(flattenText(r.AuthorName), "@")
	text, emotes := extractTextAndEmotes(r.Message)
	if text == "" {
		return nil
	}
	return &chat.Event{
		ID:          r.ID,
		Platform:    "youtube",
		Kind:        chat.EventKindMessage,
		Timestamp:   parseUsecTimestamp(r.TimestampUsec),
		UserID:      r.AuthorExternalChannelID,
		UserName:    author,
		DisplayName: author,
		AvatarURL:   bestThumbnailURL(r.AuthorPhoto),
		Roles:       extractAuthorRoles(r.AuthorBadges),
		Mentions:    chat.ExtractMentions(text),
		Text:        text,
		EmoteSpans:  emotes,
	}
}

func parsePaidMessage(r *paidMessageRenderer) *chat.Event {
	author := strings.TrimLeft(flattenText(r.AuthorName), "@")
	text, emotes := extractTextAndEmotes(r.Message)
	amountStr := flattenText(r.PurchaseAmountText)
	amount, currency := parsePurchaseAmount(amountStr)

	return &chat.Event{
		ID:          r.ID,
		Platform:    "youtube",
		Kind:        chat.EventKindSuperChat,
		Timestamp:   parseUsecTimestamp(r.TimestampUsec),
		UserID:      r.AuthorExternalChannelID,
		UserName:    author,
		DisplayName: author,
		AvatarURL:   bestThumbnailURL(r.AuthorPhoto),
		Roles:       extractAuthorRoles(r.AuthorBadges),
		Text:        text,
		EmoteSpans:  emotes,
		Count:       1,
		UnitAmount:  amount,
		Amount:      amount,
		Currency:    currency,
	}
}

func parsePaidSticker(r *paidStickerRenderer) *chat.Event {
	author := strings.TrimLeft(flattenText(r.AuthorName), "@")
	amountStr := flattenText(r.PurchaseAmountText)
	amount, currency := parsePurchaseAmount(amountStr)

	stickerLabel := "Super Sticker"
	var stickerURL string
	if r.Sticker != nil {
		for _, v := range slices.Backward(r.Sticker.Thumbnails) {
			u := strings.TrimSpace(v.URL)
			if u != "" {
				stickerURL = u
				if strings.HasPrefix(stickerURL, "//") {
					stickerURL = "https:" + stickerURL
				}
				break
			}
		}
		if r.Sticker.Accessibility != nil && r.Sticker.Accessibility.AccessibilityData != nil {
			if lbl := strings.TrimSpace(r.Sticker.Accessibility.AccessibilityData.Label); lbl != "" {
				stickerLabel = lbl
			}
		}
	}

	var spans []chat.EmoteSpan
	if stickerURL != "" {
		spans = []chat.EmoteSpan{
			{
				Start: 0,
				End:   utf8.RuneCountInString(stickerLabel),
				ID:    "super_sticker",
				Name:  stickerLabel,
				URL:   stickerURL,
			},
		}
	}

	return &chat.Event{
		ID:          r.ID,
		Platform:    "youtube",
		Kind:        chat.EventKindSuperSticker,
		Timestamp:   parseUsecTimestamp(r.TimestampUsec),
		UserID:      r.AuthorExternalChannelID,
		UserName:    author,
		DisplayName: author,
		AvatarURL:   bestThumbnailURL(r.AuthorPhoto),
		Roles:       extractAuthorRoles(r.AuthorBadges),
		ItemName:    stickerLabel,
		RewardTitle: stickerLabel,
		EmoteSpans:  spans,
		Count:       1,
		UnitAmount:  amount,
		Amount:      amount,
		Currency:    currency,
	}
}

func parseMembershipItem(r *membershipItemRenderer) *chat.Event {
	author := strings.TrimLeft(flattenText(r.AuthorName), "@")
	primaryHeader := flattenText(r.HeaderPrimaryText)
	subHeader := flattenText(r.HeaderSubtext)
	msgText, emotes := extractTextAndEmotes(r.Message)

	kind := chat.EventKindSub
	months := 1

	combinedHeader := strings.ToLower(primaryHeader + " " + subHeader)
	if m := reMonthsCount.FindStringSubmatch(combinedHeader); len(m) > 1 {
		if parsed, err := strconv.Atoi(m[1]); err == nil && parsed > 0 {
			months = parsed
			kind = chat.EventKindResub
		}
	} else if msgText != "" && primaryHeader != "" {
		kind = chat.EventKindResub
	}

	return &chat.Event{
		ID:          r.ID,
		Platform:    "youtube",
		Kind:        kind,
		Timestamp:   parseUsecTimestamp(r.TimestampUsec),
		UserID:      r.AuthorExternalChannelID,
		UserName:    author,
		DisplayName: author,
		AvatarURL:   bestThumbnailURL(r.AuthorPhoto),
		Roles:       extractAuthorRoles(r.AuthorBadges),
		Text:        msgText,
		EmoteSpans:  emotes,
		Months:      months,
	}
}

func parseGiftPurchase(r *giftPurchaseRenderer) *chat.Event {
	if r.Header == nil || r.Header.LiveChatSponsorshipsHeaderRenderer == nil {
		return nil
	}
	hdr := r.Header.LiveChatSponsorshipsHeaderRenderer
	author := strings.TrimLeft(flattenText(hdr.AuthorName), "@")
	primary := flattenText(hdr.PrimaryText)

	count := 1
	if m := reGiftsCount.FindStringSubmatch(primary); len(m) > 1 {
		if parsed, err := strconv.Atoi(m[1]); err == nil && parsed > 0 {
			count = parsed
		}
	}

	return &chat.Event{
		ID:          r.ID,
		Platform:    "youtube",
		Kind:        chat.EventKindGiftSub,
		Timestamp:   parseUsecTimestamp(r.TimestampUsec),
		UserID:      r.AuthorExternalChannelID,
		UserName:    author,
		DisplayName: author,
		AvatarURL:   bestThumbnailURL(hdr.AuthorPhoto),
		Roles:       extractAuthorRoles(hdr.AuthorBadges),
		Count:       count,
	}
}

func parseGiftRedemption(r *giftRedemptionRenderer) *chat.Event {
	author := strings.TrimLeft(flattenText(r.AuthorName), "@")
	if author == "" {
		return nil
	}
	msgText := flattenText(r.Message)
	var gifter string
	if idx := strings.LastIndex(strings.ToLower(msgText), " by "); idx >= 0 {
		gifter = strings.TrimLeft(strings.TrimRight(strings.TrimSpace(msgText[idx+4:]), ".!"), "@")
	} else if idx := strings.LastIndex(strings.ToLower(msgText), " from "); idx >= 0 {
		gifter = strings.TrimLeft(strings.TrimRight(strings.TrimSpace(msgText[idx+6:]), ".!"), "@")
	}

	return &chat.Event{
		ID:          r.ID,
		Platform:    "youtube",
		Kind:        chat.EventKindGiftRedemption,
		Timestamp:   parseUsecTimestamp(r.TimestampUsec),
		UserID:      r.AuthorExternalChannelID,
		UserName:    author,
		DisplayName: author,
		AvatarURL:   bestThumbnailURL(r.AuthorPhoto),
		Roles:       extractAuthorRoles(r.AuthorBadges),
		Recipient:   gifter,
		Count:       1,
	}
}

func parseDonation(r *donationRenderer) *chat.Event {
	author := strings.TrimLeft(flattenText(r.AuthorName), "@")
	if author == "" {
		author = "Donor"
	}
	text, emotes := extractTextAndEmotes(r.Message)
	amountStr := flattenText(r.PurchaseAmountText)
	if amountStr == "" {
		amountStr = flattenText(r.Subtext)
	}
	amount, currency := parsePurchaseAmount(amountStr)

	return &chat.Event{
		ID:          r.ID,
		Platform:    "youtube",
		Kind:        chat.EventKindCharityDonation,
		Timestamp:   parseUsecTimestamp(r.TimestampUsec),
		UserID:      r.AuthorExternalChannelID,
		UserName:    author,
		DisplayName: author,
		AvatarURL:   bestThumbnailURL(r.AuthorPhoto),
		Roles:       extractAuthorRoles(r.AuthorBadges),
		Text:        text,
		EmoteSpans:  emotes,
		Count:       1,
		UnitAmount:  amount,
		Amount:      amount,
		Currency:    currency,
	}
}

func parseBannerRedirect(r *bannerRedirectRenderer) *chat.Event {
	author := strings.TrimLeft(flattenText(r.AuthorName), "@")
	bannerMsg := flattenText(r.BannerMessage)
	if author == "" && len(r.BannerMessage.Runs) > 0 {
		author = strings.TrimLeft(strings.TrimSpace(r.BannerMessage.Runs[0].Text), "@")
	}
	if author == "" {
		return nil
	}
	id := strings.TrimSpace(r.ID)
	if id == "" {
		id = fmt.Sprintf("yt-raid-%s-%d", strings.ToLower(author), time.Now().UnixNano())
	}
	return &chat.Event{
		ID:          id,
		Platform:    "youtube",
		Kind:        chat.EventKindRaid,
		Timestamp:   time.Now(),
		UserID:      author,
		UserName:    author,
		DisplayName: author,
		Text:        bannerMsg,
		Count:       1,
	}
}

func parseEngagementRedirect(r *engagementMessageRenderer) *chat.Event {
	msgText := flattenText(r.Message)
	lower := strings.ToLower(msgText)
	if !strings.Contains(lower, "redirect") && !strings.Contains(lower, "raided") {
		return nil
	}
	var author string
	if len(r.Message.Runs) > 0 {
		author = strings.TrimLeft(strings.TrimSpace(r.Message.Runs[0].Text), "@")
	}
	if author == "" {
		author = "Channel"
	}
	return &chat.Event{
		ID:          r.ID,
		Platform:    "youtube",
		Kind:        chat.EventKindRaid,
		Timestamp:   parseUsecTimestamp(r.TimestampUsec),
		UserID:      author,
		UserName:    author,
		DisplayName: author,
		Text:        msgText,
		Count:       1,
	}
}

func parseGiftMessage(r *giftMessageViewModel) *chat.Event {
	author := strings.TrimSpace(strings.TrimLeft(flattenViewModelText(r.AuthorName), "@"))
	rawText := flattenViewModelText(r.Text)

	var giftName string
	var jewels float64

	if m := reGiftSentForJewels.FindStringSubmatch(rawText); len(m) > 2 {
		giftName = strings.TrimSpace(m[1])
		numStr := strings.ReplaceAll(m[2], ",", "")
		if parsed, err := strconv.ParseFloat(numStr, 64); err == nil && parsed > 0 {
			jewels = parsed
		}
	} else if m := reGiftSentSimple.FindStringSubmatch(rawText); len(m) > 1 {
		giftName = strings.TrimSpace(m[1])
	}

	if author == "" || giftName == "" {
		if m := reGiftA11y.FindStringSubmatch(strings.TrimSpace(r.GiftImageA11yLabel)); len(m) > 2 {
			if author == "" && m[1] != "" {
				author = strings.TrimSpace(strings.TrimLeft(m[1], "@"))
			}
			if giftName == "" && m[2] != "" {
				giftName = strings.TrimSpace(m[2])
			}
		}
	}

	if author == "" {
		return nil
	}
	if giftName == "" {
		giftName = "Gift"
	}

	if jewels <= 0 {
		if known, ok := knownYouTubeGiftJewels[strings.ToLower(giftName)]; ok {
			jewels = known
		}
	}

	giftURL := bestViewModelImageURL(r.GiftImage)

	var spans []chat.EmoteSpan
	if giftURL != "" {
		spans = []chat.EmoteSpan{
			{
				Start: 0,
				End:   utf8.RuneCountInString(giftName),
				ID:    "youtube_gift_" + strings.ToLower(strings.ReplaceAll(giftName, " ", "_")),
				Name:  giftName,
				URL:   giftURL,
			},
		}
	}

	userID := strings.TrimSpace(r.AuthorExternalChannelID)
	if userID == "" {
		userID = author
	}

	avatarURL := bestThumbnailURL(r.AuthorPhoto)
	if avatarURL == "" {
		avatarURL = bestViewModelAvatarURL(r.AuthorAvatar)
	}
	if avatarURL == "" {
		avatarURL = bestViewModelAvatarURL(r.DecoratedAvatarViewModel)
	}

	return &chat.Event{
		ID:          r.ID,
		Platform:    "youtube",
		Kind:        chat.EventKindGift,
		Timestamp:   parseUsecTimestamp(r.TimestampUsec),
		UserID:      userID,
		UserName:    author,
		DisplayName: author,
		AvatarURL:   avatarURL,
		Roles:       extractAuthorRoles(r.AuthorBadges),
		ItemName:    giftName,
		RewardTitle: giftName,
		EmoteSpans:  spans,
		Count:       1,
		UnitAmount:  jewels,
		Amount:      jewels,
		Currency:    "Jewels",
	}
}

func flattenViewModelText(vt viewModelText) string {
	if vt.Content != "" {
		return strings.TrimSpace(vt.Content)
	}
	return flattenText(textRuns{
		SimpleText: vt.SimpleText,
		Runs:       vt.Runs,
	})
}

func flattenText(tr textRuns) string {
	if tr.SimpleText != "" {
		return strings.TrimSpace(tr.SimpleText)
	}
	var sb strings.Builder
	for _, run := range tr.Runs {
		if run.Text != "" {
			sb.WriteString(run.Text)
		} else if run.Emoji != nil && len(run.Emoji.Shortcuts) > 0 {
			sb.WriteString(run.Emoji.Shortcuts[0])
		}
	}
	return strings.TrimSpace(sb.String())
}

func extractTextAndEmotes(tr textRuns) (string, []chat.EmoteSpan) {
	if tr.SimpleText != "" && len(tr.Runs) == 0 {
		return tr.SimpleText, nil
	}
	var sb strings.Builder
	var spans []chat.EmoteSpan
	runeOffset := 0

	for _, run := range tr.Runs {
		if run.Emoji != nil {
			token := run.Text
			if token == "" && len(run.Emoji.Shortcuts) > 0 {
				token = run.Emoji.Shortcuts[0]
			}
			if token == "" {
				token = strings.TrimSpace(run.Emoji.EmojiID)
			}
			if token == "" {
				token = ":emoji:"
			}
			var imgURL string
			if run.Emoji.Image != nil && len(run.Emoji.Image.Thumbnails) > 0 {
				for _, v := range slices.Backward(run.Emoji.Image.Thumbnails) {
					u := strings.TrimSpace(v.URL)
					if u != "" {
						imgURL = u
						if strings.HasPrefix(imgURL, "//") {
							imgURL = "https:" + imgURL
						}
						break
					}
				}
			}
			tokenRunes := utf8.RuneCountInString(token)
			sb.WriteString(token)
			spans = append(spans, chat.EmoteSpan{
				Start: runeOffset,
				End:   runeOffset + tokenRunes,
				ID:    run.Emoji.EmojiID,
				Name:  token,
				URL:   imgURL,
			})
			runeOffset += tokenRunes
			continue
		}
		if run.Text != "" {
			sb.WriteString(run.Text)
			runeOffset += utf8.RuneCountInString(run.Text)
		}
	}

	return sb.String(), spans
}

func extractAuthorRoles(badges []authorBadge) []string {
	var roles []string
	seen := make(map[string]bool)
	addRole := func(r string) {
		if !seen[r] {
			seen[r] = true
			roles = append(roles, r)
		}
	}

	for _, b := range badges {
		r := b.LiveChatAuthorBadgeRenderer
		if r == nil {
			continue
		}
		iconType := ""
		if r.Icon != nil {
			iconType = strings.ToUpper(r.Icon.IconType)
		}
		tooltip := strings.ToLower(r.Tooltip)

		switch {
		case iconType == "OWNER" || strings.Contains(tooltip, "owner"):
			addRole("broadcaster")
		case iconType == "MODERATOR" || strings.Contains(tooltip, "moderator"):
			addRole("mod")
		case iconType == "VERIFIED" || strings.Contains(tooltip, "verified"):
			addRole("vip")
		case r.CustomThumbnail != nil || strings.Contains(tooltip, "member"):
			addRole("subscriber")
		}
	}
	return roles
}

func parsePurchaseAmount(raw string) (float64, string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 1, "USD"
	}
	m := reAmountNumbers.FindStringSubmatch(s)
	if len(m) < 2 {
		return 1, s
	}
	numStr := strings.ReplaceAll(m[1], ",", "")
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || val <= 0 {
		val = 1
	}
	currency := strings.TrimSpace(strings.Replace(s, m[1], "", 1))
	switch currency {
	case "$", "US$":
		currency = "dollars"
	case "€":
		currency = "euros"
	case "£":
		currency = "pounds"
	case "¥":
		currency = "yen"
	case "":
		currency = "USD"
	}
	return val, currency
}

func parseUsecTimestamp(usecStr string) time.Time {
	if usec, err := strconv.ParseInt(usecStr, 10, 64); err == nil && usec > 0 {
		return time.UnixMicro(usec)
	}
	return time.Now()
}

// YouTube Data API v3 liveChatMessages.list models & parser

type dataAPILiveChatResponse struct {
	NextPageToken         string                `json:"nextPageToken"`
	PollingIntervalMillis int                   `json:"pollingIntervalMillis"`
	OfflineAt             string                `json:"offlineAt"`
	Items                 []dataAPILiveChatItem `json:"items"`
}

type dataAPILiveChatItem struct {
	ID      string `json:"id"`
	Snippet *struct {
		Type               string `json:"type"`
		LiveChatID         string `json:"liveChatId"`
		AuthorChannelID    string `json:"authorChannelId"`
		PublishedAt        string `json:"publishedAt"`
		DisplayMessage     string `json:"displayMessage"`
		TextMessageDetails *struct {
			MessageText string `json:"messageText"`
		} `json:"textMessageDetails"`
		SuperChatDetails *struct {
			AmountMicros        string `json:"amountMicros"`
			Currency            string `json:"currency"`
			AmountDisplayString string `json:"amountDisplayString"`
			UserComment         string `json:"userComment"`
		} `json:"superChatDetails"`
		SuperStickerDetails *struct {
			AmountMicros         string `json:"amountMicros"`
			Currency             string `json:"currency"`
			AmountDisplayString  string `json:"amountDisplayString"`
			SuperStickerMetadata *struct {
				StickerID string `json:"stickerId"`
				AltText   string `json:"altText"`
			} `json:"superStickerMetadata"`
		} `json:"superStickerDetails"`
		NewSponsorDetails *struct {
			MemberLevelName string `json:"memberLevelName"`
			IsUpgrade       bool   `json:"isUpgrade"`
		} `json:"newSponsorDetails"`
		MemberMilestoneChatDetails *struct {
			MemberLevelName string `json:"memberLevelName"`
			MemberMonth     int    `json:"memberMonth"`
			UserComment     string `json:"userComment"`
		} `json:"memberMilestoneChatDetails"`
		MembershipGiftingDetails *struct {
			GiftMembershipsCount int    `json:"giftMembershipsCount"`
			GiftMembershipsLevel string `json:"giftMembershipsLevelName"`
		} `json:"membershipGiftingDetails"`
		GiftMembershipReceivedDetails *struct {
			MemberLevelName                  string `json:"memberLevelName"`
			GifterChannelID                  string `json:"gifterChannelId"`
			AssociatedMembershipGiftingMsgID string `json:"associatedMembershipGiftingMessageId"`
		} `json:"giftMembershipReceivedDetails"`
		MessageDeletedDetails *struct {
			DeletedMessageID string `json:"deletedMessageId"`
		} `json:"messageDeletedDetails"`
		UserBannedDetails *struct {
			BannedUserDetails *struct {
				ChannelID   string `json:"channelId"`
				DisplayName string `json:"displayName"`
			} `json:"bannedUserDetails"`
			BanType            string `json:"banType"`
			BanDurationSeconds int    `json:"banDurationSeconds"`
		} `json:"userBannedDetails"`
	} `json:"snippet"`
	AuthorDetails *struct {
		ChannelID       string `json:"channelId"`
		DisplayName     string `json:"displayName"`
		IsVerified      bool   `json:"isVerified"`
		IsChatOwner     bool   `json:"isChatOwner"`
		IsChatSponsor   bool   `json:"isChatSponsor"`
		IsChatModerator bool   `json:"isChatModerator"`
	} `json:"authorDetails"`
}

// ParseDataAPILiveChatResponse parses a YouTube Data API v3 GET /liveChat/messages JSON payload into
// normalized chat events, moderation events, the next page token, and suggested poll delay.
func ParseDataAPILiveChatResponse(data []byte) (events []*chat.Event, modEvents []*chat.ModerationEvent, nextPageToken string, pollDelay time.Duration, err error) {
	var resp dataAPILiveChatResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, nil, "", 0, fmt.Errorf("unmarshal liveChat/messages response: %w", err)
	}

	if strings.TrimSpace(resp.OfflineAt) != "" {
		return nil, nil, "", 0, nil
	}

	nextPageToken = strings.TrimSpace(resp.NextPageToken)
	pollDelay = 5 * time.Second
	if resp.PollingIntervalMillis > 0 {
		pollDelay = time.Duration(resp.PollingIntervalMillis) * time.Millisecond
	}
	if pollDelay < 2*time.Second {
		pollDelay = 2 * time.Second
	} else if pollDelay > 15*time.Second {
		pollDelay = 15 * time.Second
	}

	for _, item := range resp.Items {
		if item.Snippet == nil {
			continue
		}
		sn := item.Snippet
		msgType := strings.TrimSpace(sn.Type)

		switch msgType {
		case "messageDeletedEvent":
			if sn.MessageDeletedDetails != nil && strings.TrimSpace(sn.MessageDeletedDetails.DeletedMessageID) != "" {
				modEvents = append(modEvents, &chat.ModerationEvent{
					Platform:        "youtube",
					Action:          chat.ModActionDeleteMessage,
					TargetMessageID: strings.TrimSpace(sn.MessageDeletedDetails.DeletedMessageID),
					Timestamp:       parseRFC3339Timestamp(sn.PublishedAt),
				})
			}
			continue

		case "userBannedEvent":
			if sn.UserBannedDetails != nil && sn.UserBannedDetails.BannedUserDetails != nil {
				targetUID := strings.TrimSpace(sn.UserBannedDetails.BannedUserDetails.ChannelID)
				if targetUID != "" {
					modEvents = append(modEvents, &chat.ModerationEvent{
						Platform:     "youtube",
						Action:       chat.ModActionBanUser,
						TargetUserID: targetUID,
						Timestamp:    parseRFC3339Timestamp(sn.PublishedAt),
					})
				}
			}
			continue
		}

		author := ""
		userID := strings.TrimSpace(sn.AuthorChannelID)
		var roles []string
		if item.AuthorDetails != nil {
			author = strings.TrimLeft(strings.TrimSpace(item.AuthorDetails.DisplayName), "@")
			if userID == "" {
				userID = strings.TrimSpace(item.AuthorDetails.ChannelID)
			}
			if item.AuthorDetails.IsChatOwner {
				roles = append(roles, "broadcaster")
			}
			if item.AuthorDetails.IsChatModerator {
				roles = append(roles, "mod")
			}
			if item.AuthorDetails.IsVerified {
				roles = append(roles, "vip")
			}
			if item.AuthorDetails.IsChatSponsor {
				roles = append(roles, "subscriber")
			}
		}
		if author == "" {
			author = userID
		}
		ts := parseRFC3339Timestamp(sn.PublishedAt)

		switch msgType {
		case "textMessageEvent":
			text := strings.TrimSpace(sn.DisplayMessage)
			if sn.TextMessageDetails != nil && strings.TrimSpace(sn.TextMessageDetails.MessageText) != "" {
				text = strings.TrimSpace(sn.TextMessageDetails.MessageText)
			}
			if text == "" {
				continue
			}
			events = append(events, &chat.Event{
				ID:          item.ID,
				Platform:    "youtube",
				Kind:        chat.EventKindMessage,
				Timestamp:   ts,
				UserID:      userID,
				UserName:    author,
				DisplayName: author,
				Roles:       roles,
				Mentions:    chat.ExtractMentions(text),
				Text:        text,
			})

		case "superChatEvent":
			var text, amountDisplay string
			if sn.SuperChatDetails != nil {
				text = strings.TrimSpace(sn.SuperChatDetails.UserComment)
				amountDisplay = sn.SuperChatDetails.AmountDisplayString
			}
			if text == "" {
				text = strings.TrimSpace(sn.DisplayMessage)
			}
			amount, currency := parsePurchaseAmount(amountDisplay)
			events = append(events, &chat.Event{
				ID:          item.ID,
				Platform:    "youtube",
				Kind:        chat.EventKindSuperChat,
				Timestamp:   ts,
				UserID:      userID,
				UserName:    author,
				DisplayName: author,
				Roles:       roles,
				Text:        text,
				Count:       1,
				UnitAmount:  amount,
				Amount:      amount,
				Currency:    currency,
			})

		case "superStickerEvent":
			var amountDisplay string
			stickerLabel := "Super Sticker"
			if sn.SuperStickerDetails != nil {
				amountDisplay = sn.SuperStickerDetails.AmountDisplayString
				if sn.SuperStickerDetails.SuperStickerMetadata != nil && strings.TrimSpace(sn.SuperStickerDetails.SuperStickerMetadata.AltText) != "" {
					stickerLabel = strings.TrimSpace(sn.SuperStickerDetails.SuperStickerMetadata.AltText)
				}
			}
			amount, currency := parsePurchaseAmount(amountDisplay)
			events = append(events, &chat.Event{
				ID:          item.ID,
				Platform:    "youtube",
				Kind:        chat.EventKindSuperSticker,
				Timestamp:   ts,
				UserID:      userID,
				UserName:    author,
				DisplayName: author,
				Roles:       roles,
				ItemName:    stickerLabel,
				RewardTitle: stickerLabel,
				Count:       1,
				UnitAmount:  amount,
				Amount:      amount,
				Currency:    currency,
			})

		case "newSponsorEvent":
			var subTier string
			if sn.NewSponsorDetails != nil {
				subTier = strings.TrimSpace(sn.NewSponsorDetails.MemberLevelName)
			}
			events = append(events, &chat.Event{
				ID:          item.ID,
				Platform:    "youtube",
				Kind:        chat.EventKindSub,
				Timestamp:   ts,
				UserID:      userID,
				UserName:    author,
				DisplayName: author,
				Roles:       roles,
				SubTier:     subTier,
				Months:      1,
			})

		case "memberMilestoneChatEvent":
			months := 1
			var text, subTier string
			if sn.MemberMilestoneChatDetails != nil {
				if sn.MemberMilestoneChatDetails.MemberMonth > 0 {
					months = sn.MemberMilestoneChatDetails.MemberMonth
				}
				text = strings.TrimSpace(sn.MemberMilestoneChatDetails.UserComment)
				subTier = strings.TrimSpace(sn.MemberMilestoneChatDetails.MemberLevelName)
			}
			events = append(events, &chat.Event{
				ID:          item.ID,
				Platform:    "youtube",
				Kind:        chat.EventKindResub,
				Timestamp:   ts,
				UserID:      userID,
				UserName:    author,
				DisplayName: author,
				Roles:       roles,
				SubTier:     subTier,
				Text:        text,
				Months:      months,
			})

		case "membershipGiftingEvent":
			count := 1
			var subTier string
			if sn.MembershipGiftingDetails != nil {
				if sn.MembershipGiftingDetails.GiftMembershipsCount > 0 {
					count = sn.MembershipGiftingDetails.GiftMembershipsCount
				}
				subTier = strings.TrimSpace(sn.MembershipGiftingDetails.GiftMembershipsLevel)
			}
			events = append(events, &chat.Event{
				ID:          item.ID,
				Platform:    "youtube",
				Kind:        chat.EventKindGiftSub,
				Timestamp:   ts,
				UserID:      userID,
				UserName:    author,
				DisplayName: author,
				Roles:       roles,
				SubTier:     subTier,
				Count:       count,
			})

		case "giftMembershipReceivedEvent":
			var gifter, subTier string
			if sn.GiftMembershipReceivedDetails != nil {
				gifter = strings.TrimSpace(sn.GiftMembershipReceivedDetails.GifterChannelID)
				subTier = strings.TrimSpace(sn.GiftMembershipReceivedDetails.MemberLevelName)
			}
			events = append(events, &chat.Event{
				ID:          item.ID,
				Platform:    "youtube",
				Kind:        chat.EventKindGiftRedemption,
				Timestamp:   ts,
				UserID:      userID,
				UserName:    author,
				DisplayName: author,
				Roles:       roles,
				SubTier:     subTier,
				Recipient:   gifter,
				Count:       1,
			})
		}
	}

	return events, modEvents, nextPageToken, pollDelay, nil
}

func parseRFC3339Timestamp(tsStr string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(tsStr)); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(tsStr)); err == nil {
		return t
	}
	return time.Now()
}
