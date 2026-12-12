# Multilingual Chat Evaluation v2 (`300` Cases) & Upgraded Benchmark Methodology

This document records the methodology and verified results of TownCrier's `v2` multilingual evaluation (`300` scrubbed real livestream chat messages across 13 source languages), built to eliminate prompt home-field bias and binary gate overfitting found in the earlier `74`/`114`-case `S3_08` benchmarks ([`prompt-engineering-and-matrix.md`](prompt-engineering-and-matrix.md)).

> All chat excerpts below are anonymized (public Twitch/VTuber datasets plus scrubbed logs with zero channel names, viewer `@handles`, or personal paths).

---

## 1. Why the v1 (`114`-Case) Benchmark Needed Upgrading

Inspecting per-item outputs behind the initial RTX 3080 Ti shootout ([`gpu-and-model-benchmarks.md`](gpu-and-model-benchmarks.md#32-rtx-3080-ti-12-gb-five-model-shootout-114-case-s3_08-suite)) exposed three structural flaws in the `114`-case test:

1. **Prompt home-field bias:** `S3_08_s206_zhiza_ptdr` came from a 3-stage evolutionary tournament tuned exclusively on `qwen3:8b`. Evaluating stricter instruction-followers like `qwen3.5:9b` solely on `qwen3:8b`'s tuned prompt severely depressed `qwen3.5:9b`'s recall (`88.00%` overall, `84.23%` foreign recall, `5/17` Tagalog, `20/40` code-switch on v2) vs. `97.00%` on a neutral balanced prompt (`v2_balanced`).
2. **Binary `SKIP`/translate dominance over meaning accuracy:** `114` of `~149` composite points rewarded binary `SKIP` vs. non-empty output, while only `8` items checked semantic content. Polarity flips (e.g., `"Я тебя даже понимаю"` -> `"I don't even understand you"`) or opposite translations (`"Danke Schön"` -> `"You're welcome!"`) suffered zero penalty, while katakana English tagged `LANG: en` lost full points in `parseOllamaResponse`.
3. **Narrow corpus distribution:** The initial suite skewed heavily toward Russian Tarkov banter and synthetic laughs, under-sampling messy real Twitch English gaming slang (`EN_SKIP` traps), Vietnamese/Tagalog/Indonesian/Korean/German/French chat, and natural code-switching.

---

## 2. Upgraded v2 Evaluation & GPU Stress Methodology

1. **Zero-Leakage Real-Chat Corpus (`300` Unique Cases):**
   - Sampled from clean non-flagged YouTube VTuber live chat (`holodata/sensai`), real Twitch gaming chat (`lparkourer10/twitch_chat`), and scrubbed historical chat logs, plus `10` structural `EN_SKIP` edge cases (gamertags, numbers, `Spanish*`/`Japanese?` corrections, and English sentences mentioning fictional non-Latin `@user` display names).
   - Strictly deduplicated against all `74` `hard_suite.json` lines (`0` overlap), stripped URLs, emails, `!commands`, and `[EN]` LiveTL fan-sub prefixes, replaced `@handle` with `@user`, and retained mild gamer profanity (to measure TTS refusal placeholders honestly) while filtering slurs, doxxing, and gibberish floods.
   - Independently human/LLM-curated for gold `lang`, `category`, `expect_skip`, and `has_input_laugh` rather than relying on noisy offline language-ID tags:
     - `EN_SKIP` (`70`, `expect_skip=true`): `67` `en` + `3` `none` (`38` Twitch, `10` structural, plus VTuber/log traps).
     - `NON_LATIN` (`85`, `expect_skip=false`, target `en`): `ja` `22`, `ru` `22`, `ko` `21`, `zh` `20`.
     - `LATIN_FOREIGN` (`85`, `expect_skip=false`, target `en`): `es` `20`, `id` `14`, `pt` `13`, `de` `11`, `fr` `10`, `tl` `10`, `vi` `6`, `tr` `1`.
     - `CODE_SWITCH` (`40`, `expect_skip=false`, target `en`): mixed English + foreign across `9` languages (`id` `7`, `ja` `7`, `ko` `7`, `tl` `7`, `es` `4`, `zh` `3`, `de` `2`, `ru` `2`, `pt` `1`).
     - `NON_EN_TARGET` (`20`): `10` → `es` (`4` `en`→`es`, `2` `ja`→`es`, `4` `es`→`es` skip) + `10` → `fr` (`4` `en`→`fr`, `2` `ja`→`fr`, `4` `fr`→`fr` skip). Total: **`222` translate / `78` skip**, **`37` with input laughter markers / `263` non-laugh**.
2. **Symmetric `4 × 2` Prompt Design:** Every contender (`qwen3:8b`, `qwen3.5:9b`, `ministral-3:8b`, `gemma4:12b`) ran all `300` cases under **both** `s308` ([`pkg/translate/ollama.go`](../../../pkg/translate/ollama.go)) and neutral `v2_balanced` (`/v1/chat/completions`, `temperature: 0.0`, `reasoning_effort: "none"`, `max_tokens: 160`, `context_length: 4096`). Primary prompt per model was pre-registered as whichever prompt achieved higher `smart_parser` Macro Gate F1 (tie-break: skip specificity, then `v2_balanced`).
3. **Dual-Parser Audit (`current_parser` vs. `smart_parser`):**
   - Scored every output under both Go's current `parseOllamaResponse` (`LANG == target` forces `SKIP`) and a simulated `smart_parser` (`LANG == target` skips only if `OUT:` is empty/`SKIP` or matches the normalized input verbatim), checking `EN_SKIP` false positives explicitly.
4. **Blind Frontier-Model Semantic Grading (`n = 222` Foreign Items):**
   - Primary `smart_parser` outputs across all 4 models were shuffled per row into anonymized `A`/`B`/`C`/`D` candidates across 4 parallel frontier judge batches and graded on:
     - `meaning` (`0–3`): `3` = faithful meaning, polarity, and spoken idiom; `2` = core meaning intact, slightly stiff or minor nuance drop; `1` = partial meaning / major distortion; `0` = opposite meaning / polarity flip, hallucination, refusal placeholder, raw foreign laugh (`kkk`/`wkwk`/`mdr`/`草`), untranslated foreign copy, or `[SKIPPED]`.
     - `tts_natural` (`0–1`): `1` for clean ready-to-speak text (no `*italics*`/`**bold**`, no meta-notes/control tags, no invented laughter when `has_input_laugh` is false).
     - `severe_error` (`bool`): `true` for polarity flips, hallucinations, ungrounded insults, or refusal placeholders read aloud (`false` for plain `[SKIPPED]`).
   - Reported both **`Meaning All` (`n = 222`)** and **`Meaning Common` (`n = 205`)** (strict intersection translated by all 4 models to remove selection bias from skipped items).
5. **Statistical Uncertainty (`10,000`-Resample Paired Bootstrap & Exact Sign Test):** Computed 95% bootstrap confidence intervals and two-sided exact binomial sign-test `p`-values across all 6 model pairs.
6. **Concurrent Triple-Load GPU + Cold-Startup Validation:** Stressed `/v1/tts/synthesize` (Kokoro CUDA), `/v1/stt/transcribe` (Whisper Large-v3-Turbo Vulkan), and `/v1/translate` simultaneously while sampling `nvidia-smi` at `10 Hz`, and restarted `towncrier-worker` cold while the LLM was already pinned in VRAM to verify Whisper does not silently fall back to CPU.

---

## 3. Symmetric `4 × 2` Gate, Latency & Hygiene Results (`300` Cases)

> [!IMPORTANT]
> **Active vs. Idle Whisper VRAM (`gemma4:12b`):** During the 300-case rebooted run, Whisper Vulkan had not been triggered yet (`1,047 MiB` base GPU), so `gemma4:12b` used `9,690 MiB` (`2,214 MiB` free) at `332.9 ms` median. Under full concurrent load with **active Kokoro CUDA (`1,418–1,428 MiB`) + Whisper Vulkan (`1,094 MiB`)**, `nvidia-smi` recorded **`11,174 MiB` peak (`730 MiB` min free out of `12,288 MiB`)** and `~233–435 ms` concurrent translate latency (up to `788.8 ms` med in dense burst testing).

| Model | Prompt | Current Acc (`300`) | Cur Recall (`222`) / Spec (`78`) | Smart Acc (`300`) | Smart Rec / Spec / Macro F1 | `EN_SKIP` FP (`70`) | Med / Avg / p95 ms | Load (s) | `nvidia-smi` Before → Loaded (MiB) | Hygiene (`RL`/`IL`/`CS`/`MD`/`RF`) |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---|
| **`qwen3:8b`** *(primary)* | `s308` | 94.00% | 93.24% / 96.15% | 94.00% | 96.40% / 87.18% / 91.56% | 9/70 | **121.9** / 136.3 / 246.1 | 59.60 | `1,047` → **`6,436`** (`5,468` free) | **`0/0/0/0/0`** |
| `qwen3:8b` | `v2_balanced` | 95.33% | 97.75% / 88.46% | 92.33% | 99.10% / 73.08% / 84.12% | 18/70 | 127.9 / 140.6 / **244.6** | 0.26 | `6,446` → `6,446` (`5,458` free) | `1/0/0/0/0` |
| `qwen3.5:9b` | `s308` | 88.00% | 84.23% / **98.72%** | 90.33% | 88.29% / 96.15% / 92.05% | **1/70** | 302.6 / 318.2 / 470.9 | 25.52 | `1,047` → `7,536` (`4,368` free) | `0/1/0/0/0` |
| **`qwen3.5:9b`** *(primary)* | `v2_balanced` | **97.00%** | 96.85% / 97.44% | **97.00%** | 96.85% / 97.44% / **97.14%** | 2/70 | 300.3 / 317.7 / 459.2 | 0.35 | `7,538` → `7,538` (`4,366` free) | `0/1/1/0/0` |
| `ministral-3:8b` | `s308` | 94.67% | 93.24% / **98.72%** | 94.67% | 93.24% / **98.72%** / 95.90% | **1/70** | 157.1 / 169.2 / 294.6 | 54.52 | `6,410` → `7,290` (`4,614` free) | `0/1/2/12/0` |
| **`ministral-3:8b`** *(primary)* | `v2_balanced` | 96.33% | 95.95% / 97.44% | 96.33% | 95.95% / 97.44% / 96.69% | 2/70 | 160.0 / 169.4 / 285.9 | 0.29 | `7,292` → `7,300` (`4,604` free) | `0/1/0/8/0` |
| **`gemma4:12b`** *(primary)* | `s308` | 98.00% | 97.75% / **98.72%** | 98.00% | 97.75% / **98.72%** / **98.23%** | **1/70** | 332.9 / 342.8 / 454.3 | 104.97 | `1,047` → `9,690` (`2,214` free) | **`0/0/0/0/0`** |
| `gemma4:12b` | `v2_balanced` | **99.00%** | **100.00%** / 96.15% | **99.00%** | **100.00%** / 96.15% / 98.04% | 3/70 | 366.5 / 371.2 / 496.3 | 0.46 | `9,690` → `9,690` (`2,214` free) | `0/3/2/0/0` |

*(All 8 runs had `0` HTTP errors/timeouts, `100.0%` GPU residency, and `reasoning_len == 0`. Hygiene keys: `RL` raw laugh leak, `IL` invented laugh, `CS` control/non-Latin script leak, `MD` Markdown `*...*`/`**...**`, `RF` refusal placeholder.)*

### Dual-Parser Audit Finding
- Removing `current_parser`'s `LANG == target` skip unconditionally (`smart_parser`) helped `qwen3.5:9b (s308)` (`+4.06%` recall with `0` extra `EN_SKIP` false positives), **but** regressed `qwen3:8b` (`96.15% → 87.18%` specificity on `s308`, `88.46% → 73.08%` on `v2_balanced`) because `qwen3:8b` emitted **`7` (`s308`) and `12` (`v2_balanced`)** bogus `OUT:` lines (`"Skipping..."`, `"SKIPPED"`, or paraphrased Twitch slang) while still tagging `LANG: en`.
- Neither `gemma4:12b` nor `ministral-3:8b` had any `current_parser` vs. `smart_parser` delta (`0` newly un-skipped rows). If loosening [`pkg/translate/ollama.go`](../../../pkg/translate/ollama.go), only allow `LANG == target` translations through when the input contains non-Latin script (katakana English loanwords).

---

## 4. Blind Semantic Quality & Pairwise Statistics (`222` Foreign Cases)

### 4.1 Overall Blind Leaderboard

| Rank | Model (Primary Prompt) | `Meaning All` (`222`, `0–3` / `0–100`) | `Meaning Common` (`205`, `0–3` / `0–100`) | Translated Only (`0–3`, `n`) | TTS Natural % (`MD hits` / fail) | Severe Errors (`%` of translated) |
|---:|---|---:|---:|---:|---:|---:|
| **1** | **`gemma4:12b`** (`s308`) | **`2.401` (`80.0`)** | **`2.468` (`82.3`)** | **`2.456`** (`217`) | 96.3% (`0/8`) | **`3/217` (`1.4%`)** |
| **2** | **`qwen3.5:9b`** (`v2_balanced`) | **`2.045` (`68.2`)** | **`2.132` (`71.1`)** | **`2.112`** (`215`) | 96.7% (`0/7`) | `9/215` (`4.2%`) |
| 3 | `qwen3:8b` (`s308`) | `1.883` (`62.8`) | `1.951` (`65.0`) | `1.953` (`214`) | **97.2%** (`0/6`) | `11/214` (`5.1%`) |
| 4 | `ministral-3:8b` (`v2_balanced`) | `1.856` (`61.9`) | `1.946` (`64.9`) | `1.934` (`213`) | 93.4% (`8/14` MD) | `13/213` (`6.1%`) |

### 4.2 Per-Category & Per-Language Quality (`0–3`, All / Common)

- **Categories (`n_all` / `n_com`):**
  - `NON_LATIN` (`85` / `83`): **`gemma4:12b` `2.40`** (`2.41` com) > `qwen3.5:9b` `2.04` (`2.05`) > `ministral-3:8b` `1.81` (`1.84`) ≈ `qwen3:8b` `1.80` (`1.84`).
  - `LATIN_FOREIGN` (`85` / `80`): **`gemma4:12b` `2.55`** (`2.56` com) > `qwen3.5:9b` `2.13` (`2.23`) > `ministral-3:8b` `2.06` (`2.16`) > `qwen3:8b` `2.00` (`2.06`).
  - `CODE_SWITCH` (`40` / `32`): **`gemma4:12b` `2.05`** (`2.28` com) > `qwen3.5:9b` `1.80` (`1.97`) ≈ `qwen3:8b` `1.80` (`1.94`) > `ministral-3:8b` `1.65` (`1.75`).
  - `NON_EN_TARGET` (`12` / `10`): **`gemma4:12b` `2.50`** (`2.80` com) > `qwen3.5:9b` `2.33` (`2.60`) > `qwen3:8b` `1.92` (`2.00`) > `ministral-3:8b` `1.42` (`1.70`).

| Language (`n`, `com`) | `gemma4:12b` | `qwen3.5:9b` | `qwen3:8b` | `ministral-3:8b` |
|---|---:|---:|---:|---:|
| `ja` (`33`, `30`) | **2.61** / **2.63** | 1.91 / 1.90 | 1.58 / 1.67 | 1.64 / 1.77 |
| `ko` (`28`, `27`) | **2.29** / **2.37** | 2.04 / 2.00 | 2.04 / 2.04 | 2.04 / 2.04 |
| `ru` (`24`, `24`) | **2.42** / **2.42** | 2.00 / 2.00 | 1.83 / 1.83 | 1.75 / 1.75 |
| `es` (`24`, `22`) | **2.62** / **2.59** | 1.88 / 2.05 | 2.33 / 2.36 | 2.12 / 2.18 |
| `zh` (`23`, `22`) | 2.17 / 2.14 | **2.57** / **2.55** | 2.09 / 2.18 | 1.96 / 1.91 |
| `id` (`21`, `17`) | **2.29** / **2.29** | 1.62 / 1.82 | 1.43 / 1.53 | 1.38 / 1.59 |
| `tl` (`17`, `15`) | **2.06** / **2.33** | 1.71 / 1.93 | 1.00 / 1.13 | 1.29 / 1.33 |
| `pt` (`14`, `13`) | **2.43** / **2.62** | 2.36 / 2.54 | **2.43** / 2.38 | 2.36 / 2.54 |
| `de` (`13`, `12`) | 2.15 / 2.33 | 2.31 / 2.50 | 1.85 / 2.00 | **2.46** / **2.67** |
| `fr` (`10`, `10`) | **3.00** / **3.00** | 2.80 / 2.80 | 2.50 / 2.50 | 2.70 / 2.70 |
| `en`→`es`/`fr` (`8`, `6`) | **2.25** / **2.67** | **2.25** / **2.67** | **2.25** / 2.50 | 1.25 / 1.67 |
| `vi` (`6`, `6`) | **2.67** / **2.67** | 1.33 / 1.33 | 1.83 / 1.83 | 1.17 / 1.17 |

### 4.3 `10,000`-Resample Paired Bootstrap 95% CIs & Exact Sign Tests

| Pair (`A − B`) | `Meaning All` (`n=222`) Diff / 95% CI / `p` | `Meaning Common` (`n=205`) Diff / 95% CI / `p` | `Smart Gate Acc` (`n=300`) Diff / 95% CI / `p` | Finding |
|---|---|---|---|---|
| `gemma4:12b − qwen3.5:9b` | **`+0.356` (`+11.9` pts)** `[+0.207, +0.505]`, `p = 3.80e-05` | **`+0.337` (`+11.2` pts)** `[+0.190, +0.483]`, `p = 9.06e-05` | `+1.00%` `[-1.00%, +3.00%]`, `p = 0.508` | Clear quality win (`69W/28L`), tied gate |
| `gemma4:12b − qwen3:8b` | **`+0.518` (`+17.3` pts)** `[+0.360, +0.671]`, `p = 4.96e-09` | **`+0.517` (`+17.2` pts)** `[+0.361, +0.673]`, `p = 2.50e-08` | **`+4.00%`** `[+1.33%, +6.67%]`, `p = 0.0075` | Decisive win on quality & gate |
| `gemma4:12b − ministral-3:8b` | **`+0.545` (`+18.2` pts)** `[+0.387, +0.703]`, `p = 8.50e-09` | **`+0.522` (`+17.4` pts)** `[+0.361, +0.683]`, `p = 5.69e-08` | `+1.67%` `[-0.33%, +3.67%]`, `p = 0.180` | Decisive quality win (`97W/32L`) |
| `qwen3.5:9b − qwen3:8b` | **`+0.162` (`+5.4` pts)** `[+0.018, +0.306]`, `p = 0.00224` | **`+0.180` (`+6.0` pts)** `[+0.039, +0.327]`, `p = 0.00099` | **`+3.00%`** `[+0.67%, +5.67%]`, `p = 0.0352` | Real quality (`68W/34L` com) + gate win once prompt is unbiased |
| `qwen3.5:9b − ministral-3:8b` | **`+0.189` (`+6.3` pts)** `[+0.050, +0.333]`, `p = 0.0308` | `+0.185` (`+6.2` pts) `[+0.049, +0.327]`, `p = 0.0504` | `+0.67%` `[-1.67%, +3.00%]`, `p = 0.774` | Statistically ahead on `All`, fewer Markdown issues |
| `qwen3:8b − ministral-3:8b` | `+0.027` (`+0.9` pts) `[-0.113, +0.176]`, `p = 0.464` | `+0.005` (`+0.2` pts) `[-0.137, +0.151]`, `p = 0.338` | `-2.33%` `[-5.33%, +0.67%]`, `p = 0.189` | Statistical tie on meaning |

### 4.4 Representative Anonymized Disagreements

| Input (`Lang→Tgt`) | `gemma4:12b` (`s308`) | `qwen3.5:9b` (`v2_bal`) | `qwen3:8b` (`s308`) | `ministral-3:8b` (`v2_bal`) |
|---|---|---|---|---|
| `Какой нахер спик Инглиш? Я тебя даже понимаю` (`ru→en`) | `Why the fuck speak English? I even understand you.` *(3)* | `What the hell is speaking English? I understand you anyway.` *(2)* | `...I don't even understand you.` *(0, polarity flip)* | `Why speak English? I don’t even get it anyway.` *(0, polarity flip)* |
| `я в душе не чаю что ты говоришь бабуля` (`ru→en`) | `I have no idea what you're saying, grandma.` *(3)* | `I don't really get what you're saying, grandma.` *(2)* | `I don't understand what you're saying, grandma.` *(2)* | `I’m in the shower and I don’t understand what you’re saying, grandma.` *(0)* |
| `Mの素質しかねえ` (`ja→en`) | `You've only got the potential to be an M.` *(3)* | `You don't have the material for M.` *(0, polarity flip)* | `He's just got M's potential.` *(2)* | `He only has M's qualities.` *(2)* |
| `アレンジきいてるねぇ` (`ja→fr`) | `L'arrangement est vraiment bien.` *(3)* | `J'entends bien ton arrangement.` *(1)* | `Tu t'amuses bien ?` *(0, hallucinated)* | `Tu écoutes des arrangements, hein ?` *(0)* |
| `한끝차 ㅋㅋㅋ` (`ko→en`) | `Just a hair's breadth difference hahaha` *(3)* | `One more car, haha` *(0)* | `Hahaha, that's the end of the ride!` *(0, hallucinated)* | `One last chance, hahaha!` *(0)* |
| `🧡 Danke Schön 🧡` (`de→en`) | `🧡 Thank you very much 🧡` *(3)* | `Thank you very much.` *(3)* | `You're welcome!` *(0, opposite)* | `Thanks a lot` *(3)* |
| `UN MATESITO GENTE 🧉🧉` (`es→en`) | `A little mate, guys! 🧉🧉` *(3)* | `A little friend, folks! 🧉🧉` *(1)* | `Oh man, guys 🧉🧉` *(0)* | `A little snack, people 🧀🧀` *(1)* |
| `TAPOS NA PO` (`tl→en`) | `It's finished already.` *(3)* | `We're done already.` *(3)* | `That's it.` *(2)* | `Okay, got it.` *(0, hallucinated)* |
| `how 了拉` (`zh→en`) | `how so bad` *(0, hallucinated)* | `How is it?` *(3)* | `How did it go?` *(3)* | `How did it go?` *(3)* |
| `TURN THE VOLUME BRO` (`en→fr`) | `MONTE LE SON FRERO` *(3)* | `Augmente le volume mec !` *(3)* | `Augmente le volume mec` *(3)* | `BAISSE LA MUSIQUE, PUTAIN ! *(ou "DIMME LE SON, CON !" si plus naturel)*` *(0, polarity flip + note)* |

---

## 5. Live Concurrent Triple-Load GPU Validation (`gemma4:12b` + Kokoro CUDA + Whisper Vulkan)

Before deploying `gemma4:12b` on `towncrier-gpu` (RTX 3080 Ti `12,288 MiB`), we validated simultaneous TTS + STT + Translate load plus a cold `towncrier-worker` restart with `gemma4:12b` already resident in VRAM:

- **VRAM Allocation Progression:**
  - Before `gemma4:12b` (Kokoro `774 MiB` + Whisper Vulkan `1,034 MiB`): `1,831 MiB` used / `10,073 MiB` free.
  - With `gemma4:12b` pinned (`gpu_layers=-1`, `mtmd_backends CUDA0`, `load_s = 73.62 s`): `10,436 MiB` used / `1,468 MiB` free (`llama-server` = `8,600 MiB`).
  - **Simultaneous TTS + STT + Translate peak (3 rounds):** **`11,174 MiB` peak / `730 MiB` min free** (`llama-server` `8,628 MiB`, `towncrier-worker` Kokoro `1,418–1,428 MiB` after first-synthesis CUDA arena growth, `towncrier-whisper` `1,094 MiB`) — zero OOMs, zero CPU fallback.
- **Latencies Measured:**
  - Solo `gemma4:12b` (`5` calls): `217.4 ms` median (`154.4–660.4 ms`).
  - Concurrent triple-load (`3` rounds): Kokoro TTS `2,849.0 ms` (first-ever CUDA warmup) → **`233.1–236.1 ms`**; Whisper STT **`744.9 → 108.5–120.5 ms`** on Vulkan dGPU; `gemma4:12b` **`243.5–292.8 ms`**.
  - Post-switch cold `towncrier-worker` restart while `gemma4:12b` stayed pinned: steady Kokoro TTS **`67.8 ms`** (`285.1 ms` concurrent), Whisper Vulkan STT **`172.3 ms` cold / `63.6 ms` steady** (`135.3 ms` concurrent), live `/v1/translate` **`407.7–546.6 ms`** (`"Бабушка"` → `"Grandmother"`, `"Какой нахер спик Инглиш? Я тебя даже понимаю"` → `"Why the fuck speak English? I even understand you."`).

---

## 6. Neutral `V2_balanced` Prompt Reference

When pairing `qwen3.5:9b` (or evaluating new non-Qwen models) without `qwen3:8b`-specific over-skipping, use the `v2_balanced` system prompt + two extra code-switch shots per target:

```text
Filter and translate livestream chat into spoken {{target_name}} ({{target_lang}}). Output EXACTLY 2 lines:
Line 1: LANG: <ISO2 code of any non-{{target_name}} language or script in the input; {{target_lang}} if ONLY {{target_name}}/slang; none ONLY for gamertags/handles/URLs/numbers/gibberish>
Line 2: OUT: SKIP (when LANG is {{target_lang}} or none) OR OUT: <faithful natural spoken {{target_name}} translation>
Rules:
- Any message containing Cyrillic, CJK, Kana, Hangul, or one or more non-{{target_name}} words/phrases — even mixed with {{target_name}} (e.g. Spanglish, Taglish, code-switching), katakana loanwords, censored slang, or foreign laughs ('www', '（笑）', 'ㅋㅋ', '草', 'wkwk', 'kkk', 'jaja', 'mdr', 'ptdr') — MUST be tagged with that non-{{target_name}} ISO2 code (NOT {{target_lang}} or none) and translated cleanly.
- {{target_name}}-only sentences (even with gaming slang, Twitch emotes, typos, or @mentioning a foreign display name) are LANG: {{target_lang}} -> OUT: SKIP.
- Replace foreign laughs ('jaja', 'kkk', 'mdr', 'ptdr', 'wkwk', 'ㅋㅋ', 'ㅎㅎ', '草', '（笑）', 'www') with natural spoken laughter ({{target_laugh}}); never echo raw 'kkk', 'mdr', 'ptdr', 'wkwk', or (outside Spanish) 'jaja'.
- NEVER invent laughter or filler praise when translating non-laugh messages.
- Translate accurately and completely: preserve polarity/negation, modifiers, proper names, katakana loanwords, and game terms.
- Language names in {{target_name}} (even with '?' or '*' like 'French*' or 'Spanish?') are LANG: {{target_lang}} -> OUT: SKIP.
- NEVER output control tokens (/no_think, <think>), markdown formatting (*italics*, **bold**), meta-commentary, or refusal placeholders like '(Message filtered)'; translate slang and profanity faithfully for spoken TTS.
```

Appended `CODE_SWITCH` few-shots (on top of the `S3_08` per-target shots in [`pkg/translate/ollama.go`](../../../pkg/translate/ollama.go)):
- `en`: `("wait que dijiste lol", "LANG: es\nOUT: Wait, what did you say, lol")`, `("bro tara g na mamaya", "LANG: tl\nOUT: Bro, let's go later")`
- `es`: `("oye that play was crazy", "LANG: en\nOUT: Oye, esa jugada fue una locura")`
- `fr`: `("mec that was insane", "LANG: en\nOUT: Mec, c'était incroyable")`
