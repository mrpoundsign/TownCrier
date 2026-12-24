//! Canonical web profile/channel URL construction ported from `pkg/platform/profile.go`.

/// Returns the canonical web profile/channel URL for a given platform user.
///
/// Returns an empty string if the platform or identity is empty or unsupported.
pub fn profile_url(platform_name: &str, username: &str, user_id: &str) -> String {
    let plat = platform_name.trim().to_ascii_lowercase();
    let user = username.trim();
    let uid = user_id.trim();

    let clean_user = user.strip_prefix('@').unwrap_or(user);

    match plat.as_str() {
        "twitch" => {
            if !clean_user.is_empty() {
                return format!("https://www.twitch.tv/{}", urlencoding::encode(clean_user));
            }
            if !uid.is_empty() {
                return format!("https://www.twitch.tv/{}", urlencoding::encode(uid));
            }
        }
        "kick" => {
            if !clean_user.is_empty() {
                return format!("https://kick.com/{}", urlencoding::encode(clean_user));
            }
            if !uid.is_empty() {
                return format!("https://kick.com/{}", urlencoding::encode(uid));
            }
        }
        "tiktok" => {
            if is_valid_tiktok_handle(clean_user) {
                return format!(
                    "https://www.tiktok.com/@{}",
                    urlencoding::encode(clean_user)
                );
            }
        }
        "youtube" => {
            // Canonical YouTube channel IDs begin with "UC" (typically 24 chars).
            if uid.starts_with("UC") && uid.len() >= 20 {
                return format!(
                    "https://www.youtube.com/channel/{}",
                    urlencoding::encode(uid)
                );
            }
            if !clean_user.is_empty() {
                return format!(
                    "https://www.youtube.com/@{}",
                    urlencoding::encode(clean_user)
                );
            }
            if !uid.is_empty() {
                return format!(
                    "https://www.youtube.com/channel/{}",
                    urlencoding::encode(uid)
                );
            }
        }
        _ => {}
    }

    String::new()
}

/// Reports whether `s` looks like a real TikTok `@handle`
/// (ASCII letters, digits, underscores, or periods, with at least one non-digit).
///
/// Numeric user IDs and free-form display names (spaces/emojis) always 404 at `/@<value>`.
pub(crate) fn is_valid_tiktok_handle(s: &str) -> bool {
    if s.is_empty() {
        return false;
    }
    let mut has_non_digit = false;
    for b in s.bytes() {
        match b {
            b'a'..=b'z' | b'A'..=b'Z' | b'_' | b'.' => has_non_digit = true,
            b'0'..=b'9' => {}
            _ => return false,
        }
    }
    has_non_digit
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Go parity: `pkg/platform/profile_test.go::TestProfileURL`
    #[test]
    fn test_profile_url() {
        let cases = [
            (
                "twitch username",
                "twitch",
                "streamer123",
                "98765",
                "https://www.twitch.tv/streamer123",
            ),
            (
                "twitch with leading @ and uppercase platform",
                "TWITCH",
                "@streamer_two",
                "",
                "https://www.twitch.tv/streamer_two",
            ),
            (
                "twitch fallback to user_id",
                "twitch",
                "",
                "98765",
                "https://www.twitch.tv/98765",
            ),
            (
                "kick username",
                "Kick",
                "gamer_guy",
                "112233",
                "https://kick.com/gamer_guy",
            ),
            (
                "kick fallback to user_id",
                "kick",
                "",
                "112233",
                "https://kick.com/112233",
            ),
            (
                "tiktok username",
                "TikTok",
                "dance_queen",
                "445566",
                "https://www.tiktok.com/@dance_queen",
            ),
            (
                "tiktok with leading @",
                "tiktok",
                "@dance_queen",
                "445566",
                "https://www.tiktok.com/@dance_queen",
            ),
            (
                "tiktok handle with dots underscores and digits",
                "tiktok",
                "user.123_abc",
                "445566",
                "https://www.tiktok.com/@user.123_abc",
            ),
            (
                "tiktok numeric-only username rejected",
                "tiktok",
                "7123456789012345678",
                "7123456789012345678",
                "",
            ),
            (
                "tiktok empty username with numeric userID rejected",
                "tiktok",
                "",
                "445566",
                "",
            ),
            (
                "tiktok display name with spaces rejected",
                "tiktok",
                "Cool Viewer",
                "445566",
                "",
            ),
            (
                "tiktok display name with emojis rejected",
                "tiktok",
                "Sarah \u{2728}",
                "445566",
                "",
            ),
            (
                "youtube with channel ID",
                "YouTube",
                "Igor Creator",
                "UC6391gIzzyKbri_pkMzFcoQ",
                "https://www.youtube.com/channel/UC6391gIzzyKbri_pkMzFcoQ",
            ),
            (
                "youtube handle",
                "youtube",
                "CoolHandle",
                "",
                "https://www.youtube.com/@CoolHandle",
            ),
            (
                "youtube handle with @",
                "youtube",
                "@CoolHandle",
                "",
                "https://www.youtube.com/@CoolHandle",
            ),
            (
                "youtube short non-UC user_id fallback",
                "youtube",
                "",
                "short_id",
                "https://www.youtube.com/channel/short_id",
            ),
            ("unsupported platform", "discord", "chatter", "123", ""),
            ("empty identifiers", "twitch", "", "", ""),
        ];

        for (name, platform, username, user_id, want) in cases {
            let got = profile_url(platform, username, user_id);
            assert_eq!(
                got, want,
                "case {name}: profile_url({platform:?}, {username:?}, {user_id:?}) = {got:?}, want {want:?}"
            );
        }
    }
}
