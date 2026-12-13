### Changed
- **Main Window Title (`internal/ui`, `internal/app`)**: Simplified the main desktop window title from `TownCrier <version> — Streamer Neural TTS` to `TownCrier`, and updated legacy window focus priority matching for `"TownCrier"`.

### Fixed
- **System Tray Hover Tooltip (`internal/ui`, `cmd/towncrier`, `cmd/towncrier-worker-gui`)**: Set the system tray icon hover tooltip to `TownCrier` (and `TownCrier Worker` in the worker GUI) on both bootstrap and main tray setup so mousing over the minimized tray icon displays the application name.
