### Changed
- Renamed user-facing `Logs` navigation and preset labels in the Blood desktop UI to `Chat Views` (and `Logs & Backups` in Settings to `History & Backups`) while preserving all `config.json`, SQLite, and CLI compatibility keys.
- Redesigned **Chat Views → Live Views** with Go-parity left-accent preset cards, `Open Window` / `Open View` / `Edit` / `Delete` actions, clean scale pills, and the 3-column Workflow Tips & OBS Integration strip.
- Redesigned **Chat Views → Search History** with a compact toolbar, collapsible `> Filters` drawer, page-size cycling (`25` / `50` / `100`), `Matching Totals` pill strip, date separator rows, single-line truncated usernames, inline event/translation pills, and a clean 5-column table.
- Rebuilt the detached `--live-log` pop-out window with Go's zero-chrome `LIVE` monetization summary header, 5-column aligned table with date headers, inline badges, translated text, and optional bottom Send Chat bar.
- Split **Settings → History & Backups** into `Chat History` and `Backups & Recovery` sub-tabs, deduplicated retention TTL sliders, added 3-column storage metric cards (`STORED EVENTS`, `STREAM SESSIONS`, `AVATAR CACHE`), and moved `Mirror OBS Live Chat Overlay Style` into `Chat Feed Display`.

### Fixed
- Removed misplaced event-logging, STT-when-offline, retention, backup/restore, and avatar cache controls from **Chat Views → Search History** (keeping them exclusively in **Settings → History & Backups**).
- Added a `Redact Message` action inside the user moderation modal so logged messages remain redactable without a per-row `Redact` column.
- Fixed standalone `/overlay/chat` being constrained to a 38%-wide `#chatWrap` box instead of filling 100% of the OBS Browser Source viewport, added merged-card consecutive message grouping (`.msg-line` / `.msg-line.cont`), crisp platform SVGs, trailing colons on usernames, right-floated status icons, translation-first display, readable positive-event card contrast, and full monetization totals in `/api/overlay/chat`.
