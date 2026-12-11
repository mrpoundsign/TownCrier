# `towncrier-worker` Hardware & LLM Translation Research

Empirical hardware sizing, GPU/CPU latency benchmarks, real-chat translation audits, and evolutionary prompt-engineering evaluations behind TownCrier's self-hosted LAN offload worker (`cmd/towncrier-worker` inside [`mrpoundsign/TownCrier`](https://github.com/mrpoundsign/TownCrier)).

---

## Documents in This Archive

| Document | Contents |
| --- | --- |
| [`gpu-and-model-benchmarks.md`](gpu-and-model-benchmarks.md) | 8 GB / 10 GB / 12 GB GPU VRAM budgets, Kokoro CUDA vs. CPU TTFA, RTX 3080 + RTX 3080 Ti (`qwen3:8b`, `gemma4:12b`, `gemma3:12b`, `ministral-3:8b`, `qwen3.5:9b`) cross-model scorecards, and Ollama runtime pitfalls. |
| [`prompt-engineering-and-matrix.md`](prompt-engineering-and-matrix.md) | 584-message anonymized real-chat audit, `I7` -> `I18` iteration log, 32-variant evolutionary permutation matrix, 40-case unseen holdout, single-JSON compatibility finding, and final winning prompts. |
| [`future-ideas.md`](future-ideas.md) | Completed/next-up 12 GB benchmarks (`gemma4:e4b`, `ministral-3:8b` tuning), per-language `few_shot_by_lang` JSON support, fullwidth laugh pre-normalization, hot-reloading, and regression harnesses. |

---

## Production Configuration Snapshot (`RTX 3080 10 GB` -> `RTX 3080 Ti 12 GB`)

- **Worker compose defaults ([`../docker-compose.yml`](../docker-compose.yml)):** `OLLAMA_LLM_LIBRARY=cuda_v12`, `OLLAMA_KEEP_ALIVE=-1`, `OLLAMA_FLASH_ATTENTION=1`, `OLLAMA_KV_CACHE_TYPE=q8_0`, `OLLAMA_CONTEXT_LENGTH=4096`.
- **Selected LLM & inference flags:** `qwen3:8b` (`Q4_K_M`), OpenAI-compatible `/v1/chat/completions`, `"temperature": 0.0`, `"reasoning_effort": "none"` per translation request (no global thinking disable).
- **Residency & latency observed:** `5,306,423,704 / 5,306,423,704` bytes (`100%` VRAM, `context_length: 4096`); **`~6.3–7.2 GiB / 10,240 MiB`** on RTX 3080 10 GB (`140.7 ms/req` avg) and **`7,256 / 12,288 MiB`** (`4,648 MiB` free, **`128.8 ms` median / `135.7 ms` avg**) on RTX 3080 Ti 12 GB alongside `Kokoro-82M:cuda`. Beat `gemma3:12b` (`144.5`, CPU spill, `1,407.6 ms` med), `ministral-3:8b` (`143.5`, `148.6 ms` med), and `qwen3.5:9b` (`140.0`, `292.3 ms` med); only `gemma4:12b` edged accuracy (`146.5`) at `6.1x` higher latency (`788.8 ms` med) and `410 MiB` free VRAM.
- **Selected prompt (`S3_08_s206_zhiza_ptdr`):** Baked into [`pkg/translate/ollama.go`](../../../pkg/translate/ollama.go) with per-target `defaultOllamaFewShot` sets (`en`, `es`, `fr`) and `{{target_laugh}}` substitution (`145.0` composite score, `111/114` hard pass, `35/35` `EN_SKIP`, `8/8` semantic checks, `0` `/no_think`, raw-laugh, parrot, or invented-laugh leaks).

See [`../README.md`](../README.md) for deployment instructions and CLI configuration.
