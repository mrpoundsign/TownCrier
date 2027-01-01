### Added
- **Go-parity Bot Automation Studio modals & tabs (Blood)**: Added Edit/Add modals across **Commands & Voice**, **Event Triggers & Interval Timers** (including platform event specs, OBS event presets, conditional reward/amount filters, global min gap, and trigger Test runs), **Execution Queues**, and **Global & Session Variables** (with side-by-side interactive `List / Array` item editing, masking for sensitive values, `Reset`, and `Reset Session Vars`).
- **Grouped searchable pickers (`tc-kit`)**: Added reusable `PickerItem`, natural case-insensitive sorting, `searchable_select_trigger`, and `searchable_picker_modal`, replacing raw IDs across all 31 sub-action kinds (including cascading plugin -> action -> schema parameter pickers, actions, groups, commands, timers, queues, voices, audio outputs, sound presets, overlays, variables, and OBS scenes/inputs).
- **Inline C# sub-action editor (Blood)**: Added a dedicated line-numbered monospace C# code editor directly inside the Sub-Action Editor modal for `run_csharp_script` and `run_csharp_method` steps (with Script Name, Entry Method, Save Result Var, Assembly Refs, Copy Code, and Verify Compile).
- **Real `file_io` execution in `tc-bot`**: Implemented hardened path validation and filesystem execution for all 7 Go `file_io` operations (`read_random_line`, `read_line`, `read_lines`/`read_text`, `write_line`/`write_text`, `append_line`, `file_exists`, `folder_exists`) plus `foreach`/`repeat` target-action mode.
- **Matching Go & Blood Bot docshots**: Added `bot-subaction-edit`, `bot-subaction-file-io`, and `bot-picker-modal` docshots in both Go and Blood along with the `bash build.sh blood-screenshots` helper.

### Changed
- **Commands & Voice layout (Blood)**: Kept Blood's side-by-side two-card layout while upgrading rows to Go-parity metadata, `Enabled` toggles, `Edit`/`Delete` controls, and modal editors.
- **OBS Studio tab (Blood)**: Simplified to pure WebSocket v5 connection configuration (enable/auto-reconnect, host, port, OS-Keyring password, Connect/Disconnect/Test/Refresh, discovered counts) plus the read-only capabilities reference card.
- **Streamer.bot tab (Blood)**: Removed the inline C# snippet scratchpad (C# snippets are now edited strictly inside action sub-actions) and added missing inbound/outbound WebSocket server config and OAuth sidecar toggles.
- **Lossless Go `config.json` round-trip (Blood)**: Preserved and wrote back full Bot actions, commands, voice commands, triggers, timers, timer min gap, queues, variables, C# scripts, and Streamer.bot config fields.
- **Windows build script**: Fixed `blood/scripts/build-windows-gui.ps1` to resolve the worktree folder name reliably and stage into `C:\Users\mrpou\Documents\Projects\Builds\TownCrier\<worktree>\`.

### Fixed
- Fixed broken `file_io` sub-action execution ("let them know") in the Blood Bot engine.
- Fixed canonical Go OBS sub-action op dispatch (`set_source_visible`, `set_volume`, `zoom_source`, `reset_transform`, `media_action`, `studio_mode`, `save_replay`).
- Preserved multiline `plugin_action` / `streamerbot_action` params and C# source code on step save without truncating newlines.
- Eliminated raw ID entry fields across Bot sub-action, trigger, command, timer, and queue editors.
