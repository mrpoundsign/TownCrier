# TownCrier LAN GPU Worker (`towncrier-worker`)

Dockerized headless LAN offload server pairing **TownCrier Worker** (`:8770/tcp`, `:8771/udp` discovery) with **Ollama** (`:11434/tcp`) for remote neural TTS (Kokoro-82M CUDA + Supertonic INT8 CPU), Whisper STT (Vulkan dGPU), and LLM livestream chat translation.

---

## 1. Quick Start

> **Security note:** When `TOWNCRIER_REMOTE_TOKEN` is unset, `towncrier-worker` accepts requests without authentication. Set `TOWNCRIER_REMOTE_TOKEN` (for example in your environment or `docker-compose.yml`) and restrict ports `8770/tcp` and `8771/udp` to your trusted LAN before starting the stack.

From the repository root (or after `cd cmd/towncrier-worker`), start the Compose stack:

```bash
docker compose -f cmd/towncrier-worker/docker-compose.yml up -d --build
```

Check worker readiness, active providers, and GPU telemetry:

```bash
curl -s http://127.0.0.1:8770/v1/info | jq .
curl -s http://127.0.0.1:11434/api/ps | jq .
```

---

## 2. GPU VRAM Sizing & Recommended Ollama Models

With **Kokoro-82M CUDA** (`~0.77 GiB` idle / `~1.42–2.66 GiB` active ONNX Runtime arena) and **Whisper Large-v3-Turbo `Q5_0` Vulkan** (`~0.90–1.09 GiB`) loaded alongside the CUDA driver context (`~0.40 GiB`), non-LLM baseline VRAM is **`~1.83–4.0 GiB`**:

| GPU Tier | Free for Ollama (Kokoro CUDA) | Recommended General + Multilingual Model | Observed Behavior & Notes |
| --- | ---: | --- | --- |
| **8 GB** (e.g., RTX 2070 SUPER) | `~3.8–4.0 GiB` | `gemma3:4b` or `qwen3.5:4b` (or `translategemma:4b` for translation-only) | 4B models run ~50%–67% in VRAM with CPU spill (`~530–1250 ms` on 2070S). |
| **10 GB** (e.g., RTX 3080 10 GB) | `~5.8–6.0 GiB` | **`qwen3:8b`** *(best all-rounder)* or **`qwen3.5:4b` / `gemma3:4b`** *(100% VRAM)* | `qwen3:8b` reaches **100% VRAM** (`5.31 GB`, `~6.3–7.2 GiB / 10,240 MiB` total card usage w/ `Kokoro-82M:cuda`, averaging `~130–141 ms/req` w/ Flash Attn + `q8_0` KV + 4096 ctx); falls back to `~88%` (`~240–460 ms`) when concurrent Whisper/Kokoro arenas tighten headroom. 4B models run **100% VRAM** (`~92–220 ms`). |
| **12 GB** (e.g., RTX 3080 Ti 12 GB) | `~7.8–8.6 GiB` | **`gemma4:12b`** *(best translation quality + Vision, live-verified)*, **`qwen3.5:9b`** w/ `V2_balanced` *(best mid-VRAM multimodal)*, or **`qwen3:8b`** *(lowest latency / max headroom)* | Live-verified under concurrent `Kokoro CUDA` + `Whisper Vulkan`: **`gemma4:12b`** (`8,628 MiB`, `gpu_layers=-1`) peaked at **`11,174 / 12,288 MiB` (`730 MiB` free)** with `~217–435 ms` translate latency (`80.0 / 100` v2 blind quality, `1.4%` severe errors). **`qwen3.5:9b`** (`V2_balanced`, `~4.4 GiB` idle-Whisper free, `300.3 ms` med) significantly beats `qwen3:8b` (`71.1` vs `65.0` common quality, `97.00%` gate). **`qwen3:8b`** (`~4.6–5.5 GiB` free, **`121.9 ms` med**) remains the fastest low-VRAM fallback. See [`research/multilingual-v2-eval-and-methodology.md`](research/multilingual-v2-eval-and-methodology.md). |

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

To experiment with prompts for a new model (e.g., after swapping in a 12 GB GPU), pass `--translate-prompt-file /models/translate-prompt.json` (or set `TOWNCRIER_TRANSLATE_PROMPT_FILE`) pointing to a JSON file.

The snippet below shows an **English-target (`en`) example**; when targeting another language (such as `es` or `fr`), replace the `few_shot` `assistant` lines with target-language translations/skips so a shared example list does not cause output-language drift:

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

## 5. Repeatable Benchmark & GPU Validation Methodology (When Swapping GPUs / Models)

1. **Confirm full GPU residency via `nvidia-smi` + `ollama` logs (not `/api/ps` alone):**
   * Inspect `/api/ps` after warming a model (`size_vram / size == 1.0`), **and** verify real memory allocation with `nvidia-smi --query-compute-apps` plus `docker logs towncrier-ollama` (`gpu_layers=-1` / `CUDA0`) — some Gemma 4 tags under-report `size_vram` in `/api/ps` despite full GPU allocation.
   * Confirm `docker exec towncrier-ollama nvidia-smi -L` lists the GPU (see Troubleshooting below).
2. **Measure true Kokoro streaming Time-to-First-Audio (TTFA) + CUDA arena growth:**
   * `POST /v1/tts/synthesize` with `"stream": true` flushes HTTP 200 headers immediately *before* inference begins, then writes binary PCM frames: `[uint32 LE sample_rate][uint32 LE num_samples][num_samples * float32 LE]`.
   * Measure TTFA from request start until the **first complete PCM frame** arrives, **after** at least one prior synthesis call has expanded Kokoro's CUDA ONNX workspace (`~774 MiB` idle → `~1.42 GiB` active).
3. **Run concurrent triple-load + cold-worker startup verification:**
   * Fire simultaneous requests across `POST /v1/tts/synthesize`, `POST /v1/stt/transcribe` (2s PCM16LE), and `POST /v1/translate` while sampling `nvidia-smi` (`10 Hz`) to measure peak VRAM headroom.
   * Restart `towncrier-worker` cold **while the LLM stays pinned in VRAM** and verify Whisper logs `vulkan:...` rather than silently falling back to `cpu (4 threads)` (`~20 s` decode).
4. **Evaluate translation quality fairly across prompts, parsers, and blind grading:**
   * Avoid grading challenger models solely on a prompt tuned for another model (`s308` depressed `qwen3.5:9b` by `-9.0%` vs. neutral `v2_balanced`) or relying only on binary `SKIP` accuracy.
   * Use zero-leakage scrubbed real livestream chat covering noisy English `EN_SKIP` slang, non-Latin languages, Latin languages, code-switching, and non-English targets; audit both `current_parser` (`LANG == target` skip) and a smart parser; grade non-skipped outputs blindly (`0–3` meaning, `0–1` TTS naturalness, `severe_error` flag on both all foreign items and the common translated intersection); and check paired bootstrap 95% confidence intervals before picking a new default. See [`research/multilingual-v2-eval-and-methodology.md`](research/multilingual-v2-eval-and-methodology.md).

---

## 6. Troubleshooting

* **Ollama silently falls back to CPU (`vram_gib: 0` / `Failed to initialize NVML: Unknown Error`):**
  * After unattended driver/systemd reloads on Ubuntu 24.04, long-lived containers using NVIDIA Container Runtime can lose cgroup NVML access (`llama-server GPU discovery watchdog timed out` in `docker logs towncrier-ollama`).
  * Fix: `docker restart towncrier-ollama` (or `docker compose up -d ollama`), then verify `docker exec towncrier-ollama nvidia-smi -L` lists the GPU.

---

## 7. Research & Benchmark Archive

Detailed GPU sizing notes, anonymized 584-row real-chat audits, the 32-variant permutation matrix, the v2 `300`-case real-chat blind evaluation (`gemma4:12b` vs. `qwen3.5:9b` vs. `qwen3:8b` vs. `ministral-3:8b`), concurrent triple-load testing, and follow-up ideas live in [`research/README.md`](research/README.md).
