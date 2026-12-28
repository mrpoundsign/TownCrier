# Tasks: TownCrier Blood Rewrite — Implementation Blueprint

> **Agent Guide**: Read [prd.md](prd.md) first for goals, non-negotiable constraints, and design decisions (`BD1`–`BD10`). Execute **one phase at a time** strictly inside `blood/` (never edit Go files). Before committing GUI changes, build and stage native Windows `TownCrier-blood.exe` and wait for user GUI testing (`AGENTS.md` Rule #5).

---

## Phase 1 — Core Hotfixes, Secrets/Persistence, `tc-kit` Overhaul & Decoupled Mic Gate / Async STT

*Goal: Eliminate the worst audio/security/UI bugs, make `tc-kit` genuinely pleasant to use, and cleanly separate TTS Mic Ducking Gate from an async Whisper STT pipeline.*

### P1.1 — Critical Audio, PulseAudio & Navigation Hotfixes
- [ ] **Fix Volume 0% blasting 100%** in `blood/tc-audio/lib.blood` (`pan_mono_to_stereo_into`, lines 124–126): clamp `gain_in` to `[0.0, 2.0]` instead of mapping `gain_in <= 0.0` to `1.0`. Add unit test asserting `gain_in == 0.0` outputs all zeros.
- [ ] **Fix Linux PulseAudio 1-device cap** in `blood/tc-audio/pulse.blood` (`pa_parse_sink_list`, lines 316–352): properly advance past each sink/source proplist terminator (`'N'`) and fixed tail fields to parse all entries (`found_next = true` when another `'L'` entry follows), with a multi-sink byte-fixture unit test.
- [ ] **Fix UTF-8 byte-slice panic** in `blood/tc-kit/widgets.blood` (`avatar`, around line 623): extract up to 2 Unicode scalar chars safely instead of slicing raw byte range `name[0..2]`. Add test with emoji/CJK usernames.
- [ ] **Fix navigation & dropdown close bugs** in `blood/tc-desktop/state.blood` (lines 1348–1406) and `blood/tc-desktop/modals.blood`:
  - `.SelectSettings(ss)` must also set `s.active_tab = .Settings` and `s.show_quick_jump = false`.
  - `.SelectTab(t)` must also set `s.show_quick_jump = false`.
  - `.PickTTSMode(i)` must set `s.open_tts_mode_dd = false`.
  - Add regression unit test verifying Quick Jump buttons and Dashboard `Platforms` switch tab and close modal.
- [ ] **Fix Panic/Skip/Clear Windows flush parity & `.Speak` epoch tagging** in `blood/tc-desktop/main.blood` (lines 1054–1075) and `blood/tc-desktop/runtime.blood` (line 701):
  - Call `tc_sherpa.win_flush()` on REST `.PanicToggle`, `.SkipCurrent`, and `.ClearAudioQueue` on Windows.
  - Stamp `RuntimeCmd.Speak` with `epoch: u64` at enqueue time so rapid Panic → Clear Panic drops pre-panic queued speech inside `run_tts_worker`.
  - Immediately fire `panic_flag`/`win_flush()` when voice trigger `"panic_mute"` runs in the same UI frame.

### P1.2 — Atomic Auto-Save Config & OS Credential Manager (`blood/tc-secrets/`)
- [ ] **Create `blood/tc-secrets/`** (`package.blood`, `secrets_bridge.c`, `lib.blood`) and register it in `blood/workspace.blood`:
  - Windows: `advapi32` `CredWriteW` / `CredReadW` / `CredDeleteW` targeting `"TownCrier-Blood/<key>"`.
  - Linux: `dlopen("libsecret-1.so.0")` with clean in-memory/env fallback when running headless without a keyring daemon.
  - Expose `get_secret(key) -> Option<str>`, `set_secret(key, val) -> bool`, `delete_secret(key) -> bool`, plus unit tests using memory backend.
- [ ] **Move secrets out of JSON & ZIPs** in `blood/tc-desktop/persistence.blood` (`DesktopPersistedConfig`, `PersistedPlatform`), `state.blood`, and `runtime.blood`:
  - Stop persisting `twitch_oauth`, `platforms[*].oauth_token`, `obs_password`, and `remote_bearer_token` in `blood-config.json`, `.bak.1..5`, or `ExportBackupZip`.
  - Load/save those fields through `tc_secrets` (with one-time migration & scrub if legacy plaintext fields exist in an old `blood-config.json`).
- [ ] **Crash-atomic writes & debounced auto-save** in `blood/tc-desktop/persistence.blood` (lines 186–193) and `state.blood`:
  - Replace write-`.tmp`-then-overwrite with true atomic write + rename (add thin C `rename`/`MoveFileExW` helper if `std.sys.Fs` lacks atomic replace).
  - Add `config_dirty: bool` + `config_save_countdown: u64` (~15 ticks / 500ms debounce) in `Tick` so all settings and Bot Studio edits auto-save cleanly.
- [ ] **Restore persisted selections in `live_init`** (`blood/tc-desktop/state.blood:674-780` + `main.blood:673-715`):
  - Restore `blend_a`/`blend_b` indices (matching against `filtered_voices` or storing voice IDs directly instead of indices).
  - Sync `selected_sink_idx`/`selected_mic_idx` once `.AudioSinks`/`.MicSources` arrive so dropdowns show the real active device instead of index `0`.

### P1.3 — `tc-kit` Widget Toolkit Overhaul (`blood/tc-kit/widgets.blood`)
- [ ] **Upgrade `dropdown`**:
  - Remove the hard 12-item cap (`widgets.blood:595`) and wrap menu items inside `v.scroll` with bounded height (`max 260pt`) so all 89 LAN voices are reachable.
  - Add optional searchable `dropdown_search` variant with inline filter input.
  - Add click-outside invisible scrim/dismiss layer so clicking anywhere outside closes open dropdowns cleanly, plus Up/Down/Enter/Esc keyboard handling.
  - Ensure open dropdown menus escape parent `card` `clip_children: true` clipping.
- [ ] **Fix `slider` click-to-seek** (`widgets.blood:454-475`):
  - Compute click X ratio inside track rect on pointer down instead of calling `on_change(inc_val)`. Keep drag + Left/Right keyboard stepping.
- [ ] **Enhance `text_input` & form helpers**:
  - Add `masked: bool` password support (renders bullets `•` while preserving real string in state) and use it for Twitch OAuth, OBS Password, and bearer tokens.
  - Add `on_submit` (Enter key) and optional inline clear (`X`) button; wire Enter-to-submit on Quick Speak, Add Viewer, Add Blocked Word, Add Custom Bot, and modals.
  - Add `form_row(title, description, right_control)`, `helper_text(text)`, `callout_banner(kind, text)`, `confirm_modal(...)`, and `disabled: bool` visual/interaction gating on `btn`, `toggle`, `slider`, `dropdown`.
- [ ] **Fix `Esc` conflict with modals** (`main.blood:52` vs `widgets.blood:676`):
  - When any modal is open (`editing_viewer_idx.is_some() || show_new_action_modal || show_quick_jump || show_about || show_template_help || confirm_open`), `Esc` closes the top modal instead of toggling Panic Mute.

### P1.4 — Decouple TTS Mic Ducking Gate from Whisper STT
- [ ] **Split state machines** in `blood/tc-stt/lib.blood`:
  - Keep `MicGateConfig` / `MicGateState` dedicated solely to **TTS ducking/pausing**:
    - `mode: VadMode` (`.Off`, `.Duck`, `.Pause`)
    - `threshold_db: f32 = -36.0` (matches live dBFS meter directly; replace linear RMS threshold)
    - `release_ms: i64 = 400`
    - `duck_level: f32 = 0.20` (`0.05..0.80`)
  - Add independent `SttEndpointConfig` / `SttEndpointState`:
    - `enabled: bool = false` (or `true` when mic enabled & user wants STT)
    - `subtitles_enabled: bool = true`
    - `voice_commands_enabled: bool = true`
    - `threshold_db: f32 = -38.0`
    - `phrase_pause_ms: i64 = 450`
    - `preroll_ms: i64 = 300`
    - `max_utterance_ms: i64 = 12000`
  - Ensure `MicGateConfig.mode == .Off` **never** suppresses `SttEndpointState.update(...)`! Add unit test specifically proving `.Off` keeps STT utterance capture active while returning `duck = 1.0` and `pause = false`.
- [ ] **Direct audio-worker pause flag & clean resume** in `blood/tc-desktop/main.blood` & `blood/tc-desktop/runtime.blood`:
  - Pass `vad_pause_flag` directly into `run_audio_worker` alongside `manual_paused_flag` (no 33ms UI-tick hop at `main.blood:919`).
  - Rewind `offset` back by the buffered chunk duration (or sentence start) when resuming from Mic-Gate pause so resuming does not eat 120–320ms of speech.
  - Wire live `duck_level` atomic (`vad_duck_bits`) instead of hardcoded `0.25`.

### P1.5 — Dedicated Async Whisper STT Worker, Pre-Roll, Hallucination Filter & 503 Retry
- [ ] **Add pre-roll ring buffer & max-utterance auto-flush** in `blood/tc-stt/lib.blood` (or `endpoint.blood`):
  - 300ms circular `f32` ring buffer (`4800` samples @ 16 kHz) prepended when speech onset triggers.
  - Auto-flush utterance once length hits `max_utterance_ms` instead of silently discarding audio past 10s.
- [ ] **Add hallucination filter** (`clean_transcript` in `blood/tc-stt/filter.blood`, matching Go `pkg/stt/filter.go`):
  - Strip bracketed/parenthesized/asterisk stage tags (`[BLANK_AUDIO]`, `(laughing)`, `*sigh*`, `♪`), filter common silence hallucinations, and collapse degenerate repetition loops. Add thorough unit tests.
- [ ] **Upgrade `tc-remote` STT client** (`blood/tc-remote/lib.blood:296-309`):
  - Add optional `model`, `spoken_langs`, `prompt_b64`, and `bearer_token` headers (`X-TownCrier-STT-Model`, `X-TownCrier-Spoken-Langs`, `X-TownCrier-STT-Prompt-B64`).
  - Add HTTP `503` cold-load wait/retry handling with status callback (`"Warming up Whisper on LAN GPU..."`).
- [ ] **Spawn dedicated `run_stt_worker`** in `blood/tc-desktop/runtime.blood` + `main.blood`:
  - `run_mic_worker` pushes finished `SttUtterance { samples, sample_rate, captured_at_ms }` onto a bounded `Channel<SttUtterance>` (non-blocking `try_send`) so mic reads, dBFS meter, and TTS ducking NEVER stall during Whisper HTTP requests.
  - `run_stt_worker` runs `transcribe_remote` → `clean_transcript` → emits `.SttStatus` (`speaking`/`transcribing`/`ready + latency ms`/error), `.SubtitleUpdate` (only if `subtitles_enabled`), and `.VoiceTranscript` (only if `voice_commands_enabled`).
- [ ] **Add `--smoke-stt` CLI mode** in `blood/tc-desktop/main.blood`: sends a short test WAV/buffer (or synthesized TTS phrase) to `/v1/stt/transcribe` and prints transcript + latency + `EXIT=0`.

### P1.6 — Audio & Speech/Subtitles UI Clarity Redesign + Phase 1 Gate
- [ ] **Audio & Devices** (rename sidebar section `"Audio & Spatial"` → `"Audio & Devices"` in `blood/tc-desktop/{state,settings_view}.blood`):
  - **Remove core 3D Spatial Audio controls**: drop `Spatial Viewer Panning` toggle and `Room Ambience` slider (and unused live `spatial_enabled`/`spatial_ambience` knobs; keep clean stereo playback per `BD11`).
  - **Microphone Input** card: shared mic selector, refresh, mute toggle, live dBFS peak LED meter + `-XX dB` readout, active consumer pills (`TTS Ducking Gate`, `Whisper STT`, `Live Subtitles`, `Voice Commands`).
  - **TTS Mic Ducking Gate** card with explicit helper copy (*"Controls only what happens to TTS playback while you talk. Does not turn off speech recognition."*): `Off (No Ducking)` / `Duck TTS` / `Pause TTS`, **Ducked TTS Volume** slider (`5–80%`), **Gate Threshold** slider (`-55..-10 dB` matching meter), **Release Hold** slider (`100–2000 ms`), and cross-link to Speech & Subtitles.
- [ ] **Speech & Subtitles** (`blood/tc-desktop/settings_view.blood`):
  - Independent toggles with helper descriptions for **Whisper Speech Recognition**, **Live Subtitles (OBS CC)**, and **Bot Voice Commands**.
  - Phrase pause selector (`300 / 450 / 650 / 900 ms`), spoken language selector, custom vocabulary terms input, live STT status dot + decode latency ms, and recent transcript history list (last 10 items).
- [ ] **Mask secret fields** on Platforms (`twitch_oauth`) and Bot → OBS (`obs_password`) and add Remote Bearer Token masked input.
- [ ] **Phase 1 Verification Gate**:
  - `cd blood && blood check && blood test` (0 failures).
  - Run `--screenshot` and inspect `audio`, `stt`, `tts`, `platforms`, `dashboard` PNGs with `read_file`.
  - Run `--smoke`, `--smoke-runtime`, `--smoke-stt`, `--smoke-twitch steven_poole68`.
  - Build & stage Windows `TownCrier-blood.exe` and wait for user GUI test before committing.

---

## Phase 2 — Live Chat Pipeline, Real Speech Queue, TTS/STT Local Parity & Translation

*Goal: Stop bypassing `tc-chat`, `tc-queue`, `tc-tts`, and `tc-translate` live; make Dashboard totals, sanitization, queueing, local offline TTS & STT (`Silero VAD` + `towncrier-whisper` + `sherpa-onnx`), Voice Blender, Auto-Idle, and translation work for real.*

### P2.1 — Full Platform Events & Single Live `SpeechRouter` + `SpeechQueue` Pipeline
- [ ] Carry full `tc_chat.Event` (`kind`, `amount`, `currency`, `emote_spans`, `roles`, `user_id`, `is_bot_signal`) inside `BackendEvent.IncomingChat` (`blood/tc-desktop/{runtime,main,state}.blood`).
- [ ] Replace synthetic `s.now_ms += 1500` (`state.blood:1025`) with real clock `now_ms = (std.sys.Clock.now() / 1_000_000u64).to_i64()`.
- [ ] Route every accepted event through `tc_chat.SpeechRouter.route(...)` and pass the **sanitized** text/voice/speed into `s.session.queue` (removing the raw `txt` bypass at `state.blood:1105-1112`).
- [ ] Drive TTS dispatch from `s.session.queue.dequeue_next(now_ms)` + `effective_speed(now_ms)` so priority-0 paid events jump chat, D30 30s staleness TTL drops stale chat, 1.3x fast catchup engages past depth 5, and Dashboard `Queue: N pending` / `NEXT UP` drain accurately.
- [ ] Fix double bot-command execution (`state.blood:1046` vs `tc-app/lib.blood:56`) and suppress speaking raw `!command` text when a command matches.
- [ ] Fix D42 tri-state inheritance (Global vs Override On / Override Off per platform) and wire `max_dup_words`, `coalesce_sec`, `filter_zalgo`, `filter_ascii_art`, `deduplicate_emotes`, `speak_emotes`, and `speak_platform_name` end-to-end.
- [ ] Fix first-time viewer auto-pin (`state.blood:1084`): store `voice_id = ""` until the user explicitly sets a viewer override.

### P2.2 — Alert Templates, 113-Entry Known Bots & Windows Auto-Idle
- [ ] Port Go's 19+ alert templates (`sub`, `resub`, `gift_sub`, `cheer`, `raid`, `redemption`, `super_chat`, `super_sticker`, `gift`, `follow`, `watch_streak`, `charity_donation`, `announcement`) into `blood/tc-chat/router.blood` with `{var}` interpolation.
- [ ] Expand `tc-core-utils` embedded known-bot matcher from 14 flat names to Go's platform-scoped 113 entries (`pkg/bots/known_bots.json`) + `allow_overrides` & `ignore_broadcaster` UI.
- [ ] Add `tc_win_idle_ms()` (`GetLastInputInfo` in C bridge) and wire real `TTSMode.AutoIdle` timeout slider + active/idle countdown status pill on Dashboard.

### P2.3 — TTS Failover, Circuit Breaker, Clause Chunker & Full Kokoro SID Map
- [ ] Wire `tc_remote.CircuitBreaker`, bearer token auth, HTTP `503` cold-load retry, and `/v1/models/ensure` into `blood/tc-remote/lib.blood` and `runtime.blood`.
- [ ] Fix mid-stream failover (`runtime.blood:604-693`): lazily call `tc_sherpa.try_init_local()` when LAN fails and unload/reclaim once LAN recovers; report real backend (`DirectML` vs `CPU`) instead of hardcoded `"(CPU)"`.
- [ ] Map all 54 Kokoro v1.0 voices in `blood/tc-sherpa/lib.blood:33-72` (adding `hf_*`, `hm_*`, `if_*`, `im_*`, `jf_*`, `jm_*`, `pf_*`, `pm_*`, `zf_*`, `zm_*`, `em_santa`).
- [ ] Wire `tc_tts.chunk_clauses` + `clean_espeak_stray_dots` into `run_tts_worker`.

### P2.4 — Real Voice Blender, Saved Blends, Searchable Voice Picker & Multi-Family Local TTS
- [ ] Update `SynthesizeRemoteReq` in `blood/tc-remote/lib.blood` to send Go's `blend` JSON struct for transient blend previews & saved blends; persist named custom blends & voice favorites in `blood-config.json`.
- [ ] Upgrade `Settings → TTS & Voice Blender` using `tc_kit.dropdown_search` so all 89 LAN voices are searchable, filterable by family/gender, and assignable cleanly as default or saved blend.
- [ ] Add multi-family local `sherpa-onnx` loading (`Supertonic`, `Kitten`, `Piper`, alongside `Kokoro`) in `blood/tc-sherpa/sherpa_bridge.c` + SHA-256 verified local TTS model downloader/manager UI so offline TTS works standalone.

### P2.5 — Fix Translation Pipeline, Direct Providers & 2-Tier Cache
- [ ] Detect language and translate sanitized message text *before* prepending `"${user} says "`.
- [ ] Fix SQLite ordering in `blood/tc-desktop/runtime.blood:727-761`: insert row before updating `spoken_text`, or pass `translated_text` directly into `append_event_to_db`.
- [ ] Wire `tc_translate.TranslationCache` (L1 LRU + L2 frequency-gated disk JSON).
- [ ] Wire direct `Ollama`, `DeepL`, `Google`, and `LibreTranslate` providers with working `Priority` / `Round-Robin` routing and `tc-secrets` API keys.

### P2.6 — Local Offline STT (`Silero VAD`, `towncrier-whisper`, `sherpa-onnx` Fallback & Failover)
- [ ] Extend `blood/tc-sherpa/sherpa_bridge.c` + `blood/tc-sherpa/lib.blood` to wrap `SherpaOnnxVoiceActivityDetector` (**Silero VAD**) and `OfflineWhisper` ONNX INT8 CPU engine (`sherpa-onnx-c-api` `dlopen`).
- [ ] Implement `blood/tc-stt/whisper_cpp.blood` speaking Go's exact `TCWS` (`0x54435753`) / `TCW2` (`0x54435732`) binary stdio protocol (`pkg/stt/whisper_cpp.go`) to spawn `towncrier-whisper.exe` (Vulkan dGPU / iGPU / CPU GGML Whisper).
- [ ] Add Vulkan GPU adapter enumeration, CPU thread cap selector, and SHA-256 verified STT model downloader/manager (`silero_vad.onnx`, `whisper_tiny`, `whisper_base`, `whisper_small`, `whisper_turbo` GGML & ONNX).
- [ ] Wire automatic `LAN ↔ Local` STT failover (prefer LAN when healthy, fall back cleanly to `towncrier-whisper` / `sherpa-onnx` CPU when offline) and add UI compute-device / model-download controls under `Speech & Subtitles`; add Phase 2 tests and pass full Linux/Windows gate.

---

## Phase 3 — Platforms (Auto-Reconnect, Kick `tc_tls` WS, Twitch EventSub/OAuth) & OBS v5 Sync

*Goal: Rock-solid live platform ingestion with TLS 1.2/1.3, EventSub/OAuth, auto-reconnect, per-platform settings, moderation, and real OBS v5 bidirectional sync.*

### P3.1 — Auto-Reconnect Supervisor & RFC 6455 WebSocket over `tc_tls`
- [ ] Add reusable exponential backoff supervisor (`1s → 30s`, instant cancel on disconnect/quit) shared by Twitch, YouTube, Kick, TikTok, and OBS.
- [ ] Add RFC 6455 WebSocket client framing (handshake, masking, ping/pong, close, fragmented frames) directly over `tc_tls.TlsStream` so TLS 1.2 endpoints work on both Linux OpenSSL 3 and Windows Schannel.

### P3.2 — Kick, YouTube & TikTok Live Parity
- [ ] Migrate `blood/tc-platforms/kick_live.blood:96` off `http.WsConn` onto `tc_tls` WebSocket; preserve `emote_spans` and parse raids/subs cleanly.
- [ ] Fix `blood/tc-platforms/youtube_live.blood` to parse real SuperChat `amount` + `currency` (remove hardcoded `1.0 USD`), SuperStickers, memberships, and custom emoji spans.
- [ ] Wire `TikTokGiftDedup` + `"like"` event parsing into `blood/tc-platforms/tiktok_live.blood` and sync `likes_mode_idx` (`Off / Ticker / Feed`) to `LiveServerState`.

### P3.3 — Twitch EventSub WebSocket & OAuth Device Code
- [ ] Implement Twitch OAuth Device Code browser login storing tokens in `tc-secrets` (dual broadcaster + bot accounts optional).
- [ ] Implement Twitch EventSub WebSocket (`wss://eventsub.wss.twitch.tv/ws` over `tc_tls`): follows, subs, resubs, giftsubs, cheers, raids, Channel Points redemptions, keepalive timeout, and `session_reconnect`.
- [ ] Parse IRC `emotes=` tag in `blood/tc-platforms/lib.blood` and add basic Helix outbound chat + moderation (delete/timeout/ban).

### P3.4 — Per-Platform Settings Pages, Header Badges & Outbound Chat / Moderation
- [ ] Make header platform tiles clickable multi-state status indicators (green/amber/red/gray) with hover tooltips, jumping straight to `Settings → Platforms → <Platform>`.
- [ ] Split Settings Platforms card into 4 dedicated platform sub-pages with D42 tri-state inheritance, Read Rules (All/Prefix/Role/Paid), Alert Templates + min thresholds, and per-platform Voice/Speed/Pitch override.
- [ ] Add inline multi-platform **Send Chat** bar and click-username **Moderation Menu** (Delete/Timeout/Ban/Add Bot/Assign Voice) in Dashboard & Logs.

### P3.5 — OBS WebSocket v5 Handshake, Events & Bidirectional Mic-Mute Sync
- [ ] Fix `blood/tc-obs/live.blood`: wait for and verify `op=2` Identified before reporting connected; change `eventSubscriptions` from `33` to `2047` (`Inputs=8` included).
- [ ] Parse `op=5` events (`CurrentProgramSceneChanged`, `StreamStateChanged`, `RecordStateChanged`, `InputMuteStateChanged`, `InputNameChanged`, `InputRemoved`) and sync live OBS state to UI (replacing optimistic booleans and hardcoded `"TownCrier TTS"` / `"Mic/Aux"` names).
- [ ] Wire `MuteSyncState` live into the mic & subtitles pipeline (fail-open on OBS disconnect, temporary manual override indicator in header `Mic` button) + auto-reconnect; pass Phase 3 Linux/Windows gate.

---

## Phase 4 — Dual Plugin Host (Native `TCRP` + `.wasm`), Full Bot Studio + Streamer.bot/C# Sidecar, Logs/Viewers, Overlays & Desktop Shell

*Goal: Mandatory dual plugin hosting (Native `TCRP` + sandboxed `.wasm` runtime), complete 31-sub-action Bot Studio & Streamer.bot compatibility, indexed SQLite history, secure Go-compatible overlays/control API, and Windows desktop shell polish.*

### P4.1 — Dual Plugin Host (Native Subprocess `TCRP` + Sandboxed `.wasm`) & `ui.proto` Tabs
- [ ] Fix `blood/tc-pluginhost/scanner.blood` to parse Go's `plugin.json` schema (`uuid`, `binaries.<os>/<arch>`, standalone `.wasm` + WASM bundles) and hash the actual compiled binary instead of `plugin.json`.
- [ ] Update `blood/tc-proto/plugin.blood` framing to Go's exact 12-byte preamble (`['T','C','R','P'][u16 major][u16 min_minor][u32 token_len][token]`) and loopback TCP `127.0.0.1:0` spawn contract (`--towncrier-plugin`).
- [ ] Embed a C WASM runtime bridge (`wasmtime` / `wasm3`) hosting standalone `.wasm` and bundled WASM plugins with Go's exact `_initialize` / `tc_abi_version` / `tc_dispatch` ABI, memory/timeout sandboxing, and host RPC imports (`internal/pluginhost/wasm_provider.go` parity).
- [ ] Implement shared host RPCs across both Native `TCRP` and `.wasm` backends (TTS speak, chat send, moderate, bot vars get/set/list, SQLite KV `BLOB`/prefix list, emit trigger, run bot action, OBS proxy, outbound HTTP/WS proxy, secrets) and declarative `UIPatchBatch` plugin tab rendering in `tc_kit`.

### P4.2 — Complete Bot Automation Core (All 31 Sub-Actions, 8 Trigger Classes, Queues & 8-Table `bot_state.db`)
- [ ] Move Bot execution off the UI thread onto named Blocking (FIFO) & Concurrent execution queues (`internal/bot/queues.go` parity, bounded pending, pause/resume/clear on Panic Mute); wire dual global + per-user cooldowns on the real clock.
- [ ] Implement all **8 trigger classes**: Chat Commands (`prefix`/`exact`/`regex`, aliases, roles, permission groups, `ConsumeTTS`), First Words, Platform Events (min/max thresholds, reward/item filters), Voice Commands (`phonetic`/`contains`/`exact`/`regex`, choice-groups, wake-word arming window, pass `m.args`), Interval Timers (live-only, min chat lines, initial delay, global min-gap pacing), OBS Events, Plugin Triggers, and Manual/API.
- [ ] Implement all **31 sub-action kinds** matching `internal/bot/subactions.go`: `speak_tts`, `play_sound`, `send_chat`, `moderate`, `redemption_status`, `platform_action`, `set_var` (5 scopes + typed/list/regex/JSON), `inc_var`, nested `if_else`, `while`, `foreach`, `repeat`, `break`, `delay`, `http_request` (any method/headers/JSON var capture), `run_action`, `overlay_broadcast`, `overlay_visibility`, 19 `obs` ops, `voice_subtitles`, `plugin_action` (incl. C# sidecar), `streamerbot_action`, `comment`, `file_io`, `bot_control`, `random_group`, `deck_visual`, `quote`, `input_dialog`, `run_program`, and `notification` — with nested step editor & confirm-on-delete.
- [ ] Implement full template interpolation (`%var%`, `~global~`, `%global.k%`/`%session.k%`/`%action.k%`/`%user.k%`, list accessors, `%random(min,max)%`, `%pick()%`, `%date%`/`%time%`, `%obs.*%`, 40+ event args) and inline `$math(...)$` evaluator across *all* sub-action kinds.
- [ ] Create dedicated 8-table SQLite `bot_state.db` (`global_vars`, `session_vars`, `bot_meta`, `user_vars`, `user_groups`, `bot_groups`, `bot_quotes`, `reward_user_counters`).

### P4.3 — Full Streamer.bot Compatibility (`.sb` Import, `/sb-ws`, Outbound Bridge & C# Roslyn Sidecar)
- [ ] Replace `blood/tc-compat-streamerbot` decoder with real Streamer.bot Base64+Gzip (`SBAE`/`SBE1`/`NS4E`) camelCase JSON parser + import preview modal mapping actions, commands, triggers, timers, queues, sub-actions, and C# scripts (`99998`/`99999`).
- [ ] Implement inbound `@streamerbot/client`-compatible WebSocket server (`/sb-ws` + dedicated port + SHA-256 auth + live event streaming).
- [ ] Implement outbound WebSocket bridge to external Streamer.bot with auto-reconnect and remote `DoAction`.
- [ ] Wire full **C# Roslyn Sidecar** integration via `P4.1` Native `TCRP` host (`run_csharp_script`, `run_csharp_method`, `compile_csharp_script` matching `internal/bot/csharp_subaction.go`) plus C# script editor & compile-check UI under `Bot → Streamer.bot`.

### P4.4 — Logs & Viewers Full SQLite Parity
- [ ] Move SQLite access onto a persistent `bsqlite` connection in a dedicated DB worker (add indexes on `event_logs`, remove per-write open/close DDL overhead).
- [ ] Populate real `stream_sessions` rows (replacing hardcoded `session_id = 1`) and real formatted wall-clock timestamps (replacing `"saved"` and `"live"` stubs).
- [ ] Wire `tc-eventlog/v4.blood` trigram search + pagination across full DB; add configurable retention days + DB backup/restore.
- [ ] Upgrade Viewers: platform-scoped key (`platform:user`), speed override, spoken nickname, `Always Allow` flag, duplicate check, Delete (with `confirm_modal`), multi-account linking, and virtualized `ui.VList` rendering.

### P4.5 — Overlays & Control API Security, SSE & Go Compatibility
- [ ] Fix `build_overlay_cookie_header` (`blood/tc-ws/lib.blood:25`) to emit `Path=/` (resolving `/api/overlay/*` `403`).
- [ ] Enforce constant-time bearer/query token auth + strict `Origin`/`Sec-Fetch-Site` checks on all `/api/*` control endpoints.
- [ ] Add real-time SSE (`/api/overlay/stream`, `/api/overlay/subtitles/stream`), `/overlay/tts` (Now Speaking), Unified Canvas layout, and style/CSS editors.
- [ ] Wire `/ws` Protobuf+JSON (`tc_ws.dispatch_control_proto`) and align `GET /api/actions` + `POST /api/bot/run` with Go's `ExternalActionCatalog` for Stream Deck & PoundControl; expand Stream Deck export with runnable assets.

### P4.4 — Real Native Subprocess (`TCRP`) Plugin Host & `ui.proto` Tabs
- [ ] Fix `blood/tc-pluginhost/scanner.blood` to parse Go's `plugin.json` schema (`uuid`, `binaries.<os>/<arch>`) and hash the actual compiled binary instead of `plugin.json`.
- [ ] Update `blood/tc-proto/plugin.blood` framing to Go's exact 12-byte preamble (`['T','C','R','P'][u16 major][u16 min_minor][u32 token_len][token]`) and loopback TCP `127.0.0.1:0` spawn contract.
- [ ] Implement native subprocess host RPCs (TTS speak, chat send, bot vars, SQLite KV `BLOB`/prefix list, emit trigger, overlay route) and declarative `UIPatchBatch` plugin tab rendering in `tc_kit`.

### P4.6 — Windows Desktop Shell Polish & Final Lint Cleanup
- [ ] Windows System Tray (`Shell_NotifyIconW`: `Show`, `Panic Mute`, `Quit`, `Keep in Tray on Close`, `Start Minimized`).
- [ ] OS-wide Global Hotkeys (`RegisterHotKey` for configurable Panic Mute & Cycle TTS Mode).
- [ ] Window Geometry persistence (width, height, maximized), Single-Instance lock, and full fuzzy `Ctrl+K` Settings Search indexing every card/control.
- [ ] Clean up remaining `blood lint` warnings (`silent_catch` / `empty_catch_swallow`) across `blood/tc-*`, run full Linux + Windows verification and screenshot suite, and request final user sign-off.
