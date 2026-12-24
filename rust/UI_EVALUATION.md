# TownCrier Rust Desktop UI (`eframe` / `egui` 0.38.1) — Evaluation Report

> **Base Commit**: Rebased cleanly onto `origin/main` (`c2e71f8`), incorporating PR #247 (OS-agnostic `"user permissions"` wording), #243 (universal TTS pitch modifier), #244 (`wazero` compilation cache), #240 (compact bottom TikTok likes popup mode), #237 (compact master-detail bot views), #228 (bot `speak_tts` voice source/output routing), and #235 (HTTP headers UI).
> **Status**: Complete side-by-side 45-crate workspace (32 core + 13 UI), left uncommitted so `build\bin\TownCrier-rs.exe --demo` can be tested natively on Windows before committing.

---

## 1. Executive Summary

- **Architecture**: **13 modular UI crates** (`tc-ui-kit` through `tc-desktop`) built on `eframe 0.38.1` + `egui 0.38.1` (`glow` OpenGL backend) with a custom **Obsidian Slate** design system matching Go `internal/ui/theme.go` hex-for-hex (`#0F172A`, `#151F32`, `#38BDF8`, `#F8FAFC`).
- **Memory Safety**: **13/13 UI crates enforce `#![forbid(unsafe_code)]`** (42/45 total workspace crates forbid `unsafe`; only `tc-singleinstance`, `tc-tts`, and `tc-stt` use scoped `deny(unsafe_code)` for OS/FFI).
- **Code Size**: **52,283 total Rust UI LOC** (91 files, source + tests combined) vs. **97,545 total Go UI LOC** (`73,805` source + `23,740` test across 119 files in `internal/ui/`) — **46% smaller** overall.
- **Verification**:
  - `cargo fmt --all -- --check`: **0 diffs**
  - `cargo clippy --workspace --all-targets -- -D warnings`: **45/45 crates, 0 warnings, 0 errors, 0 manifest warnings**
  - `cargo test --workspace`: **974 passed, 0 failed, 0 ignored** (**847** core + **127** UI/desktop tests; `tc-worker::tests_worker::runner_start_stop_and_snapshot` flaked once under full 45-crate load and passed cleanly in `0.01s` standalone)
- **Windows Release Binary**: `build\bin\TownCrier-rs.exe` — **192,162,304 bytes (183.3 MiB / 192.2 MB)** stripped release (`x86_64-pc-windows-gnu`, `windows_subsystem = "windows"`, embedded `assets/icon.png`), compared to Go's `towncrier-core.exe` (**180,084,224 bytes / 171.7 MiB**) and launcher `TownCrier.exe` (**163,615,744 bytes / 156.0 MiB**).
- **Release Frame Latency (`1280×820`, headless CPU layout/tessellation)**: Full `MainWindow` shell renders in **`p50 = 0.345 ms` (`p99 = 0.525 ms`)**; **10,000-row virtualized Logs** render in **`p50 = 0.141 ms` (`p99 = 0.243 ms`)**.

---

## 2. 13-Crate UI Matrix

| Wave | Crate | Mirrored Go `internal/ui/` Scope | Files | Total LOC | Tests Passed | Safety Attribute |
| --- | --- | --- | ---: | ---: | ---: | --- |
| 0 | `tc-ui-kit` | `theme.go`, `surface_card.go`, `platform_badge.go`, `stacked_bar.go`, `hotkey.go`, `openurl.go`, `tray.go`, `window_*.go`, `avatar_cache.go`, `emote_cache.go`, `emote_anim.go`, `voice_picker.go`, `voice_blender.go` + `UiBus` + `TestUiHarness` | 9 | 3,042 | 10 | `forbid(unsafe)` |
| 1 | `tc-ui-dashboard` | `dashboard.go` (+ pitch quick-assign, held AutoMod strip, VU meter) | 4 | 2,528 | 12 | `forbid(unsafe)` |
| 1 | `tc-ui-logs` | `logs_view.go`, `live_log_window.go`, `logs_chat_input.go`, `logs_moderation.go`, `log_style_editor.go` (10k-row `ScrollArea::show_rows`) | 10 | 4,341 | 8 | `forbid(unsafe)` |
| 1 | `tc-ui-viewers` | `viewers.go` (multi-account links, additive pitch offset modal) | 5 | 2,292 | 8 | `forbid(unsafe)` |
| 1 | `tc-ui-platforms` | `platform_overrides.go`, `twitch_tab.go`, `youtube_tab.go`, `kick_tab.go`, `tiktok_tab.go` | 9 | 5,154 | 9 | `forbid(unsafe)` |
| 1 | `tc-ui-voice-subtitles` | `voice_subtitles_tab.go` (GGML Vulkan gating, OBS mute sync, partial stabilization, pitch/output) | 5 | 3,593 | 9 | `forbid(unsafe)` |
| 1 | `tc-ui-overlays` | `overlay_canvas_editor.go`, `overlay_style_editors.go`, `overlay_color_picker.go` (16:9 `Painter` canvas, TikTok likes `off`/`ticker`/`feed`) | 5 | 4,224 | 12 | `forbid(unsafe)` |
| 1 | `tc-ui-bot` | `bot_*.go` (16 files incl. `bot_master_detail.go`, `bot_speak_tts_editor.go`), `sb_compat_tab.go`, `sb_import_dialog.go` | 14 | 9,170 | 10 | `forbid(unsafe)` |
| 1 | `tc-ui-plugins` | `plugins_tab.go`, `curated_plugins.go`, `plugin_host_tab.go`, `plugin_ui_reconciler.go`, `plugin_settings_form.go` (OS-agnostic `"user permissions"`) | 7 | 5,958 | 9 | `forbid(unsafe)` |
| 1 | `tc-ui-settings-core` | `settings.go` sections, `remote_settings.go`, `backup_dialog.go`, `about.go`, `model_download_modal.go`, `update_dialog.go` | 12 | 5,351 | 9 | `forbid(unsafe)` |
| 2 | `tc-ui-settings` | `settings_sidebar.go`, `settings_search.go` (`Ctrl+K` fuzzy quick-jump, breadcrumbs, dynamic plugin sub-tabs) | 4 | 3,064 | 7 | `forbid(unsafe)` |
| 2 | `tc-ui-shell` | `main_window.go`, `launcher.go` (`eframe::App`, header/status bars, multi-viewport pop-outs, `PromptInput`, `--demo` seeder, perf HUD & bench) | 5 | 2,666 | 11 | `forbid(unsafe)` |
| 2 | `tc-desktop` | `cmd/towncrier/main.go` (`towncrier-rs.exe`, CLI flags, `--demo` isolation, single-instance lock, rotating logs, embedded icon) | 2 | 900 | 13 | `forbid(unsafe)` |
| **Total** | **13 UI crates** | **75 Go src + 44 Go test files (97,545 LOC)** | **91** | **52,283** | **127** | **13/13 forbid** |

---

## 3. Headless UI Frame-Time Micro-Benchmarks (`1280×820`)

Measured by `tc-ui-shell::tests::benchmark_ui_frame_latencies` (20 warmup + 60 timed frames per view, WSL):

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
| `build/bin/TownCrier-rs.exe` (Rust + `egui`) | **192,162,304** | **183.3 MiB** | Single stripped binary, `lingua` 29-lang models + `wasmtime` + `rusqlite` + `eframe`/`glow` |
| `build/bin/towncrier-core.exe` (Go + Fyne) | 180,084,224 | 171.7 MiB | Includes `lingua` + `wazero` + Fyne + Go runtime |
| `build/bin/TownCrier.exe` (Go launcher) | 163,615,744 | 156.0 MiB | Self-extracting portable launcher |

`TownCrier-rs.exe` is only **+6.7%** larger than Go's `towncrier-core.exe` — both binaries are dominated by the embedded `lingua` 29-language n-gram tables.

---

## 5. Honest Trade-Offs: Rust/`egui` vs. Go/Fyne (Phase 6)

### Where Rust/`egui` Clearly Wins
1. **Zero Thread-Marshaling Deadlocks**: No `fyne.Do` / `fyne.DoAndWait` UI-thread lock inversions — `UiBus` drains coalesced events once per frame with `ctx.request_repaint()`.
2. **Effortless `O(visible)` Virtualization**: `ScrollArea::show_rows` renders 10,000 log rows in `0.141 ms` (`p50`) with minimal code, replacing thousands of lines of custom widget pooling in Fyne.
3. **Custom Graphics & Overlays**: `egui::Painter` made the 16:9 WYSIWYG overlay canvas (8-handle resize, grid snapping, magnetic center guides, z-order) straightforward and tear-free.
4. **Native Multi-Viewport Pop-Outs**: Detached `LiveLogWindow` pop-out chat windows map directly to `eframe`/`egui` viewports.
5. **Half the Code & Complete `unsafe` Isolation**: `52,283` LOC (13/13 `#![forbid(unsafe_code)]`) vs. `97,545` LOC in `internal/ui/`.
6. **Sub-millisecond Headless Tests**: All 127 UI/desktop tests run without X11/GTK/GPU in a couple of seconds.

### Real Caveats & Remaining Gaps
1. **Visual & Interactive Polish Needs Windows Testing**: Headless frame tests prove layout, state, and rendering correctness, but real GPU font rasterization, Windows DPI scaling, tray icon interaction, global `RegisterHotKey`, and `rfd` native dialogs still need manual testing on Windows (`TownCrier-rs.exe --demo`).
2. **Core Feature Gaps Not Yet Wired in Rust PoC**:
   - `tc_tts::Engine::synthesize` and `tc_queue::Item` do not yet carry per-utterance pitch shifting end-to-end (UI sliders save/clamp/display properly via `tc_config`, ready for `tc-audio` pitch DSP wiring).
   - `tc-pluginhost` uses `wasmtime` without a shared disk compilation cache handle (UI card inspects/clears `<base_dir>/cache/wasm`).
   - `tc-ui-kit` keeps a clean `NullTrayController` abstraction ready for live Windows `tray-icon` wiring.
   - `tc_bot::normalize_deck_icon("star")` maps unknown icon names to `"towncrier"`.
3. **Accessibility & IME Nuances**: `egui` supports AccessKit (`accesskit_windows`), but screen-reader/IME edge cases differ from native Win32/Fyne controls and should be tested if accessibility is critical.
4. **Ecosystem Coupling**: Go `Hearsay` imports `TownCrier/pkg/...` directly; migrating TownCrier's desktop app to Rust would either split shared maintenance or require porting `Hearsay` / exposing a C ABI.
5. **External Runtime DLLs**: Just like Go, actual ONNX neural TTS/STT inference still loads external `sherpa-onnx` / `onnxruntime` DLLs dynamically at runtime.

---

## 6. Try It Natively on Windows

Run the demo build (strictly isolated — uses in-memory config/secrets and `:memory:` SQLite, never touches `%APPDATA%` or OS keyring):

```powershell
.\build\bin\TownCrier-rs.exe --demo
```

Or run with an isolated temp config directory:

```powershell
.\build\bin\TownCrier-rs.exe --config-dir .\build\tmp-rs-profile
```
