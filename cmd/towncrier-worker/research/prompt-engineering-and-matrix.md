# Prompt Engineering & 32-Variant Permutation Matrix (`qwen3:8b`)

This document records the real-world livestream chat audit, iterative prompt development (`I7` -> `I18`), 3-stage evolutionary permutation matrix (`32` variants), `40`-case unseen holdout validation (`114` total cases), and final winning prompt deployed on `qwen3:8b` (`/v1/chat/completions`, `"temperature": 0.0`, `"reasoning_effort": "none"`).

> All chat examples in this repository document have been anonymized (no channel names, archive paths, or viewer `@handles`).

---

## 1. Phase 1: Real Livestream Chat Corpus Audit

Historical translated `event_logs` rows were deduplicated into **584 unique (`raw_text`, `source_lang`) messages spanning 25 detected languages** (predominantly legacy `whatlanggo` detections on English/gaming chat plus genuine Russian, Japanese, Spanish, Portuguese, French, German, Indonesian, and Korean messages).

### 1.1 Stratified Replay on `I7` (`80` Messages) & Full `584`-Row Sweep
- **80-message live worker replay (`I7`):** `0` errors, **`87.1 ms` median** (`183.9 ms` p95, `259.6 ms` max; `SKIP` median `86.8 ms`, `TRANSLATE` median `145.0 ms`).
  - **`44 / 44`** legacy `whatlanggo` English false-positives cleanly caught and `SKIP`ped (including `"dammit lol"`, `"look at screen"`, `"I've been defaced!"`, `"hide ur legos"`, `"troll gonna troll"`, `"@ForeignDisplayName that's why she's got em! Glad it worked for you"`).
  - **`20 / 20`** untranslated English gaming/slang messages forced past `lingua-go` cleanly `SKIP`ped (`85.1–90.5 ms`).
  - **`14 / 16`** genuine foreign messages translated; **`2`** false skips (`Бабушка` and `（笑）（笑）（笑）（笑）（笑）`).
- **Full 584-row `I7` sweep (`59 s` total):** `511` skipped / `73` translated. Surfacing every miss produced five concrete failure classes:
  1. **Few-shot parroting:** `I7`'s `gg すごいね -> GG, that's awesome!` caused `Japanese*` to emit `GG, that's awesome!`.
  2. **False `LANG: none` on single non-Latin words/laughs:** `Бабушка`, `дануна`, `них...кхм`, `（笑）（笑）（笑）（笑）（笑）` skipped as handles.
  3. **Raw laugh leaks (TTS hazard):** `kkk`, `mdr`, `wkwk` echoed phonetically instead of converting to spoken laughter.
  4. **Dropped modifiers & vocabulary misses:** `おなら` -> `"Belch!"` (*"fart"*), `オー、マイ・グッドネス・ダーク・サード・ディメンション` dropped `"Dark"`, `Фууууу, пве плеер` dropped `"PvE"`, `тарков` became `"Tarok"`.
  5. **Idiom / `/no_think` / punctuation failures:** `Russian?` echoed literally, `я в душе не чаю что ты говоришь бабуля` mistranslated `"в душе"` as `"I'm in the shower"`, and `/no_think` occasionally leaked in outputs.

---

## 2. Phase 2: Iterative Exploration (`I7` -> `I18`) on `74`-Case Hard Suite

The `74`-case regression suite broke down into `20` Non-Latin Foreign (`NL01`–`NL20`), `17` Latin/Code-Switched Foreign (`LT01`–`LT17`), `25` English `SKIP` (`SK01`–`SK25`), `8` Laugh Localization (`LG01`–`LG08`), and `4` Spanish-Target Generality (`ES01`–`ES04`), including `6` semantic checks (`NL01`, `NL03`, `NL04`, `NL11`, `NL12`, `NL13`):

| Iteration | Total (`74`) | Non-Latin (`20`) | Latin (`17`) | `EN_SKIP` (`25`) | Clean Laughs (`8`) | `ES` Gen (`4`) | Semantics (`6`) | Notes |
| --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | --- |
| `I7_baseline` | 69/74 | 16/20 | 17/17 | 24/25 | 5/8 | 4/4 | 0/6 | Go original default; `kkk`/modifier drops; `NL01`/`NL02` skipped |
| `I11_rules_only_4shot` | 70/74 | 17/20 | 17/17 | 24/25 | 8/8 | 4/4 | 1/6 | Clean laughs fixed via rules |
| `I12_clean_6shot` | 68/74 | 16/20 | 16/17 | 24/25 | 8/8 | 4/4 | 4/6 | Semantic fidelity rose to 4/6 |
| `I13_8shot_high_recall` | 71/74 | 18/20 | 17/17 | 24/25 | 8/8 | 4/4 | 1/6 | More shots helped recall, hurt modifiers |
| `I14_concise_6shot` | 72/74 | 19/20 | 17/17 | 24/25 | 8/8 | 4/4 | 4/6 | Parroted `"Hahaha, nice one, bro!"` |
| `I15_clean_7shot` | 71/74 | 18/20 | 17/17 | 24/25 | 8/8 | 4/4 | 5/6 | 2 invented laughs + 1 `/no_think` leak |
| `I16_clean_5shot` | 70/74 | 19/20 | 15/17 | 24/25 | 8/8 | 4/4 | 5/6 | 9 invented laughs |
| `I17_clean_3shot` | 71/74 | 20/20 | 15/17 | 24/25 | 8/8 | 4/4 | 5/6 | 14 invented laughs |
| **`I18_literal_8shot`** | **72/74** | 19/20 | **17/17** | 24/25 | **8/8** | **4/4** | **5/6** | Best seed (`125.2 ms` median / `228.1 ms` p95), but still missed `NL05`, `SK21`, `NL04` `"Dark"` |

---

## 3. Phase 3: 3-Stage Evolutionary Permutation Matrix (`32` Variants -> Top 8)

To eliminate remaining misses systematically without overfitting, we evolved the top 3 seeds (`I18`, `I15`, `I14`) across three stages (`Top 3` -> `Top 5` -> `Top 8`) under a strict zero-leakage composite rubric:

$$\text{score} = \text{hard\_ok} + 1.5\cdot\text{laugh\_clean} + 2.0\cdot\text{sem\_ok} - 10\cdot\text{kkk\_leaks} - 5\cdot\text{control\_leaks} - 2\cdot\text{invented\_laughs} - 3\cdot\text{parrot\_leaks}$$

### 3.1 Stage 1 (`12` Seeds & Single-Axis Permutations -> Top 3)

| Rank | Variant | Score | Hard (`74`) | Laugh (`8`) | Sem (`6`) | Leaks (`inv`/`par`/`kkk`/`ctrl`) | Avg ms | Finding |
|---:|---|---:|---:|---:|---:|---|---:|---|
| **1** | `S1_I18_star_anchor` | **95.0** | **73/74** | 8/8 | 5/6 | `0/0/0/0` | 130.8 | `(even with '?' or '*')` + `"Korean*"` fixed `SK21` (`Japanese*`) & `ES03`; missed `NL05` |
| **2** | `S1_I18` *(seed)* | **93.0** | 71/74 | 8/8 | 5/6 | `0/0/0/0` | **130.5** | Missed `NL05`, `SK21` (`Haha!`), `ES03` (`LANG: es`) |
| **3** | `S1_I18_cyrillic_slang` | **93.0** | 71/74 | 8/8 | 5/6 | `0/0/0/0` | 131.4 | Same as `I18` on Stage 1 |
| 4 | `S1_I18_mid_laugh` | 93.0 | 71/74 | 8/8 | 5/6 | `0/0/0/0` | 131.8 | Moving laugh shot earlier eliminated `Haha!` parrot on `SK21` (`Japanese`) |
| 5 | `S1_I15_no_ctrl` | 91.5 | 71/74 | 7/8 | 5/6 | `0/0/0/0` | 130.6 | Explicit `/no_think` guard gave `+9.0` over `S1_I15` |
| 6 | `S1_I18_generic_games` | 90.0 | 72/74 | 8/8 | 3/6 | `0/0/0/0` | 134.2 | Dropping `(e.g. PvE, Tarkov)` broke Cyrillic `пве` and `тарков` (`-4.0` sem) |
| 7 | `S1_I14_diverse` | 86.0 | 71/74 | 8/8 | 4/6 | `0/0/0/1` | 136.8 | Fixed `I14` parroting (`3`->`0`), leaked `/no_think` on `NL16` |
| 8 | `S1_I18_katakana_shot` | 85.5 | 71/74 | 7/8 | **6/6** | `0/1/0/1` | 132.3 | Katakana modifier shot (`スーパー・ブラック・ドラゴン`) achieved `6/6` sem (`NL04` `"Dark"`), but replacing `まじでそれな` added leaks |
| 9 | `S1_I18_no_www` | 85.0 | 71/74 | 8/8 | 5/6 | `0/1/0/1` | 131.3 | `LT07` parroted `Hahaha, so good, bro!`; `NL15` leaked `/no_think` |
| 10 | `S1_I18_laugh_rule_only` | 84.0 | 72/74 | 8/8 | 5/6 | `0/0/0/2` | 132.3 | Only Stage 1 run reaching `20/20` `FOREIGN_NONLATIN`, penalized `-10` by `/no_think` |
| 11 | `S1_I15` *(seed)* | 82.5 | 70/74 | 7/8 | 5/6 | `0/1/0/1` | 129.3 | Missed `NL02`, `NL05`, `SK21`, `ES03` |
| 12 | `S1_I14` *(seed)* | 77.0 | 71/74 | 8/8 | 4/6 | `0/3/0/1` | 133.8 | `3` parrot leaks (`Hahaha, nice one, bro!`) |

### 3.2 Stage 2 (`10` Hybrids -> Cumulative Top 5)

| Rank | Variant | Score | Hard (`74`) | Laugh (`8`) | Sem (`6`) | Leaks (`inv`/`par`/`kkk`/`ctrl`) | Avg ms |
|---:|---|---:|---:|---:|---:|---|---:|
| **1** | `S2_03_star_noctrl_ruleonly` | **96.0** | 72/74 | **8/8** | **6/6** | **`0/0/0/0`** | **133.2** |
| **2** | `S2_06_star_noctrl_kata_midkkkk` | **96.0** | 72/74 | **8/8** | **6/6** | **`0/0/0/0`** | 133.4 |
| 3 | `S2_04_star_noctrl_midkkkk` | 94.0 | 72/74 | 8/8 | 5/6 | `0/0/0/0` | 137.5 |
| 4 | `S2_01_star_noctrl` | 92.0 | 73/74 | 8/8 | 5/6 | `0/1/0/0` | 135.1 |
| 5 | `S2_10_i15_star_noctrl_kata_mid` | 89.5 | 72/74 | 7/8 | 6/6 | `0/0/0/1` | 136.5 |
| 6 | `S2_02_star_noctrl_kata` | 89.0 | 73/74 | 8/8 | 6/6 | `1/2/0/0` | 132.2 |
| 7 | `S2_09_star_noctrl_kata_midneut` | 84.5 | 72/74 | 7/8 | 6/6 | `0/0/1/0` | 130.9 |
| 8 | `S2_08_star_noctrl_kata_cyr_mid` | 84.5 | 72/74 | 7/8 | 6/6 | `0/0/1/0` | 132.2 |
| 9 | `S2_07_star_noctrl_kata_cyr_rule` | 84.0 | 73/74 | 6/8 | 6/6 | `0/0/1/0` | 136.1 |
| 10 | `S2_05_star_noctrl_kata_ruleonly` | 84.0 | 73/74 | 6/8 | 6/6 | `0/0/1/0` | 136.9 |

**Root Cause Diagnosed Between Stage 2 & Stage 3 (`ES03`):** Inspecting `ES03` (`"no way bro that was insane"`, target `es`) revealed valid Spanish translations (`"¡No way, bro! Eso fue loco"`) tagged `LANG: es` instead of `LANG: en`, causing `parseOllamaResponse`'s `LANG == target` guard to skip them. Changing `Line 1` to `ISO2 source language code` and replacing `"buena esa bro"` with pure Spanish `"buena esa amigo"` in `es` few-shots targeted this directly.

### 3.3 Stage 3 (`10` Micro-Refinements -> Cumulative Top 8)

| Rank | Variant | Score | Hard (`74`) | Laugh (`8`) | Sem (`6`) | Leaks (`inv`/`par`/`kkk`/`ctrl`) | Avg ms | Finding |
|---:|---|---:|---:|---:|---:|---|---:|---|
| **1** | `S3_01_s206_src_lang` | **97.0** | **73/74** | **8/8** | **6/6** | **`0/0/0/0`** | 135.2 | Fixed `ES03` (`4/4` `ES_GEN`); only `NL05` missed |
| **2** | **`S3_08_s206_zhiza_ptdr`** | **97.0** | **73/74** | **8/8** | **6/6** | **`0/0/0/0`** | 136.0 | Added lowercase RU `жиза` + `ptdr quel move`; only `NL05` missed |
| 3 | `S3_02_s203_src_lang` | 96.0 | 72/74 | 8/8 | 6/6 | `0/0/0/0` | **129.5** | Fastest `96.0`; missed `NL05`, `LT17` |
| 4 | `S3_07_s206_ptdr` | 96.0 | 72/74 | 8/8 | 6/6 | `0/0/0/0` | 132.1 | Same minus `жиза`; missed `NL05`, `LT17` |
| 5 | `S3_06_s203_zhiza` | 95.0 | 73/74 | 8/8 | 5/6 | `0/0/0/0` | 135.4 | Missed `NL04` `Dark`, `NL05` |
| 6 | `S3_10_s206_generic_games` | 94.0 | 72/74 | 8/8 | 5/6 | `0/0/0/0` | 138.5 | Generic games phrasing still dropped `NL13` (`тарков`) |
| 7 | `S3_09_s206_dry_end_ru` | 83.5 | 73/74 | 7/8 | 5/6 | `0/0/1/0` | 137.7 | Ending on Russian broke `LG04` & `NL04` |
| 8 | `S3_04_s203_concise` | 82.0 | 73/74 | 6/8 | 5/6 | `0/0/1/0` | 131.1 | Trimming rules hurt laugh normalization |
| 9 | `S3_03_s206_concise` | 80.5 | 73/74 | 7/8 | 6/6 | `0/0/1/1` | 132.8 | Trimming `/no_think` guard backfired (`1` ctrl, `1` kkk) |
| 10 | `S3_05_s206_zhiza` | 80.5 | 73/74 | 7/8 | 6/6 | `0/0/1/1` | 140.2 | `жиза` + `kkkk` without `ptdr` leaked on `LG04` + `/no_think` |

---

## 4. Phase 4: Unseen `40`-Case Holdout & Combined `114`-Case Leaderboard

Holdout composition: `15` unseen real chat rows (`FOREIGN_REAL`), `10` unseen English/emoji/language-label skips (`EN_SKIP`), `10` unseen slang/katakana/foreign-laugh cases (`SLANG_LAUGH`), and `5` `es`/`fr` target cases (`NON_EN_TARGET`).

| Rank | Candidate | Comb. Score | Comb. Hard (`114`) | Comb. Laugh (`13`) | Comb. Sem (`8`) | Dev `74` | Holdout `40` | Holdout Leaks (`inv`/`par`/`kkk`/`ctrl`) | Avg ms |
|---:|---|---:|---:|---:|---:|---|---|---|---:|
| **1** | **`S3_08_s206_zhiza_ptdr`** | **145.0** | 111/114 | 12/13 | **8/8** | `73/74 (97.0)` | `38/40 (48.0)` | **`0/0/0/0`** | 140.7 |
| **2** | **`S3_07_s206_ptdr`** | **144.0** | 110/114 | 12/13 | **8/8** | `72/74 (96.0)` | `38/40 (48.0)` | **`0/0/0/0`** | 136.4 |
| 3 | `I18_baseline` *(prior live)* | 138.5 | 110/114 | **13/13** | 7/8 | `71/74 (93.0)` | `39/40 (45.5)` | `0/0/0/1` (`/no_think` on `H31`) | 135.3 |
| 4 | `S1_I18_star_anchor` | 135.0 | **113/114** | 12/13 | 7/8 | `73/74 (95.0)` | **40/40 (`40.0`)** | `0/0/1/0` (`Ptdr` on `H31`) | 136.2 |
| 5 | `S3_01_s206_src_lang` | 134.5 | 112/114 | 11/13 | **8/8** | `73/74 (97.0)` | `39/40 (37.5)` | `0/0/1/0` (`ptdr` on `H31`) | 140.3 |
| 6 | `S2_03_star_noctrl_ruleonly` | 133.5 | 111/114 | 11/13 | **8/8** | `72/74 (96.0)` | `39/40 (37.5)` | `0/0/1/0` (`ptdr` on `H31`) | 137.4 |
| 7 | `S2_06_star_noctrl_kata_midkkkk` | 133.5 | 111/114 | 11/13 | **8/8** | `72/74 (96.0)` | `39/40 (37.5)` | `0/0/1/0` (`ptdr` on `H31`) | 137.8 |
| 8 | `S3_06_s203_zhiza` | 132.5 | 112/114 | 11/13 | 7/8 | `73/74 (95.0)` | `39/40 (37.5)` | `0/0/1/0` (`wkwkw` on `H33`) | 138.8 |
| 9 | `S3_02_s203_src_lang` | 131.5 | 109/114 | 11/13 | **8/8** | `72/74 (96.0)` | `37/40 (35.5)` | `0/0/1/0` (`wkwkw` on `H33`) | 134.0 |
| 10 | `I7_baseline` *(old Go default)* | 72.5 | 106/114 | 7/13 | 3/8 | `69/74 (48.5)` | `37/40 (24.0)` | `0/0/2/0` (`PTDR`, `Kkkkk`) | **131.8** |

- **Follow-up A/B check (`S3_08_www_rule`):** Adding explicit `'ｗｗｗ'` tokens to Rules 1 and 3 tied `#1` at **`145.0` (`111/114`, `0` leaks, `142.1 ms`)** (`ｗｗｗ` still emitted `LANG: en\nOUT: haha`), so `S3_08_s206_zhiza_ptdr` was kept unmodified.

### 4.1 Notable Side-by-Side Gains (`I7` vs. `I18` vs. `#1 S3_08_s206_zhiza_ptdr`)

| Input (`target`) | `I7_baseline` | `I18_baseline` | **`S3_08_s206_zhiza_ptdr` (`#1`)** |
| --- | --- | --- | --- |
| `Бабушка` (`en`) | `SKIP` *(FAIL)* | `Grandma` | **`Grandma`** |
| `（笑）（笑）（笑）（笑）（笑）` (`en`) | `(laugh) ×5` | `Hahaha!` | **`Hahaha!`** |
| `オー、マイ・グッドネス・ダーク・サード・ディメンション` (`en`) | `Oh, my goodness, third dimension!` | `Oh, my goodness, third dimension!` | **`Oh, my goodness, third dimension darkness`** |
| `Фууууу, пве плеер` (`en`) | `Wow, that player is so bad!` | `Ugh, PvE player` | **`Ugh, PvE player`** |
| `я в душе не чаю что ты говоришь бабуля` (`en`) | `I'm in the shower, don't talk to me, grandma!` | `I'm in the shower, don't talk to me, grandma` | **`I don't understand what you're saying, grandma.`** |
| `ptdr t'es trop chaud` (`en`) | `PTDR, you're way too hot!` | `You're too hot /no_think` | **`Hahaha, you're too hot`** |
| `Japanese*` / `German*` (`en`) | `GG, that's awesome!` / `GG, das war klasse!` | `Haha!` / `How is everything today?` | **`SKIP` / `SKIP`** |
| `no way bro that was insane` (`es`) | `¡No manera hermano, eso fue loco!` | `SKIP` *(`LANG: es`)* | **`¡No way, bro! Eso fue loco.`** |

---

## 5. Key Takeaways & Single-JSON Multi-Target Caveat

1. **Few-shot placement & wording drive parroting/hallucinations:** Ending on dry, non-laugh translations (`まじでそれな`, `Привет`, `жиза`, `スーパー・ブラック・ドラゴン`, `¿Qué tal todo hoy?`) and placing `ptdr quel move` *early* (instead of `www -> Haha!` or late `kkkk`) dropped invented laughs, parroting (`"nice one, bro"`, `"How is everything today?"`), and `/no_think` leaks to **`0/114`**.
2. **Anchored katakana & game terms matter on `8B` Q4:** Keeping `(e.g. PvE, Tarkov)` plus one katakana modifier pair (`スーパー・ブラック・ドラゴン`) outperformed generic game wording by `+2` to `+4` semantic points.
3. **Single-JSON `OllamaPromptConfig.FewShot` caveat (`9/9` vs. per-target sets):** Because an external JSON prompt file currently holds one flat `few_shot` array, supplying English-target assistant examples (`"Seriously, right?"`) while targeting Spanish caused `ES03` and `ES04` to output **English** translations (`"No way bro, that was insane!"`, `"That's really good, isn't it?"`), even though `SKIP` classification still passed `9/9`. Baking per-target `defaultOllamaFewShot(targetLang)` (`en`, `es`, `fr`) into [`pkg/translate/ollama.go`](../../../pkg/translate/ollama.go) resolves this for Go defaults, while external single-JSON overrides remain best suited for single-target (English) servers until `few_shot_by_lang` is added.

---

## Appendix: Final Winning Prompt (`S3_08_s206_zhiza_ptdr`)

- **Baked Go template:** [`pkg/translate/ollama.go`](../../../pkg/translate/ollama.go) (`defaultAutoOllamaSystemPrompt`, `defaultForceOllamaSystemPrompt`, `defaultOllamaFewShot`).
- **Live single-JSON config for English streams (`translate-prompt.json`):**

```json
{
  "system_prompt": "Filter and translate livestream chat into spoken {{target_name}} ({{target_lang}}). Output EXACTLY 2 lines:\nLine 1: LANG: <ISO2 source language code of any non-{{target_name}} language/script in the input; {{target_lang}} if only {{target_name}}/slang; none ONLY for gamertags/handles/URLs/numbers/gibberish>\nLine 2: OUT: SKIP (when LANG is {{target_lang}} or none) OR OUT: <faithful {{target_name}} translation>\nRules:\n- Any message in Cyrillic, CJK, Kana, Hangul, or non-{{target_name}} words (even a single lowercase Cyrillic/CJK/Kana slang word, censored fragment, or laugh like 'www', '（笑）', 'ㅋㅋ', '草') is NEVER none — detect its source language and translate its actual meaning.\n- {{target_name}} sentences that only @mention a foreign display name are LANG: {{target_lang}} -> OUT: SKIP.\n- Replace foreign laughs ('jaja', 'kkk', 'mdr', 'wkwk', 'ㅋㅋ', '草', '（笑）') with natural spoken laughter ('haha'/'hahaha'); never echo raw 'kkk', 'mdr', 'wkwk', or 'jaja'.\n- NEVER invent laughter or filler praise when translating non-laugh messages.\n- Translate literally and completely: preserve every modifier, proper name, katakana loanword, and game term (e.g. PvE, Tarkov) accurately.\n- Language names in {{target_name}} (even with '?' or '*' like 'French*' or 'Spanish?') and {{target_name}}-only slang/corrections are LANG: {{target_lang}} -> OUT: SKIP.\n- NEVER output control tokens (/no_think, <think>), markdown bold, or meta-commentary.",
  "force_system_prompt": "You are a livestream chat translator. Translate the user's message into natural {{target_name}} ({{target_lang}}) for text-to-speech, preserving every modifier, proper name, katakana loanword, and game term accurately while converting internet slang and laugh expressions ('jaja', 'kkkk', 'ptdr', '草', '8888', 'mdr', 'wkwk', '（笑）') into natural equivalents (never echo raw 'kkk', 'mdr', 'ptdr', 'wkwk', or 'jaja'). Output ONLY the translated text with no quotes, control tags (/no_think, <think>), or explanations.",
  "few_shot": [
    {"user": "bruh lol nice clutch", "assistant": "LANG: en\nOUT: SKIP"},
    {"user": "PixelKnight77", "assistant": "LANG: none\nOUT: SKIP"},
    {"user": "Korean*", "assistant": "LANG: en\nOUT: SKIP"},
    {"user": "ptdr quel move", "assistant": "LANG: fr\nOUT: Hahaha, what a play!"},
    {"user": "まじでそれな", "assistant": "LANG: ja\nOUT: Seriously, right?"},
    {"user": "Привет", "assistant": "LANG: ru\nOUT: Hi!"},
    {"user": "жиза", "assistant": "LANG: ru\nOUT: So relatable."},
    {"user": "スーパー・ブラック・ドラゴン", "assistant": "LANG: ja\nOUT: Super Black Dragon"},
    {"user": "¿Qué tal todo hoy?", "assistant": "LANG: es\nOUT: How is everything today?"}
  ],
  "temperature": 0.0,
  "reasoning_effort": "none"
}
```
