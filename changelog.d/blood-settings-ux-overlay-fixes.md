### Added
- **Floating Jump-to-Setting Search** (`blood/tc-desktop/settings_search.blood`): Added 70+ ranked search entries across all 12 Settings sections and sub-tabs with section › sub-tab breadcrumbs, click/Enter jump navigation, and Esc dismiss.
- **Native Windows File & Folder Pickers** (`blood/tc-sherpa/`): Added `tc_win_open_file_dialog` (`GetOpenFileNameW`) and `tc_win_pick_folder_dialog` (`SHBrowseForFolderW`) wired to `Browse...` and `Clear` controls on all Settings path inputs (chimes, Event Alert sounds, custom ONNX model directory, backup ZIP/JSON import, custom SQLite DB path, and extra plugin search path).
- **Global Event Alert Templates & Explicit Per-Platform Overrides**: Added `global_notifications` and `notification_overrides` to the Blood config schema and `tc-config/merge.blood`, with a `Global | <enabled platforms>` scope bar in **Text-to-Speech → Event Alerts** and explicit `Override` / `Use Global` controls synced back into `config.json` for Go compatibility.

### Changed
- **Grouped Settings Sidebar & Horizontal Sub-Tabs**: Reorganized Blood's Settings navigation into 12 sections across 4 uppercase eyebrow groups (`GENERAL`, `AUDIO & SPEECH`, `CHAT & RULES`, `INTEGRATIONS`) with a top sub-tab/breadcrumb bar and `Changes save automatically` indicator.
- **Option 2 Platforms / Text-to-Speech / Rules & Safety Layout**:
  - **Platforms** now holds Connections, OAuth, and platform-native switches only, with deep links to **Text-to-Speech**.
  - **Text-to-Speech** owns 6 sub-tabs: `Voice & Mode`, `Platform Voices & Rules`, `Event Alerts`, `Mic Gate`, `Hardware & Models`, and `Voice Blender`.
  - **Rules & Safety** features a `Global | Twitch | YouTube | TikTok | Kick` scope bar on `Chat Rules` with `Reset to Global`.
- **OBS & Overlays Layout**: Split into `Core Overlays`, `Chat Views Display`, and `Stream Deck & API`, placing the interactive **Unified Canvas** stage above the fold and moving `Export Stream Deck .sdPlugin` out of Backups.
- **Unified Translation Provider Chain**: Consolidated duplicate translation provider toggle cards into a single ordered chain with inline expandable `Configure` panels.
- **Disabled-Platform Gating & Tab Ordering**: Hid disabled platforms from the top-left header bar (and its separator when none are enabled), collapsed disabled cards on **Platforms**, hid disabled platforms across TTS, Chat Rules, OBS Overlays color pickers, and Settings Search, and pinned **Settings** as the right-most navigation tab even when plugins add main tabs.
- **Refreshed Docshots**: Regenerated all 37 deterministic Blood screenshots in `blood/docs/screenshots/` targeting each Settings sub-tab.

### Fixed
- **Go-Compatible `unified_layout_json` & `overlay_style_json`**: Fixed `marshal_unified_layout_json` / `parse_unified_layout_json` to emit and decode Go's bare JSON map (with legacy `{"items": ...}` fallback) so saved widget positions are no longer silently reset, and added camelCase `overlay_style_json` round-trip encoding/decoding (with snake_case fallback).
- **Phantom Raw CSS & Stale Style Override**: Removed the non-existent raw `Global Custom Overlay CSS` and `Custom Subtitle Overlay CSS` inputs from Settings, stopped double-injecting stale `overlay_custom_css` after structured styles in `overlay_html.blood`, and auto-generated `overlay_custom_css` on save for Go interop.
- **Settings Deduplication & Cleanup**: Removed the raw `out-####` ID badge from Additional Audio Outputs, removed duplicated `Output Mode` / `Auto-AFK` controls from `Engine Tuning & Model Packs`, removed duplicated hotkeys, redundant Master Volume slider, duplicate OBS Mic Mute Sync / OBS WebSocket cards from **Subtitles**, hallucinated `Live SSRF Netguard URL Validator` and `Plugin SQLite KV Inspector` widgets, and internal developer jargon labels.
