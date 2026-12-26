### Added
- **Clear Avatar Cache button** in **Settings → Logs & Backups → Storage & Database Maintenance**, clearing cached viewer avatars from disk and memory on demand (#269).
- **Automatic avatar refresh and bounded disk cleanup** in `app.AvatarStore`: persisted normalized source URLs (`meta/<stem>.url`, ignoring volatile signing params like TikTok `x-expires`/`x-signature`), stale-while-revalidate 24h refresh TTL (preserving existing cached avatars on upstream failures), old-extension cleanup on format change (e.g., `.png` → `.jpg`), throttled last-seen tracking, startup + periodic (6h) pruning of inactive viewers (>30 days) and total disk usage (>200 MiB down to 85%), and cleanup of orphaned legacy flat avatar PNGs (#269).

### Changed
- **Unified UI avatar cache** (`internal/ui.AvatarCache`) onto the shared `Session.AvatarStore()` across `MainWindow`, `Dashboard`, `Logs`, `Settings`, and pop-out Live Log windows — eliminating duplicate downloads and flat disk files while keeping circular cropping, monogram fallbacks, and ETag-driven re-cropping in the UI layer (#269).
