# Future Ideas & Follow-Up Experiments

Follow-on hardware, schema, and quality improvements identified during the `qwen3:8b` RTX 3080 research cycle:

---

## 1. 12 GB GPU Upgrade Benchmarking (`RTX 3080 Ti`) — *Completed; Next Creative Uses*
- **Completed v1 `114`-Case Matrix & Multimodal Follow-Ups ([`gpu-and-model-benchmarks.md`](gpu-and-model-benchmarks.md#32-rtx-3080-ti-12-gb-five-model-shootout-114-case-s3_08-suite)):** Benchmarked `gemma4:12b` (`146.5`), `qwen3:8b` (`145.0`), `gemma3:12b` (`144.5`), `ministral-3:8b` (`143.5` std / `141.5` `S3_08_tts_clean`), `qwen3.5:9b` (`140.0`), and `gemma4:e4b` (`128.0`, `80.3 ms` med, `3,268 MiB` free VRAM).
- **Completed v2 `300`-Case Real-Chat Blind Eval & Live Concurrent Stress Test ([`multilingual-v2-eval-and-methodology.md`](multilingual-v2-eval-and-methodology.md)):** Tested `gemma4:12b`, `qwen3.5:9b`, `qwen3:8b`, and `ministral-3:8b` symmetrically across `s308` and neutral `v2_balanced` with blind frontier semantic grading (`222` foreign items) and paired bootstrap CIs, plus live triple-load GPU testing proving `gemma4:12b` runs cleanly alongside active `Kokoro-82M:cuda` + `Whisper` Vulkan (`11,174 / 12,288 MiB` peak, `730 MiB` free).
- **Next creative opportunities:**
  - **Chat-triggered summaries, vision reactions & tool calling:** Leverage Vision + Tools support already live in `gemma4:12b` (or mid-VRAM `qwen3.5:9b` / fast `gemma4:e4b`) for stream recaps, Q&A, and OBS/bot actions alongside chat translation.

## 2. Script-Aware `LANG == target` Parser Guard (`pkg/translate/ollama.go`)
- The v2 dual-parser audit showed `qwen3.5:9b (s308)` missed katakana/mixed items solely because `LANG == target` forced `SKIP`, **but** removing `LANG == target` unconditionally caused `qwen3:8b` to speak `7–12` bogus English paraphrases (`"Skipping..."`, `"SKIPPED"`) when `LANG: en` was paired with a non-`SKIP` `OUT:` line.
- **Idea:** Only bypass the `LANG == target` skip guard when `OUT:` is non-`SKIP` **and** the original input contains non-Latin script (katakana English loanwords) or substantially differs across scripts, preserving the ASCII-English safety net for smaller models.

## 3. Host-Side Markdown Emphasis Stripping for TTS
- Under blind TTS naturalness grading, `8` of `ministral-3:8b`'s `14` naturalness failures (`6` fewer on `gemma4`/`qwen`) came solely from Markdown `*italics*` / `**bold**` (even under explicit `v2_balanced` prompt bans).
- **Idea:** Strip paired `*...*` / `**...**` emphasis markers in Go right before queuing TTS audio so spoken output never pronounces literal asterisks or stalls on punctuation.

## 4. Neutral `V2_balanced` Prompt Profile
- Adding two code-switching few-shot turns (`es`, `tl`) and explicit English-slang vs. mixed-language rules jumped `qwen3.5:9b` from `88.00%` to `97.00%` Gate accuracy (`+9.0%`) and pushed `gemma4:12b` to `100.00%` foreign recall (`222/222`). Ship `v2_balanced` alongside `s308` as a selectable preset for multimodal models.

## 5. Per-Language Few-Shot Maps in `OllamaPromptConfig` (`few_shot_by_lang`)
- Currently [`OllamaPromptConfig`](../../../pkg/translate/ollama.go) exposes a single `few_shot` array, which caused `es` targets (`ES03`, `ES04`) to drift into English output when paired with English-assistant examples.
- **Idea:** Add an optional `"few_shot_by_lang": { "en": [...], "es": [...], "fr": [...] }` map to `OllamaPromptConfig`, falling back to `few_shot` or `defaultOllamaFewShot(targetLang)` so custom external JSON files work cleanly for multilingual streamers too.

## 6. Fullwidth Laugh Normalization & Obscured Single-Word Slang
- Across all 114 regression cases, `S3_08_s206_zhiza_ptdr` (`#1`) had only 3 misses: `NL05` (`дануна` -> `SKIP`), `H15` (`hi nana chao` -> `SKIP`), and `H35` (`ｗｗｗ` -> `LANG: en\nOUT: Hahaha`, skipped by `parseOllamaResponse` because `lang == target`).
- **Idea:** Pre-normalize fullwidth ASCII `ｗｗｗ` -> `www` (or handle fullwidth `ｗ` runs before calling Ollama) so standalone fullwidth Japanese laughs reliably tag `ja`.

## 7. Checked-In Regression Runner & Anonymized Benchmark Fixture
- Keep an anonymized benchmark script + JSON fixture (`dev` + `holdout`) in the repo so upgrading Ollama, swapping GPUs, or changing prompt templates can be verified in ~1.5 minutes against a known `/v1/chat/completions` + `/v1/translate` baseline (including a built-in latency gate catching accidental `/api/chat` thinking regressions).

## 8. Hot-Reloading `--translate-prompt-file`
- Support reloading the JSON prompt file on `SIGHUP` or file `mtime` change inside [`internal/worker/backends.go`](../../../internal/worker/backends.go) so operators can iterate on `/opt/towncrier/translate-prompt.json` without restarting `towncrier-worker` (and losing loaded ONNX/Whisper warm state).

## 9. Structured JSON Output vs. Two-Line `LANG:`/`OUT:` Format
- Measure whether `response_format` JSON schema output improves `LANG:` accuracy on edge cases like `ｗｗｗ` / `ES03` without increasing TTFT or breaking `qwen3:8b` KV-cache prefix hits compared to the lightweight two-line format.

## 10. Configurable Domain / Game-Term Hints
- Stage 1 (`S1_I18_generic_games`) and Stage 3 (`S3_10`) showed that dropping concrete examples (`(e.g. PvE, Tarkov)`) hurt Cyrillic gaming transliterations (`пве`, `тарков`). Adding an optional `game_terms` template variable populated from the active stream category could keep prompts domain-aware for any game without hardcoding one title.

## 11. Background Ollama Model Pre-Warm on Worker Startup
- Even with `OLLAMA_KEEP_ALIVE=-1`, a host reboot leaves the `~5 GB` model cold on disk (taking `~42–45 s` over 1 GbE iSCSI), causing initial `/v1/translate` calls to exceed the `15 s` HTTP timeout. Issuing an asynchronous `POST /api/generate` (`{"model": ..., "keep_alive": -1}` with a `>= 60 s` timeout) when `towncrier-worker` starts eliminates first-request cold-load failures after reboots.
