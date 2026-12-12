# `towncrier-worker` Hardware & LLM Translation Research

Empirical hardware sizing, GPU/CPU latency benchmarks, real-chat translation audits, and evolutionary prompt-engineering evaluations behind TownCrier's self-hosted LAN offload worker (`cmd/towncrier-worker` inside [`mrpoundsign/TownCrier`](https://github.com/mrpoundsign/TownCrier)).

---

## Documents in This Archive

| Document | Contents |
| --- | --- |
| [`gpu-and-model-benchmarks.md`](gpu-and-model-benchmarks.md) | 8 GB / 10 GB / 12 GB GPU VRAM budgets, Kokoro CUDA vs. CPU TTFA, RTX 3080 + RTX 3080 Ti v1 (`114`-case) & v2 (`300`-case) benchmarks, concurrent GPU stress results, and Ollama pitfalls. |
| [`prompt-engineering-and-matrix.md`](prompt-engineering-and-matrix.md) | 584-message anonymized real-chat audit, `I7` -> `I18` iteration log, 32-variant evolutionary permutation matrix, 40-case unseen holdout, single-JSON compatibility finding, and final winning `s308` prompts. |
| [`multilingual-v2-eval-and-methodology.md`](multilingual-v2-eval-and-methodology.md) | v2 `300`-case real-chat blind evaluation across `4` contenders × `2` prompts (`s308` vs. neutral `v2_balanced`), dual-parser audit, `10,000`-resample paired bootstrap CIs, concurrent `gemma4:12b` triple-load test, and upgraded methodology. |
| [`future-ideas.md`](future-ideas.md) | Completed 12 GB multimodal/v2 milestones, script-aware `LANG == target` guard, TTS Markdown stripping, `V2_balanced` prompt profile, `few_shot_by_lang`, hot-reloading, and startup pre-warming. |

---

## Production Configuration Snapshot (`RTX 3080 10 GB` -> `RTX 3080 Ti 12 GB`)

- **Worker compose defaults ([`../docker-compose.yml`](../docker-compose.yml)):** `OLLAMA_LLM_LIBRARY=cuda_v12`, `OLLAMA_KEEP_ALIVE=-1`, `OLLAMA_FLASH_ATTENTION=1`, `OLLAMA_KV_CACHE_TYPE=q8_0`, `OLLAMA_CONTEXT_LENGTH=4096`.
- **Selected LLM & inference flags (`12 GB` live):** **`gemma4:12b`** (`Q4_K_M`, Vision+Tools, verified live on RTX 3080 Ti 12 GB alongside `Kokoro-82M:cuda` + `Whisper` Vulkan at **`11,174 / 12,288 MiB` concurrent peak (`730 MiB` free)**, `80.0 / 100` v2 blind quality, `1.4%` severe errors, `217 ms` solo / `243–435 ms` concurrent); **`qwen3.5:9b`** w/ `V2_balanced` is the mid-VRAM runner-up (`71.1 / 100` common, `97.00%` gate, `300.3 ms` med, `p = 0.00099` vs. `qwen3:8b`), and **`qwen3:8b`** remains the **`10 GB` RTX 3080 default** and lowest-latency `12 GB` fallback (`121.9 ms` med, `5,468 MiB` free). All translation calls target `/v1/chat/completions` with `"temperature": 0.0`, `"reasoning_effort": "none"`.
- **Selected prompt (`S3_08_s206_zhiza_ptdr` default + `V2_balanced` option):** `S3_08_s206_zhiza_ptdr` is baked into [`pkg/translate/ollama.go`](../../../pkg/translate/ollama.go) with per-target `defaultOllamaFewShot` sets (`en`, `es`, `fr`) and `{{target_laugh}}` substitution (`98.00%` v2 gate accuracy on `gemma4:12b`; `94.00%` on `qwen3:8b`). See [`multilingual-v2-eval-and-methodology.md`](multilingual-v2-eval-and-methodology.md) for the neutral `V2_balanced` prompt recommended when running `qwen3.5:9b`.

See [`../README.md`](../README.md) for deployment instructions and CLI configuration.
