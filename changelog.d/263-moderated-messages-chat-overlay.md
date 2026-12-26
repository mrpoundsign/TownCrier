### Fixed
- Never show AutoMod-held, denied, deleted, or moderation action entries in the OBS Chat Overlay (`/overlay/chat` or Unified `/overlay`), while keeping them visible in the desktop Live Log (#263).
- Immediately remove messages from the live OBS Chat Overlay DOM when denied, deleted, timed out/banned, or when chat is cleared (including unwrapping grouped message cards cleanly), and persist those outcomes so overlay reloads never resurrect moderated messages (#263).

### Added
- Show an **OBS Chat Overlay** badge and green accent bar on the active Live Log preset card in the Logs tab when the OBS Live Chat Overlay is enabled, updating live when the assigned preset changes in Settings.
