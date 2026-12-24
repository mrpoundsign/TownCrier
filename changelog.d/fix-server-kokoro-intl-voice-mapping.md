### Fixed
- Fixed remote and multi-engine TTS playback silently falling back `kokoro_intl:*` voices (e.g., `kokoro_intl:pm_alex`, `kokoro_intl:im_nicola`) to `"af"` (female) by cross-routing `kokoro_intl` ↔ `kokoro` inside `MultiEngine.resolveEngineAndVoice`.
- Advertised `kokoro_intl:*` voice IDs from the remote worker and `RemoteEngine.Voices()` when multilingual Kokoro (53+ speakers) is loaded so remote chatter voice pools include them accurately.
