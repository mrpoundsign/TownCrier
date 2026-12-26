### Added
- **Shared Local `AvatarStore` & `/api/overlay/avatar` Serving (#266)**: Added a pure-Go local avatar store (`internal/app/avatar_store.go`) that validates and caches both full-size viewer avatars and reduced `<=96×96` PNG thumbnails on disk (`<cacheDir>/avatars/{full,thumb}`), and upgraded `/api/overlay/avatar` to serve local bytes directly (with `ETag` / `304 Not Modified` and `?size=full|thumb`) across all four platforms (`twitch`, `kick`, `youtube`, `tiktok`).
- **Plugin API `avatar_url` & `live_avatar_url` (`proto/plugin/v1`) (#266)**: Added additive `string avatar_url` (local TownCrier `/api/overlay/avatar?...` URL) and `string live_avatar_url` (raw upstream CDN URL) fields to `StreamEvent` (fields `34`, `35`) and `EventLogEntry` (fields `16`, `17`), wired across live event dispatch and `QueryEventLogs` backfill responses.

### Fixed
- **TikTok Viewer Avatars (#265)**: Bumped `github.com/mrpoundsign/gotiktoklive` to `v0.0.5-tc.6`, which populates `User.ProfilePicture` with a largest-first fallback (`AvatarLarge` → `AvatarJpg` → `AvatarMedium` → `AvatarThumb`) instead of silently dropping avatars whenever `AvatarJpg` is absent.
- **YouTube Gift Sender Avatars (#265)**: Updated `giftMessageViewModel` parsing to support nested `authorAvatar.avatarViewModel.image.sources[]` and `decoratedAvatarViewModel.avatar.avatarViewModel.image.sources[]` payloads and pick the largest-width image source.

### Security
- **Per-Client Encrypted Scoped Overlay Cookies (#267)**: Upgraded `tc_overlay_auth` from a static shared HMAC token to a per-client AES-256-GCM encrypted `HttpOnly; SameSite=Strict` cookie with explicit `overlay` (read-only overlays & read-only `/ws`) and `designer` (overlay style/media/action writes) scopes, rejected cookies on control API endpoints (`/api/panic`, `/api/mode`, `/api/bot/run`, etc.), and stopped built-in overlay HTML/JS assets from appending `?token=` onto sub-requests.
