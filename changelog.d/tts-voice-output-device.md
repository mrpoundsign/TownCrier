### Added
- **Explicit Voice Source & Output Routing for Bot `speak_tts` Sub-Actions**: Added a `Voice` mode selector (`Bot / Response Voice`, `Default Voice (Global)`, `Custom Voice`), a `Bot / Response Output` routing option (`@bot`) alongside configured audio outputs, and an inline **Test TTS** preview button routed through the selected output device.
- **Bot / Response Output Device Setting**: Added a `Bot / Response Output` selector in **Bot → Commands & Voice** and **Settings → Voice & Subtitles** (`voice_detection.response_output_id`) so Bot / Response TTS cues and previews can target any configured output device by default.

### Changed
- **Output-Aware Voice Previews**: Voice picker previews for Bot / Response Voice and `speak_tts` sub-actions now route audio directly through the selected configured output device.
