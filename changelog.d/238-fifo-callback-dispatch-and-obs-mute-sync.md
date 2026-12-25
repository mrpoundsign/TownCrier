### Fixed
- Introduced a shared stdlib-only on-demand FIFO dispatcher (`pkg/syncx.FIFO`) and eliminated out-of-order async callback races across:
  - OBS WebSocket v5 client `onStatus` and `onEvent` callbacks (including `ObsDisconnected` and `Connected`), draining pending callbacks before emitting `StateDisconnected` on disconnect (#238).
  - OBS microphone mute-sync reconciliation in `Session`: serialized transitions under `obsMuteSyncMu`, cancelled superseded or closed in-flight `GetInputMute` RPCs via context cancellation, prevented unrelated config reloads from aborting active hydration, and removed the `testing.Testing()` synchronous divergence (#238).
  - Twitch, TikTok, Kick, and YouTube connector status callbacks (and Twitch live-state callbacks).
  - Speech queue depth change notifications (including moderation cancellation paths in `CancelMessage`, `CancelUser`, and `CancelAllForPlatform`).
  - `Session.onEventDispatched` chat feed delivery order during message bursts.
