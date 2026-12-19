### Added
- Documented plugin trigger `%token%` variables via `TriggerArgDescriptor` on `TriggerDescriptor` in `proto/plugin/v1/manifest.proto`, surfacing plugin trigger descriptions, variable hints, and clickable `?` Variable Picker entries under **Plugin Triggers** in Bot Automation, and populating sample values during **Test Trigger**.

### Fixed
- Fixed `bot.Engine.OnPluginTrigger` to forward `messageId` / `msgId` as reply context and enforce per-user trigger cooldowns (`UserCooldownSec`).
- Fixed overlapping wrapped hint text in the **Add / Edit Event Trigger** dialog by wrapping its scroll area in `newPanelVScroll` and performing a two-pass `Relayout()` when dynamic sections or wrapped hints update (`bot_trigger_editor.go`, `bot_tab.go`).
