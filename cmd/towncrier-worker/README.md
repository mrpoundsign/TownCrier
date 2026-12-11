# TownCrier LAN GPU Worker (`towncrier-worker`)

Dockerized headless LAN offload server pairing **TownCrier Worker** (`:8770/tcp`, `:8771/udp` discovery) with **Ollama** (`:11434/tcp`) for remote neural TTS (Kokoro-82M CUDA + Supertonic INT8 CPU), Whisper STT (Vulkan dGPU), and LLM livestream chat translation.

---

## 1. Quick Start

```bash
docker compose up -d --build
```

Check worker readiness, active providers, and GPU telemetry:

```bash
curl -s http://127.0.0.1:8770/v1/info | jq .
curl -s http://127.0.0.1:11434/api/ps | jq .
```

---

## 2. GPU VRAM Sizing & Recommended Ollama Models

With **Kokoro-82M CUDA** (`~2.54–2.66 GiB` steady-state ONNX Runtime arena) and **Whisper Large-v3-Turbo `Q5_0` Vulkan** (`~0.90–1.00 GiB`) loaded alongside the CUDA driver context (`~0.40 GiB`), non-LLM baseline VRAM is **`~3.6–4.0 GiB`**:

| GPU Tier | Free for Ollama (Kokoro CUDA) | Recommended General + Multilingual Model | Observed Behavior & Notes |
| --- | ---: | --- | --- |
| **8 GB** (e.g., RTX 2070 SUPER) | `~3.8–4.0 GiB` | `gemma3:4b` or `qwen3.5:4b` (or `translategemma:4b` for translation-only) | 4B models run ~50%–67% in VRAM with CPU spill (`~530–1250 ms` on 2070S). |
| **10 GB** (e.g., RTX 3080 10 GB) | `~5.8–6.0 GiB` | **`qwen3:8b`** *(best all-rounder)* or **`qwen3.5:4b` / `gemma3:4b`** *(100% VRAM)* | `qwen3:8b` reaches **100% VRAM** (`5.31 GB`, `~6.3–7.2 GiB / 10,240 MiB` total card usage w/ `Kokoro-82M:cuda`, averaging `~130–141 ms/req` w/ Flash Attn + `q8_0` KV + 4096 ctx); falls back to `~88%` (`~240–460 ms`) when concurrent Whisper/Kokoro arenas tighten headroom. 4B models run **100% VRAM** (`~92–220 ms`). |
| **12 GB** (e.g., RTX 3080 Ti 12 GB) | `~7.8–8.0 GiB` | **`qwen3:8b`** *(best daily speed+headroom)*, **`ministral-3:8b` / `qwen3.5:9b`** *(100% VRAM, Vision+Tools)*, or **`gemma4:12b`** *(if Kokoro runs on CPU)* | `qwen3:8b` holds **100% VRAM** with **`4,648 MiB` free** (`128.8 ms` med); `ministral-3:8b` (`148.6 ms` med, `1,808 MiB` free) and `qwen3.5:9b` (`292.3 ms` med, `1,566 MiB` free) also fit 100% alongside `Kokoro-82M:cuda`; `gemma4:12b` achieves the highest translation prose score (`146.5`) at `~789 ms` med with only `410 MiB` free (while `gemma3:12b` spills to `77.5%` VRAM / `1,408 ms` med). See [`research/gpu-and-model-benchmarks.md`](research/gpu-and-model-benchmarks.md). |

### Kokoro CUDA vs. CPU Trade-off
* On a 4-core/8-thread Intel i7-6700K, **Kokoro-82M CUDA** streams first PCM audio in **`48–275 ms`** (median) vs. **`603–877 ms`** on **CPU INT8 (`threads=4`)** (`687–981 ms` with `threads=8`).
* Keep Kokoro on CUDA unless freeing `~2.6 GiB` VRAM is specifically needed to fit a 12B model on a 12 GB card (note: `internal/worker/backends.go` enables CUDA automatically whenever `libonnxruntime_providers_cuda.so` is present in `/app`).

---

## 3. Ollama Environment Tuning

[`docker-compose.yml`](docker-compose.yml) sets:

```yaml
- OLLAMA_LLM_LIBRARY=cuda_v12
- OLLAMA_KEEP_ALIVE=-1
- OLLAMA_FLASH_ATTENTION=1
- OLLAMA_KV_CACHE_TYPE=q8_0
- OLLAMA_CONTEXT_LENGTH=4096
```

* `OLLAMA_KEEP_ALIVE=-1` keeps the loaded translation model pinned in VRAM indefinitely across idle gaps, avoiding `~42–45 s` cold reloads on slower or networked storage (such as 1 GbE iSCSI) that would otherwise exceed the worker's `15 s` translation client timeout.
* `OLLAMA_FLASH_ATTENTION=1` + `OLLAMA_KV_CACHE_TYPE=q8_0` + `OLLAMA_CONTEXT_LENGTH=4096` prevents 128K/256K-capable models (`gemma3`, `qwen3`, `qwen3.5`, `gemma4`) from reserving excess KV-cache VRAM.
* TownCrier sends `"reasoning_effort": "none"` per translation request on `/v1/chat/completions`, so thinking-capable models (`qwen3:8b`, `qwen3.5:4b`) stay fast (`~240–460 ms`) for live chat without disabling reasoning globally for other LAN callers.

---

## 4. Customizing Prompts Without Rebuilding (`--translate-prompt-file`)

To experiment with prompts for a new model (e.g., after swapping in a 12 GB GPU), pass `--translate-prompt-file /models/translate-prompt.json` (or set `TOWNCRIER_TRANSLATE_PROMPT_FILE`) pointing to a JSON file:

```json
{
  "system_prompt": "Classify and translate livestream chat for target language {{target_name}} ({{target_lang}})...",
  "force_system_prompt": "Translate into natural {{target_name}} ({{target_lang}})...",
  "few_shot": [
    { "user": "bruh lol nice clutch", "assistant": "LANG: en\nOUT: SKIP" },
    { "user": "jajaja buena esa amigo", "assistant": "LANG: es\nOUT: Hahaha, nice one, buddy!" }
  ],
  "temperature": 0.0,
  "reasoning_effort": "none"
}
```

* **Placeholders:** `{{target_name}}` (e.g., `English`), `{{target_lang}}` (e.g., `en`), and `{{target_laugh}}` (`'jaja'/'jajaja'` for `es`, `'haha'/'hahaha'` otherwise) are substituted in both system prompts and `few_shot` turns. Note that a single external JSON `few_shot` list uses the same assistant examples for all targets, whereas baked defaults in [`pkg/translate/ollama.go`](../../pkg/translate/ollama.go) select per-target `few_shot` sets (`en`, `es`, `fr`); see [`research/prompt-engineering-and-matrix.md`](research/prompt-engineering-and-matrix.md) for details.
* **`reasoning_effort`:** Defaults to `"none"` when omitted; set `"default"` or `"auto"` to omit the field from `/v1/chat/completions` payloads, or `"low"` / `"medium"` / `"high"`.
* **Built-in parser:** Responses may emit two lines (`LANG: <iso|none>` and `OUT: <SKIP|translation>`) or plain text (`SKIP` or translation). When `force_translate` is false, `OUT: SKIP`, `LANG: none`, or `LANG: <target_lang>` all skip cleanly without speaking/rewriting target-language slang.

---

## 5. Repeatable Benchmark Methodology (When Swapping GPUs / Models)

1. **Confirm full GPU residency (no silent CPU fallback or layer spill):**
   * Inspect `/api/ps` after warming a model: `size_vram / size` should be `1.0` (100% GPU) or near-1.0, never `0` (`0%` GPU).
   * Confirm `docker exec towncrier-ollama nvidia-smi -L` lists the GPU (see Troubleshooting below).
2. **Measure true Kokoro streaming Time-to-First-Audio (TTFA):**
   * `POST /v1/tts/synthesize` with `"stream": true` flushes HTTP 200 headers immediately *before* inference begins, then writes binary PCM frames: `[uint32 LE sample_rate][uint32 LE num_samples][num_samples * float32 LE]`.
   * Measure TTFA from request start until the **first complete PCM frame** (header + sample payload) arrives—not HTTP response header time.
3. **Verify `SKIP` + slang + code-switching accuracy:**
   * Evaluate unseen target-language gaming slang (`"lmao gg bro that was insane"`, `"wtf bruh lmaooo"`, `"sheesh no cap fr fr"`), usernames/gibberish (`"xXShadowSlayerXx"`, `"asdfghjkl"`), foreign slang (`jaja`, `草 88888`, `ㅋㅋㅋㅋ`, `mdr`, `kkk`, `wkwk`), and mixed code-switching (`"gg wp めっちゃ上手いじゃん"`, `"lol das war richtig krass digga"`).
   * Check both `EN_SKIP` (must return `SKIP` or matching `LANG:`) and `TRANSLATE` (non-empty, not verbatim echo, no meta-text leakage, no leftover CJK/Hangul).

---

## 6. Troubleshooting

* **Ollama silently falls back to CPU (`vram_gib: 0` / `Failed to initialize NVML: Unknown Error`):**
  * After unattended driver/systemd reloads on Ubuntu 24.04, long-lived containers using NVIDIA Container Runtime can lose cgroup NVML access (`llama-server GPU discovery watchdog timed out` in `docker logs towncrier-ollama`).
  * Fix: `docker restart towncrier-ollama` (or `docker compose up -d ollama`), then verify `docker exec towncrier-ollama nvidia-smi -L` lists the GPU.

---

## 7. Research & Benchmark Archive

Detailed GPU sizing notes, anonymized 584-row real-chat audits, the 32-variant permutation matrix + 40-case unseen holdout evaluation, and follow-up ideas live in [`research/README.md`](research/README.md).
