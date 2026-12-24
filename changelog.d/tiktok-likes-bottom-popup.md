### Added
- **OBS Chat Overlay — Compact Bottom TikTok Likes Popup**: Added a single-slot transient `#likeTicker` bar pinned below the chat feed (in both `/overlay/chat` and `/overlay`) that updates in place with a light 500ms throttle, accumulates rapid taps from the same viewer, inherits the active overlay theme, and automatically fades out after 5 seconds of inactivity without cluttering chat history.

### Changed
- **TikTok Likes Display Mode Selector**: Replaced the `Show TikTok Likes in Chat Feed (Debounced)` checkbox with a 3-way **TikTok Likes Display** dropdown (`Off`, `Bottom Popup (Compact)`, `Chat Feed Rows (Debounced)`), automatically migrating existing `chat_overlay_show_tiktok_likes_feed: true` configs to `Bottom Popup (Compact)`.
