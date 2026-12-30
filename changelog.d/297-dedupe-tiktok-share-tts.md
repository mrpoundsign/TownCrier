### Added
- **Per-Session TikTok Share TTS Deduplication (#297)**: Deduplicate TikTok `EventKindShare` TTS announcements per viewer within an active session (keyed by platform and `UserID`, with case-insensitive `UserName`/`DisplayName` fallback) so repeat shares from the same viewer are read aloud at most once per stream/session while still recording every share in the Event Log.
