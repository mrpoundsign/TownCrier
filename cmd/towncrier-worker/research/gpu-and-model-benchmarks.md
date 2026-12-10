# GPU Sizing, TTS Streaming Latency & Model Benchmarks

All measurements below were collected against `towncrier-worker` and `ollama/ollama` over a 10 GB RTX 3080 (plus earlier 8 GB RTX 2070 SUPER / i7-6700K CPU TTS baselines documented in [`../README.md`](../README.md)).

---

## 1. Non-LLM VRAM Baseline & Tier Sizing

With GPU inference active across the full offload stack, baseline non-LLM allocation is **`~3.6–4.0 GiB`**:

- **Kokoro-82M (`cuda` ONNX Runtime arena):** `~2.54–2.66 GiB` steady-state
- **Whisper Large-v3-Turbo (`Q5_0` Vulkan dGPU):** `~0.90–1.00 GiB`
- **CUDA driver / desktop context overhead:** `~0.40 GiB`

| GPU Tier | Free for Ollama (`Kokoro CUDA`) | Recommended General + Multilingual Model | Verified Notes |
| --- | ---: | --- | --- |
| **8 GB** (e.g., RTX 2070 SUPER) | `~3.8–4.0 GiB` | `gemma3:4b` or `qwen3.5:4b` *(or `translategemma:4b` for translation-only)* | 4B models run `~50%–67%` in VRAM with CPU spill (`~530–1250 ms` on 2070S). |
| **10 GB** (e.g., RTX 3080 10 GB) | `~5.8–6.0 GiB` | **`qwen3:8b`** *(best all-rounder)* or **`qwen3.5:4b` / `gemma3:4b`** *(4B headroom)* | With `OLLAMA_FLASH_ATTENTION=1`, `OLLAMA_KV_CACHE_TYPE=q8_0`, and `OLLAMA_CONTEXT_LENGTH=4096`, `qwen3:8b` held **`100%` VRAM (`5,306,423,704 / 5,306,423,704` bytes)** alongside live `Kokoro-82M:cuda` (`6,340–7,178 MiB / 10,240 MiB` total card usage); heavier concurrent Kokoro/Whisper arenas can tighten headroom to `~88%` (`~240–460 ms`). |
| **12 GB** (e.g., RTX 3080 Ti 12 GB) | `~7.8–8.0 GiB` | **`qwen3.5:9b`** or **`ministral-3:8b`** *(100% VRAM w/ Kokoro CUDA)* | Unlocks **12B** (`gemma4:12b` / `gemma3:12b`) 100% in VRAM if Kokoro runs on CPU (`model.int8.onnx`). *(On the 10 GB host, `aya-expanse:8b` and `ministral-3:8b` were pruned to free local disk space and remain deferred to 12 GB evaluation.)* |

---

## 2. Kokoro-82M CUDA vs. CPU INT8 Streaming TTFA

- **Kokoro-82M CUDA:** Streams first PCM audio in **`48–275 ms` (median)** on GPU.
- **Kokoro-82M CPU INT8 (`i7-6700K`, 4c/8t):** Streams first PCM audio in **`603–877 ms`** at `threads=4` and **`687–981 ms`** at `threads=8` (`internal/worker/backends.go` enables CUDA automatically whenever `libonnxruntime_providers_cuda.so` is present in `/app`).
- **Benchmarking rule:** Because `/v1/tts/synthesize` with `"stream": true` flushes HTTP 200 headers immediately *before* inference begins, true streaming Time-to-First-Audio (TTFA) must be measured when the **first complete binary PCM frame** (`[uint32 LE sample_rate][uint32 LE num_samples][num_samples * float32 LE]`) arrives—not at HTTP header receipt.

---

## 3. Cross-Model Translation Comparison (`I18` Prompt, RTX 3080 10 GB)

All three models were evaluated on the same `74`-case regression suite ([`prompt-engineering-and-matrix.md`](prompt-engineering-and-matrix.md)) using `/v1/chat/completions`, `"temperature": 0.0`, `"reasoning_effort": "none"`, and `context_length: 4096`:

| Model | Total (`74`) | Non-Latin (`20`) | Latin / Code-Switched (`17`) | `EN_SKIP` (`25`) | Clean Laughs (`8`) | `ES` Gen (`4`) | Semantic Checks (`6`) | Median / p95 ms | Behavioral Notes |
| --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | ---: | --- |
| **`qwen3:8b`** | **72/74** | 19/20 | **17/17** | 24/25 | **8/8** | **4/4** | 5/6 | **125.2 / 228.1** | Best overall accuracy and latency; `100%` VRAM (`5.31 GB`); led Latin/code-switched accuracy by a wide margin (`+5` to `+8` over 4B models). |
| **`qwen3.5:4b`** | 66/74 | 19/20 | 12/17 | 24/25 | 7/8 | 4/4 | **6/6** | 219.7 / 310.8 | Strongest semantic fidelity on katakana modifiers (`6/6`), but dropped 5 Latin/Tagalog/mixed-script inputs and ran ~1.75x slower median latency. |
| **`gemma3:4b`** | 66/74 | **20/20** | 9/17 | **25/25** | 8/8 | 4/4 | 5/6 | 159.8 / 223.3 | Caught all non-Latin & `EN_SKIP` inputs, but missed `8/17` Latin foreign rows and hallucinated `"Haha!"` on `4` non-laugh inputs (`おなら`, `дануна`, `ебать`, `хуясе`). |

---

## 4. Operational Pitfalls & Fixes

### 4.1 `/v1/chat/completions` (`"reasoning_effort": "none"`) vs. `/api/chat`
- Ollama's **OpenAI-compatible** endpoint (`/v1/chat/completions`, used by [`pkg/translate/ollama.go`](../../../pkg/translate/ollama.go)) honors `"reasoning_effort": "none"` per request, keeping `qwen3:8b` at **`~76–141 ms/req`** without disabling reasoning globally for other LAN callers.
- Ollama's **native** `/api/chat` endpoint silently ignores `"reasoning_effort": "none"` (it expects `"think": false`). During Stage 1 development, an evaluation script mistakenly targeted `/api/chat` and hit `~2,170–2,250 ms/req` because `qwen3:8b` spent its token budget on hidden reasoning, returning empty `content` (`22–32/74`). Always gate benchmarks on latency (`<= 450 ms/req`) and verify empty `reasoning` fields.

### 4.2 NVML Cgroup Timeout (`0%` GPU Residency)
- After unattended systemd/driver reloads on Ubuntu 24.04, long-lived containers using NVIDIA Container Runtime can lose cgroup NVML access (`Failed to initialize NVML: Unknown Error` / `llama-server GPU discovery watchdog timed out`), silently falling back to CPU (`vram_gib: 0`).
- **Fix:** `docker restart towncrier-ollama`, then verify `docker exec towncrier-ollama nvidia-smi -L` and confirm `size_vram == size` in `GET /api/ps`.

### 4.3 `OLLAMA_KV_CACHE_TYPE=q8_0` + `OLLAMA_FLASH_ATTENTION=1` + `4096` Context
- Without capping `OLLAMA_CONTEXT_LENGTH=4096` and enabling Flash Attention + `q8_0` KV cache, 128K/256K-capable models reserve excessive KV VRAM and spill layers onto system RAM even on 10 GB cards.

### 4.4 1 GbE iSCSI Cold-Load vs. `15 s` Client Timeout
- When `/var/lib`/root storage is backed by an iSCSI disk (`towncrier_gpu_r`) over a `1000 Mb/s` link, reading `~4,978 MiB` of `qwen3:8b` tensors (`4,643.78 MiB` `CUDA0` + `333.84 MiB` `CUDA_Host`) cold from disk takes **`~42–45 s`** vs. **`~2.4 s`** once warm in Linux page cache.
- If `OLLAMA_KEEP_ALIVE` expires while the blob is uncached, the first translation requests hit the worker's `15 s` HTTP client timeout (`499` in Ollama logs) until the chunks land in page cache.
- **Fix:** Set `OLLAMA_KEEP_ALIVE=-1` in `docker-compose.yml` and pre-warm `qwen3:8b` after boot/recreate.
