# Future Ideas & Follow-Up Experiments

Follow-on hardware, schema, and quality improvements identified during the `qwen3:8b` RTX 3080 research cycle:

---

## 1. 12 GB GPU Upgrade Benchmarking (`RTX 3080 Ti`) — *Initial 5-Model Shootout Done; Follow-Ups*
- **Completed ([`gpu-and-model-benchmarks.md`](gpu-and-model-benchmarks.md#32-rtx-3080-ti-12-gb-five-model-shootout-114-case-s3_08-suite)):** Benchmarked `gemma4:12b` (`146.5`, `788.8 ms` med, `410 MiB` free), `qwen3:8b` (`145.0`, `128.8 ms` med, `4,648 MiB` free), `gemma3:12b` (`144.5`, `77.5%` VRAM spill, `1,407.6 ms` med), `ministral-3:8b` (`143.5`, `148.6 ms` med, `1,808 MiB` free), and `qwen3.5:9b` (`140.0`, `292.3 ms` med, `1,566 MiB` free).
- **Next multimodal / creative candidates to test on 12 GB:**
  - **`gemma4:e4b`** (`6.13 GiB` manifest): Gemma 4 multimodal (Vision + Tools + Thinking) in a smaller footprint that should keep `~3+ GiB` VRAM free alongside `Kokoro-82M:cuda` + `Whisper` while retaining Gemma 4's strong idiom prose.
  - **Prompt-tuned `ministral-3:8b`** (`148.6 ms` med, `1,808 MiB` free): Fastest tested Vision + Tools model; test adding explicit anti-Markdown / anti-refusal rules so it supports both fast live chat translation and screen/screenshot reactions cleanly.
  - **Chat-triggered summaries, bot banter & tool calling:** Leverage existing `Tools` support on `qwen3:8b` (or Vision + Tools on `ministral-3:8b` / `gemma4:e4b`) for stream recaps, Q&A, and OBS/bot actions without dropping translation quality.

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
