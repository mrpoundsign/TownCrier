# Future Ideas & Follow-Up Experiments

Follow-on hardware, schema, and quality improvements identified during the `qwen3:8b` RTX 3080 research cycle:

---

## 1. 12 GB GPU Upgrade Benchmarking (`RTX 3080 Ti`)
- Once a 12 GB card (`~7.8–8.0 GiB` free alongside Kokoro CUDA + Whisper Vulkan) is installed, benchmark:
  - **`qwen3.5:9b`** (expected `100%` VRAM alongside Kokoro CUDA) vs. `qwen3:8b` on both the 74-case hard suite and 40-case holdout—checking whether `qwen3.5:9b` closes `qwen3.5:4b`'s Latin/code-switching gap (`12/17`) while keeping `6/6` katakana semantic accuracy.
  - **`ministral-3:8b`** for European/Latin slang (`Tagalog`, `French`, `Indonesian`, `Spanish`).
  - **Kokoro CPU INT8 + `gemma4:12b` / `gemma3:12b`** (`~603–877 ms` TTS TTFA trade-off vs. 12B translation fidelity).

## 2. Per-Language Few-Shot Maps in `OllamaPromptConfig` (`few_shot_by_lang`)
- Currently [`OllamaPromptConfig`](../../../pkg/translate/ollama.go) exposes a single `few_shot` array, which caused `es` targets (`ES03`, `ES04`) to drift into English output when paired with English-assistant examples.
- **Idea:** Add an optional `"few_shot_by_lang": { "en": [...], "es": [...], "fr": [...] }` map to `OllamaPromptConfig`, falling back to `few_shot` or `defaultOllamaFewShot(targetLang)` so custom external JSON files work cleanly for multilingual streamers too.

## 3. Fullwidth Laugh Normalization & Obscured Single-Word Slang
- Across all 114 regression cases, `S3_08_s206_zhiza_ptdr` (`#1`) had only 3 misses: `NL05` (`дануна` -> `SKIP`), `H15` (`hi nana chao` -> `SKIP`), and `H35` (`ｗｗｗ` -> `LANG: en\nOUT: Hahaha`, skipped by `parseOllamaResponse` because `lang == target`).
- **Idea:** Pre-normalize fullwidth ASCII `ｗｗｗ` -> `www` (or handle fullwidth `ｗ` runs before calling Ollama) so standalone fullwidth Japanese laughs reliably tag `ja`.

## 4. Checked-In Regression Runner & Anonymized Benchmark Fixture
- Keep an anonymized benchmark script + JSON fixture (`dev` + `holdout`) in the repo so upgrading Ollama, swapping GPUs, or changing prompt templates can be verified in ~1.5 minutes against a known `/v1/chat/completions` + `/v1/translate` baseline (including a built-in latency gate catching accidental `/api/chat` thinking regressions).

## 5. Hot-Reloading `--translate-prompt-file`
- Support reloading the JSON prompt file on `SIGHUP` or file `mtime` change inside [`internal/worker/backends.go`](../../../internal/worker/backends.go) so operators can iterate on `/opt/towncrier/translate-prompt.json` without restarting `towncrier-worker` (and losing loaded ONNX/Whisper warm state).

## 6. Structured JSON Output vs. Two-Line `LANG:`/`OUT:` Format
- Measure whether `response_format` JSON schema output improves `LANG:` accuracy on edge cases like `ｗｗｗ` / `ES03` without increasing TTFT or breaking `qwen3:8b` KV-cache prefix hits compared to the lightweight two-line format.

## 7. Configurable Domain / Game-Term Hints
- Stage 1 (`S1_I18_generic_games`) and Stage 3 (`S3_10`) showed that dropping concrete examples (`(e.g. PvE, Tarkov)`) hurt Cyrillic gaming transliterations (`пве`, `тарков`). Adding an optional `game_terms` template variable populated from the active stream category could keep prompts domain-aware for any game without hardcoding one title.

## 8. Background Ollama Model Pre-Warm on Worker Startup
- Even with `OLLAMA_KEEP_ALIVE=-1`, a host reboot leaves the `~5 GB` model cold on disk (taking `~42–45 s` over 1 GbE iSCSI), causing initial `/v1/translate` calls to exceed the `15 s` HTTP timeout. Issuing an asynchronous `POST /api/generate` (`{"model": ..., "keep_alive": -1}` with a `>= 60 s` timeout) when `towncrier-worker` starts eliminates first-request cold-load failures after reboots.
