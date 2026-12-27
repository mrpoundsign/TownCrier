# TownCrier Blood Rewrite — Feature-Parity Vertical Evaluation

> **Status**: Full 21-package Blood `v0.0.25` architecture & parity prototype on branch `rewrite_towncrier_blood` (`blood/`). Zero existing Go files were modified (`git status -s` shows only `?? blood/`) and nothing has been committed. Built with **Blood `v0.0.25`** (store vintage `#e480e909`) + **Ubuntu Clang `20.1.8`** + **LLD `20.1.8`** in WSL2.

---

## 1. Installing & Uninstalling Blood via `asdf`

Blood is not yet in the official `asdf` plugin registry, so this workspace uses the audited community plugin [`aognio/asdf-blood`](https://github.com/aognio/asdf-blood) (which verifies upstream `SHA256SUMS.txt` fail-closed, places `std-store/` beside `bin/blood`, and smoke-tests `blood --version`):

```bash
# Install
asdf plugin add blood https://github.com/aognio/asdf-blood.git
asdf install blood 0.0.25
asdf set -u blood 0.0.25
blood --version   # blood 0.0.25 (store vintage #e480e909)

# Clean uninstall
asdf uninstall blood 0.0.25
asdf plugin remove blood
rm -rf ~/.cache/blood   # optional: clears Blood's global compilation/pkg cache
```

Native Linux compilation (`blood build`, default native `blood test`) requires **Clang 16+** and **LLD** (`sudo apt update && sudo apt install -y clang lld`).

---

## 2. Full 21-Package Workspace Matrix (`blood/workspace.blood`)

All **27 verified dependencies** (`proto`, `audio`, `regex`, `verify`, `sql`, `bsqlite`, `zip`, `log`, `http` + `schedule`/`tls`/`tls.io`, `ui`, `tui` + `terminal`) are locked in `blood/package.lock`. Notably, `terminal` and `tui` report **`0 c_sources, 0 libs`**.

| Wave | Package | LOC | Scope & Highlights |
| --- | --- | ---: | --- |
| 0 | `tc-proto` | 779 | `control.v1` + `plugin.v1` + `ui.proto` (`PluginManifest`, `PluginEvent`, `UIPatchBatch`, `UINode`, `OverlayRoute`) + `TCRP` binary framing |
| 1 | `tc-config` | 475 | Full config hierarchy, D42 global+platform overrides, pitch clamping, `normalize_remote_tts_models`, `PluginsConfig` SHA-256 pinning, 5-backup atomic rotation in `MemFs` |
| 1 | `tc-audio` | 531 | Chimes, constant-power pan, **all 8 `BuiltinSoundPresets` + 4 `EarconKind`**, zero-alloc `Ring` panic-mute callback, `StereoConvolver`, `psola_shift`, WAV encode, `SoftwarePlayer` (duck/rewind/pause/panic epoch), `resample_pcm` |
| 1 | `tc-core-utils` | 430 | `phrase` template expansion, `bots` matcher + allow overrides, `netguard` SSRF IP/URL validator, `secrets` store + redaction, `singleinstance` lock in `MemFs`, `backup` ZIP & `streamdeck` `.sdPlugin` ZIP via `pkg/zip` |
| 2 | `tc-tts` | 336 | Voice catalog (`kokoro`/`supertonic`/`kitten_mini`/`kitten_nano`/`piper`), voice blender + auto-blend pool, clause chunker + stray-dot cleaner, Issue #21 frequency-gated cache (`count >= 2`), failover |
| 2 | `tc-stt` | 196 | Mic-gate VAD (RMS + hangover + duck/pause), wake-word voice trigger matcher (cooldown + arg extraction), `compact_transcripts` |
| 2 | `tc-translate` | 206 | Offline script + stopword detector (13 languages: JA/KO/ZH/RU/AR/HI/EN/ES/FR/DE/PT/IT/NL), `priority`/`round_robin` router, cache, `http.Client.Stub` offline tests |
| 2 | `tc-obs` | 142 | OBS WebSocket v5 codec, SHA-256+base64 auth challenge-response, scene/mute/record/stream/hotkey builders, mute-sync state |
| 2 | `tc-remote` | 100 | LAN GPU worker client (`/health`, `/v1/summarize`), circuit breaker, bearer auth, tested offline via `http.Client.Stub` |
| 3 | `tc-chat` | 1,045 | `Event` + `is_bot_signal`, CTCP `/me`, emote span shifting, Twitch CDN URL normalizer, Unicode sanitizer, `split_into_sentences`, 4-tier voice router, `naturalize_name`, `strip_twitch_emote_prefix`, `CopypastaTracker`, `ChatterVoiceTracker`, `ChatterSpatialTracker`, `SpeechRouter` (20s coalescing), `IgnoreMentionsMode`, `verify.property` test |
| 4 | `tc-queue` | 324 | Two-tier priority queue (D30 30s TTL never drops paid events, 1.3× catchup, panic mute/epoch) + **exhaustive `verify.Model` finite-state model check** |
| 4 | `tc-platforms` | 232 | OAuth PKCE (`S256`), Twitch IRC v3 tag parser, YouTube SuperChat, Kick `[emote:id:name]` spans, TikTok gift streak/barrage deduplication (#259/#260) |
| 4 | `tc-eventlog` | 287 | Pure-Blood `bsqlite` v4 store (linear `Database.close(move db)` leak-checked), FTS5 probe, **pure-Blood trigram inverted index (`event_logs_trigrams`)**, moderation redaction, session end |
| 4 | `tc-compat-streamerbot` | 104 | Streamer.bot `.sb` zlib compress/decompress (`std.compress.deflate`), JSON parser, action mapper to `tc-bot`, `ImportReport` |
| 4 | `tc-pluginhost` | 228 | Dual-backend registry (`Wasm` / `Native`), SHA-256 trust pinning, capability gate, `UIPatchBatch` revision-checked reconciler, overlay routes, plugin-scoped `bsqlite` KV store |
| 4 | `tc-bot` | 350 | Triggers, command cooldowns, sub-actions (`SpeakTTS`, `PlaySound`, `SendChat`, `SetVar`, `MathAdd`, `ConditionalIf`, SSRF-guarded `HttpRequest`, `ObsSetMute`, recursion-guarded `RunAction`, `Log`, `Break`), `%var%` interpolation, `bsqlite` global var persistence |
| 5 | `tc-ws` | 190 | `control.v1` binary Protobuf dispatcher + OBS browser overlays (`/overlay/chat`, `/overlay/subtitles`) with `HttpOnly; SameSite=Strict` cookie/token auth |
| 5 | `tc-app` | 178 | Full `Session` coordinator wiring platforms, bots, copypasta, commands, TTS queue, player, voice triggers, OBS mute sync, and WS state + end-to-end integration tests |
| 5 | `tc-ui` | 439 | **Full 8-tab Obsidian Slate Desktop Shell** (`Dashboard`, `Logs` **10k-row virtualized `VList`**, `Viewers`, `Platforms`, `Bot Studio`, `Plugins` w/ SHA-256 approve button, `Overlays`, `Settings`) verified headlessly via `ui.FakeShell` + `ui.OutlineText` |
| 5 | `tc-tui` | 84 | **Runnable zero-C native terminal app** (`build/bin/towncrier-blood`, **620 KB**) built on `pkg/tui` wired to `tc_app.Session` |
| 5 | `tc-parity` | 218 | Native `--release` Go `main` → Blood differential parity & micro-benchmark runner (`build/bin/tc-parity-blood`, **302 KB**) |
| **Total** | **21 packages** | **6,874** | **79/79 tests passed, 0 failed, 0 refused, 0 lint findings** |

---

## 3. Verification Gates, Build Timings & Binary Sizes (WSL2, Clang 20.1.8)

| Command | Result | Wall Time | Artifact Size |
| --- | --- | ---: | ---: |
| `blood check` (21 packages) | `ok: check` | **1.582 s** | — |
| `blood lint` (21 packages) | `ok: 0 lint findings` | **0.908 s** | — |
| `blood test` (all 79 native tests, incremental) | `passed=79 failed=0 refused=0 cached=62` | **6.357 s** | — |
| `blood build --release tc_parity.main` | `ok` | **3.501 s** | **302 KB** |
| `blood build --release tc_tui.main` | `ok` (zero C libs!) | **2.119 s** | **620 KB** |
| `go test -count=1 ./pkg/audio ./pkg/chat ./pkg/queue` | PASS (zero Go edits) | **0.341 s** | — |

---

## 4. Cross-Language Differential Parity (Go `main` → Blood `v0.0.25`)

Generated from live Go packages via `go run blood/scripts/parity_go.go build/blood-parity` and verified by `build/bin/tc-parity-blood build/blood-parity`:

| Check | Result |
| --- | --- |
| `default_chime_samples` (3,360 f32) | **`max_abs_diff = 0.0`** (exact!) |
| `default_translation_chime_samples` (6,000 f32) | **`max_abs_diff = 0.0`** (exact!) |
| `pan_mono_to_stereo` (4,800 f32, `pan=0.35`) | **`max_abs_diff = 0.0`** (exact!) |
| **All 8 `BuiltinSoundPresets`** (`soft_beep` .. `woodblock_tap`) | **8/8 exact (`max_abs_diff = 0.0`)** |
| **All 4 `EarconKind`** (`stream_online`, `stream_offline`, `mention`, `wake_word`) | **4/4 exact (`max_abs_diff = 0.0`)** |
| `control.v1` `ServerEnvelope` binary wire bytes | **59/59 bytes exact match** |
| `chat_sanitizer` (6 cases incl. Japanese, URL, tabs, blocked word) | **6/6 exact match** |
| `strip_twitch_emote_prefix` (5 cases incl. camelCase globals) | **5/5 exact match** |
| `split_into_sentences` (4 cases incl. `Dr.` abbreviation) | **4/4 exact match** |

### Micro-Benchmarks (`tc-parity-blood --release`, 1,000 iterations)

| Workload | Blood `v0.0.25` (`-O3`) | Rust (`rewrite_towncrier_rust`) | Go (`rewrite_towncrier_rust`) |
| --- | ---: | ---: | ---: |
| `control.v1` `ServerEnvelope` encode | **`0.036 µs` (36 ns/op)** | `0.180 µs` (180 ns round-trip) | `1.743 µs` (1,743 ns round-trip) |
| `chat_sanitize` (ASCII fast-path) | **`0.518 µs` (518 ns/op)** | `146.8 µs` (sanitize + route) | `42.5 µs` (sanitize + route) |
| `pan_mono_to_stereo` (2,400 samples, alloc) | **`0.909 µs` (909 ns/op)** | — | — |
| `pan_mono_to_stereo_into` (2,400 samples, 0-alloc) | **`0.344 µs` (344 ns/op)** | — | — |
| Release binary size (`towncrier-blood` / `TownCrier-rs.exe` / `towncrier-core.exe`) | **620 KB** (TUI) / **2.0 MB** (GUI, no `lingua`/ONNX) | 183.3 MiB (full w/ `lingua`) | 171.7 MiB (full w/ `lingua`) |

---

## 5. Honest Remaining Gaps vs. Production Go TownCrier

Blood `v0.0.25` went **shockingly** far — 21 cohesive packages, 6,874 LOC, 79/79 passing native tests, 0 lint findings, exact bit-for-bit audio/protobuf/text parity with Go, an 8-tab headless `pkg/ui` shell, and a **620 KB** zero-C runnable terminal app.

What remains outside pure-Blood `v0.0.25` right now:
1. **Hardware Audio & Neural Inference C FFI**: Live WASAPI playback (`miniaudio`), microphone capture, and ONNX TTS/STT (`sherpa-onnx` DirectML/CPU) still require C FFI bindings (`allow_ffi: true`).
2. **Real Live Network Daemons**: Protocol codecs/parsers (`Twitch IRC`, `Kick`, `YouTube`, `TikTok`, `OBS v5`, `HTTP REST/WS`, `OAuth PKCE`) are implemented and stub-tested, not wired to live sockets/TLS (Blood explicitly marks `pkg/tls` and `std.crypto` as **unaudited pre-alpha**).
3. **WASM Plugin Guest Host**: No pure-Blood WASM interpreter/JIT runtime (`wazero`/`wasmtime`) exists in `pkg/`, so hosting `.wasm` plugins would require C FFI.
4. **Embedded `lingua` 75-Language Model**: Replaced here with a fast 13-language script/stopword detector (avoiding Go/Rust's ~124 MB embedded n-gram tables).
5. **Native `bsqlite` FTS5**: Verified unsupported in `bsqlite v0.0.25`; worked around cleanly with our pure-Blood `event_logs_trigrams` inverted index table.
6. **Native Desktop Window Backends**: `tc-ui` tests all 8 tabs headlessly via `ui.FakeShell`, while opening a real Linux window requires `wgpu-native` v29 (and Windows desktop builds target experimental `x86_64-pc-windows-msvc` + D3D12/DirectWrite).
7. **Live Interactive `tc-tui` Loop**: `towncrier-blood` currently renders a live `tc_app.Session` dashboard snapshot via `tui.Runtime.capture_text()` cleanly without needing raw tty mode; wiring `tui.run(...)` enables interactive keyboard control (`m`/`p`/`d`/`q`).
8. **Go Ecosystem Coupling**: `Hearsay` imports `TownCrier/pkg/...` directly; migrating TownCrier away from Go would require porting `Hearsay` or exposing a C ABI.

---

## 6. Reproducing Everything

```bash
# Run all 21 packages (check, lint, test)
cd blood
blood check && blood lint && blood test

# Generate Go reference fixtures & run expanded parity verifier
cd ..
go run blood/scripts/parity_go.go build/blood-parity
cd blood && blood build --release tc_parity.main -o ../build/bin/tc-parity-blood
../build/bin/tc-parity-blood ../build/blood-parity

# Build and run the zero-C native TownCrier terminal dashboard
blood build --release tc_tui.main -o ../build/bin/towncrier-blood
../build/bin/towncrier-blood
```

---

## 7. Full Native Desktop GUI (`blood/tc-desktop`)

Rebuilt after checkpoint commit `233b3db` (22 packages total) to match TownCrier's full Obsidian Slate desktop UI (`docs/screenshots/dashboard.png` and `bot-actions.png`):

- **Window Chrome & Hotkeys**: Custom top bar with platform dots, 5 primary tabs (`Dashboard`, `Bot`, `Viewers`, `Logs`, `Settings`), Mic mute, Volume slider, Quick Jump (`Ctrl+K`), About, Fullscreen (`[ ]` / `F11`), and **Red Close (`X` / `Ctrl+Q` → `cmds.quit()`)**, plus persistent bottom status footer with `Live Sim` toggle and red **`PANIC MUTE (Esc)`** button.
- **Dashboard**: 2-column hero split (**Currently Speaking** w/ VU meter, spring progress bar, voice pill, inline test speak `v.field` + **Queue & Playback Controls** w/ `Always On | Auto Idle | Always Off` segments, Pause/Resume, Skip, Clear, NEXT UP preview, and 7 event simulators) over a **Live Activity Feed** with dynamic Session Totals chips (`Bits`, `Diamonds`, `USD`, `Subs`, `Follows`), colored platform badges, clickable usernames opening the Viewer Mod Modal, paid row tint, and status chips.
- **Bot Studio (6 sub-tabs)**: `Commands & Voice` (inline command add + wake-word voice trigger tester), `Actions & Sub-Actions` (master-detail split, `+ New Action` modal, add Speak/Sound/Log steps, Up/Dn/Del reorder, live Dry-Run trace), `Triggers & Timers`, `Queues & Variables` (live global var CRUD + `%vars%` help modal), `OBS Studio` (scene switcher, record/stream/mute-sync toggles), and `Streamer.bot` (live zlib round-trip import into `tc_bot.BotEngine`).
- **Viewers & Logs**: Colored avatar directory + Viewer Mod Modal (voice cycler, `-12..+12` pitch slider, mute switch) and 10,000-row virtualized Logs with search, platform segments, Paid Only switch, `+1000 Rows` stress button, and per-row `Redact`.
- **Settings (10 searchable sections)**: General & Rules, Platforms (D42 + live PKCE S256 challenge), Safety & Bots (blocked words, custom bots, **live SSRF Netguard URL tester**), TTS & **Interactive Voice Blender**, Audio & Spatial (8 presets w/ live `tc_audio` synthesize & RMS readout), Speech & Subtitles (Mic-Gate VAD), Translation (**live 13-language offline detector**), OBS Overlays (**live 16:9 `v.canvas` WYSIWYG stage** + sliders + token rotate), Plugins (SHA-256 trust approval + KV editor), and Remote & Backups (real ZIP backup & Stream Deck `.sdPlugin` ZIP builders).
- **Binary & Linked GPU Stack (`build/bin/TownCrier-blood`)**: **`2.0 MB` native ELF built in `5.222 s`**, linked against `libwgpu_native.so` (Vulkan), `libharfbuzz.so.0`, `libfreetype.so.6`, `libfontconfig.so.1`, `libwayland-client.so.0`, `libxkbcommon.so.0`, `libxcb.so.1`, and `libxcb-randr.so.0`.

### Launching the Real GUI

```bash
cd ~/.gemini/antigravity/worktrees/TownCrier/rewrite_towncrier_blood
./build/bin/TownCrier-blood          # Live GUI (PulseAudio + LAN GPU + Local ONNX + HTTP :8765)
./build/bin/TownCrier-blood --smoke  # Non-GUI live audio + LAN GPU TTS/translate + sherpa-onnx check
```

**On Windows (zero-external-DLL D3D12 + DirectWrite):**
```powershell
.\blood\scripts\build-windows-gui.ps1
# Stages to C:\Users\mrpou\Documents\Projects\Builds\TownCrier\rewrite_towncrier_blood\TownCrier-blood.exe
```

## 8. Live Multi-Threaded Runtime (`8.8 MB` Release ELF)

All previously simulated paths are now wired to real live subsystems inside `tc_desktop`'s `scope { ... }` worker architecture (keeping all `linear` handles — `Channel`, `Sink`, `Shared`, `Atomic`, `PulsePlayer`, `Fd` — strictly outside `DesktopState`):

- **Pure-Blood PulseAudio Output (`tc-audio/pulse.blood`, 636 LOC)**: Native PulseAudio protocol v16 over `std.sys.Unix` + `std.sys.Net` (zero C code, zero apt deps). Real sink discovery (`RDPSink`), 20 ms chunked stereo panning (`pan_mono_to_stereo_into`), live RMS VU meters, pause/resume, live volume, and instant `<5 ms` `PA_COMMAND_FLUSH_PLAYBACK_STREAM` on Panic Mute / Skip. Main thread owns `Unix`/`Env` and hot-swaps `PulsePlayer` handles into the worker via `Channel<PulsePlayer>`.
- **Live LAN GPU Neural TTS & Translation (`tc-remote/lib.blood`)**: Uses `http.Client.Reactor(ClientReactorConfig { allow_http: true, allow_private_ips: true })` to talk directly to `http://192.168.86.125:8770` (`/v1/info`, `/v1/tts/synthesize` binary float32 LE PCM frames, and `/v1/translate` on `gemma4:12b`).
- **Optional Local Offline `sherpa-onnx` Kokoro-82M (`tc-sherpa/`)**: Thread-safe (`pthread_mutex_t`) `dlopen()` bridge loading `libonnxruntime.so` + `libsherpa-onnx-c-api.so` at runtime with exact `c-api.h v1.13.8` ABI layouts and `lexicon-us-en.txt` / `lang="en-us"`. Uses a 2-step `tc_sherpa_synth_len` + `tc_sherpa_take_samples(@ptr mut [f32])` API so Blood needs zero `std.Unsafe`.
- **Live Twitch IRC (`tc-platforms/twitch_live.blood`)**: TLS 1.3 WebSocket client (`wss://irc-ws.chat.twitch.tv:443`) supporting anonymous (`justinfan`) and OAuth chat read, feeding parsed messages straight into the live speech queue, feed, SQLite log, and OBS overlay.
- **Live OBS WebSocket v5 (`tc-obs/live.blood`)**: `ws://` client with SHA-256 challenge-response auth, scene list discovery, scene switch, mute sync, record, and stream toggles.
- **Live Local HTTP REST & OBS Overlay Server (`tc-ws/server_live.blood`)**: Loopback server on `http://127.0.0.1:8765` serving `/health`, `/api/state`, `/api/speak`, `/api/panic`, `/api/mode`, `/api/volume`, `/api/actions`, `/overlay/chat`, `/overlay/subtitles`, `/api/overlay/feed`, and `/api/overlay/subtitle` with `HttpOnly; SameSite=Strict` cookie/token auth.
- **Real Disk Persistence (`tc-desktop/persistence.blood`)**: Config at `~/.config/com.github.mrpoundsign.towncrier/blood-config.json` (5-backup rotation, separate from Go's `config.json`), SQLite event log via `bsqlite` at `~/.local/share/com.github.mrpoundsign.towncrier/blood-events.db`, and real ZIP backup / Stream Deck `.sdPlugin` disk exports.
- **Verification**:
  - `blood check`: `ok: check` (all 23 packages).
  - `blood test`: **`89/89` passed, `0` failed, `0` skipped, `0` refused** (includes live loopback HTTP+Overlay server test, `TempDir` SQLite/config round-trip, `tc-sherpa`, `tc-obs`, `tc-platforms`, `tc-remote`, `tc-audio`, and full UI navigation test).
  - `./build/bin/TownCrier-blood --smoke`:
    - `SMOKE_AUDIO: OK (sink=RDPSink, samples=3360)`
    - `SMOKE_LAN: OK (gpu=NVIDIA GeForce RTX 2070 SUPER, tts=31667@24000Hz played=true, translate="Good play")`
    - `SMOKE_SHERPA: OK (samples=23988@24000Hz)`


