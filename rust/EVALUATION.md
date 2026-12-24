# TownCrier Rust Rewrite — Non-UI Core Parity & Evaluation Report

> **Archive Status**: Archived at tag `archive/rust-core-poc-2026-12` (pinned to Go base commit `4b0ace5`). TownCrier remains on Go after the Phase 6 Fyne v2 UI architecture overhaul (`fyne_ui_architecture_overhaul`) and `wazero` compilation caching addressed the primary user-visible performance bottlenecks without splitting the `Hearsay` ecosystem or rewriting the 68k-LOC desktop GUI.
>
> **Later Update (`rewrite_towncrier_rust`)**: Branch `rewrite_towncrier_rust` extended this 32-crate core PoC into a full **45-crate desktop UI + OS-wired build** (`eframe`/`egui 0.38`, `cpal`/WASAPI, `tray-icon`, Win32 `RegisterHotKey`, Windows Credential Manager, end-to-end TTS pitch DSP, visual/SVG/media parity, and live Windows QA fixes — **1,004 passing tests**). See [`UI_EVALUATION.md`](./UI_EVALUATION.md) for current status, remaining gaps, and build/resume instructions.

## Restoring This PoC

```bash
git worktree add ../TownCrier-rust-poc archive/rust-core-poc-2026-12
cd ../TownCrier-rust-poc
# In WSL:
./rust/scripts/setup-toolchain.sh
./rust/scripts/build-go-parity.sh
./rust/scripts/verify-all.sh
```

---

## 1. Executive Summary

The **entire non-UI core** of TownCrier (45 non-UI Go packages, 777 real Go `Test*` functions excluding `TestMain`) was rewritten test-first into a side-by-side **32-crate Rust Cargo workspace** under `rust/`, leaving the existing Go codebase untouched.

- **Test Parity & Verification**: **847 passed, 0 failed, 0 ignored** across all 32 crates (`cargo test --workspace`), **0 clippy warnings** (`-D warnings`), **0 rustfmt diffs**, **0 workspace manifest warnings**, and **32/32 crates cross-compile to `x86_64-pc-windows-gnu`**.
- **Memory Safety**: **29/32 crates** enforce `#![forbid(unsafe_code)]`; the remaining **3/32** (`tc-singleinstance`, `tc-tts`, `tc-stt`) enforce `#![deny(unsafe_code)]` with `unsafe` isolated strictly to their OS/FFI modules (`lock_windows.rs`, `sherpa.rs`, `sherpa_whisper.rs`).
- **Cross-Language Differential Parity**: **100% PASS** across Config JSON round-trips, Audio DSP (`0.000e0` max diff on chimes/pan, `2.861e-6` on partitioned-FFT binaural HRTF), Chat sanitizer, TTS sentence chunker, `control.v1` Protobuf binary + ProtoJSON, SQLite `eventlog` FTS5 trigram interop, and live execution of Go-built `native-echo` and `wasm-greeter.wasm` (`-buildmode=c-shared`) inside Rust `tc-pluginhost` (`wasmtime`).
- **Existing Go Repo Integrity**: `./build.sh lint` (`go fix --diff`: 0 diff, `golangci-lint-v2`: 0 issues) and `./build.sh test-pkg` (590 passed, 2 skipped) passed cleanly.

---

## 2. Full 32-Crate Parity, LOC & Safety Matrix

| Wave | Rust Crate | Go Package(s) | Go `Test*` | Rust Passed | Rust LOC (src / tests) | Safety Attribute |
| --- | --- | --- | ---: | ---: | ---: | --- |
| 0 | `tc-proto` | `pkg/pluginv1`, `internal/ws/controlv1` | 0 | 5 | 786 / 0 | `forbid(unsafe)` |
| 1 | `tc-config` | `pkg/config` | 65 | 69 | 5,904 / 2,904 | `forbid(unsafe)` |
| 1 | `tc-audio` | `pkg/audio`, `pkg/audio/hrtf` | 34 | 35 | 2,936 / 1,301 | `forbid(unsafe)` |
| 1 | `tc-phrase` | `pkg/phrase` | 3 | 3 | 269 / 0 | `forbid(unsafe)` |
| 1 | `tc-logging` | `pkg/logging`, `internal/logging` | 12 | 12 | 1,491 / 0 | `forbid(unsafe)` |
| 1 | `tc-secrets` | `pkg/secrets` | 4 | 7 | 441 / 0 | `forbid(unsafe)` |
| 1 | `tc-netguard` | `internal/netguard` | 4 | 8 | 639 / 0 | `forbid(unsafe)` |
| 1 | `tc-singleinstance` | `internal/singleinstance` | 7 | 10 | 1,057 / 0 | `deny(unsafe)` + `lock_windows.rs` |
| 1 | `tc-streamdeck` | `internal/streamdeck` | 3 | 7 | 716 / 0 | `forbid(unsafe)` |
| 1 | `tc-oauth` | `pkg/platform`, `pkg/platform/oauth` | 6 | 16 | 2,335 / 0 | `forbid(unsafe)` |
| 1 | `tc-obs` | `internal/bot/obs` | 7 | 11 | 2,110 / 1,145 | `forbid(unsafe)` |
| 2 | `tc-pluginsdk` | `pkg/pluginsdk`, `pkg/pluginsdk/ui` | 9 | 19 | 3,480 / 0 | `forbid(unsafe)` |
| 2 | `tc-remote` | `pkg/remote` | 19 | 21 | 3,935 / 1,877 | `forbid(unsafe)` |
| 2 | `tc-tts` | `pkg/tts` | 34 | 34 | 8,539 / 2,302 | `deny(unsafe)` + `sherpa.rs` |
| 3 | `tc-chat` | `pkg/chat` | 59 | 59 | 6,256 / 2,568 | `forbid(unsafe)` |
| 3 | `tc-stt` | `pkg/stt` | 20 | 20 | 5,127 / 1,411 | `deny(unsafe)` + `sherpa_whisper.rs` |
| 4 | `tc-bots` | `pkg/bots` | 8 | 9 | 744 / 545 | `forbid(unsafe)` |
| 4 | `tc-queue` | `pkg/queue` | 20 | 25 | 2,153 / 2,059 | `forbid(unsafe)` |
| 4 | `tc-translate` | `pkg/translate` | 18 | 18 | 4,071 / 1,693 | `forbid(unsafe)` |
| 4 | `tc-eventlog` | `internal/eventlog` | 29 | 29 | 4,154 / 2,507 | `forbid(unsafe)` |
| 4 | `tc-compat-streamerbot` | `internal/compat/streamerbot` | 24 | 25 | 8,481 / 2,495 | `forbid(unsafe)` |
| 4 | `tc-platform-twitch` | `pkg/platform/twitch`, `twitchtest` | 46* | 48 | 8,955 / 3,713 | `forbid(unsafe)` |
| 4 | `tc-platform-youtube` | `pkg/platform/youtube`, `youtubetest` | 20* | 20 | 5,300 / 1,637 | `forbid(unsafe)` |
| 4 | `tc-platform-kick` | `pkg/platform/kick`, `kicktest` | 19* | 19 | 3,762 / 1,242 | `forbid(unsafe)` |
| 4 | `tc-platform-tiktok` | `pkg/platform/tiktok`, `tiktoktest`, `gotiktoklive` | 20* | 23 | 3,498 / 1,341 | `forbid(unsafe)` |
| 4 | `tc-pluginhost` | `internal/pluginhost` | 46 | 50 | 8,461 / 4,435 | `forbid(unsafe)` |
| 5 | `tc-backup` | `internal/backup` | 2 | 4 | 562 / 0 | `forbid(unsafe)` |
| 5 | `tc-bot` | `internal/bot` | 81 | 81 | 13,287 / 9,548 | `forbid(unsafe)` |
| 5 | `tc-ws` | `internal/ws` | 31 | 31 | 5,278 / 3,295 | `forbid(unsafe)` |
| 5 | `tc-worker` | `internal/worker`, `cmd/towncrier-worker` | 24 | 24 | 5,336 / 1,527 | `forbid(unsafe)` |
| 6 | `tc-app` | `internal/app`, `apptest`, `cmd/towncrier` CLI | 103* | 103 | 14,922 / 4,055 | `forbid(unsafe)` |
| 7 | `tc-bench` | Cross-language parity & benchmarks | — | 2 | 430 / 274 | `forbid(unsafe)` |
| **Total** | **32 crates** | **45 non-UI packages** | **777 real tests**\* | **847 passed** | **135,415 / 53,874** | **29 forbid / 3 scoped FFI** |

*\*Excludes 5 `TestMain` harness functions (`twitch`, `youtube`, `kick`, `tiktok`, `app`) and 4 loopback guards from Go's raw `grep '^func Test'` count (786).*

---

## 3. Cross-Language Differential Parity Results

Verified live by `rust/crates/tc-bench/tests/differential_parity.rs` (`0.08s`) and `tc-pluginhost`:

| Domain | Verification Method | Result |
| --- | --- | --- |
| **`config.json` Schema** | Go `DefaultConfig()` → Rust `serde_json` deserialize/re-serialize → Go `json.Unmarshal` | **PASS** (exact field/value parity; unknown keys preserved in `Config::extra`) |
| **Audio Chimes & Panning** | Float32 PCM max abs diff vs. Go | **`chime=0.000e0`**, **`trans_chime=0.000e0`**, **`pan=0.000e0`** |
| **Binaural 3D HRTF Spatialization** | Partitioned-FFT BRIR + 4-line Hadamard FDN (1s @ 24 kHz) | **`2.861e-6` max diff** (`<= 1e-5`) |
| **Chat Sanitizer** | Golden cases (elongation, URLs, blocked words, CJK, whitespace, empty) | **PASS** |
| **TTS Sentence Chunker** | Multi-sentence / clause / no-punctuation cases | **PASS** |
| **`control.v1` Wire Protocol** | Binary Protobuf + canonical `EmitUnpopulated` ProtoJSON Go ↔ Rust | **PASS** |
| **SQLite `eventlog` + FTS5** | Go creates v4 DB → Rust opens, queries FTS5 trigram, appends → Go queries | **PASS** |
| **Native Plugin Host (`TCRP`)** | Go-built `native-echo` spawned by Rust `tc-pluginhost` | **PASS** |
| **WASM Plugin Host (`wasmtime`)** | Go-built `wasm-greeter.wasm` (`-buildmode=c-shared`) inside Rust `tc-pluginhost` | **PASS** (incl. `_start` rejection matching Go error verbatim) |

---

## 4. Quantitative Go vs. Rust Benchmarks (WSL, Release / Optimized)

### 4.1 End-to-End Headless Worker (`towncrier-worker-go` vs. `towncrier-worker-rs`)

Both built stripped without sherpa native runtime (`-tags nosherpa` for Go, dynamic `libloading` for Rust), measured via `rust/scripts/bench-workers.py` with `--disable-stt --disable-translate --token ...` under 16-thread HTTP load (`urllib`, no keep-alive):

| Metric | Go (`towncrier-worker-go`) | Rust (`towncrier-worker-rs`) | Delta |
| --- | ---: | ---: | --- |
| Stripped binary size (Linux ELF) | **133.85 MB** | 142.88 MB | +6.7% (`lingua` models dominate both) |
| Stripped binary size (Windows `.exe`) | **135 MB** | 143 MB | +5.9% (`lingua` models dominate both) |
| Cold startup to `/v1/health` 200 | 269.44 ms | **123.17 ms** | **2.19× faster (-54.3%)** |
| Idle RSS (`VmRSS`) | 13.07 MB | **7.96 MB** | **-39.1%** |
| Peak RSS (`VmHWM`) under load | 18.21 MB | **9.50 MB** | **-47.8%** |
| `/v1/health` throughput (16t) | 1,310.7 rps (p50 `10.83 ms`, p99 `24.63 ms`) | **1,452.7 rps** (p50 `10.09 ms`, p99 `25.85 ms`) | +10.8% |
| `/v1/info` auth throughput (16t) | **1,425.9 rps** (p50 `10.21 ms`, p99 `24.18 ms`) | 1,367.3 rps (p50 `10.70 ms`, p99 `25.78 ms`) | -4.1% (client-bound noise) |

### 4.2 Microbenchmarks (`rust/scripts/parity_go.go bench` vs. `bench_compare --release`)

| Workload | Go | Rust | Result |
| --- | ---: | ---: | --- |
| Audio HRTF binaural spatial (1s @ 24 kHz) | 10,031 µs | **1,100 µs** | **9.12× faster (Rust)** |
| Audio stereo pan (1s @ 24 kHz) | 125.5 µs | **41.6 µs** | **3.02× faster (Rust)** |
| Audio `SoftwarePlayer::render_frames(512)` jitter | N/A (CGo/GC) | **p50 `287 ns`, p99 `289 ns`, max `7.71 µs`** | Deterministic sub-10µs callback |
| Protobuf binary round-trip (`ServerEnvelope`) | 1,743 ns | **180 ns** | **9.67× faster (Rust)** |
| ProtoJSON round-trip (`ServerEnvelope`) | 17.22 µs | **2.71 µs** | **6.36× faster (Rust)** |
| WASM uncached cold compile (`wasm-greeter.wasm`, 9.5 MB) | 3,156 ms (`wazero`) | **907 ms (`wasmtime`)** | **3.48× faster (Rust)**\* |
| WASM `OnEvent` dispatch (unsubscribed filter) | **0.365 µs** | 0.410 µs | Tie (sub-µs) |
| Config JSON round-trip | 184.7 µs | **57.5 µs** | **3.21× faster (Rust)** |
| SQLite FTS5 trigram search (10k rows) | 2,377 µs | **980 µs** | **2.43× faster (Rust)** |
| SQLite 10k bulk insert | 4,754 ms | **2,306 ms** | **2.06× faster (Rust)** |
| Streamer.bot `.sb` decode & map | **4.74 ms** | 4.96 ms | Tie (~1.05×) |
| Queue enqueue 1,000 + clear | **286.8 µs** | 921.7 µs | Go **3.21× faster** (unoptimized Rust port) |
| Chat sanitize + route | **42.5 µs** | 146.8 µs | Go **3.45× faster** (unoptimized Rust port) |

*\*Correction on `wazero` precompilation*: `wazero` **does** support persistent on-disk precompilation caching via `wazero.NewCompilationCacheWithDir(dir)` + `rtCfg.WithCompilationCache(cache)`. The 3,156 ms figure above reflects Go's uncached cold compile at commit `4b0ace5` (which also compiles twice when a plugin requests `max_memory_mb > 32`). Once `wazero` compilation caching is enabled, repeat startup times are fast in both Go and Rust; `wasmtime` retains an advantage mainly for first-ever cold compiles and shipping build-time AOT `.cwasm` binaries.

---

## 5. Windows Cross-Compilation & DLL Audit

- **Full workspace check**: `cargo check --workspace --target x86_64-pc-windows-gnu` passed **32/32 crates in 1m 10s** with **0 errors**.
- **Standalone release binary**: `towncrier-worker-rs.exe` (**143 MB**, stripped, LTO thin).
- **DLL imports (`x86_64-w64-mingw32-objdump -p`)**: Only standard Windows OS DLLs (`kernel32.dll`, `ntdll.dll`, `ws2_32.dll`, `advapi32.dll`, `bcrypt.dll`, `bcryptprimitives.dll`, `api-ms-win-core-synch-l1-2-0.dll`, `ole32.dll`, `shell32.dll`, `msvcrt.dll`). **Zero** MinGW runtime DLLs, **zero** OpenSSL, **zero** VC++ redistributable.

---

## 6. Comparison vs. Phase 6 Fyne v2 UI Overhaul (`fyne_ui_architecture_overhaul`)

The Phase 6 overhaul of `internal/ui` on branch `fyne_ui_architecture_overhaul` (single-owner UI thread + 16ms coalescing `UIBus`, lazy tab mounting, 11 virtualized lists, 0 view mutexes) solved the dominant user-facing bottlenecks directly in Go:

| Area | Phase 6 Fyne Overhaul (Go) | Rust Non-UI Core PoC |
| --- | --- | --- |
| `MainWindow` build | **12.4× faster** (`332.7 ms → 26.9 ms`), **-83% allocs** (`274.2 → 46.2 MB`) | Would require rewriting ~68k LOC of UI |
| Tab switch (all tabs) | **4.4× faster** (`164.0 → 37.3 ms`), **-75% allocs** | — |
| Viewers refresh (100 rows) | **22.7× faster** (`61.7 → 2.72 ms`), **-80% allocs** | — |
| Bot tab refresh | **11.1× faster** (`38.4 → 3.45 ms`), **-90% allocs** | — |
| Chat burst (200 msgs) | **2.3× faster** (`171.8 → 74.9 ms`), **-17% allocs** | — |
| UI concurrency / races | 0 view mutexes (`26 → 0`), 0 `RWMutex`, 0 `uiRenderMu`, 4,536 `-race` tests pass | Compile-time `Send`/`Sync`, 29/32 `forbid(unsafe)` |
| Backend micro-metrics | Unchanged | 2×–9.7× faster DSP, Protobuf, SQLite, cold startup; -39%/-48% worker RSS |
| Ecosystem & build speed | **~11s** worker builds; keeps `Hearsay` imports intact | **~1m10s+** release builds; strands `Hearsay` |

### Why We Decided to Stay on Go (and Archive This PoC)
- **Architecture beat language**: Phase 6's `11×–23×` UI speedups removed the jank users actually feel, while Rust's wins sit largely below human perception (`9 ms` per 1s of audio, `1.4 ms` FTS5 search, `8 MB` RSS beside GB-scale ONNX/Ollama models).
- **Hybrid (Option B) isn't worth the dual-language tax**: Once Phase 6 and `wazero` compilation caching land, maintaining Go + Rust side by side costs far more than the remaining ~5–9 MB RSS saving.
- **Highest-ROI Go follow-ups** (without Rust):
  1. Slim or externalize `lingua-go` (currently **124 MB** of the 134 MB worker binary due to embedding all 75 languages).
  2. Switch `database/sql` from `modernc.org/sqlite` to `mattn/go-sqlite3` (`-tags sqlite_fts5`) if event logs grow past 100k+ rows.
  3. Replace `p.mu` in `pkg/audio/player.go`'s `onAudioCallback` with a lock-free SPSC ring buffer.
  4. Tune `GOGC=50` / `GOMEMLIMIT` on desktop and worker processes.
- **When to revisit this archive**: Only if deciding to leave Fyne entirely for a full single-language Rust desktop app (e.g., `egui`/`eframe` or `Tauri v2`) and planning a matching migration for `Hearsay`.

---

## 7. Known Gaps in This Archived PoC

- `internal/ui`, `cmd/installer`, `cmd/worker-installer`, and `cmd/towncrier-worker-gui` were not ported.
- `tc-audio` has `SoftwarePlayer` + `ringbuf` SPSC bridge only (no `cpal`/WASAPI hardware backend wired yet).
- `tc-app`'s `idle::system_idle_duration` and `focus_existing_instance` are safe stubs pending Win32 wiring.
- Windows FFI paths (`tc-singleinstance`, `tc-tts`, `tc-stt`) cross-compiled cleanly but were not interactively smoke-tested on native Windows.
- `tc-chat` string allocations and `tc-queue` per-enqueue depth notices are unoptimized first-pass ports.
