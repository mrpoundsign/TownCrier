# GPU Sizing, TTS Streaming Latency & Model Benchmarks

All measurements below were collected against `towncrier-worker` and `ollama/ollama` across **10 GB RTX 3080** and **12 GB RTX 3080 Ti** GPUs (plus earlier 8 GB RTX 2070 SUPER / i7-6700K CPU TTS baselines documented in [`../README.md`](../README.md)).

---

## 1. Non-LLM VRAM Baseline & Tier Sizing

With GPU inference active across the full offload stack, baseline non-LLM allocation is **`~3.6–4.0 GiB`**:

- **Kokoro-82M (`cuda` ONNX Runtime arena):** `~0.77 GiB` idle / `~1.42–2.66 GiB` active synthesis workspace (first synthesis expands the CUDA arena by `~654 MiB` on `towncrier-worker`, reaching up to `~2.66 GiB` under sustained concurrent multi-voice load)
- **Whisper Large-v3-Turbo (`Q5_0` Vulkan dGPU):** `~0.90–1.00 GiB`
- **CUDA driver / desktop context overhead:** `~0.40 GiB`

| GPU Tier | Free for Ollama (`Kokoro CUDA`) | Recommended General + Multilingual Model | Verified Notes |
| --- | ---: | --- | --- |
| **8 GB** (e.g., RTX 2070 SUPER) | `~3.8–4.0 GiB` | `gemma3:4b` or `qwen3.5:4b` *(or `translategemma:4b` for translation-only)* | 4B models run `~50%–67%` in VRAM with CPU spill (`~530–1250 ms` on 2070S). |
| **10 GB** (e.g., RTX 3080 10 GB) | `~5.8–6.0 GiB` | **`qwen3:8b`** *(best all-rounder)* or **`qwen3.5:4b` / `gemma3:4b`** *(4B headroom)* | With `OLLAMA_FLASH_ATTENTION=1`, `OLLAMA_KV_CACHE_TYPE=q8_0`, and `OLLAMA_CONTEXT_LENGTH=4096`, `qwen3:8b` held **`100%` VRAM (`5,306,423,704 / 5,306,423,704` bytes)** alongside live `Kokoro-82M:cuda` (`6,340–7,178 MiB / 10,240 MiB` total card usage); heavier concurrent Kokoro/Whisper arenas can tighten headroom to `~88%` (`~240–460 ms`). |
| **12 GB** (e.g., RTX 3080 Ti 12 GB) | `~7.8–8.6 GiB` | **`gemma4:12b`** *(best overall translation quality + Vision, live-verified)*, **`qwen3.5:9b`** w/ `V2_balanced` *(best mid-VRAM multimodal option)*, or **`qwen3:8b`** *(lowest latency / max headroom)* | Verified on RTX 3080 Ti: **`gemma4:12b`** (`s308`) ran **`100%` GPU (`gpu_layers=-1`, `8,628 MiB`)** concurrently alongside active `Kokoro-82M:cuda` (`774 MiB` idle → `1,418–1,428 MiB`) + `Whisper` Vulkan (`1,094 MiB`), peaking at **`11,174 / 12,288 MiB` (`730 MiB` free)** at `~217–435 ms` concurrent latency (`80.0 / 100` v2 blind quality, `1.4%` severe errors). **`qwen3.5:9b`** (`V2_balanced`, `~7,538 MiB` total / `~4.4 GiB` idle-Whisper free, `300.3 ms` med) significantly beats `qwen3:8b` (`71.1` vs `65.0` common quality, `97.0%` vs `94.0%` gate). **`qwen3:8b`** (`~6,436 MiB` total / `~4.6–5.5 GiB` free, **`121.9 ms` med**) remains the fastest low-VRAM fallback. `gemma3:12b` spilled to `77.5%` VRAM (`1,407.6 ms` med). |

---

## 2. Kokoro-82M CUDA vs. CPU INT8 Streaming TTFA

- **Kokoro-82M CUDA:** Streams first PCM audio in **`48–275 ms` (median)** on GPU.
- **Kokoro-82M CPU INT8 (`i7-6700K`, 4c/8t):** Streams first PCM audio in **`603–877 ms`** at `threads=4` and **`687–981 ms`** at `threads=8` (`internal/worker/backends.go` enables CUDA automatically whenever `libonnxruntime_providers_cuda.so` is present in `/app`).
- **Benchmarking rule:** Because `/v1/tts/synthesize` with `"stream": true` flushes HTTP 200 headers immediately *before* inference begins, true streaming Time-to-First-Audio (TTFA) must be measured when the **first complete binary PCM frame** (`[uint32 LE sample_rate][uint32 LE num_samples][num_samples * float32 LE]`) arrives—not at HTTP header receipt.

---

## 3. Cross-Model Translation Comparison

### 3.1 `I18` Prompt on RTX 3080 10 GB (`74`-Case Hard Suite)

All three models were evaluated on the `74`-case regression suite ([`prompt-engineering-and-matrix.md`](prompt-engineering-and-matrix.md)) using `/v1/chat/completions`, `"temperature": 0.0`, `"reasoning_effort": "none"`, and `context_length: 4096`:

| Model | Total (`74`) | Non-Latin (`20`) | Latin / Code-Switched (`17`) | `EN_SKIP` (`25`) | Clean Laughs (`8`) | `ES` Gen (`4`) | Semantic Checks (`6`) | Median / p95 ms | Behavioral Notes |
| --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | ---: | --- |
| **`qwen3:8b`** | **72/74** | 19/20 | **17/17** | 24/25 | **8/8** | **4/4** | 5/6 | **125.2 / 228.1** | Best overall accuracy and latency; `100%` VRAM (`5.31 GB`); led Latin/code-switched accuracy by a wide margin (`+5` to `+8` over 4B models). |
| **`qwen3.5:4b`** | 66/74 | 19/20 | 12/17 | 24/25 | 7/8 | 4/4 | **6/6** | 219.7 / 310.8 | Strongest semantic fidelity on katakana modifiers (`6/6`), but dropped 5 Latin/Tagalog/mixed-script inputs and ran ~1.75x slower median latency. |
| **`gemma3:4b`** | 66/74 | **20/20** | 9/17 | **25/25** | 8/8 | 4/4 | 5/6 | 159.8 / 223.3 | Caught all non-Latin & `EN_SKIP` inputs, but missed `8/17` Latin foreign rows and hallucinated `"Haha!"` on `4` non-laugh inputs (`おなら`, `дануна`, `ебать`, `хуясе`). |

### 3.2 RTX 3080 Ti 12 GB Five-Model Shootout (`114`-Case `S3_08` Suite)

After swapping in the **RTX 3080 Ti (12 GB)** with `Kokoro-82M:cuda` + `Whisper Large-v3-Turbo` loaded in `towncrier-worker`, all 5 contenders (`Q4_K_M`, `ollama` v`0.40.21`) were evaluated across the combined `74`-case dev + `40`-case unseen holdout suite (`114` total) using the winning `S3_08_s206_zhiza_ptdr` prompt (`reasoning_effort: "none"`, `temperature: 0.0`, `max_tokens: 128`):

| Rank | Model | Score | Hard (`114`) | Dev `74` | Hold `40` | `EN_SKIP` (`35`) | Laugh (`13`) | Sem (`8`) | Leaks (`inv`/`par`/`kkk`/`ctrl`) | Median / Avg / p95 ms | `api/ps` VRAM % | `nvidia-smi` Used / Free | Ollama Capabilities |
|---:|---|---:|---:|---:|---:|---:|---:|---:|---|---:|---:|---:|---|
| **1** | **`gemma4:12b`** | **146.5** | 111/114 | 72/74 | **39/40** | **35/35** | **13/13** | **8/8** | **`0/0/0/0`** | 788.8 / 808.5 / 1,227.5 | `100.0%` *(see below)* | `11,494` / **`410 MiB`** | Vision, Tools, Thinking |
| **2** | **`qwen3:8b`** | **145.0** | 111/114 | **73/74** | 38/40 | **35/35** | 12/13 | **8/8** | **`0/0/0/0`** | **128.8 / 135.7 / 233.3** | **`100.0%`** (`5.31 GB`) | **`7,256` / `4,648 MiB`** | Tools, Thinking *(text-only)* |
| 3 | `gemma3:12b` | 144.5 | 111/114 | 72/74 | **39/40** | **35/35** | **13/13** | **8/8** | `1/0/0/0` (`LT14`) | 1,407.6 / 1,506.0 / 2,303.2 | `77.5%` (`6.11 / 7.88 GB`) | `10,918` / `986 MiB` | Vision |
| 4 | `ministral-3:8b` | 143.5 | **112/114** | **73/74** | **39/40** | **35/35** | **13/13** | 7/8 | `1/0/0/0` (`NL14`; `4` `*...*`, `1` filtered) | 148.6 / 168.9 / 250.8 | `100.0%` (`5.39 GB`) | `10,096` / `1,808 MiB` | Vision, Tools |
| 5 | `ministral-3:8b` (`S3_08_tts_clean`) | 141.5 | 110/114 | 71/74 | **39/40** | **35/35** | **13/13** | 7/8 | `1/0/0/0` (`NL14`; `3` `*...*`, `0` filtered) | 139.1 / 155.0 / 234.6 | `100.0%` (`5.39 GB`) | `10,108` / `1,796 MiB` | Vision, Tools |
| 6 | `qwen3.5:9b` | 140.0 | 106/114 | 68/74 | 38/40 | **35/35** | 12/13 | **8/8** | `0/0/0/0` | 292.3 / 301.1 / 400.3 | `100.0%` (`5.55 GB`) | `10,338` / `1,566 MiB` | Vision, Tools, Thinking |
| 7 | `gemma4:e4b` | 128.0 | 106/114 | 69/74 | 37/40 | **35/35** | 12/13 | **8/8** | `1/0/1/0` (`LT10`, `H35`; `1` `*clutch*`) | **80.3 / 89.5 / 134.6** | `100.0%` *(under-rep.)* | `8,636` / `3,268 MiB` | Vision, Audio, Tools |

- **`qwen3:8b` vs. `ministral-3:8b` / `gemma4:e4b` in v1 follow-ups:** Under `S3_08_tts_clean` (explicitly banning Markdown emphasis and `(Message filtered)` placeholders), `ministral-3:8b` eliminated `(Message filtered)` (`LT17` became `SKIP`) and ran slightly faster (`139.1 ms` med), **but** still leaked `3` `*...*` Markdown hits (`NL06`, `NL11`, `NL13`), translated `бабка` as `"bitch"`, invented 1 laugh (`NL14`), and regressed `NL18` (`141.5`). Meanwhile `gemma4:e4b` (`6.13 GiB` manifest, Vision+Audio+Tools) was the fastest model tested (`80.3 ms` med, `3,268 MiB` free VRAM), **but** dropped `-17.0` points (`106/114`) on short slang and code-switching.

### 3.3 v2 `300`-Case Blind Benchmark & Concurrent `gemma4:12b` Stress Test

Because the `114`-case suite above over-weighted binary `SKIP` gating and tested only `qwen3:8b`'s home-field `S3_08` prompt, we re-evaluated all four primary contenders (`qwen3:8b`, `qwen3.5:9b`, `ministral-3:8b`, `gemma4:12b`) on **`300` scrubbed real livestream chat messages across 13 languages** (`78` skip / `222` translate) across **both** `s308` and neutral `v2_balanced`, followed by **blind `A`/`B`/`C`/`D` semantic grading (`0–3`)** and `10,000`-resample paired bootstrap significance testing (full report & methodology in [`multilingual-v2-eval-and-methodology.md`](multilingual-v2-eval-and-methodology.md)):

| Model (Primary Prompt) | Smart Gate Acc (`300`) | `EN_SKIP` FP (`70`) | Blind `Meaning All` (`222`) | Blind `Meaning Common` (`205`) | Severe Errors (`%` tr.) | Median / p95 ms *(idle Whisper)* |
|---|---:|---:|---:|---:|---:|---:|
| **`gemma4:12b`** (`s308` / `v2`) | **`98.00%`** *(99.00% `v2`)* | **`1/70`** | **`2.401` (`80.0`)** | **`2.468` (`82.3`)** | **`3/217` (`1.4%`)** | `332.9 / 454.3` |
| **`qwen3.5:9b`** (`v2_balanced`) | **`97.00%`** *(vs. `88.00%` `s308`)* | `2/70` | **`2.045` (`68.2`)** | **`2.132` (`71.1`)** | `9/215` (`4.2%`) | `300.3 / 459.2` |
| **`qwen3:8b`** (`s308`) | `94.00%` | `9/70` | `1.883` (`62.8`) | `1.951` (`65.0`) | `11/214` (`5.1%`) | **`121.9 / 246.1`** |
| **`ministral-3:8b`** (`v2_balanced`) | `96.33%` | `2/70` | `1.856` (`61.9`) | `1.946` (`64.9`) | `13/213` (`6.1%`) | `160.0 / 285.9` |

- **V2 Key Findings:**
  - **`gemma4:12b` leads decisively on quality and gate:** Beat every 8B–9B model by `+11.2` to `+17.4` points (`p = 3.80e-05` vs. `qwen3.5:9b`, `p < 1e-8` vs. `qwen3:8b` / `ministral-3:8b`) with one-third the severe errors (`1.4%`). Under simultaneous triple-load stress (`Kokoro CUDA` + `Whisper Vulkan` + `gemma4:12b`), peak VRAM reached **`11,174 / 12,288 MiB` (`730 MiB` free)** with **`233–285 ms` Kokoro TTS**, **`108–172 ms` Whisper Vulkan STT**, and **`243–435 ms` concurrent translation**, surviving even a cold `towncrier-worker` restart while `gemma4:12b` remained pinned in VRAM.
  - **`qwen3.5:9b` truly outperforms `qwen3:8b` once prompt-unbiased:** Switching from `qwen3:8b`'s `s308` prompt to neutral `v2_balanced` raised `qwen3.5:9b` `+9.0%` on gating (`88.00% → 97.00%`, `p = 0.0352` vs. `qwen3:8b`'s `94.00%`) and `+6.0` points on common translated quality (`p = 0.00099`, `68` wins vs. `34` losses), at `~2.5x` higher median latency (`300.3 ms` vs. `121.9 ms`).
  - **`qwen3:8b` remains the speed/headroom champion**, though real Twitch English slang exposed `9/70` `EN_SKIP` false positives on `s308` and `11` (`5.1%`) severe errors.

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
- **Fix:** Set `OLLAMA_KEEP_ALIVE=-1` in `docker-compose.yml` and pre-warm the active model after boot/recreate.

### 4.5 Gemma 4 `/api/ps` VRAM Reporting Quirk & Startup Allocation Order
- Ollama `v0.40.21` under-reports `size` and `size_vram` in `GET /api/ps` for Gemma 4 weights (`810,727,504`–`910,625,339` bytes for `gemma4:12b` despite `8.0 GB` on disk; `396,162,496` bytes for `gemma4:e4b`). Always check `nvidia-smi` (total card memory + `nvidia-smi --query-compute-apps`) and `docker logs towncrier-ollama` (`gpu_layers=-1` / `CUDA0`) rather than trusting `/api/ps` alone.
- When running large (`~8.6 GiB`) models alongside `Kokoro-82M:cuda` and `Whisper Large-v3-Turbo` Vulkan on a `12 GB` GPU, always test a **cold `towncrier-worker` restart with the LLM already resident** plus an active TTS synthesis call (`+654 MiB` CUDA workspace allocation) and confirm `WhisperCpp` logs `vulkan:...` rather than silently falling back to `cpu (4 threads)`.
