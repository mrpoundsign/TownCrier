### Added
- **User-Configured Plugin Export Paths & File Picker UI (`proto/plugin/v1`, `pkg/pluginsdk`, `internal/pluginhost`, `internal/ui`)**: Extended `SaveExportFile` with `target_setting_key` and atomic temp-file writes restricted strictly to user-saved `SETTING_FIELD_TYPE_FILE` settings (preventing guest `SaveGlobalSettings` forgery while preserving trusted `InvokeConfigAction` overrides), and added a `Browse…` file/folder picker for `SETTING_FIELD_TYPE_FILE` plugin settings.
- **Global Overlay Theme RPC, Host Timezone & `stream_online` Plugin Events (`proto/plugin/v1`, `pkg/pluginsdk`, `internal/pluginhost`, `internal/app`)**: Added `GetOverlayTheme` returning resolved `--tc-*` global overlay CSS variables, passed host timezone info in `InitRequest` (`(*Host).HostLocation()`), and dispatched `stream_online` plugin events when a stream session starts or resumes after an OBS reconnect.

### Changed
- **LLM Plugin Action Timeout (`internal/pluginhost`)**: Raised `wasmLLMActionTimeout` to `180s` for LLM-capable WASM plugins so full-session backfill and recap actions complete reliably without premature deadline timeouts.
