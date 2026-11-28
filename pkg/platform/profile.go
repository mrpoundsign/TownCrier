package platform

import (
	"net/url"
	"strings"
)

// ProfileURL returns the canonical web profile/channel URL for a given platform user.
// Returns an empty string if the platform or identity is empty or unsupported.
func ProfileURL(platformName, username, userID string) string {
	plat := strings.ToLower(strings.TrimSpace(platformName))
	user := strings.TrimSpace(username)
	uid := strings.TrimSpace(userID)

	cleanUser := strings.TrimPrefix(user, "@")

	switch plat {
	case "twitch":
		if cleanUser != "" {
			return "https://www.twitch.tv/" + url.PathEscape(cleanUser)
		}
		if uid != "" {
			return "https://www.twitch.tv/" + url.PathEscape(uid)
		}
	case "kick":
		if cleanUser != "" {
			return "https://kick.com/" + url.PathEscape(cleanUser)
		}
		if uid != "" {
			return "https://kick.com/" + url.PathEscape(uid)
		}
	case "tiktok":
		if isValidTikTokHandle(cleanUser) {
			return "https://www.tiktok.com/@" + url.PathEscape(cleanUser)
		}
	case "youtube":
		// Canonical YouTube channel IDs begin with "UC" (typically 24 chars).
		if strings.HasPrefix(uid, "UC") && len(uid) >= 20 {
			return "https://www.youtube.com/channel/" + url.PathEscape(uid)
		}
		if cleanUser != "" {
			return "https://www.youtube.com/@" + url.PathEscape(cleanUser)
		}
		if uid != "" {
			return "https://www.youtube.com/channel/" + url.PathEscape(uid)
		}
	}
	return ""
}

// isValidTikTokHandle reports whether s looks like a real TikTok @handle
// (ASCII letters, digits, underscores, or periods, with at least one non-digit).
// Numeric user IDs and free-form display names (spaces/emojis) always 404 at /@<value>.
func isValidTikTokHandle(s string) bool {
	if s == "" {
		return false
	}
	hasNonDigit := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == '.':
			hasNonDigit = true
		case c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return hasNonDigit
}
