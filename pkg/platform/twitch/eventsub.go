package twitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"golang.org/x/net/websocket"
)

const (
	DefaultEventSubWSURL         = "wss://eventsub.wss.twitch.tv/ws"
	DefaultHelixBaseURL          = "https://api.twitch.tv/helix"
	DefaultOAuthValidateURL      = "https://id.twitch.tv/oauth2/validate"
	DefaultTwitchGQLURL          = "https://gql.twitch.tv/gql"
	DefaultTwitchPublicClientID  = "kimne78kx3ncx6brgo4mv6wki5h1ko"
	DefaultLivePollInterval      = 30 * time.Second
	DefaultFollowerCacheTTL      = 30 * time.Minute
	defaultEventSubKeepaliveGrace = 15 * time.Second
)

var errEventSubUnauthorized = errors.New("eventsub HTTP 401 unauthorized")

// eventSubEnvelope represents the top-level Twitch EventSub WebSocket frame.
type eventSubEnvelope struct {
	Metadata struct {
		MessageID        string `json:"message_id"`
		MessageType      string `json:"message_type"`
		MessageTimestamp string `json:"message_timestamp"`
		SubscriptionType string `json:"subscription_type,omitempty"`
	} `json:"metadata"`
	Payload json.RawMessage `json:"payload"`
}

type eventSubWelcomePayload struct {
	Session struct {
		ID                      string `json:"id"`
		Status                  string `json:"status"`
		KeepaliveTimeoutSeconds int    `json:"keepalive_timeout_seconds"`
		ReconnectURL            string `json:"reconnect_url"`
	} `json:"session"`
}

type eventSubNotificationPayload struct {
	Subscription struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Version string `json:"version"`
	} `json:"subscription"`
	Event json.RawMessage `json:"event"`
}

type eventSubFollowEvent struct {
	UserID               string `json:"user_id"`
	UserLogin            string `json:"user_login"`
	UserName             string `json:"user_name"`
	BroadcasterUserID    string `json:"broadcaster_user_id"`
	BroadcasterUserLogin string `json:"broadcaster_user_login"`
	BroadcasterUserName  string `json:"broadcaster_user_name"`
	FollowedAt           string `json:"followed_at"`
}

type eventSubRedemptionEvent struct {
	ID                   string `json:"id"`
	BroadcasterUserID    string `json:"broadcaster_user_id"`
	BroadcasterUserLogin string `json:"broadcaster_user_login"`
	BroadcasterUserName  string `json:"broadcaster_user_name"`
	UserID               string `json:"user_id"`
	UserLogin            string `json:"user_login"`
	UserName             string `json:"user_name"`
	UserInput            string `json:"user_input"`
	Status               string `json:"status"`
	RedeemedAt           string `json:"redeemed_at"`
	Reward               struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Cost   int    `json:"cost"`
		Prompt string `json:"prompt"`
	} `json:"reward"`
}

type eventSubAutoRedemptionEvent struct {
	ID                   string `json:"id"`
	BroadcasterUserID    string `json:"broadcaster_user_id"`
	BroadcasterUserLogin string `json:"broadcaster_user_login"`
	BroadcasterUserName  string `json:"broadcaster_user_name"`
	UserID               string `json:"user_id"`
	UserLogin            string `json:"user_login"`
	UserName             string `json:"user_name"`
	UserInput            string `json:"user_input"`
	RedeemedAt           string `json:"redeemed_at"`
	Message              *struct {
		Text      string                    `json:"text"`
		Fragments []eventSubMessageFragment `json:"fragments"`
	} `json:"message"`
	Reward struct {
		Type          string `json:"type"`
		ChannelPoints int    `json:"channel_points"`
		Cost          int    `json:"cost"`
		Emote         *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"emote"`
	} `json:"reward"`
}

type eventSubBitsUseEvent struct {
	BroadcasterUserID    string `json:"broadcaster_user_id"`
	BroadcasterUserLogin string `json:"broadcaster_user_login"`
	BroadcasterUserName  string `json:"broadcaster_user_name"`
	UserID               string `json:"user_id"`
	UserLogin            string `json:"user_login"`
	UserName             string `json:"user_name"`
	Bits                 int    `json:"bits"`
	Type                 string `json:"type"` // "cheer", "power_up", "combo"
	Message              *struct {
		Text      string                    `json:"text"`
		Fragments []eventSubMessageFragment `json:"fragments"`
	} `json:"message"`
	PowerUp *struct {
		Type            string `json:"type"` // "celebration", "gigantify_an_emote", "message_effect"
		MessageEffectID string `json:"message_effect_id"`
		Emote           *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"emote"`
	} `json:"power_up"`
}

type eventSubMessageFragment struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Emote *struct {
		ID         string   `json:"id"`
		EmoteSetID string   `json:"emote_set_id,omitempty"`
		OwnerID    string   `json:"owner_id,omitempty"`
		Format     []string `json:"format,omitempty"`
	} `json:"emote"`
	Cheermote *struct {
		Prefix string `json:"prefix"`
		Bits   int    `json:"bits"`
		Tier   int    `json:"tier"`
	} `json:"cheermote"`
	Mention *struct {
		UserID    string `json:"user_id"`
		UserLogin string `json:"user_login"`
		UserName  string `json:"user_name"`
	} `json:"mention"`
}

type eventSubChatNotificationEvent struct {
	BroadcasterUserID    string `json:"broadcaster_user_id"`
	BroadcasterUserLogin string `json:"broadcaster_user_login"`
	BroadcasterUserName  string `json:"broadcaster_user_name"`
	ChatterUserID        string `json:"chatter_user_id"`
	ChatterUserLogin     string `json:"chatter_user_login"`
	ChatterUserName      string `json:"chatter_user_name"`
	Color                string `json:"color"`
	ChatterIsAnonymous   bool   `json:"chatter_is_anonymous"`
	MessageID            string `json:"message_id"`
	SystemMessage        string `json:"system_message"`
	NoticeType           string `json:"notice_type"`
	Message              struct {
		Text      string                    `json:"text"`
		Fragments []eventSubMessageFragment `json:"fragments"`
	} `json:"message"`
	Badges []struct {
		SetID string `json:"set_id"`
		ID    string `json:"id"`
	} `json:"badges"`
	Sub *struct {
		SubTier        string `json:"sub_tier"`
		IsPrime        bool   `json:"is_prime"`
		DurationMonths int    `json:"duration_months"`
	} `json:"sub"`
	Resub *struct {
		CumulativeMonths int    `json:"cumulative_months"`
		DurationMonths   int    `json:"duration_months"`
		StreakMonths     int    `json:"streak_months"`
		SubTier          string `json:"sub_tier"`
		IsPrime          bool   `json:"is_prime"`
	} `json:"resub"`
	SubGift *struct {
		DurationMonths     int    `json:"duration_months"`
		CumulativeTotal    int    `json:"cumulative_total"`
		RecipientUserID    string `json:"recipient_user_id"`
		RecipientUserName  string `json:"recipient_user_name"`
		RecipientUserLogin string `json:"recipient_user_login"`
		SubTier            string `json:"sub_tier"`
		CommunityGiftID    string `json:"community_gift_id"`
	} `json:"sub_gift"`
	CommunitySubGift *struct {
		ID              string `json:"id"`
		Total           int    `json:"total"`
		SubTier         string `json:"sub_tier"`
		CumulativeTotal int    `json:"cumulative_total"`
	} `json:"community_sub_gift"`
	GiftPaidUpgrade *struct {
		GifterIsAnonymous bool   `json:"gifter_is_anonymous"`
		GifterUserID      string `json:"gifter_user_id"`
		GifterUserName    string `json:"gifter_user_name"`
		GifterUserLogin   string `json:"gifter_user_login"`
	} `json:"gift_paid_upgrade"`
	PrimePaidUpgrade *struct {
		SubTier string `json:"sub_tier"`
	} `json:"prime_paid_upgrade"`
	PayItForward *struct {
		GifterIsAnonymous  bool   `json:"gifter_is_anonymous"`
		GifterUserID       string `json:"gifter_user_id"`
		GifterUserName     string `json:"gifter_user_name"`
		GifterUserLogin    string `json:"gifter_user_login"`
		RecipientUserID    string `json:"recipient_user_id"`
		RecipientUserName  string `json:"recipient_user_name"`
		RecipientUserLogin string `json:"recipient_user_login"`
	} `json:"pay_it_forward"`
	Raid *struct {
		UserID      string `json:"user_id"`
		UserName    string `json:"user_name"`
		UserLogin   string `json:"user_login"`
		ViewerCount int    `json:"viewer_count"`
	} `json:"raid"`
	Announcement *struct {
		Color string `json:"color"`
	} `json:"announcement"`
	BitsBadgeTier *struct {
		Tier int `json:"tier"`
	} `json:"bits_badge_tier"`
	CharityDonation *struct {
		CharityName string `json:"charity_name"`
		Amount      struct {
			Value         int    `json:"value"`
			DecimalPlaces int    `json:"decimal_places"`
			Currency      string `json:"currency"`
		} `json:"amount"`
	} `json:"charity_donation"`
	WatchStreak *struct {
		StreakCount          int `json:"streak_count"`
		ChannelPointsAwarded int `json:"channel_points_awarded"`
	} `json:"watch_streak"`
}

type eventSubChannelRaidEvent struct {
	FromBroadcasterUserID    string `json:"from_broadcaster_user_id"`
	FromBroadcasterUserLogin string `json:"from_broadcaster_user_login"`
	FromBroadcasterUserName  string `json:"from_broadcaster_user_name"`
	ToBroadcasterUserID      string `json:"to_broadcaster_user_id"`
	ToBroadcasterUserLogin    string `json:"to_broadcaster_user_login"`
	ToBroadcasterUserName     string `json:"to_broadcaster_user_name"`
	Viewers                  int    `json:"viewers"`
}

type eventSubChatMessageEvent struct {
	BroadcasterUserID           string `json:"broadcaster_user_id"`
	BroadcasterUserLogin        string `json:"broadcaster_user_login"`
	BroadcasterUserName         string `json:"broadcaster_user_name"`
	ChatterUserID               string `json:"chatter_user_id"`
	ChatterUserLogin            string `json:"chatter_user_login"`
	ChatterUserName             string `json:"chatter_user_name"`
	Color                       string `json:"color"`
	MessageID                   string `json:"message_id"`
	MessageType                 string `json:"message_type"`
	ChannelPointsCustomRewardID string `json:"channel_points_custom_reward_id"`
	Message                     struct {
		Text      string                    `json:"text"`
		Fragments []eventSubMessageFragment `json:"fragments"`
	} `json:"message"`
	Reply *struct {
		ParentMessageID   string `json:"parent_message_id"`
		ParentMessageBody string `json:"parent_message_body"`
		ParentUserID      string `json:"parent_user_id"`
		ParentUserLogin   string `json:"parent_user_login"`
		ParentUserName    string `json:"parent_user_name"`
	} `json:"reply"`
	Badges []struct {
		SetID string `json:"set_id"`
		ID    string `json:"id"`
	} `json:"badges"`
	Cheer *struct {
		Bits int `json:"bits"`
	} `json:"cheer"`
}

type eventSubMessageDeleteEvent struct {
	BroadcasterUserLogin string `json:"broadcaster_user_login"`
	MessageID            string `json:"message_id"`
}

type eventSubClearUserMessagesEvent struct {
	BroadcasterUserLogin string `json:"broadcaster_user_login"`
	TargetUserID         string `json:"target_user_id"`
	TargetUserLogin      string `json:"target_user_login"`
}

type eventSubClearChatEvent struct {
	BroadcasterUserLogin string `json:"broadcaster_user_login"`
}

// ParseEventSubModeration parses a Twitch EventSub moderation notification payload into a normalized chat.ModerationEvent.
func ParseEventSubModeration(subType string, eventRaw json.RawMessage, fallbackChannel string) (*chat.ModerationEvent, error) {
	switch subType {
	case "channel.chat.message_delete":
		var de eventSubMessageDeleteEvent
		if err := json.Unmarshal(eventRaw, &de); err != nil {
			return nil, err
		}
		if strings.TrimSpace(de.MessageID) == "" {
			return nil, nil
		}
		ch := cleanChannelName(de.BroadcasterUserLogin)
		if ch == "" {
			ch = fallbackChannel
		}
		return &chat.ModerationEvent{
			Platform:        "twitch",
			Channel:         ch,
			Action:          chat.ModActionDeleteMessage,
			TargetMessageID: strings.TrimSpace(de.MessageID),
			Timestamp:       time.Now(),
		}, nil

	case "channel.chat.clear_user_messages":
		var ce eventSubClearUserMessagesEvent
		if err := json.Unmarshal(eventRaw, &ce); err != nil {
			return nil, err
		}
		targetLogin := strings.ToLower(strings.TrimSpace(ce.TargetUserLogin))
		targetID := strings.TrimSpace(ce.TargetUserID)
		if targetID == "" && targetLogin == "" {
			return nil, nil
		}
		ch := cleanChannelName(ce.BroadcasterUserLogin)
		if ch == "" {
			ch = fallbackChannel
		}
		return &chat.ModerationEvent{
			Platform:       "twitch",
			Channel:        ch,
			Action:         chat.ModActionBanUser,
			TargetUserID:   targetID,
			TargetUserName: targetLogin,
			Timestamp:      time.Now(),
		}, nil

	case "channel.chat.clear":
		var cle eventSubClearChatEvent
		if err := json.Unmarshal(eventRaw, &cle); err != nil {
			return nil, err
		}
		ch := cleanChannelName(cle.BroadcasterUserLogin)
		if ch == "" {
			ch = fallbackChannel
		}
		return &chat.ModerationEvent{
			Platform:  "twitch",
			Channel:   ch,
			Action:    chat.ModActionClearChat,
			Timestamp: time.Now(),
		}, nil
	}
	return nil, nil
}

type eventSubParseOptions struct {
	skipChatHighlighted       bool
	skipChatPowerUp           bool
	skipAutoRedemptionPowerUp bool
	giftTracker               *communityGiftTracker
}

// ParseEventSubNotification parses a Twitch EventSub notification payload into a normalized chat.Event.
func ParseEventSubNotification(subType string, msgID string, eventRaw json.RawMessage, fallbackChannel string) (*chat.Event, error) {
	return parseEventSubNotificationWithOptions(subType, msgID, eventRaw, fallbackChannel, nil, eventSubParseOptions{})
}

func parseEventSubNotificationWithOptions(subType string, msgID string, eventRaw json.RawMessage, fallbackChannel string, catalog *CheermoteCatalog, opts eventSubParseOptions) (*chat.Event, error) {
	switch subType {
	case "channel.follow":
		var fe eventSubFollowEvent
		if err := json.Unmarshal(eventRaw, &fe); err != nil {
			return nil, fmt.Errorf("unmarshal channel.follow event: %w", err)
		}
		userLogin := strings.ToLower(strings.TrimSpace(fe.UserLogin))
		displayName := strings.TrimSpace(fe.UserName)
		if displayName == "" {
			displayName = userLogin
		}
		if userLogin == "" {
			return nil, nil
		}
		ch := cleanChannelName(fe.BroadcasterUserLogin)
		if ch == "" {
			ch = fallbackChannel
		}
		ts := time.Now()
		if fe.FollowedAt != "" {
			if parsed, err := time.Parse(time.RFC3339, fe.FollowedAt); err == nil {
				ts = parsed
			}
		}
		id := msgID
		if id == "" {
			id = fmt.Sprintf("twitch-follow-%s-%d", userLogin, ts.UnixNano())
		}
		return &chat.Event{
			ID:          id,
			Platform:    "twitch",
			Channel:     ch,
			Kind:        chat.EventKindFollow,
			Timestamp:   ts,
			UserID:      fe.UserID,
			UserName:    userLogin,
			DisplayName: displayName,
			Roles:       []string{"follower"},
		}, nil

	case "channel.channel_points_custom_reward_redemption.add":
		var re eventSubRedemptionEvent
		if err := json.Unmarshal(eventRaw, &re); err != nil {
			return nil, fmt.Errorf("unmarshal redemption event: %w", err)
		}
		userLogin := strings.ToLower(strings.TrimSpace(re.UserLogin))
		displayName := strings.TrimSpace(re.UserName)
		if displayName == "" {
			displayName = userLogin
		}
		if userLogin == "" {
			return nil, nil
		}
		ch := cleanChannelName(re.BroadcasterUserLogin)
		if ch == "" {
			ch = fallbackChannel
		}
		ts := time.Now()
		if re.RedeemedAt != "" {
			if parsed, err := time.Parse(time.RFC3339, re.RedeemedAt); err == nil {
				ts = parsed
			}
		}
		id := re.ID
		if id == "" {
			id = msgID
		}
		if id == "" {
			id = fmt.Sprintf("twitch-redemption-%s-%d", userLogin, ts.UnixNano())
		}
		return &chat.Event{
			ID:          id,
			Platform:    "twitch",
			Channel:     ch,
			Kind:        chat.EventKindRedemption,
			Timestamp:   ts,
			UserID:      re.UserID,
			UserName:    userLogin,
			DisplayName: displayName,
			Text:        strings.TrimSpace(re.UserInput),
			Amount:      float64(re.Reward.Cost),
			Currency:    "points",
			RewardID:    strings.TrimSpace(re.Reward.ID),
			RewardTitle: strings.TrimSpace(re.Reward.Title),
		}, nil

	case "channel.channel_points_automatic_reward_redemption.add":
		return parseAutomaticRedemptionEvent(msgID, eventRaw, fallbackChannel, catalog, opts)

	case "channel.bits.use":
		return parseBitsUseEvent(msgID, eventRaw, fallbackChannel, catalog)

	case "channel.chat.notification":
		return parseChatNotificationEvent(msgID, eventRaw, fallbackChannel, catalog, opts.giftTracker)

	case "channel.chat.message":
		return parseChatMessageEventWithOptions(msgID, eventRaw, fallbackChannel, catalog, opts)

	case "channel.raid":
		var re eventSubChannelRaidEvent
		if err := json.Unmarshal(eventRaw, &re); err != nil {
			return nil, fmt.Errorf("unmarshal channel.raid event: %w", err)
		}
		toLogin := strings.ToLower(strings.TrimSpace(re.ToBroadcasterUserLogin))
		toName := strings.TrimSpace(re.ToBroadcasterUserName)
		if toName == "" {
			toName = toLogin
		}
		if toName == "" {
			return nil, nil
		}
		ch := cleanChannelName(re.FromBroadcasterUserLogin)
		if ch == "" {
			ch = fallbackChannel
		}
		id := msgID
		if id == "" {
			id = fmt.Sprintf("twitch-outgoing-raid-%s-%d", toLogin, time.Now().UnixNano())
		}
		return &chat.Event{
			ID:          id,
			Platform:    "twitch",
			Channel:     ch,
			Kind:        chat.EventKindOutgoingRaid,
			Timestamp:   time.Now(),
			UserID:      strings.TrimSpace(re.ToBroadcasterUserID),
			UserName:    toLogin,
			DisplayName: toName,
			Count:       re.Viewers,
			Text:        fmt.Sprintf("raided %s with %d viewers!", toName, re.Viewers),
		}, nil
	}

	return nil, nil
}

func formatTwitchPowerUpOrRewardTitle(rawType string) string {
	switch strings.ToLower(strings.TrimSpace(rawType)) {
	case "celebration":
		return "On-Screen Celebration"
	case "gigantify_an_emote":
		return "Gigantified Emote"
	case "message_effect":
		return "Message Effects"
	case "combo":
		return "Bits Combo"
	case "send_highlighted_message":
		return "Highlight My Message"
	case "single_message_bypass_sub_mode":
		return "Send a Message in Sub-Only Mode"
	case "random_sub_emote_unlock":
		return "Unlock a Random Sub Emote"
	case "chosen_sub_emote_unlock":
		return "Choose an Emote to Unlock"
	case "chosen_modified_sub_emote_unlock":
		return "Modify a Single Emote"
	default:
		clean := strings.TrimSpace(rawType)
		if clean == "" {
			return ""
		}
		parts := strings.Split(clean, "_")
		for i, p := range parts {
			if p == "" {
				continue
			}
			r, size := utf8.DecodeRuneInString(p)
			parts[i] = string(unicode.ToUpper(r)) + strings.ToLower(p[size:])
		}
		return strings.Join(parts, " ")
	}
}

func parseBitsUseEvent(msgID string, eventRaw json.RawMessage, fallbackChannel string, catalog *CheermoteCatalog) (*chat.Event, error) {
	var be eventSubBitsUseEvent
	if err := json.Unmarshal(eventRaw, &be); err != nil {
		return nil, fmt.Errorf("unmarshal channel.bits.use event: %w", err)
	}
	useType := strings.ToLower(strings.TrimSpace(be.Type))
	// Regular cheers are emitted by channel.chat.message with full badges, emotes, and reply metadata.
	if useType == "" || useType == "cheer" {
		return nil, nil
	}

	userLogin := strings.ToLower(strings.TrimSpace(be.UserLogin))
	displayName := strings.TrimSpace(be.UserName)
	if displayName == "" {
		displayName = userLogin
	}
	if userLogin == "" {
		return nil, nil
	}
	ch := cleanChannelName(be.BroadcasterUserLogin)
	if ch == "" {
		ch = fallbackChannel
	}

	var name string
	switch useType {
	case "power_up":
		if be.PowerUp != nil {
			name = formatTwitchPowerUpOrRewardTitle(be.PowerUp.Type)
		}
		if name == "" {
			name = "Bits Power-Up"
		}
	case "combo":
		name = "Bits Combo"
	default:
		name = formatTwitchPowerUpOrRewardTitle(useType)
		if name == "" {
			name = "Bits Power-Up"
		}
	}

	var text string
	var emotes []chat.EmoteSpan
	if be.Message != nil {
		text, emotes = parseTrimmedEventSubMessage(be.Message.Text, be.Message.Fragments, catalog)
	}

	id := strings.TrimSpace(msgID)
	if id == "" {
		id = fmt.Sprintf("twitch-bitsuse-%s-%d", userLogin, time.Now().UnixNano())
	}

	return &chat.Event{
		ID:          id,
		Platform:    "twitch",
		Channel:     ch,
		Kind:        chat.EventKindCheer,
		Timestamp:   time.Now(),
		UserID:      strings.TrimSpace(be.UserID),
		UserName:    userLogin,
		DisplayName: displayName,
		Text:        text,
		EmoteSpans:  emotes,
		Amount:      float64(be.Bits),
		UnitAmount:  1,
		Currency:    "bits",
		Count:       be.Bits,
		ItemName:    name,
		RewardTitle: name,
	}, nil
}

func parseAutomaticRedemptionEvent(msgID string, eventRaw json.RawMessage, fallbackChannel string, catalog *CheermoteCatalog, opts eventSubParseOptions) (*chat.Event, error) {
	var ae eventSubAutoRedemptionEvent
	if err := json.Unmarshal(eventRaw, &ae); err != nil {
		return nil, fmt.Errorf("unmarshal automatic redemption event: %w", err)
	}
	rewardType := strings.ToLower(strings.TrimSpace(ae.Reward.Type))
	cost := ae.Reward.ChannelPoints
	if cost <= 0 {
		cost = ae.Reward.Cost
	}
	if opts.skipAutoRedemptionPowerUp && cost == 0 {
		switch rewardType {
		case "celebration", "gigantify_an_emote", "message_effect":
			// Bits Power-Ups are handled via channel.bits.use when active.
			return nil, nil
		}
	}

	userLogin := strings.ToLower(strings.TrimSpace(ae.UserLogin))
	displayName := strings.TrimSpace(ae.UserName)
	if displayName == "" {
		displayName = userLogin
	}
	if userLogin == "" {
		return nil, nil
	}
	ch := cleanChannelName(ae.BroadcasterUserLogin)
	if ch == "" {
		ch = fallbackChannel
	}

	ts := time.Now()
	if ae.RedeemedAt != "" {
		if parsed, err := time.Parse(time.RFC3339, ae.RedeemedAt); err == nil {
			ts = parsed
		}
	}

	title := formatTwitchPowerUpOrRewardTitle(rewardType)
	if title == "" {
		title = "Automatic Reward"
	}
	text := strings.TrimSpace(ae.UserInput)
	var emotes []chat.EmoteSpan
	if ae.Message != nil {
		msgText, msgEmotes := parseTrimmedEventSubMessage(ae.Message.Text, ae.Message.Fragments, catalog)
		switch text {
		case "":
			text = msgText
			emotes = msgEmotes
		case msgText:
			emotes = msgEmotes
		}
	}

	id := strings.TrimSpace(ae.ID)
	if id == "" {
		id = strings.TrimSpace(msgID)
	}
	if id == "" {
		id = fmt.Sprintf("twitch-autoredemp-%s-%d", userLogin, ts.UnixNano())
	}

	return &chat.Event{
		ID:          id,
		Platform:    "twitch",
		Channel:     ch,
		Kind:        chat.EventKindRedemption,
		Timestamp:   ts,
		UserID:      strings.TrimSpace(ae.UserID),
		UserName:    userLogin,
		DisplayName: displayName,
		Text:        text,
		EmoteSpans:  emotes,
		Amount:      float64(cost),
		Currency:    "points",
		ItemName:    title,
		RewardID:    rewardType,
		RewardTitle: title,
	}, nil
}

func parseTrimmedEventSubMessage(rawMsgText string, fragments []eventSubMessageFragment, catalog *CheermoteCatalog) (string, []chat.EmoteSpan) {
	trimmedText := strings.TrimSpace(rawMsgText)
	emotes, _ := parseEventSubFragments(fragments, catalog)
	if len(emotes) > 0 {
		leadTrimmed := utf8.RuneCountInString(rawMsgText) - utf8.RuneCountInString(strings.TrimLeftFunc(rawMsgText, unicode.IsSpace))
		textRuneLen := utf8.RuneCountInString(trimmedText)
		adjusted := emotes[:0]
		for _, sp := range emotes {
			sp.Start -= leadTrimmed
			sp.End -= leadTrimmed
			if sp.Start >= 0 && sp.End <= textRuneLen && sp.Start < sp.End {
				adjusted = append(adjusted, sp)
			}
		}
		emotes = adjusted
	}
	return trimmedText, emotes
}

func parseEventSubFragments(fragments []eventSubMessageFragment, catalog *CheermoteCatalog) ([]chat.EmoteSpan, []string) {
	var emotes []chat.EmoteSpan
	var mentions []string
	runeOffset := 0

	for _, frag := range fragments {
		fragLen := utf8.RuneCountInString(frag.Text)
		switch frag.Type {
		case "emote":
			if frag.Emote != nil && fragLen > 0 {
				emID := strings.TrimSpace(frag.Emote.ID)
				var imgURL string
				if emID != "" {
					imgURL = "https://static-cdn.jtvnw.net/emoticons/v2/" + emID + "/default/dark/1.0"
				}
				emotes = append(emotes, chat.EmoteSpan{
					Start:   runeOffset,
					End:     runeOffset + fragLen,
					ID:      emID,
					Name:    frag.Text,
					OwnerID: strings.TrimSpace(frag.Emote.OwnerID),
					URL:     imgURL,
				})
			}
		case "cheermote":
			if frag.Cheermote != nil && fragLen > 0 {
				prefix := strings.TrimSpace(frag.Cheermote.Prefix)
				bits := frag.Cheermote.Bits
				if prefix == "" && frag.Text != "" {
					if p, b, ok := splitCheermoteToken(strings.TrimSpace(frag.Text)); ok {
						prefix = p
						if bits <= 0 {
							bits = b
						}
					}
				}
				if bits > 0 {
					imgURL, col, ok := catalog.Resolve(prefix, bits)
					if !ok {
						imgURL, col, _ = catalog.Resolve("cheer", bits)
					}
					if prefix == "" {
						prefix = "cheer"
					}
					emotes = append(emotes, chat.EmoteSpan{
						Start: runeOffset,
						End:   runeOffset + fragLen,
						ID:    "cheermote:" + strings.ToLower(prefix),
						Name:  frag.Text,
						URL:   imgURL,
						Bits:  bits,
						Color: col,
					})
				}
			}
		case "mention":
			if frag.Mention != nil {
				mLogin := strings.TrimSpace(frag.Mention.UserLogin)
				if mLogin == "" {
					mLogin = strings.TrimSpace(frag.Mention.UserName)
				}
				if mLogin != "" {
					mentions = append(mentions, mLogin)
				}
			}
		}
		runeOffset += fragLen
	}

	return emotes, mentions
}

func parseChatMessageEventWithOptions(msgID string, eventRaw json.RawMessage, fallbackChannel string, catalog *CheermoteCatalog, opts eventSubParseOptions) (*chat.Event, error) {
	var me eventSubChatMessageEvent
	if err := json.Unmarshal(eventRaw, &me); err != nil {
		return nil, fmt.Errorf("unmarshal channel.chat.message event: %w", err)
	}

	userLogin := strings.ToLower(strings.TrimSpace(me.ChatterUserLogin))
	displayName := strings.TrimSpace(me.ChatterUserName)
	if displayName == "" {
		displayName = userLogin
	}
	if userLogin == "" {
		return nil, nil
	}

	ch := cleanChannelName(me.BroadcasterUserLogin)
	if ch == "" {
		ch = fallbackChannel
	}

	var roles []string
	var isBotSignal bool
	for _, b := range me.Badges {
		switch b.SetID {
		case "broadcaster":
			if !slices.Contains(roles, "broadcaster") {
				roles = append(roles, "broadcaster")
			}
		case "moderator":
			if !slices.Contains(roles, "mod") {
				roles = append(roles, "mod")
			}
		case "vip":
			if !slices.Contains(roles, "vip") {
				roles = append(roles, "vip")
			}
		case "subscriber", "founder":
			if !slices.Contains(roles, "subscriber") {
				roles = append(roles, "subscriber")
			}
		case "bot-badge":
			isBotSignal = true
		}
	}
	if ch != "" && userLogin == ch && !slices.Contains(roles, "broadcaster") {
		roles = append(roles, "broadcaster")
	}

	msgText, isAction, actionPrefixRunes := chat.StripCTCPAction(me.Message.Text)
	emotes, fragMentions := parseEventSubFragments(me.Message.Fragments, catalog)
	fragmentsFramed := len(me.Message.Fragments) > 0 && strings.HasPrefix(me.Message.Fragments[0].Text, "\x01ACTION ")
	if actionPrefixRunes > 0 && fragmentsFramed {
		emotes = chat.ShiftEmoteSpans(emotes, -actionPrefixRunes, utf8.RuneCountInString(msgText))
	}
	var mentions []string
	seenMentions := make(map[string]struct{})
	addMention := func(u string) {
		u = strings.TrimPrefix(strings.TrimSpace(u), "@")
		if u == "" {
			return
		}
		lower := strings.ToLower(u)
		if _, exists := seenMentions[lower]; !exists {
			seenMentions[lower] = struct{}{}
			mentions = append(mentions, u)
		}
	}
	for _, m := range fragMentions {
		addMention(m)
	}
	for _, m := range chat.ExtractMentions(msgText) {
		addMention(m)
	}

	var isReply bool
	var replyToUser string
	var replyToText string
	if me.Reply != nil && (me.Reply.ParentMessageID != "" || me.Reply.ParentUserLogin != "" || me.Reply.ParentUserName != "") {
		isReply = true
		replyToUser = strings.TrimSpace(me.Reply.ParentUserLogin)
		if replyToUser == "" {
			replyToUser = strings.TrimSpace(me.Reply.ParentUserName)
		}
		replyToText = strings.TrimSpace(me.Reply.ParentMessageBody)
	}

	kind := chat.EventKindMessage
	var amount float64
	var unitAmount float64
	var currency string
	var count int
	var rewardTitle string
	rewardID := strings.TrimSpace(me.ChannelPointsCustomRewardID)

	if me.Cheer != nil && me.Cheer.Bits > 0 {
		kind = chat.EventKindCheer
		amount = float64(me.Cheer.Bits)
		unitAmount = 1
		count = me.Cheer.Bits
		currency = "bits"
	} else {
		switch strings.ToLower(strings.TrimSpace(me.MessageType)) {
		case "channel_points_highlighted":
			if opts.skipChatHighlighted {
				return nil, nil
			}
			kind = chat.EventKindRedemption
			rewardTitle = "Highlight My Message"
		case "power_ups_gigantified_emote":
			if opts.skipChatPowerUp {
				return nil, nil
			}
			kind = chat.EventKindRedemption
			rewardTitle = "Gigantified Emote"
		case "power_ups_message_effect":
			if opts.skipChatPowerUp {
				return nil, nil
			}
			kind = chat.EventKindRedemption
			rewardTitle = "Message Effects"
		}
	}

	id := strings.TrimSpace(me.MessageID)
	if id == "" {
		id = msgID
	}
	if id == "" {
		id = fmt.Sprintf("twitch-msg-%s-%d", userLogin, time.Now().UnixNano())
	}

	return &chat.Event{
		ID:          id,
		Platform:    "twitch",
		Channel:     ch,
		Kind:        kind,
		Timestamp:   time.Now(),
		UserID:      strings.TrimSpace(me.ChatterUserID),
		UserName:    userLogin,
		DisplayName: displayName,
		UserColor:   chat.NormalizeHexColor(me.Color),
		Roles:       roles,
		IsBotSignal: isBotSignal,
		IsAction:    isAction,
		IsReply:     isReply,
		ReplyToUser: replyToUser,
		ReplyToText: replyToText,
		Mentions:    mentions,
		Text:        msgText,
		EmoteSpans:  emotes,
		Amount:      amount,
		UnitAmount:  unitAmount,
		Currency:    currency,
		Count:       count,
		RewardID:    rewardID,
		RewardTitle: rewardTitle,
	}, nil
}

func parseChatNotificationEvent(msgID string, eventRaw json.RawMessage, fallbackChannel string, catalog *CheermoteCatalog, giftTracker *communityGiftTracker) (*chat.Event, error) {
	var ce eventSubChatNotificationEvent
	if err := json.Unmarshal(eventRaw, &ce); err != nil {
		return nil, fmt.Errorf("unmarshal channel.chat.notification event: %w", err)
	}

	noticeType := strings.ToLower(strings.TrimSpace(ce.NoticeType))
	noticeType = strings.TrimPrefix(noticeType, "shared_chat_")

	ch := cleanChannelName(ce.BroadcasterUserLogin)
	if ch == "" {
		ch = fallbackChannel
	}

	userLogin := strings.ToLower(strings.TrimSpace(ce.ChatterUserLogin))
	displayName := strings.TrimSpace(ce.ChatterUserName)
	userID := strings.TrimSpace(ce.ChatterUserID)
	if ce.ChatterIsAnonymous && userLogin == "" {
		userLogin = "anonymous"
		displayName = "Anonymous"
	}
	if displayName == "" {
		displayName = userLogin
	}

	var roles []string
	var isBotSignal bool
	for _, b := range ce.Badges {
		switch b.SetID {
		case "broadcaster":
			roles = append(roles, "broadcaster")
		case "moderator":
			roles = append(roles, "mod")
		case "vip":
			roles = append(roles, "vip")
		case "subscriber", "founder":
			roles = append(roles, "subscriber")
		case "bot-badge":
			isBotSignal = true
		}
	}

	trimmedText, emotes := parseTrimmedEventSubMessage(ce.Message.Text, ce.Message.Fragments, catalog)

	var (
		kind        chat.EventKind
		text        = trimmedText
		months      int
		count       int
		amount      float64
		currency    string
		subTier     string
		recipient   string
		itemName    string
		rewardTitle string
	)

	switch noticeType {
	case "watch_streak":
		kind = chat.EventKindWatchStreak
		count = 1
		if ce.WatchStreak != nil {
			if ce.WatchStreak.StreakCount > 0 {
				count = ce.WatchStreak.StreakCount
			}
			if ce.WatchStreak.ChannelPointsAwarded > 0 {
				amount = float64(ce.WatchStreak.ChannelPointsAwarded)
				currency = "points"
			}
		}
	case "sub":
		kind = chat.EventKindSub
		months = 1
		count = 1
		if ce.Sub != nil {
			if ce.Sub.IsPrime {
				subTier = "Prime"
			} else {
				subTier = formatTwitchSubPlan(ce.Sub.SubTier)
			}
		}
	case "resub":
		kind = chat.EventKindResub
		months = 1
		count = 1
		if ce.Resub != nil {
			if ce.Resub.CumulativeMonths > 0 {
				months = ce.Resub.CumulativeMonths
			}
			if ce.Resub.IsPrime {
				subTier = "Prime"
			} else {
				subTier = formatTwitchSubPlan(ce.Resub.SubTier)
			}
		}
	case "sub_gift":
		count = 1
		var communityGiftID string
		var recipientID, recipientLogin, recipientDisplay string
		if ce.SubGift != nil {
			communityGiftID = strings.TrimSpace(ce.SubGift.CommunityGiftID)
			recipientID = strings.TrimSpace(ce.SubGift.RecipientUserID)
			recipientLogin = strings.ToLower(strings.TrimSpace(ce.SubGift.RecipientUserLogin))
			recipientDisplay = strings.TrimSpace(ce.SubGift.RecipientUserName)
			if recipientDisplay == "" {
				recipientDisplay = recipientLogin
			}
			if recipientLogin == "" {
				recipientLogin = strings.ToLower(recipientDisplay)
			}
			subTier = formatTwitchSubPlan(ce.SubGift.SubTier)
		}
		gifterKey := giftTrackerKey(userID, userLogin, ce.ChatterIsAnonymous)
		isCommunityGift := communityGiftID != ""
		if giftTracker != nil {
			if isCommunityGift {
				giftTracker.Consume(ch, communityGiftID, gifterKey)
			} else {
				isCommunityGift = giftTracker.Consume(ch, "", gifterKey)
			}
		}
		if isCommunityGift {
			kind = chat.EventKindGiftRedemption
			gifterDisplay := displayName
			if gifterDisplay == "" {
				gifterDisplay = userLogin
			}
			recipient = gifterDisplay
			if recipientLogin != "" {
				userID = recipientID
				userLogin = recipientLogin
				displayName = recipientDisplay
				roles = nil
				isBotSignal = false
				ce.Color = ""
			}
			if gifterDisplay != "" {
				text = "Received a gift subscription from " + gifterDisplay
			} else {
				text = "Received a gift subscription"
			}
			emotes = nil
		} else {
			kind = chat.EventKindGiftSub
			recipient = recipientDisplay
			if recipient != "" {
				text = "gifted a subscription to " + recipient
				emotes = nil
			}
		}
	case "community_sub_gift":
		kind = chat.EventKindGiftSub
		count = 1
		var communityGiftID string
		if ce.CommunitySubGift != nil {
			communityGiftID = strings.TrimSpace(ce.CommunitySubGift.ID)
			if ce.CommunitySubGift.Total > 0 {
				count = ce.CommunitySubGift.Total
			}
			subTier = formatTwitchSubPlan(ce.CommunitySubGift.SubTier)
		}
		if giftTracker != nil {
			gifterKey := giftTrackerKey(userID, userLogin, ce.ChatterIsAnonymous)
			giftTracker.Record(ch, communityGiftID, gifterKey, count)
		}
		if count == 1 {
			text = "gifted 1 community subscription!"
		} else {
			text = fmt.Sprintf("gifted %d community subscriptions!", count)
		}
		emotes = nil
	case "prime_paid_upgrade":
		kind = chat.EventKindSubUpgrade
		count = 1
		if ce.PrimePaidUpgrade != nil {
			subTier = formatTwitchSubPlan(ce.PrimePaidUpgrade.SubTier)
		}
		if subTier != "" {
			itemName = "Upgraded from a Prime subscription to " + subTier
		} else {
			itemName = "Upgraded from a Prime subscription"
		}
	case "gift_paid_upgrade":
		kind = chat.EventKindSubUpgrade
		count = 1
		if ce.GiftPaidUpgrade != nil && !ce.GiftPaidUpgrade.GifterIsAnonymous {
			recipient = strings.TrimSpace(ce.GiftPaidUpgrade.GifterUserName)
			if recipient == "" {
				recipient = strings.TrimSpace(ce.GiftPaidUpgrade.GifterUserLogin)
			}
		}
		if recipient != "" {
			itemName = "Upgraded a gift subscription from " + recipient
		} else {
			itemName = "Upgraded a gift subscription"
		}
	case "pay_it_forward":
		kind = chat.EventKindSubUpgrade
		count = 1
		if ce.PayItForward != nil {
			recipient = strings.TrimSpace(ce.PayItForward.RecipientUserName)
			if recipient == "" {
				recipient = strings.TrimSpace(ce.PayItForward.RecipientUserLogin)
			}
		}
		if recipient != "" {
			itemName = "Paid forward a gift subscription to " + recipient
		} else {
			itemName = "Paid forward a gift subscription to the community"
		}
	case "raid":
		kind = chat.EventKindRaid
		if ce.Raid != nil {
			if ce.Raid.UserLogin != "" {
				userLogin = strings.ToLower(strings.TrimSpace(ce.Raid.UserLogin))
			}
			if ce.Raid.UserName != "" {
				displayName = strings.TrimSpace(ce.Raid.UserName)
			}
			if ce.Raid.UserID != "" {
				userID = strings.TrimSpace(ce.Raid.UserID)
			}
			count = ce.Raid.ViewerCount
		}
		text = fmt.Sprintf("raided with %d viewers!", count)
		emotes = nil
	case "bits_badge_tier":
		kind = chat.EventKindBitsBadgeTier
		if ce.BitsBadgeTier != nil {
			count = ce.BitsBadgeTier.Tier
			amount = float64(ce.BitsBadgeTier.Tier)
		}
		currency = "bits"
	case "announcement":
		kind = chat.EventKindAnnouncement
	case "charity_donation":
		kind = chat.EventKindCharityDonation
		if ce.CharityDonation != nil {
			rewardTitle = strings.TrimSpace(ce.CharityDonation.CharityName)
			itemName = rewardTitle
			val := float64(ce.CharityDonation.Amount.Value)
			for range ce.CharityDonation.Amount.DecimalPlaces {
				val /= 10
			}
			amount = val
			currency = strings.ToUpper(strings.TrimSpace(ce.CharityDonation.Amount.Currency))
			if currency == "" {
				currency = "USD"
			}
		}
	default:
		return nil, nil
	}

	if userLogin == "" {
		return nil, nil
	}

	id := strings.TrimSpace(ce.MessageID)
	if id == "" {
		id = msgID
	}
	if id == "" {
		id = fmt.Sprintf("twitch-notif-%s-%s-%d", noticeType, userLogin, time.Now().UnixNano())
	}

	return &chat.Event{
		ID:          id,
		Platform:    "twitch",
		Channel:     ch,
		Kind:        kind,
		Timestamp:   time.Now(),
		UserID:      userID,
		UserName:    userLogin,
		DisplayName: displayName,
		UserColor:   chat.NormalizeHexColor(ce.Color),
		Roles:       roles,
		IsBotSignal: isBotSignal,
		Text:        text,
		EmoteSpans:  emotes,
		Amount:      amount,
		Currency:    currency,
		ItemName:    itemName,
		RewardTitle: rewardTitle,
		SubTier:     subTier,
		Recipient:   recipient,
		Months:      months,
		Count:       count,
	}, nil
}

func (c *Connector) startEventSubLocked() {
	c.stopEventSubLocked()

	if !c.running || c.channel == "" || c.oauth == nil || !c.oauth.HasToken() {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	c.eventSubCancel = cancel
	ch := c.channel

	go c.runEventSubLoop(ctx, ch)
}

func (c *Connector) stopEventSubLocked() {
	if c.eventSubCancel != nil {
		c.eventSubCancel()
		c.eventSubCancel = nil
	}
	if c.eventSubConn != nil {
		_ = c.eventSubConn.Close()
		c.eventSubConn = nil
	}
}

// CheckUserFollowing checks whether a Twitch user follows the currently configured channel,
// caching the result per user for 30 minutes (DefaultFollowerCacheTTL).
func (c *Connector) CheckUserFollowing(ctx context.Context, userID string, userLogin string) (bool, error) {
	cleanID := strings.TrimSpace(userID)
	cleanLogin := strings.ToLower(strings.TrimSpace(userLogin))
	if cleanID == "" && cleanLogin == "" {
		return false, nil
	}

	c.mu.Lock()
	channel := c.channel
	ttl := c.followerCacheTTL
	if ttl <= 0 {
		ttl = DefaultFollowerCacheTTL
	}
	if cleanID != "" {
		if entry, ok := c.followerCache["id:"+cleanID]; ok && time.Since(entry.checkedAt) < ttl {
			c.mu.Unlock()
			return entry.following, nil
		}
	}
	if cleanLogin != "" {
		if entry, ok := c.followerCache["login:"+cleanLogin]; ok && time.Since(entry.checkedAt) < ttl {
			c.mu.Unlock()
			return entry.following, nil
		}
	}
	customFn := c.checkFollowerFn
	oauth := c.oauth
	httpClient := c.httpClient
	helixBase := strings.TrimRight(c.helixBaseURL, "/")
	broadcasterID := c.broadcasterID
	c.mu.Unlock()

	if channel == "" {
		return false, nil
	}
	if cleanLogin != "" && strings.EqualFold(cleanLogin, channel) {
		return true, nil
	}

	var following bool
	if customFn != nil {
		var err error
		following, err = customFn(ctx, channel, cleanID, cleanLogin)
		if err != nil {
			return false, err
		}
	} else {
		if oauth == nil || !oauth.HasToken() {
			return false, nil
		}
		token, err := oauth.GetValidAccessToken(ctx)
		if err != nil || token == "" {
			return false, err
		}
		if httpClient == nil {
			httpClient = &http.Client{Timeout: 10 * time.Second}
		}
		if helixBase == "" {
			helixBase = DefaultHelixBaseURL
		}
		clientID := DefaultTwitchPublicClientID
		if oauth.ClientID() != "" {
			clientID = oauth.ClientID()
		}

		if broadcasterID == "" {
			_, resolvedBroadcasterID, resErr := c.resolveEventSubUserIDs(ctx, token, channel)
			if resErr != nil || resolvedBroadcasterID == "" {
				return false, resErr
			}
			broadcasterID = resolvedBroadcasterID
			c.mu.Lock()
			if c.channel == channel {
				c.broadcasterID = broadcasterID
			}
			c.mu.Unlock()
		}

		if cleanID == "" && cleanLogin != "" {
			uURL := fmt.Sprintf("%s/users?login=%s", helixBase, url.QueryEscape(cleanLogin))
			if req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, uURL, nil); reqErr == nil {
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Client-Id", clientID)
				if resp, doErr := httpClient.Do(req); doErr == nil {
					var uResp struct {
						Data []struct {
							ID string `json:"id"`
						} `json:"data"`
					}
					_ = json.NewDecoder(resp.Body).Decode(&uResp)
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK && len(uResp.Data) > 0 {
						cleanID = strings.TrimSpace(uResp.Data[0].ID)
					}
				}
			}
		}
		if cleanID == "" {
			return false, nil
		}

		reqURL := fmt.Sprintf("%s/channels/followers?broadcaster_id=%s&user_id=%s",
			helixBase, url.QueryEscape(broadcasterID), url.QueryEscape(cleanID))
		resp, _, err := doHelixRequestWithRetry(ctx, httpClient, oauth, token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Client-Id", clientID)
			return req, nil
		})
		if err != nil {
			return false, err
		}
		var page struct {
			Data []struct {
				UserID string `json:"user_id"`
			} `json:"data"`
		}
		decErr := json.NewDecoder(resp.Body).Decode(&page)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false, fmt.Errorf("helix /channels/followers status %d", resp.StatusCode)
		}
		if decErr != nil {
			return false, decErr
		}
		following = len(page.Data) > 0
	}

	c.mu.Lock()
	if c.followerCache == nil {
		c.followerCache = make(map[string]followerCacheEntry)
	}
	entry := followerCacheEntry{
		following: following,
		checkedAt: time.Now(),
	}
	if cleanID != "" {
		c.followerCache["id:"+cleanID] = entry
	}
	if cleanLogin != "" {
		c.followerCache["login:"+cleanLogin] = entry
	}
	c.mu.Unlock()

	return following, nil
}

func (c *Connector) runEventSubLoop(ctx context.Context, channel string) {
	backoff := 2 * time.Second
	const maxBackoff = 30 * time.Second

	wsURL := c.eventSubWSURL
	if wsURL == "" {
		wsURL = DefaultEventSubWSURL
	}

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		reconnectURL, err := c.connectAndStreamEventSub(ctx, wsURL, channel)
		if ctx.Err() != nil {
			return
		}

		if reconnectURL != "" {
			wsURL = reconnectURL
			backoff = 2 * time.Second
			continue
		}

		wsURL = c.eventSubWSURL
		if wsURL == "" {
			wsURL = DefaultEventSubWSURL
		}

		if err != nil {
			log.Printf("[Twitch EventSub] Disconnected for #%s: %v (retrying in %v)", channel, err, backoff)
		}
		if c.oauth == nil || !c.oauth.HasToken() {
			log.Printf("[Twitch EventSub] OAuth token no longer available; stopping EventSub loop for #%s", channel)
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}

		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (c *Connector) connectAndStreamEventSub(ctx context.Context, wsURL string, channel string) (string, error) {
	if c.oauth == nil {
		return "", errors.New("oauth manager not configured")
	}

	token, err := c.oauth.GetValidAccessToken(ctx)
	if err != nil {
		return "", fmt.Errorf("get valid access token: %w", err)
	}

	moderatorID, broadcasterID, err := c.resolveEventSubUserIDs(ctx, token, channel)
	if err != nil {
		return "", fmt.Errorf("resolve user IDs: %w", err)
	}
	go c.fetchCheermotes(ctx, token, broadcasterID)

	wsCfg, err := websocket.NewConfig(wsURL, "https://www.twitch.tv")
	if err != nil {
		return "", fmt.Errorf("eventsub websocket config: %w", err)
	}
	conn, err := websocket.DialConfig(wsCfg)
	if err != nil {
		return "", fmt.Errorf("dial eventsub websocket: %w", err)
	}

	c.mu.Lock()
	if ctx.Err() != nil {
		c.mu.Unlock()
		_ = conn.Close()
		return "", ctx.Err()
	}
	c.eventSubConn = conn
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		if c.eventSubConn == conn {
			c.eventSubConn = nil
		}
		c.mu.Unlock()
		_ = conn.Close()
	}()

	subscribed := false
	var bitsUseSubscribed bool
	var autoRedemptionSubscribed bool
	var readTimeout time.Duration

	c.mu.Lock()
	keepaliveGrace := c.eventSubKeepaliveGrace
	c.mu.Unlock()
	if keepaliveGrace <= 0 {
		keepaliveGrace = defaultEventSubKeepaliveGrace
	}

	subscribeWithRetry := func(sessionID, subType, version string, cond map[string]string) error {
		subErr := c.createEventSubSubscription(ctx, token, sessionID, subType, version, cond)
		if errors.Is(subErr, errEventSubUnauthorized) && c.oauth != nil {
			if newTok, refErr := c.oauth.HandleUnauthorizedToken(ctx, token); refErr == nil && newTok != "" {
				token = newTok
				subErr = c.createEventSubSubscription(ctx, token, sessionID, subType, version, cond)
			}
		}
		return subErr
	}

	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		default:
		}

		if readTimeout > 0 {
			_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		}

		var rawMsg []byte
		if err := websocket.Message.Receive(conn, &rawMsg); err != nil {
			return "", err
		}

		var env eventSubEnvelope
		if err := json.Unmarshal(rawMsg, &env); err != nil {
			continue
		}

		switch env.Metadata.MessageType {
		case "session_welcome":
			var welcome eventSubWelcomePayload
			if err := json.Unmarshal(env.Payload, &welcome); err != nil || welcome.Session.ID == "" {
				continue
			}
			if welcome.Session.KeepaliveTimeoutSeconds > 0 {
				readTimeout = time.Duration(welcome.Session.KeepaliveTimeoutSeconds)*time.Second + keepaliveGrace
			}
			if !subscribed {
				subscribed = true
				sessionID := welcome.Session.ID

				c.mu.Lock()
				if c.running && c.channel == channel {
					if c.isLive {
						c.updateStatusLocked(StatusConnected, "#"+channel)
					} else {
						c.updateStatusLocked(StatusWaitingForStream, "#"+channel)
					}
				}
				c.mu.Unlock()

				// Create EventSub subscriptions for chat, moderation, follow, and channel point redemptions
				if err := subscribeWithRetry(sessionID, "channel.chat.message", "1", map[string]string{
					"broadcaster_user_id": broadcasterID,
					"user_id":             moderatorID,
				}); err != nil {
					log.Printf("[Twitch EventSub] Failed to subscribe to channel.chat.message for #%s: %v", channel, err)
					if errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				} else {
					log.Printf("[Twitch EventSub] Subscribed to channel.chat.message for #%s", channel)
				}

				for _, sub := range []struct {
					subType string
					cond    map[string]string
				}{
					{"channel.chat.message_delete", map[string]string{"broadcaster_user_id": broadcasterID, "user_id": moderatorID}},
					{"channel.chat.clear_user_messages", map[string]string{"broadcaster_user_id": broadcasterID, "user_id": moderatorID}},
					{"channel.chat.clear", map[string]string{"broadcaster_user_id": broadcasterID, "user_id": moderatorID}},
				} {
					if err := subscribeWithRetry(sessionID, sub.subType, "1", sub.cond); err != nil && errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				}

				if err := subscribeWithRetry(sessionID, "channel.follow", "2", map[string]string{
					"broadcaster_user_id": broadcasterID,
					"moderator_user_id":   moderatorID,
				}); err != nil {
					log.Printf("[Twitch EventSub] Failed to subscribe to channel.follow for #%s: %v", channel, err)
					if errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				} else {
					log.Printf("[Twitch EventSub] Subscribed to channel.follow for #%s", channel)
				}

				if err := subscribeWithRetry(sessionID, "channel.channel_points_custom_reward_redemption.add", "1", map[string]string{
					"broadcaster_user_id": broadcasterID,
				}); err != nil {
					log.Printf("[Twitch EventSub] Failed to subscribe to channel point redemptions for #%s: %v", channel, err)
					if errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				} else {
					log.Printf("[Twitch EventSub] Subscribed to channel point redemptions for #%s", channel)
				}

				if err := subscribeWithRetry(sessionID, "channel.channel_points_automatic_reward_redemption.add", "2", map[string]string{
					"broadcaster_user_id": broadcasterID,
				}); err != nil {
					log.Printf("[Twitch EventSub] Failed to subscribe to automatic reward redemptions for #%s: %v", channel, err)
					if errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				} else {
					autoRedemptionSubscribed = true
					log.Printf("[Twitch EventSub] Subscribed to automatic reward redemptions for #%s", channel)
				}

				if err := subscribeWithRetry(sessionID, "channel.bits.use", "1", map[string]string{
					"broadcaster_user_id": broadcasterID,
				}); err != nil {
					log.Printf("[Twitch EventSub] Failed to subscribe to channel.bits.use for #%s: %v", channel, err)
					if errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				} else {
					bitsUseSubscribed = true
					log.Printf("[Twitch EventSub] Subscribed to channel.bits.use for #%s", channel)
				}

				if err := subscribeWithRetry(sessionID, "channel.chat.notification", "1", map[string]string{
					"broadcaster_user_id": broadcasterID,
					"user_id":             moderatorID,
				}); err != nil {
					log.Printf("[Twitch EventSub] Failed to subscribe to channel.chat.notification for #%s: %v", channel, err)
					if errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				} else {
					log.Printf("[Twitch EventSub] Subscribed to channel.chat.notification for #%s", channel)
				}

				if err := subscribeWithRetry(sessionID, "automod.message.hold", "2", map[string]string{
					"broadcaster_user_id": broadcasterID,
					"moderator_user_id":   moderatorID,
				}); err != nil {
					log.Printf("[Twitch EventSub] Failed to subscribe to automod.message.hold for #%s: %v", channel, err)
					if errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				} else {
					log.Printf("[Twitch EventSub] Subscribed to automod.message.hold for #%s", channel)
				}

				if err := subscribeWithRetry(sessionID, "automod.message.update", "2", map[string]string{
					"broadcaster_user_id": broadcasterID,
					"moderator_user_id":   moderatorID,
				}); err != nil {
					log.Printf("[Twitch EventSub] Failed to subscribe to automod.message.update for #%s: %v", channel, err)
					if errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				} else {
					log.Printf("[Twitch EventSub] Subscribed to automod.message.update for #%s", channel)
				}

				for _, subType := range []string{"stream.online", "stream.offline"} {
					if err := subscribeWithRetry(sessionID, subType, "1", map[string]string{
						"broadcaster_user_id": broadcasterID,
					}); err != nil && errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				}

				if err := subscribeWithRetry(sessionID, "channel.raid", "1", map[string]string{
					"from_broadcaster_user_id": broadcasterID,
				}); err != nil {
					log.Printf("[Twitch EventSub] Failed to subscribe to channel.raid (outgoing) for #%s: %v", channel, err)
					if errors.Is(err, errEventSubUnauthorized) {
						return "", err
					}
				} else {
					log.Printf("[Twitch EventSub] Subscribed to channel.raid (outgoing) for #%s", channel)
				}
			}

		case "session_reconnect":
			var rec eventSubWelcomePayload
			if err := json.Unmarshal(env.Payload, &rec); err == nil && rec.Session.ReconnectURL != "" {
				return rec.Session.ReconnectURL, nil
			}

		case "revocation":
			var rev struct {
				Subscription struct {
					ID     string `json:"id"`
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"subscription"`
			}
			if err := json.Unmarshal(env.Payload, &rev); err == nil {
				log.Printf("[Twitch EventSub] Subscription revoked: type=%s status=%s", rev.Subscription.Type, rev.Subscription.Status)
				if strings.EqualFold(strings.TrimSpace(rev.Subscription.Status), "authorization_revoked") {
					if c.oauth != nil {
						_, _ = c.oauth.HandleUnauthorizedToken(ctx, token)
					}
					return "", fmt.Errorf("eventsub subscription authorization_revoked (%s)", rev.Subscription.Type)
				}
			}

		case "notification":
			var notif eventSubNotificationPayload
			if err := json.Unmarshal(env.Payload, &notif); err != nil {
				continue
			}
			subType := notif.Subscription.Type
			if subType == "" {
				subType = env.Metadata.SubscriptionType
			}
			var metaTS time.Time
			if ts, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(env.Metadata.MessageTimestamp)); parseErr == nil && !ts.IsZero() {
				metaTS = ts.UTC()
			}
			switch subType {
			case "stream.online":
				c.setStreamLive(true)
				continue
			case "stream.offline":
				c.setStreamLive(false)
				continue
			case "automod.message.hold", "automod.message.update":
				holdEv, holdErr := ParseAutoModEvent(subType, notif.Event, channel)
				if holdErr != nil {
					log.Printf("[Twitch EventSub] Error parsing %s notification: %v", subType, holdErr)
					continue
				}
				if holdEv != nil {
					c.emitAutoModHold(holdEv)
				}
				continue
			case "channel.chat.message_delete", "channel.chat.clear_user_messages", "channel.chat.clear":
				modEv, modErr := ParseEventSubModeration(subType, notif.Event, channel)
				if modErr == nil && modEv != nil && c.onModeration != nil {
					if !metaTS.IsZero() {
						modEv.Timestamp = metaTS
					}
					c.onModeration(modEv)
				}
				continue
			}
			ev, err := parseEventSubNotificationWithOptions(subType, env.Metadata.MessageID, notif.Event, channel, c.cheermoteCatalog(), eventSubParseOptions{
				skipChatHighlighted:       autoRedemptionSubscribed,
				skipChatPowerUp:           bitsUseSubscribed,
				skipAutoRedemptionPowerUp: bitsUseSubscribed,
				giftTracker:               c.giftTracker,
			})
			if err != nil {
				log.Printf("[Twitch EventSub] Error parsing %s notification: %v", subType, err)
				continue
			}
			if ev != nil {
				if !metaTS.IsZero() {
					ev.Timestamp = metaTS
				}
				if ev.Kind == chat.EventKindFollow {
					c.MarkUserFollowing(ev.UserID, ev.UserName)
				}
				c.emitEvent(ev)
			}
		}
	}
}

func (c *Connector) startLivePollLocked(channel string) {
	c.stopLivePollLocked()
	if !c.running || channel == "" {
		return
	}

	interval := c.livePollInterval
	if interval <= 0 {
		interval = DefaultLivePollInterval
	}

	ctx, cancel := context.WithCancel(context.Background())
	c.livePollCancel = cancel

	go func(ch string, pollEvery time.Duration) {
		if live, err := c.checkChannelLive(ctx, ch); err == nil && ctx.Err() == nil {
			c.setStreamLive(live)
		}
		ticker := time.NewTicker(pollEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if live, err := c.checkChannelLive(ctx, ch); err == nil && ctx.Err() == nil {
					c.setStreamLive(live)
				}
			}
		}
	}(channel, interval)
}

func (c *Connector) stopLivePollLocked() {
	if c.livePollCancel != nil {
		c.livePollCancel()
		c.livePollCancel = nil
	}
}

func (c *Connector) checkChannelLive(ctx context.Context, channel string) (bool, error) {
	c.mu.Lock()
	customFn := c.checkLiveFn
	httpClient := c.httpClient
	helixBase := strings.TrimRight(c.helixBaseURL, "/")
	gqlURL := c.gqlURL
	oauth := c.oauth
	c.mu.Unlock()

	if customFn != nil {
		return customFn(ctx, channel)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	if helixBase == "" {
		helixBase = DefaultHelixBaseURL
	}
	if gqlURL == "" {
		gqlURL = DefaultTwitchGQLURL
	}

	// 1. When OAuth is connected, exclusively use Helix /streams?user_login=<channel> (no GQL fallback)
	if oauth != nil && oauth.HasToken() {
		token, err := oauth.GetValidAccessToken(ctx)
		if err != nil || token == "" {
			return false, err
		}
		streamsURL := fmt.Sprintf("%s/streams?user_login=%s", helixBase, url.QueryEscape(channel))
		resp, _, doErr := doHelixRequestWithRetry(ctx, httpClient, oauth, token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, streamsURL, nil)
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Client-Id", oauth.ClientID())
			return req, nil
		})
		if doErr != nil {
			return false, doErr
		}
		var sResp struct {
			Data []struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			} `json:"data"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&sResp)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			return false, errors.New("helix /streams HTTP 401 unauthorized")
		}
		if resp.StatusCode != http.StatusOK {
			return false, fmt.Errorf("helix /streams status %d", resp.StatusCode)
		}
		isLive := len(sResp.Data) > 0 && (strings.EqualFold(sResp.Data[0].Type, "live") || sResp.Data[0].ID != "")
		return isLive, nil
	}

	// 2. Zero-auth fallback via Twitch public GQL UseLive query
	gqlBody := map[string]any{
		"query":     `query($login:String!){user(login:$login){stream{id}}}`,
		"variables": map[string]string{"login": channel},
	}
	rawBody, err := json.Marshal(gqlBody)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gqlURL, bytes.NewReader(rawBody))
	if err != nil {
		return false, err
	}
	req.Header.Set("Client-ID", DefaultTwitchPublicClientID)
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("twitch gql status %d", resp.StatusCode)
	}

	var gqlResp struct {
		Data struct {
			User *struct {
				Stream *struct {
					ID string `json:"id"`
				} `json:"stream"`
			} `json:"user"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&gqlResp); err != nil {
		return false, err
	}
	if gqlResp.Data.User == nil || gqlResp.Data.User.Stream == nil {
		return false, nil
	}
	return strings.TrimSpace(gqlResp.Data.User.Stream.ID) != "", nil
}

func (c *Connector) resolveEventSubUserIDs(ctx context.Context, token string, channelLogin string) (moderatorID string, broadcasterID string, err error) {
	httpClient := c.httpClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	helixBase := strings.TrimRight(c.helixBaseURL, "/")
	if helixBase == "" {
		helixBase = DefaultHelixBaseURL
	}
	validateURL := c.oauthValidateURL
	if validateURL == "" {
		validateURL = DefaultOAuthValidateURL
	}
	clientID := c.oauth.ClientID()

	// 0. Check cached user identity in OAuthManager
	if storedUID, storedLogin, _ := c.oauth.StoredUser(); storedUID != "" {
		moderatorID = storedUID
		if strings.EqualFold(storedLogin, channelLogin) {
			broadcasterID = storedUID
		}
	}

	// 1. Validate OAuth token to obtain authenticated user_id (moderator_user_id) if not cached
	if moderatorID == "" {
		doValidate := func(tok string) (*http.Response, error) {
			valReq, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, validateURL, nil)
			if reqErr != nil {
				return nil, reqErr
			}
			valReq.Header.Set("Authorization", "OAuth "+tok)
			return httpClient.Do(valReq)
		}
		if resp, doErr := doValidate(token); doErr == nil {
			if resp.StatusCode == http.StatusUnauthorized && c.oauth != nil {
				_ = resp.Body.Close()
				newTok, refErr := c.oauth.HandleUnauthorizedToken(ctx, token)
				if refErr != nil || newTok == "" {
					return "", "", errors.New("twitch oauth validate HTTP 401 unauthorized")
				}
				token = newTok
				resp, doErr = doValidate(token)
			}
			if doErr == nil && resp != nil {
				var valData struct {
					UserID string `json:"user_id"`
					Login  string `json:"login"`
				}
				_ = json.NewDecoder(resp.Body).Decode(&valData)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusUnauthorized {
					return "", "", errors.New("twitch oauth validate HTTP 401 unauthorized")
				}
				if resp.StatusCode == http.StatusOK && valData.UserID != "" {
					moderatorID = valData.UserID
					if c.oauth.store != nil {
						_ = c.oauth.store.Set(c.oauth.key("user_id"), valData.UserID)
						if valData.Login != "" {
							_ = c.oauth.store.Set(c.oauth.key("user_login"), strings.ToLower(valData.Login))
						}
					}
					if strings.EqualFold(valData.Login, channelLogin) {
						broadcasterID = valData.UserID
					}
				}
			}
		}
	}

	// 2. If broadcasterID (or moderatorID) is still unknown, query Helix /users
	if broadcasterID == "" {
		uURL := fmt.Sprintf("%s/users?login=%s", helixBase, url.QueryEscape(channelLogin))
		resp, _, doErr := doHelixRequestWithRetry(ctx, httpClient, c.oauth, token, func(tok string) (*http.Request, error) {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, uURL, nil)
			if reqErr != nil {
				return nil, reqErr
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Client-Id", clientID)
			return req, nil
		})
		if doErr != nil {
			return "", "", doErr
		}
		var usersResp struct {
			Data []struct {
				ID    string `json:"id"`
				Login string `json:"login"`
			} `json:"data"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&usersResp)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			return "", "", errors.New("helix /users HTTP 401 unauthorized")
		}
		if resp.StatusCode != http.StatusOK || len(usersResp.Data) == 0 {
			return "", "", fmt.Errorf("helix /users lookup failed for %q (status %d)", channelLogin, resp.StatusCode)
		}
		broadcasterID = usersResp.Data[0].ID
	}

	if moderatorID == "" {
		moderatorID = broadcasterID
	}

	return moderatorID, broadcasterID, nil
}

func (c *Connector) createEventSubSubscription(ctx context.Context, token string, sessionID string, subType string, version string, condition map[string]string) error {
	httpClient := c.httpClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	helixBase := strings.TrimRight(c.helixBaseURL, "/")
	if helixBase == "" {
		helixBase = DefaultHelixBaseURL
	}
	clientID := c.oauth.ClientID()

	bodyObj := map[string]any{
		"type":      subType,
		"version":   version,
		"condition": condition,
		"transport": map[string]string{
			"method":     "websocket",
			"session_id": sessionID,
		},
	}
	rawBody, err := json.Marshal(bodyObj)
	if err != nil {
		return err
	}

	subURL := helixBase + "/eventsub/subscriptions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, subURL, bytes.NewReader(rawBody))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Client-Id", clientID)
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("eventsub subscribe %s status %d: %s: %w", subType, resp.StatusCode, strings.TrimSpace(string(respBytes)), errEventSubUnauthorized)
		}
		return fmt.Errorf("eventsub subscribe %s status %d: %s", subType, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	return nil
}
