### Security
- Suppressed persistent STT transcript recording (`eventlog.db`) and plugin `stt_transcript` dispatch by default whenever no streaming service broadcast is live, preventing offline microphone speech from being persisted or forwarded unintentionally.
- Redacted verbatim spoken transcripts from rotating debug logs (`towncrier.log` and worker logs), logging only non-sensitive decode telemetry (language, timings, and character count).

### Added
- Added an opt-in **"Also Log STT Transcripts When Offline (Event Log & Plugins)"** setting (`logging.log_stt_when_offline`, default `false`) under **Settings → Event Logs → Log Retention Policy** for offline testing.
