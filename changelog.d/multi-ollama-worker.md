### Added

- Multi-Ollama instance pool support in `towncrier-worker` and `towncrier-worker-gui`: `--ollama-url` (repeatable or comma-separated) and `ollama_urls` / `TOWNCRIER_OLLAMA_URLS` now support multiple Ollama endpoints with model-affinity routing, least-in-flight selection, and automatic cooldown failover.
- Optional dedicated LLM routing (`--llm-ollama-url`, `llm_ollama_urls`, `TOWNCRIER_LLM_OLLAMA_URLS`) allowing `/v1/llm/chat` to target separate Ollama instances without blocking behind the local TTS/STT/translation priority gate.
- `GPU_BACKEND=cpu` build option in `cmd/towncrier-worker/Dockerfile` so the worker container can run TTS/STT on CPU-only hosts while offloading LLM/translation to remote GPU Ollama instances.
- Peer-only CPU TTS worker routing (`--peer-only`, `--tts-peer-url`, `--tts-peer-token`, `--discover-tts-peers`, `--disable-stt`, `--disable-translate`) and automatic server startup preloading of all configured `--tts-models` (`PreloadAllowedTTS`) so a primary worker serves GPU Kokoro locally and transparently routes non-Kokoro CPU TTS voices (`supertonic`, `kitten_mini`, `kitten_nano`, `piper`) to a dedicated CPU peer worker that stays resident and invisible to desktop clients.
- Clear **Remote**, **Local**, and **Cloud** origin icons/pills across voice selectors, model packs, Whisper STT model settings, Voice Blender, and Translation provider rows, treating Remote TTS as fully server-owned (replacing per-model client toggles/presets/tuning with a read-only server pack list) and hiding bypassed local Whisper, Kokoro compute mode, TTS hardware presets/tuning, and local/cloud translation rows when Remote Processing handles them.

### Fixed

- Remote worker `CheckUpdatesNow` and `TranslateBackend.CheckUpdates` now filter against the server's configured TTS/STT/translation models so unselectable Ollama LLMs or unconfigured Whisper files no longer appear in `/v1/info` or the Remote Models list.
- Strict remote locking across Settings (Voices, Presets, Whisper STT, Voice Picker, Voice Blender, and bypassed Translation providers when local fallback is off) so client selections cannot accidentally fall off the configured remote worker.
