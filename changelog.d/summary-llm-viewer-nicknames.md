### Added
- `GetChatFilterConfigResponse` now includes configured `viewer_nicknames` so plugins (such as Session Summary) can reuse TownCrier's viewer nicknames.
- Bot Automation actions and sub-actions now support a **Stop on error** option (enabled by default for new actions) to halt remaining steps when a step errors.

### Fixed
- Fixed a WASM plugin call-lock deadline race where queued events (`OnEvent` / `OnVoiceTranscript`) arriving behind a slow LLM action could enter `wazero` with milliseconds remaining and permanently close the module into `StatusError`.
- Failed `plugin_action` sub-actions now log errors to `towncrier.log` and halt the action chain by default instead of continuing into downstream steps with unresolved `%var%` placeholders.
