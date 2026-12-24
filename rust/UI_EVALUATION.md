# TownCrier Rust Desktop UI (`eframe` / `egui` 0.38.1) — Evaluation & Status Report

> **Base Commit**: Rebased cleanly onto `origin/main` (`c2e71f8`), incorporating PR #247 (OS-agnostic `"user permissions"` wording), #243 (universal TTS pitch modifier), #244 (`wazero` compilation cache), #240 (compact bottom TikTok likes popup mode), #237 (compact master-detail bot views), #228 (bot `speak_tts` voice source/output routing), and #235 (HTTP headers UI).
> **Status**: Complete side-by-side **45-crate workspace** (32 core + 13 UI/desktop), preserved and pushed on branch `origin/rewrite_towncrier_rust` for future reference. The existing Go codebase remains untouched on this branch.
> **Related Docs**: [`README.md`](./README.md) (quickstart) · [`EVALUATION.md`](./EVALUATION.md) (historical 32-crate non-UI core PoC benchmarks & differential parity).

---

## 1. Executive Summary

- **Architecture**: **13 modular UI crates** (`tc-ui-kit` through `tc-desktop`) built on `eframe 0.38.1` + `egui 0.38.1` (`glow` OpenGL backend) + `resvg 0.51` with a custom **Obsidian Slate** design system matching Go `internal/ui/theme.go` hex-for-hex (`#0F172A`, `#151F32`, `#38BDF8`, `#F8FAFC`).
- **Memory Safety**: **41/45 total workspace crates** enforce `#![forbid(unsafe_code)]`; **4/45** enforce `#![deny(unsafe_code)]` with `unsafe` strictly isolated to OS/FFI modules (`tc-singleinstance/src/lock_windows.rs`, `tc-tts/src/sherpa.rs`, `tc-stt/src/sherpa_whisper.rs`, `tc-desktop/src/hotkeys.rs` for Win32 `RegisterHotKey`). Across UI crates specifically: **12/13 enforce `#![forbid(unsafe_code)]`** + `tc-desktop` `deny(unsafe_code)`.
- **Code Size**: **59,730 total Rust UI LOC** (95 `.rs` files, including `examples/docshots.rs` and tests) vs. **97,545 total Go UI LOC** (`73,805` source + `23,740` test across 119 files in `internal/ui/`) — **~39% smaller** even after adding the SVG icon atlas, shared media caches, live OS wiring, and docshot generator.
- **Verification** (run in WSL with `CARGO_TARGET_DIR=$HOME/.cache/towncrier-rust-target` and `mold`):
  - `cargo fmt --all -- --check`: **0 diffs**
  - `cargo clippy --workspace --all-targets -- -D warnings`: **45/45 crates, 0 warnings, 0 errors**
  - `cargo test --workspace -j 4`: **1,004 passed, 0 failed, 0 ignored** (**863** core + **141** UI/desktop)
- **Windows Release Binary**: `build\bin\TownCrier-rs.exe` — **197,762,048 bytes (188.6 MiB / 197.8 MB)** stripped release (`x86_64-pc-windows-gnu`, `windows_subsystem = "windows"`, embedded `assets/icon.png`), compared to Go's `towncrier-core.exe` (**180,084,224 bytes / 171.7 MiB**) and launcher `TownCrier.exe` (**163,615,744 bytes / 156.0 MiB**).
- **Release Frame Latency (`1280×820`, headless CPU layout/tessellation, measured at checkpoint `13feae8`)**: Full `MainWindow` shell renders in **`p50 = 0.345 ms` (`p99 = 0.525 ms`)**; **10,000-row virtualized Logs** render in **`p50 = 0.141 ms` (`p99 = 0.243 ms`)**.

---

## 2. 13-Crate UI Matrix

| Wave | Crate | Mirrored Go `internal/ui/` Scope & Key Additions | Files | Total LOC | Tests Passed | Safety Attribute |
| --- | --- | --- | ---: | ---: | ---: | --- |
| 0 | `tc-ui-kit` | `theme.go`, `surface_card.go`, `platform_badge.go`, `stacked_bar.go`, `hotkey.go`, `openurl.go`, `tray.go`, `window_*.go`, `avatar_cache.go`, `emote_cache.go`, `emote_anim.go`, `voice_picker.go`, `voice_blender.go` + `UiBus`, `TestUiHarness`, `resvg` SVG decode, shared 2× HiDPI `SvgIcon` atlas (`icons.rs`), shared `MediaCaches` | 10 | 4,250 | 12 | `forbid(unsafe)` |
| 1 | `tc-ui-dashboard` | `dashboard.go` (+ pitch quick-assign, held AutoMod strip, VU meter, shared SVG icons & avatars/emotes) | 4 | 2,790 | 12 | `forbid(unsafe)` |
| 1 | `tc-ui-logs` | `logs_view.go`, `live_log_window.go`, `logs_chat_input.go`, `logs_moderation.go`, `log_style_editor.go` (10k-row `ScrollArea::show_rows`, `ChatTTSOverlayStyle` sync, full row coloring, circular avatars, animated emotes, local `events.db` loading, detached Live Log viewports) | 10 | 5,812 | 11 | `forbid(unsafe)` |
| 1 | `tc-ui-viewers` | `viewers.go` (multi-account links, additive pitch offset modal) | 5 | 2,292 | 8 | `forbid(unsafe)` |
| 1 | `tc-ui-platforms` | `platform_overrides.go`, `twitch_tab.go`, `youtube_tab.go`, `kick_tab.go`, `tiktok_tab.go` | 9 | 5,162 | 9 | `forbid(unsafe)` |
| 1 | `tc-ui-voice-subtitles` | `voice_subtitles_tab.go` (GGML Vulkan gating, OBS mute sync, partial stabilization, pitch/output) | 5 | 3,828 | 9 | `forbid(unsafe)` |
| 1 | `tc-ui-overlays` | `overlay_canvas_editor.go`, `overlay_style_editors.go`, `overlay_color_picker.go` (16:9 `Painter` canvas, TikTok likes `off`/`ticker`/`feed`) | 5 | 4,225 | 12 | `forbid(unsafe)` |
| 1 | `tc-ui-bot` | `bot_*.go` (16 files incl. `bot_master_detail.go`, `bot_speak_tts_editor.go`), `sb_compat_tab.go`, `sb_import_dialog.go` (window-scaled Actions list, voice playback & pitch) | 14 | 9,437 | 11 | `forbid(unsafe)` |
| 1 | `tc-ui-plugins` | `plugins_tab.go`, `curated_plugins.go`, `plugin_host_tab.go`, `plugin_ui_reconciler.go`, `plugin_settings_form.go` (OS-agnostic `"user permissions"`, inline SVG `Image` rendering, `Panel::bottom` / `render_border` layout hardening) | 7 | 7,523 | 14 | `forbid(unsafe)` |
| 1 | `tc-ui-settings-core` | `settings.go` sections, `remote_settings.go`, `backup_dialog.go`, `about.go`, `model_download_modal.go`, `update_dialog.go` (async non-blocking TTS hardware/model probing) | 12 | 6,318 | 10 | `forbid(unsafe)` |
| 2 | `tc-ui-settings` | `settings_sidebar.go`, `settings_search.go` (`Ctrl+K` fuzzy quick-jump, breadcrumbs, dynamic plugin sub-tabs) | 4 | 3,135 | 7 | `forbid(unsafe)` |
| 2 | `tc-ui-shell` | `main_window.go`, `launcher.go` (`eframe::App`, header/status bars, multi-viewport pop-outs, `PromptInput`, `--demo` seeder, `examples/docshots.rs`, `ui_scale` persisted geometry fix, startup monitor clamp) | 6 | 3,499 | 13 | `forbid(unsafe)` |
| 2 | `tc-desktop` | `cmd/towncrier/main.go` (`towncrier-rs.exe`, CLI flags, `--demo` isolation, single-instance lock, rotating logs, embedded icon, live `tray-icon`, Win32 `RegisterHotKey`, startup TTS hardware pre-warm) | 4 | 1,459 | 13 | `deny(unsafe)` (`src/hotkeys.rs`) |
| **Total** | **13 UI crates** | **75 Go src + 44 Go test files (97,545 LOC)** | **95** | **59,730** | **141** | **12 forbid / 1 scoped FFI** |

---

## 3. Headless UI Frame-Time Micro-Benchmarks (`1280×820`)

Measured on commit `13feae8` by `tc-ui-shell::tests::benchmark_ui_frame_latencies` (20 warmup + 60 timed frames per view, WSL):

| View | Debug `p50` | Debug `p95` | Debug `p99` | Release `p50` | Release `p95` | Release `p99` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Dashboard (demo) | `2.404 ms` | `2.939 ms` | `3.045 ms` | **`0.197 ms`** | `0.297 ms` | `0.304 ms` |
| Viewers (demo) | `1.486 ms` | `1.919 ms` | `2.171 ms` | **`0.090 ms`** | `0.114 ms` | `0.154 ms` |
| Logs (**10,000 rows** virtualized) | `1.902 ms` | `2.322 ms` | `2.569 ms` | **`0.141 ms`** | `0.217 ms` | `0.243 ms` |
| Bot Studio (demo) | `1.903 ms` | `2.352 ms` | `2.472 ms` | **`0.124 ms`** | `0.159 ms` | `0.290 ms` |
| Settings + Search | `1.588 ms` | `1.967 ms` | `2.176 ms` | **`0.088 ms`** | `0.150 ms` | `0.170 ms` |
| **Full `MainWindow` shell** | `3.244 ms` | `3.820 ms` | `3.984 ms` | **`0.345 ms`** | `0.520 ms` | `0.525 ms` |

*Even the full shell stays **~48× under a 16.6 ms (60 Hz) frame budget** and **~24× under an 8.3 ms (120 Hz) budget** on CPU layout/tessellation alone (before GPU draw).*

---

## 4. Binary Size Comparison

| Binary | Size (bytes) | Size (MiB) | Notes |
| --- | ---: | ---: | --- |
| `build/bin/TownCrier-rs.exe` (Rust + `egui`) | **197,762,048** | **188.6 MiB** | Single stripped binary (`+9.8%` vs. `towncrier-core.exe`), `lingua` 29-lang models + `wasmtime` + `rusqlite` + `eframe`/`glow` + `resvg` |
| `build/bin/towncrier-core.exe` (Go + Fyne) | 180,084,224 | 171.7 MiB | Includes `lingua` + `wazero` + Fyne + Go runtime |
| `build/bin/TownCrier.exe` (Go launcher) | 163,615,744 | 156.0 MiB | Self-extracting portable launcher |

Both desktop binaries are dominated by the embedded `lingua` 29-language n-gram tables; the latest delta over `13feae8` (`183.3 MiB → 188.6 MiB`) comes from adding pure-Rust `resvg` SVG rasterization and the shared icon atlas.

---

## 5. What Landed Since Initial UI Scaffold (`13feae8` + Post-Checkpoint Parity & Windows QA)

### 5.1 Native OS & Hardware Wiring (Checkpoint `13feae8`)
- **`cpal` / WASAPI live audio output**: Implemented `tc-audio/src/system.rs` with real device enumeration and playback callback routing.
- **End-to-end universal TTS pitch DSP**: Wired `-12..+12` semitone pitch shifting through `tc-audio/src/pitch.rs`, `tc-queue`, `tc-tts`, `tc-app`, and `tc-bot`.
- **Native Windows desktop integration**: Wired live `tray-icon` (`tc-desktop/src/tray.rs`), Win32 `RegisterHotKey` global hotkeys (`tc-desktop/src/hotkeys.rs`), Windows Credential Manager (`tc-secrets`), and live remote LAN worker offload (`tc-app/src/session_remote.rs`).

### 5.2 Visual & Media-Rendering Parity
- **Pure-Rust SVG rasterization (`resvg 0.51`)**: Extended `decode_image_bytes` in `tc-ui-kit/src/media.rs` to detect and rasterize SVG payloads so curated plugin `.svg` icons and inline SVG `Image` nodes in `tc-ui-plugins/src/reconciler.rs` render cleanly.
- **Shared 2× HiDPI `SvgIcon` atlas**: Added `tc-ui-kit/src/icons.rs` with an `egui::Context`-scoped shared `TextureHandle` cache (rasterized once and reused across every draw call) replacing plain glyphs/text pills for platform logos/badges, sidebar & settings navigation, log role/event/status/voice/origin icons, and node health indicators.
- **`ChatTTSOverlayStyle` sync & full row coloring**: Updated `tc-ui-logs` (`style.rs`, `view.rs`, `rows.rs`, `live_window.rs`) and `tc-ui-dashboard/src/cards.rs` to use `tc_ws::ChatTTSOverlayStyle` (mirroring `cfg.websocket.overlay_style_json` when `use_chat_overlay_style` is `true`, default), applying selection, `HeldForReview`, per-event (`PlatformEventColors`), per-platform background, badge mode, chatter name, and translated text colors.
- **Shared `Arc<MediaCaches>` for avatars & inline emotes**: Threaded a single LRU-bounded `MediaCaches` instance from `tc-ui-shell` into Dashboard, Logs (including detached Live Log viewports), and Plugins to render circular avatars (with colored monogram fallback) and inline static/animated GIF emotes (requesting timed repaints only when an animated emote is visible).

### 5.3 Live Windows QA Bug Fixes
- **PoundControl / REST Actions API (`tc-ws`)**: Accept Go `null` JSON fields (e.g., `"args": null`) and scalar map values on `/api/plugins/run` and `/api/bot/run`.
- **Bot Studio (`tc-ui-bot`, `tc-bot`, `tc-app`, `tc-tts`)**: Fixed Actions list height so it scales with window size; wired bot voice playback and universal TTS pitch modifier.
- **Event Logs (`tc-ui-logs`, `tc-ui-shell`)**: Fixed loading/populating local `events.db` records and detached Live Log viewport updates.
- **TTS Settings first-open lag/white-out fix (`tc-tts`, `tc-ui-settings-core`, `tc-desktop`)**: Cached `detect_runtime_gpu_provider()`, added non-blocking `cached_local_hardware()`, wrapped `nvidia-smi` with a `500ms` timeout and Windows `CREATE_NO_WINDOW`, moved hardware & installed model badge probes to background `spawn_blocking` tasks, and pre-warmed hardware detection on startup when not in `--demo` mode.
- **CrowdDJ plugin transport bar & window scale fixes (`tc-ui-plugins`, `tc-ui-shell`)**: Replaced manual `est_bottom_h` in `render_border` with `egui::Panel::top` / `Panel::bottom` + `CentralPanel` (`.show(ui, ...)`), fixed `render_border_middle` `Align::Min` alignment, fixed Frame-1 right-gap overflow (`HBox` with `Spacer`), aligned `Progress` bar vertically, clamped vertical `Scroll`/`VirtualList` max width, fixed `ui_scale` (`0.85`) persisted window-size zoom inflation (`persisted_window_size_from_inner_rect`), and added first-frame monitor clamping (`clamped_initial_window_inner_size`).

---

## 6. Honest Trade-Offs & Remaining Gaps for Resuming Later

### Where Rust/`egui` Clearly Wins
1. **Zero Thread-Marshaling Deadlocks**: No `fyne.Do` / `fyne.DoAndWait` UI-thread lock inversions — `UiBus` drains coalesced events once per frame with `ctx.request_repaint()`.
2. **Effortless `O(visible)` Virtualization**: `ScrollArea::show_rows` renders 10,000 log rows in `0.141 ms` (`p50`) with minimal code.
3. **Custom Graphics & Multi-Viewport Pop-Outs**: `egui::Painter` powers the 16:9 WYSIWYG overlay canvas cleanly, and detached `LiveLogWindow` pop-outs map directly to `eframe`/`egui` viewports.
4. **Smaller Codebase & Strong `unsafe` Isolation**: `59,730` LOC (12/13 UI crates `#![forbid(unsafe_code)]`; 41/45 workspace crates overall) vs. `97,545` LOC in Go `internal/ui/`.
5. **Fast Headless Verification**: All 141 UI/desktop tests run without X11/GTK/GPU.

### Remaining Gaps
1. **`wasmtime` persistent disk compilation cache**: `tc-pluginhost` does not yet wire a shared disk cache handle (the UI card inspects/clears `<base_dir>/cache/wasm`).
2. **Minor pure-safe OS stubs in `tc-app`**: `tc-app::idle::system_idle_duration` returns `Duration::ZERO` (overrideable via `Session::set_idle_provider`), and Win32 `focus_existing_instance` window activation is not wired.
3. **Packaging & companion binaries not ported**: `cmd/installer`, `cmd/worker-installer`, `cmd/towncrier-worker-gui`, GoReleaser, and self-updater are still Go-only.
4. **Remaining manual Windows QA on the latest build**: Re-verify TTS Settings first-open speed, CrowdDJ transport bar & PoundControl end-to-end flow, tray/hotkey/DPI scaling, IME/AccessKit screen-reader behavior, and local `sherpa-onnx` DirectML GPU DLL playback.
5. **Ecosystem coupling & binary size**: Go `Hearsay` imports `TownCrier/pkg/...` directly; migrating TownCrier to Rust would either split shared maintenance or require porting `Hearsay` / exposing a C ABI. Both Go and Rust binaries remain dominated by embedded `lingua` language models.
6. **Minor parity detail**: `tc_bot::normalize_deck_icon("star")` maps unknown icon names to `"towncrier"`.

---

## 7. Resuming, Building & Verifying in WSL + Testing on Windows

### Checkout / Worktree
```bash
git fetch origin
git worktree add ../TownCrier-rust origin/rewrite_towncrier_rust
```

### WSL Build Speed & Memory Settings
The workspace is configured to avoid WSL OOMs and slow `/mnt/c` 9P linking:
- `[profile.dev] debug = "line-tables-only"` in `rust/Cargo.toml` (full backtrace line numbers, much smaller link RAM/time).
- `CARGO_TARGET_DIR=$HOME/.cache/towncrier-rust-target` (native ext4 instead of `/mnt/c`, defaulted by `rust/scripts/cargo-wsl.sh`).
- `CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_RUSTFLAGS="-C link-arg=-fuse-ld=mold"` (auto-enabled by `rust/scripts/cargo-wsl.sh` when `mold` is installed; does not affect Windows cross-compilation).
- `-j 4` on `cargo test --workspace` (defaulted via `RUST_TEST_JOBS` in `rust/scripts/verify-all.sh`).

### Verify, Cross-Compile & Capture Docshots (WSL)
```bash
# Full check: rustfmt + clippy (-D warnings) + workspace tests (-j 4)
./rust/scripts/verify-all.sh

# Stripped Windows release build -> build/bin/TownCrier-rs.exe
export CARGO_TARGET_DIR="$HOME/.cache/towncrier-rust-target"
./rust/scripts/cargo-wsl.sh build --release --target x86_64-pc-windows-gnu -p tc-desktop
cp "$CARGO_TARGET_DIR/x86_64-pc-windows-gnu/release/towncrier-rs.exe" build/bin/TownCrier-rs.exe

# Headless docshots
./rust/scripts/cargo-wsl.sh run --example docshots -p tc-ui-shell -- /tmp/tc-rust-docshots
```

### Run Safely on Windows
```powershell
# Isolated demo mode (in-memory config/secrets and :memory: SQLite; never touches %APPDATA% or OS keyring)
.\build\bin\TownCrier-rs.exe --demo

# Isolated temp config directory
.\build\bin\TownCrier-rs.exe --config-dir .\build\tmp-rs-profile
```
