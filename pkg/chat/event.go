package chat

import (
	"strings"
	"time"
	"unicode/utf8"
)

// EventKind specifies the normalized classification of an inbound stream event.
type EventKind string

const (
	EventKindMessage         EventKind = "message"
	EventKindFollow          EventKind = "follow"
	EventKindSub             EventKind = "sub"
	EventKindResub           EventKind = "resub"
	EventKindGiftSub         EventKind = "gift_sub"
	EventKindGiftRedemption  EventKind = "gift_redemption"
	EventKindSubUpgrade      EventKind = "sub_upgrade"
	EventKindCheer           EventKind = "cheer"
	EventKindBitsBadgeTier   EventKind = "bits_badge_tier"
	EventKindRaid            EventKind = "raid"
	EventKindOutgoingRaid    EventKind = "outgoing_raid"
	EventKindRedemption      EventKind = "redemption"
	EventKindWatchStreak     EventKind = "watch_streak"
	EventKindSuperChat       EventKind = "super_chat"
	EventKindSuperSticker    EventKind = "super_sticker"
	EventKindGift            EventKind = "gift"
	EventKindCharityDonation EventKind = "charity_donation"
	EventKindAnnouncement    EventKind = "announcement"
	EventKindShare           EventKind = "share"
	EventKindLike            EventKind = "like"
)

// EmoteSpan defines the location and metadata of an emote in a message text.
// Start and End represent rune indices (Start inclusive, End exclusive).
type EmoteSpan struct {
	Start   int    `json:"start"`
	End     int    `json:"end"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	OwnerID string `json:"-"`
	URL     string `json:"url,omitempty"`
	Bits    int    `json:"bits,omitempty"`
	Color   string `json:"color,omitempty"`
}

const twitchEmoteCDNPrefix = "https://static-cdn.jtvnw.net/emoticons/v2/"

// NormalizeTwitchEmoteURL upgrades legacy Twitch /static/ emote CDN URLs to /default/
// so animated emotes return GIFs while static emotes continue returning PNGs.
func NormalizeTwitchEmoteURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(trimmed, twitchEmoteCDNPrefix) {
		return trimmed
	}
	rest := trimmed[len(twitchEmoteCDNPrefix):]
	if idx := strings.Index(rest, "/static/"); idx > 0 {
		return twitchEmoteCDNPrefix + rest[:idx] + "/default/" + rest[idx+len("/static/"):]
	}
	return trimmed
}

// ImageURL returns the direct image URL for this emote on the given platform,
// falling back to deterministic platform CDN URLs when URL is not explicitly set.
func (s EmoteSpan) ImageURL(platform string) string {
	if s.URL != "" {
		return NormalizeTwitchEmoteURL(s.URL)
	}
	if s.ID == "" {
		return ""
	}
	switch platform {
	case "twitch":
		return twitchEmoteCDNPrefix + s.ID + "/default/dark/1.0"
	case "kick":
		return "https://files.kick.com/emotes/" + s.ID + "/fullsize"
	default:
		return ""
	}
}

// Event represents a unified stream chat or notification event across all platforms.
type Event struct {
	ID                string      `json:"id"`
	Platform          string      `json:"platform"`
	Channel           string      `json:"channel,omitempty"`
	StreamID          string      `json:"stream_id,omitempty"`
	StreamTitle       string      `json:"stream_title,omitempty"`
	StreamOrientation string      `json:"stream_orientation,omitempty"`
	Kind              EventKind   `json:"kind"`
	Timestamp     time.Time   `json:"timestamp"`
	UserID        string      `json:"user_id"`
	UserName      string      `json:"user_name"`
	DisplayName   string      `json:"display_name"`
	AvatarURL     string      `json:"avatar_url,omitempty"`
	UserColor     string      `json:"user_color,omitempty"`
	Roles         []string    `json:"roles,omitempty"`
	FanClubLevel  int         `json:"fan_club_level,omitempty"`
	IsBotSignal   bool        `json:"is_bot_signal"`
	IsAction      bool        `json:"is_action,omitempty"`
	IsReply       bool        `json:"is_reply,omitempty"`
	ReplyToUser   string      `json:"reply_to_user,omitempty"`
	ReplyToText   string      `json:"reply_to_text,omitempty"`
	Mentions      []string    `json:"mentions,omitempty"`
	Text           string      `json:"text"`
	EmoteSpans     []EmoteSpan `json:"emote_spans,omitempty"`
	TranslatedText string      `json:"translated_text,omitempty"`
	SourceLang     string      `json:"source_lang,omitempty"`
	Amount         float64     `json:"amount,omitempty"`
	UnitAmount    float64     `json:"unit_amount,omitempty"`
	Currency      string      `json:"currency,omitempty"`
	ItemName      string      `json:"item_name,omitempty"`
	SubTier       string      `json:"sub_tier,omitempty"`
	Recipient     string      `json:"recipient,omitempty"`
	Months        int         `json:"months,omitempty"`
	Count         int         `json:"count,omitempty"`
	RewardID      string      `json:"reward_id,omitempty"`
	RewardTitle   string      `json:"reward_title,omitempty"`
	VoiceOverride string      `json:"voice_override,omitempty"`
	PitchOverride float32     `json:"pitch_override,omitempty"`
	Raw           any         `json:"raw,omitempty"`
}

// StripCTCPAction detects and strips IRC/Twitch CTCP /me framing ("\x01ACTION <text>\x01").
// When detected, it returns the unwrapped body text, isAction=true, and the number of leading
// runes removed so callers can shift rune-indexed EmoteSpans accordingly.
func StripCTCPAction(text string) (cleaned string, isAction bool, prefixRunes int) {
	const prefix = "\x01ACTION "
	if !strings.HasPrefix(text, prefix) {
		return text, false, 0
	}
	body := strings.TrimSuffix(text[len(prefix):], "\x01")
	return body, true, utf8.RuneCountInString(prefix)
}

// ShiftEmoteSpans shifts rune-indexed emote spans by delta (e.g. -prefixRunes after stripping
// a leading prefix) and drops any spans that fall outside [0, maxRunes].
func ShiftEmoteSpans(spans []EmoteSpan, delta int, maxRunes int) []EmoteSpan {
	if len(spans) == 0 || delta == 0 {
		return spans
	}
	out := make([]EmoteSpan, 0, len(spans))
	for _, sp := range spans {
		sp.Start += delta
		sp.End += delta
		if sp.Start < 0 || sp.End <= sp.Start {
			continue
		}
		if maxRunes >= 0 && sp.End > maxRunes {
			continue
		}
		out = append(out, sp)
	}
	return out
}

// IsPaidOrEvent reports whether this event is a high-priority stream event or paid message.
// Paid and stream notification events are never dropped for queue staleness (D30).
func (e *Event) IsPaidOrEvent() bool {
	if e == nil {
		return false
	}
	if e.Kind == EventKindLike {
		return false
	}
	if e.Kind != EventKindMessage {
		return true
	}
	return e.Amount > 0
}

// ModerationAction specifies the type of moderation event detected.
type ModerationAction string

const (
	ModActionDeleteMessage ModerationAction = "delete_message"
	ModActionBanUser       ModerationAction = "ban_user"
	ModActionClearChat     ModerationAction = "clear_chat"
)

// ModerationEvent represents a moderation sync action from Twitch, YouTube, etc.
type ModerationEvent struct {
	Platform        string           `json:"platform"`
	Channel         string           `json:"channel,omitempty"`
	Action          ModerationAction `json:"action"`
	TargetMessageID string           `json:"target_message_id,omitempty"`
	TargetUserID    string           `json:"target_user_id,omitempty"`
	TargetUserName  string           `json:"target_user_name,omitempty"`
	Timestamp       time.Time        `json:"timestamp"`
}

// NormalizeHexColor validates a 6-digit hex color (with or without leading '#') and returns
// canonical lowercase "#rrggbb", or "" if invalid.
func NormalizeHexColor(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "#")
	if len(s) != 6 {
		return ""
	}
	var out [7]byte
	out[0] = '#'
	for i := range 6 {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			out[i+1] = c
		case c >= 'a' && c <= 'f':
			out[i+1] = c
		case c >= 'A' && c <= 'F':
			out[i+1] = c + ('a' - 'A')
		default:
			return ""
		}
	}
	return string(out[:])
}
