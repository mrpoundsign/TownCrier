### Changed
- Removed all `"testing"` imports and `testing.Testing()` branches from production packages across TownCrier so core shipping binaries (`TownCrier`, `towncrier-worker`, `towncrier-worker-gui`, launchers) no longer import `testing` or expose `-test.*` flags (#268).
- Introduced pure-Go `pkg/testguard` for Rule 11 safety tripwires (host config/DB path guards, audio hardware disablement, OS autostart/GPU/idle guards, and Stream Deck directory isolation), activated exclusively from `*_test.go` `init()` / `TestMain` hooks (#268).
- Replaced behavioral `testing.Testing()` branches with explicit `SessionOption`s (`WithAutoNetworkProbes`, `WithEphemeralDefaultPorts`, `WithSyncVoiceSubtitles`) and unexported test-only defaults, and removed synchronous test-only divergence in log maintenance/STT compaction, TTS model update checks/downloads, and bot editor `Close()` (#268).
- Added `depguard` and `forbidigo` rules in `.golangci.yml` preventing `"testing"` imports and `testguard.Enable()` / `app.SetDefaultSessionOptions()` calls in non-`_test.go` files (#268).

### Fixed
- Fixed the intermittent data race in `TestMainWindowPlatformStatusUpdateAndTapRace` (and sibling YouTube, TikTok, and Kick platform tabs) by executing header badge navigation and `SettingsView.SelectPlatformTab` / `SelectPluginsTab` / `EnsureTabBuilt` inside `UIBus.RunUI(...)` (#268).
