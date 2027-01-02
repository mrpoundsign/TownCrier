### Fixed
- **Silero VAD 37-Hour Crash (`tc-stt`, `tc-desktop`)**: Added `VadRolloverTracker` to periodically reset `sherpa-onnx v1.13.8`'s Silero `VoiceActivityDetector` and paired `VadPreRollRing` during silence after 6 hours (with a 24-hour hard flush+reset ceiling), preventing native `int32_t` `CircularBuffer` counter overflow crashes at ~37h 16m 57s of continuous 16 kHz capture.

### Added
- **Persistent Rotating App Log (`tc-desktop`)**: Wired `tc_core_utils.RotatingLog` to `logs/towncrier.log` on `TownCrierPaths`, logging startup, shutdown, and Silero VAD soft/hard rollovers, and bundling active and rotated log files into exported support backup ZIPs.
