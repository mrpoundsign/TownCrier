# PRD: TownCrier Blood Rewrite — Full Parity Roadmap

## 1. Goal

Bring the native Blood rewrite of TownCrier (`blood/` on branch `rewrite_towncrier_blood`, Blood `v0.0.25`) to honest behavioral, security, and UI parity with Go `main` across every core subsystem—starting with fixing the live architectural bugs caught in the 2026-12-27 audit (especially decoupling **TTS Mic Ducking Gate** from **Whisper STT** and securing credentials/APIs).

## 2. Non-Negotiable Constraints

1. **100% Blood-Native Desktop GUI**: Built exclusively with `blood/tc-kit` + Blood `pkg/ui` (Obsidian Slate `#0F172A`, `#F8FAFC`, `#38BDF8`). Do **not** build a web/WS/HTTP frontend for the desktop app. The local HTTP/WS server exists solely for headless OBS Browser Source overlays and external Stream Deck / PoundControl control APIs.
2. **Strictly Scoped to `blood/`**: Do not modify existing Go files on branch `rewrite_towncrier_blood`.
3. **No Fake Data, No Dead Knobs**: `DesktopState.live_init()` starts with zero mock viewers, messages, totals, plugins, or connections. Every visible widget must be backed by real runtime behavior and persistence—or removed/clearly marked unavailable.
4. **No Plaintext Secrets**: OAuth tokens, OBS passwords, remote bearer tokens, and translation API keys must live in OS credential storage (`tc-secrets`), never in `blood-config.json`, `.bak.1..5`, or backup ZIPs.
5. **User GUI Sign-Off Before Committing**: Per `AGENTS.md` Rule #5, build and stage Windows `TownCrier-blood.exe` and wait for manual testing before committing GUI changes.

## 3. Audit Baseline (2026-12-27)

Many domain algorithms already exist and pass unit tests under `blood/tc-*`, but the audit found a large wiring gap between library code and what actually executes live in `blood/tc-desktop/`:

| Severity | Area | Verified Bug / Wiring Gap | Exact Location |
|---|---|---|---|
| **Critical** | Audio | `pan_mono_to_stereo_into` treats `gain_in <= 0.0` as `1.0` — dragging Volume to `0%` blasts audio at `100%`. | `blood/tc-audio/lib.blood:124-126` |
| **Critical** | Audio / STT | `MicGateState.update` returns `false` when `mode == .Off`, and `run_mic_worker` gates `utt_buf` / `transcribe_remote` on that boolean — setting TTS Mic Gate to `Off` disables Whisper STT, subtitles, and voice commands entirely. | `blood/tc-stt/lib.blood:41-44`, `blood/tc-desktop/runtime.blood:435-450` |
| **Critical** | Chat / Queue | `ingest_ev` calls `session.handle_event` (sanitizing and enqueuing into `s.session.queue`), discards the result, and sends raw `"${user} says ${txt}"` directly to `.Speak`. Nothing ever dequeues `s.session.queue`. Sanitization, blocked words, Zalgo/ASCII/URL/emote stripping, coalescing, priority ordering, 30s TTL, and 1.3x catchup do not run live. | `blood/tc-desktop/state.blood:1096-1127` |
| **Critical** | Security / Overlays | Overlay auth cookie sets `Path=/overlay/`, so browser `fetch('/api/overlay/feed')` and `/api/overlay/subtitle` omit the cookie and get `403 Forbidden`. Meanwhile `/api/*` control endpoints have zero auth and zero `Origin` checks. | `blood/tc-ws/lib.blood:25`, `blood/tc-ws/server_live.blood:98-116` |
| **High** | Security / Config | `twitch_oauth`, `platforms[*].oauth_token`, and `obs_password` are rendered unmasked and saved in plaintext JSON to `blood-config.json`, `.bak.1..5`, and backup ZIPs. `save_persisted_config_to` writes `.tmp` then overwrites target directly (non-atomic). Only voice pick and plugin approve auto-save. | `blood/tc-desktop/persistence.blood:88-99,186-193` |
| **High** | STT | `transcribe_remote()` blocks `run_mic_worker` synchronously (freezing mic reads, VU meter, and TTS ducking). Linear RMS threshold (`0.01..0.30`) mismatches the dBFS meter (`-54..0 dB`). Hardcoded `0.25` duck level. No pre-roll buffer, no hallucination filter, no `503` retry. Mic-gate pause hops through 33ms UI ticks and drops 120–320ms on resume. | `blood/tc-desktop/runtime.blood:435-473`, `blood/tc-desktop/main.blood:919` |
| **High** | Platforms | `IncomingChat` drops `EventKind`, `amount`, `currency`, and `emote_spans` — Dashboard Session Totals (`Bits`/`Diamonds`/`USD`/`Sub`/`Follow`) stay `0` and emotes never strip. | `blood/tc-desktop/main.blood:789-871`, `blood/tc-desktop/state.blood:1250-1255` |
| **High** | TTS | Standby local ONNX never lazy-loads on mid-stream LAN drop (falls back to chime). `"Test Blend"` sends `"blend(...)"` as `voice_id` without a `blend` JSON struct. Only 31/54 Kokoro v1.0 speaker IDs mapped (`tc-sherpa/lib.blood:33-72`). | `blood/tc-desktop/runtime.blood:604-693`, `blood/tc-desktop/state.blood:2038-2055` |
| **High** | Translation | `"${user} says "` is prepended *before* lang-detect/translate (polluting detection & translating usernames). SQLite `update_event_translation_in_db` runs *before* `append_event_to_db` (`0` rows updated). | `blood/tc-desktop/state.blood:1111`, `blood/tc-desktop/runtime.blood:727-761` |
| **High** | Bot / Clock | `ingest_ev` advances fake `s.now_ms += 1500` per message (defeating cooldowns). `match_and_run_command` runs twice and still speaks raw `!command`. | `blood/tc-desktop/state.blood:1025-1103`, `blood/tc-app/lib.blood:56` |
| **High** | `tc-kit` UI | `dropdown` hard-caps at 12 items with no `v.scroll` (89 LAN voices unreachable) and no click-outside close. `slider` click steps `+1` instead of seeking. `avatar` slices raw UTF-8 bytes `[0..2]` (traps on emoji/CJK). Quick Jump & Dashboard `Platforms` buttons don't switch to Settings or close modal. `PickTTSMode` leaves dropdown open. | `blood/tc-kit/widgets.blood:454-625`, `blood/tc-desktop/state.blood:1348-1406` |
| **Med** | Linux Audio | `pa_parse_sink_list` initializes `found_next = false` and never sets it `true` (always returns at most 1 device on Linux). | `blood/tc-audio/pulse.blood:316-352` |
| **Med** | Platforms / OBS | Zero auto-reconnect/backoff across all 4 platforms and OBS. `kick_live.blood:96` still uses `http.WsConn` instead of `tc_tls`. YT SuperChat hardcodes `1.0 USD`. TikTok ignores likes & never calls `TikTokGiftDedup`. OBS never checks `op=2` Identified, subscribes to bitmask `33` (missing `Inputs=8`), and ignores all `op=5` events. | `blood/tc-platforms/kick_live.blood:96`, `blood/tc-obs/live.blood:116-190` |
| **Med** | Plugins | `scanner.blood` looks for `id`/`runtime`/`entrypoint` instead of Go's `uuid`/`binaries`, hashing `plugin.json` instead of the binary. Zero plugin execution. | `blood/tc-pluginhost/scanner.blood:41-72` |
| **Med** | Dead Controls | `Auto Idle`, `Translation Priority/Round-Robin`, `OBS Likes Mode`, per-platform `Speak Emotes`/`Speak Platform`, `max_dup_words`/`coalesce_sec` sliders, global `Speak Names` (shadowed by per-platform defaults), and first-time viewer auto-pin. (`Spatial Viewer Panning` and `Room Ambience` are being **removed from core audio**; see `BD11`.) | `blood/tc-desktop/settings_view.blood`, `blood/tc-desktop/state.blood` |

## 4. Subsystem Requirements

### 4.1 Shell & `tc-kit` Obsidian Slate Widget Library
- Scrollable, searchable dropdowns (`v.scroll`, click-outside backdrop dismissal, Up/Down/Enter/Esc keyboard nav).
- True click-to-seek sliders, masked password fields, Enter-to-submit + clear (`X`) buttons on text inputs, disabled widget states, UTF-8 safe `avatar` initials, and `confirm_modal` for destructive actions.
- Clear descriptive form rows (`form_row` with title, helper subtitle, and right-aligned control) and tooltips/callout banners so every control explains what it does.
- Clickable multi-state header platform badges with tooltips, fuzzy `Ctrl+K` Settings Search, window geometry persistence, single-instance lock, Windows System Tray (`Keep in Tray`, `Start Minimized`), and OS-wide global hotkeys (`RegisterHotKey` for Panic Mute and Cycle TTS Mode).

### 4.2 Audio Playback & TTS Mic Ducking Gate
- Volume `0%` strictly outputs silence; master volume and duck gain apply smoothly without blasting or clipping.
- **TTS Mic Ducking Gate** (under **Audio & Spatial**) controls *only* how active TTS playback responds when the streamer speaks:
  - `Off`: do not modify TTS playback while speaking (never disables STT).
  - `Duck`: attenuate TTS playback to configurable `5–80%` (`default 20%`).
  - `Pause`: pause TTS playback immediately (direct atomic flag read by audio worker, zero 33ms UI-tick hop) and resume cleanly without eating buffered speech.
- Threshold slider in **dBFS (`-55..-10 dB`)** matching the live studio peak meter, plus configurable release hold (`100–2000 ms`).
- Fix Linux PulseAudio multi-device enumeration; preserve Windows `winmm` instant Panic/Skip/Clear flush parity (`win_flush()`).
- Core audio is **clean stereo playback only**: remove `Spatial Viewer Panning` and `Room Ambience` from `Audio & Devices` (3D spatial audio/HRTF may be built later as a plugin; see `BD11`).

### 4.3 Speech Recognition (Whisper STT) & Live Subtitles
- Dedicated `SttEndpointConfig` completely independent of `MicGateConfig.mode`.
- Separate user-facing toggles for **Whisper Speech Recognition**, **Live Subtitles (OBS CC)**, and **Bot Voice Commands**.
- Dedicated async `run_stt_worker` fed by a bounded utterance channel so HTTP calls never freeze mic capture, VU metering, or TTS ducking.
- 300ms pre-roll ring buffer (no clipped initial syllables), max-utterance auto-flush, hallucination filtering (Go `pkg/stt/filter.go` parity), `X-TownCrier-STT-Model`/`Spoken-Langs`/`STT-Prompt-B64`/bearer headers, HTTP `503` cold-load wait+retry, live latency readout, recent transcript history, and CLI `--smoke-stt`.
- **Local Offline STT (Non-Negotiable)**:
  - `Silero VAD` (`silero_vad.onnx`) + `Whisper ONNX` INT8 CPU fallback via `blood/tc-sherpa/` (`sherpa-onnx-c-api` `dlopen`).
  - Local `towncrier-whisper` subprocess engine speaking Go's exact `TCWS` (`0x54435753`) / `TCW2` (`0x54435732`) binary stdio protocol (`pkg/stt/whisper_cpp.go`) for Vulkan dGPU / iGPU / CPU GGML Whisper (`whisper_tiny`, `whisper_base`, `whisper_small`, `whisper_turbo`).
  - Vulkan GPU adapter picker, CPU thread cap, SHA-256 verified model downloader/manager, and automatic `LAN ↔ Local` STT failover.

### 4.4 Chat Pipeline, Speech Queue, Known Bots & Auto-Idle
- Single live pipeline: `Platform Event` → `KnownBots / Mention / Copypasta / Bot Command` → `SpeechRouter` → `SpeechQueue` → `TTS Worker` → `Audio Worker`.
- Full `tc_chat.Event` metadata (`kind`, `amount`, `currency`, `emote_spans`, roles) preserved end-to-end.
- Real wall-clock monotonic timestamps (`std.sys.Clock.now()`) driving D30 30s staleness TTL, 1.3x fast catchup, command cooldowns, bot timers, and SQLite logs.
- True D42 tri-state inheritance (Global Rule vs Override On / Override Off per platform).
- 19+ alert templates (`sub`, `resub`, `gift_sub`, `cheer`, `raid`, `redemption`, `super_chat`, `gift`, `follow`, etc.), platform-scoped 113-entry known-bot list with allow-overrides, and real Windows `GetLastInputInfo` OS idle detection for `Auto Idle`.

### 4.5 Neural TTS, Voice Picker, Voice Blender & Failover
- Wire `tc_remote.CircuitBreaker`, bearer auth, HTTP `503` cold-load retry, and `/v1/models/ensure`.
- Lazy mid-stream `LAN → Local sherpa-onnx` failover with honest DirectML vs CPU reporting.
- Full 54 Kokoro v1.0 speaker IDs mapped in `tc-sherpa/lib.blood`.
- Prosodic clause chunking (`chunk_clauses`, `clean_espeak_stray_dots`) wired live.
- Real Voice Blender sending Go-compatible `blend` JSON payload (`SynthesizeRemoteReq.blend`), named saved custom blends, favorites, and searchable/filterable Voice Picker unlocking all 89 LAN voices.
- Local TTS model downloader/manager + multi-family local `sherpa-onnx` fallback (`Kokoro`, `Supertonic`, `Kitten`, `Piper`) so offline mode works completely standalone without the LAN GPU worker.

### 4.6 Translation Service
- Detect language and translate *clean sanitized message text* before prepending `"<user> says "`.
- Fix SQLite ordering so translated text persists reliably.
- Wire 2-tier `TranslationCache` (L1 RAM LRU + L2 frequency-gated disk JSON).
- Support direct Ollama, DeepL, Google, and LibreTranslate providers alongside LAN worker with working `Priority` / `Round-Robin` routing and Keyring-backed API keys.

### 4.7 Live Streaming Platforms & Auth
- Exponential backoff auto-reconnect (`1s → 30s`) and stream-wait polling across all 4 platforms.
- RFC 6455 WebSocket-over-`tc_tls` so TLS 1.2/1.3 endpoints (**Kick Pusher**, **Twitch EventSub**) work on both Linux OpenSSL 3 and Windows Schannel.
- Twitch OAuth Device Code browser login + EventSub WebSocket (follows, subs, cheers, raids, Channel Points redemptions) + IRC `emotes=` parsing + Helix outbound/moderation actions.
- YouTube real SuperChat `amount`/`currency`, SuperSticker, memberships, and emoji spans.
- TikTok `TikTokGiftDedup` + `"like"` events + Likes Ticker/Feed overlay integration.
- Dedicated per-platform Settings sub-pages (Read Rules, Alert Templates, Voice/Speed/Pitch override) and inline Dashboard/Logs outbound chat + moderation menu.

### 4.8 Bot Automation Studio & OBS WebSocket v5
Full Go `main` parity is non-negotiable across Bot Studio, Streamer.bot compatibility, and OBS v5:
- **All 8 Trigger Classes**: Chat Commands (`prefix`/`exact`/`regex`, aliases, roles, permission groups, `ConsumeTTS`), First Words, Platform Events (min/max thresholds, reward/item filters), Voice Commands (`phonetic`/`contains`/`exact`/`regex`, choice-groups, wake-word arming window), Interval Timers (live-only, min chat lines, initial delay, global min-gap pacing), OBS Events, Plugin Triggers, and Manual/API.
- **Execution Queues & Cooldowns**: Blocking (FIFO) & concurrent execution queues off the UI thread, bounded pending depth, pause/resume/clear on Panic Mute, and dual global + per-user cooldowns on the real clock.
- **All 31 Sub-Action Kinds** (matching `internal/bot/subactions.go`): `speak_tts`, `play_sound`, `send_chat`, `moderate`, `redemption_status`, `platform_action`, `set_var` (5 scopes + typed/list/regex/JSON), `inc_var`, nested `if_else`, `while`, `foreach`, `repeat`, `break`, `delay`, `http_request` (any method/headers/JSON var capture), `run_action`, `overlay_broadcast`, `overlay_visibility`, 19 `obs` ops, `voice_subtitles`, `plugin_action` (incl. C# sidecar), `streamerbot_action`, `comment`, `file_io`, `bot_control`, `random_group`, `deck_visual`, `quote`, `input_dialog`, `run_program`, and `notification`.
- **Full Template & Math Engine**: `%var%`, `~global~`, `%global.k%`/`%session.k%`/`%action.k%`/`%user.k%`, list accessors, `%random()%`, `%pick()%`, `%date%`/`%time%`, `%obs.*%`, 40+ event args, and inline `$math(...)$` evaluator across all sub-action kinds.
- **Dedicated 8-Table `bot_state.db`**: `global_vars`, `session_vars`, `bot_meta`, `user_vars`, `user_groups`, `bot_groups`, `bot_quotes`, and `reward_user_counters`.
- **Complete Streamer.bot Compatibility**:
  - Real `.sb` / `SBAE` / `SBE1` / `NS4E` Base64+Gzip importer with preview dialog.
  - Inbound `@streamerbot/client`-compatible WebSocket server (`/sb-ws` + dedicated port + SHA-256 auth) and outbound Streamer.bot WS bridge (auto-reconnect + `DoAction`).
  - Full **C# Roslyn Sidecar** integration (`run_csharp_script`, `run_csharp_method`, `compile_csharp_script` over the Native `TCRP` `proto/plugin/v1` plugin host + script editor UI).
- **OBS WebSocket v5**: `op=2` verification, `eventSubscriptions=2047`, full `op=5` event parsing, auto-reconnect, live recording/streaming/scene/input sync, and bidirectional **OBS Mic-Mute Sync** (fail-open + manual override).

### 4.9 Event Log, Viewers & Persistence/Security
- `blood/tc-secrets/`: OS Credential Manager (`CredWriteW`/`CredReadW`/`CredDeleteW` via `advapi32` on Windows, Secret Service/env/memory fallback on Linux).
- Crash-atomic config writes (`write .tmp` + `rename`) + debounced auto-save on edits; restore `blend_a`/`blend_b`/`selected_sink_idx`/`selected_mic_idx` cleanly in `live_init`.
- Persistent `bsqlite` connection on a dedicated DB worker, indexed `event_logs`, real `stream_sessions`, formatted wall-clock timestamps, and trigram search pagination (`tc-eventlog/v4.blood`).
- Platform-scoped Viewers (`platform:user`) with speed override, spoken nickname, Always Allow, Delete (confirmed), multi-account linking, and virtualized `ui.VList`.

### 4.10 OBS Browser Overlays, Control API & Plugin Host
- Cookie auth fixed to `Path=/`, constant-time bearer/query token auth + strict `Origin`/`Sec-Fetch-Site` checks on `/api/*`.
- Real-time SSE push (`/api/overlay/stream`, `/api/overlay/subtitles/stream`), `/overlay/tts`, Unified Canvas, and style/CSS controls.
- Wire `/ws` Protobuf+JSON (`tc_ws.dispatch_control_proto`) and match Go's `ExternalActionCatalog` (`/api/actions`, `/api/bot/run`) for Stream Deck & PoundControl.
- Fix `tc-pluginhost/scanner.blood` to parse Go's `plugin.json` (`uuid`/`binaries`), hash real binaries, and host **both** **Native Subprocess (`TCRP`)** plugins (`127.0.0.1:0` loopback TCP + 12-byte `TCRP` preamble + bearer token + `proto/plugin/v1`) **and** sandboxed **local `.wasm` plugins** (`_initialize`, `tc_abi_version`, `tc_dispatch` ABI matching Go `internal/pluginhost/wasm_provider.go`, hosted via an embedded C WASM runtime bridge such as `wasmtime`/`wasm3`) with declarative `ui.proto` tabs rendered via `tc_kit`. Both runtimes are **mandatory** (powers native plugins such as CrowdDJ / `native-echo`, the Streamer.bot C# Roslyn Sidecar, and existing `.wasm` plugins in the wild).

## 5. Design Decisions

- **BD1 — Decoupled Mic Gate vs STT**: TTS ducking (`MicGateConfig`) and speech recognition (`SttEndpointConfig`) are independent state machines sharing the same 16 kHz mic tap. `MicGateConfig.mode == .Off` never suppresses STT.
- **BD2 — Native Desktop Only, Hardened External API**: Keep the desktop GUI 100% Blood-native; expose local HTTP/SSE/WS strictly for OBS browser overlays and Stream Deck / PoundControl with `Path=/` cookies, token auth, and Origin validation.
- **BD3 — Single Live Speech Pipeline**: Eliminate ad-hoc `.Speak` shortcuts in `ingest_ev`. All chat/event speech flows through `SpeechRouter` → `SpeechQueue` → `TTS Worker` → `Audio Worker`.
- **BD4 — OS Keyring + Atomic Auto-Save**: Introduce `blood/tc-secrets/` and crash-atomic `rename()` config writes with debounced auto-save so secrets never touch JSON/ZIPs and edits survive crashes.
- **BD5 — TLS 1.2+ via OS-Native `tc-tls`**: Extend `blood/tc-tls` (OpenSSL 3 on Linux, Schannel on Windows) with RFC 6455 WebSocket + HTTPS helpers rather than relying on Blood's TLS 1.3-only `pkg/tls`.
- **BD6 — Real Wall Clock Everywhere**: Replace synthetic `s.now_ms += 1500` with `std.sys.Clock.now()` so TTLs, cooldowns, timers, and timestamps behave accurately in live streams.
- **BD7 — Persistent Storage Worker**: Keep one `bsqlite` handle on a dedicated DB worker rather than opening/closing and re-running DDL on every event.
- **BD8 — Mandatory Dual Plugin Host (Native `TCRP` + Sandboxed `.wasm`)**: Align `scanner.blood` and IPC framing with Go's exact `proto/plugin/v1` + 12-byte `TCRP` contract (powers CrowdDJ and the Streamer.bot C# Roslyn Sidecar) **and** embed a C WASM runtime bridge (`wasmtime`/`wasm3`) supporting Go's `_initialize` / `tc_abi_version` / `tc_dispatch` ABI for existing `.wasm` plugins in the wild.
- **BD9 — Honest UI Contract**: Every control displays clear helper text describing its real effect; destructive actions require confirmation; no cosmetic/dead controls remain.
- **BD10 — Multi-OS Verification Gate**: Each phase must pass Linux `blood check && blood test`, headless GPU `--screenshot` visual review, targeted `--smoke*` probes, and native Windows `TownCrier-blood.exe` build + user GUI sign-off before commit.
- **BD11 — No Core 3D Spatial Audio**: Drop `Spatial Viewer Panning`, `Room Ambience`, and KEMAR HRTF from the core Blood audio engine to keep playback lean and honest. Spatial audio may be implemented later as an external plugin.
- **BD12 — Local-First Offline STT Parity**: Local offline STT is mandatory: pair the `towncrier-whisper` Vulkan/GGML stdio helper (`TCWS`/`TCW2`) with `sherpa-onnx` (`Silero VAD` + `OfflineWhisper` ONNX CPU fallback), SHA-256 verified model downloads, and automatic `LAN ↔ Local` failover.

## 6. Verification & Definition of Done

- `cd blood && blood check && blood test` exits `0` with zero failures.
- New unit tests cover every bugfix and decoupled state machine (volume 0%, PA sink parser, UTF-8 avatar, Mic Gate `Off` + STT active, pre-roll & hallucination filter, `SpeechQueue` priority/TTL/catchup, translation order, cookie path & Origin check, `plugin.json` `uuid`/`binaries`).
- Headless GPU screenshots (`--screenshot`) visually verified for redesigned UI sections.
- Live smoke probes pass: `--smoke`, `--smoke-runtime`, `--smoke-twitch`, and new `--smoke-stt`.
- Native Windows `TownCrier-blood.exe` builds cleanly and is staged to `/mnt/c/Users/mrpou/Documents/Projects/Builds/TownCrier/rewrite_towncrier_blood/` for manual GUI verification.
- `git status -s` stays strictly inside `blood/` (zero Go files modified).

## 7. Scope Decisions

### Resolved Scope Decisions (2026-12-27)
| Decision | Outcome |
|---|---|
| **3D Spatial Audio / Room Ambience** | **Dropped from core** (`BD11`). Remove `Spatial Viewer Panning` and `Room Ambience` from `Audio & Devices`; may return later as a plugin. |
| **Local Offline STT (and Local TTS)** | **Non-negotiable** (`BD12`). Implement `Silero VAD` + `towncrier-whisper` (`TCWS`/`TCW2` Vulkan/CPU) + `sherpa-onnx` Whisper ONNX CPU fallback + SHA-256 model downloader + multi-family local TTS (`Kokoro`, `Supertonic`, `Kitten`, `Piper`) + automatic `LAN ↔ Local` failover. |
| **Bot Studio, Streamer.bot & C# Roslyn Sidecar** | **Full parity non-negotiable**. Implement all 8 trigger classes, all 31 sub-actions, execution queues, 8-table `bot_state.db`, full `%var%`/`$math()$` engine, `.sb`/`SBAE`/`SBE1`/`NS4E` import, `/sb-ws` server, outbound WS bridge, and C# Roslyn Sidecar over Native `TCRP`. |
| **Local `.wasm` sandboxed plugin runtime** | **Critical / Non-negotiable** (`BD8`). Existing `.wasm` plugins are already in the wild; embed a C WASM runtime bridge (`wasmtime` / `wasm3`) matching Go's `_initialize` / `tc_abi_version` / `tc_dispatch` ABI alongside mandatory Native `TCRP`. |
