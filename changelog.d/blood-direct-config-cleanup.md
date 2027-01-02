### Changed
- **Direct Full-State Config Serialization (`blood/tc-config`, `tc-desktop`, `tc-parity`)**: Removed all 13 `go_*_dirty` transition flags so `build_config()` always serializes every section directly from `DesktopState` (while preserving unknown JSON keys and `audio.spatial_audio` from `base`).
- **Config API & Module Cleanup (`blood/tc-config`, `tc-desktop`, `tc-parity`)**: Renamed `blood/tc-desktop/go_config_bridge.blood` to `config_bridge.blood` and renamed Go-transition entry points (`GoConfig`, `LoadedGoConfig`, `build_go_config`, `emit_save_go_config`, `apply_loaded_go_config`, `live_init_go`, `SaveGoConfig`, etc.) to `AppConfig`, `LoadedAppConfig`, `build_config`, `emit_save_config`, `apply_loaded_config`, `init_from_config`, and `SaveConfig`.
- **Unified Save Command (`blood/tc-desktop`)**: Collapsed the duplicate `RuntimeCmd.SaveConfig(DesktopPersistedConfig)` and `SaveConfigSilent(DesktopPersistedConfig)` variants into the single canonical `AppConfig` save path.
- **Retired `.pre-blood.bak` Creation (`blood/tc-config`)**: Stopped creating `.pre-blood.bak` backups in `save_app_config_safe()` while retaining rolling `.bak.1`–`.bak.5` backups and still listing any pre-existing `.pre-blood.bak` snapshots.

### Fixed
- **Plugin Overlay Style Persistence (`blood/tc-desktop`)**: Added `ws_plugin_styles_to_app()` so `websocket.plugin_overlay_styles` edits serialize directly into `config.json` and persist across reloads.
