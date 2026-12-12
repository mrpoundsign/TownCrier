# Changelog

## [Unreleased]

### Added
- **Configurable Worker Ollama Prompts (`pkg/translate`, `internal/worker`, `cmd/towncrier-worker`)**: Added `OllamaPromptConfig`, `OllamaFewShotExample`, `LoadOllamaPromptConfig`, and `Options.OllamaPrompt` plus `--translate-prompt-file` (`TOWNCRIER_TRANSLATE_PROMPT_FILE` / `worker.Config.TranslatePromptFile`) so operators can override system prompts, few-shot turns, `temperature`, and `reasoning_effort` (with `{{target_name}}`/`{{target_lang}}`/`{{target_laugh}}` placeholders) without rebuilding the worker.
- **Worker GPU Sizing & Benchmark Guide (`cmd/towncrier-worker/README.md`, `cmd/towncrier-worker/docker-compose.yml`)**: Documented 8 GB / 10 GB / 12 GB VRAM budgets, Kokoro CUDA vs. CPU TTFA trade-offs, repeatable PCM TTFA, concurrent triple-load GPU + cold-worker validation, fair prompt/parser/blind-eval methodology, and NVML/Gemma 4 telemetry caveats; added `OLLAMA_KEEP_ALIVE=-1`, `OLLAMA_FLASH_ATTENTION=1`, `OLLAMA_KV_CACHE_TYPE=q8_0`, and `OLLAMA_CONTEXT_LENGTH=4096` defaults to the compose template.
- **Worker Research Archive (`cmd/towncrier-worker/research/`)**: Documented RTX 3080 10 GB and RTX 3080 Ti 12 GB v1 (`114`-case, incl. `gemma4:e4b` & `ministral-3:8b` `tts_clean`) and v2 (`300`-case real livestream chat across 13 languages × `s308`/`v2_balanced`, dual-parser audit, blind `0–3` semantic grading, and `10,000`-resample paired bootstrap significance testing in `multilingual-v2-eval-and-methodology.md`), plus live concurrent triple-load `gemma4:12b` validation (`11,174 / 12,288 MiB` peak VRAM, `730 MiB` free), anonymized 584-message chat audits, and follow-up ideas.

### Changed
- **Tournament-Winning Two-Line `LANG:` / `OUT:` Ollama Prompt & Per-Target `defaultOllamaFewShot` (`pkg/translate/ollama.go`)**: Upgraded the default auto-translate and force-translate Ollama prompts to the `S3_08_s206_zhiza_ptdr` tournament winner (`145.0` composite score across `114` cases, `0` `/no_think`/parrot/raw-laugh leaks) with per-target `defaultOllamaFewShot` sets (`en`, `es`, `fr`), `temperature: 0`, `"reasoning_effort": "none"`, language-label punctuation skipping (`Korean*`), katakana modifier preservation, explicit `/no_think` suppression, `{{target_laugh}}` substitution, and a parser safety guard that treats `LANG: <target>` / `LANG: none` as skipped.

### Fixed
- **`wazero` Concurrent Runtime Initialization Race & `DATA RACE` Output Visibility (`internal/pluginhost`, `build.sh`)**: Primed the initial `wazero` runtime once via `primeWazeroOnce` (`sync.Once`) in `wasmBackend.instantiateWithMemory` to prevent an upstream unsynchronized `internal/version.GetWazeroVersion` write race during concurrent WASM plugin startup/parallel tests, and updated `build.sh`'s `run_test_quiet` JSON reporter to surface any `DATA RACE` output attributed to passing tests.
- **Platform Test Isolation, Transport Interfaces & `TestDispatchEventIgnoreBroadcaster` Flake (`pkg/platform/*`, `internal/app`)**: Replaced live outbound platform dials during unit tests with consumer-defined minimal interfaces (`twitch.IRCClient`, `tiktok.LiveTracker`, `platformStarter`, `backgroundRefresher`, `apptest.PlatformHost`), `httptest`-modeled local test servers (`twitchtest`, `kicktest`, `youtubetest`, `tiktoktest`, and `internal/app/apptest.PlatformHarness`), and `_test.go`-only loopback `http.DefaultTransport` guards (`testmain_test.go`); fixed `TestDispatchEventIgnoreBroadcaster` (where `Session.Start()` previously polled live Twitch for `#mrpoundsign` and cleared `global_ephemeral` bot variables mid-test on `isLive=true`), added `TestSessionTwitchLiveTransitionResetsSessionVars`, and enabled `t.Parallel()` across `pkg/platform/*` and `internal/app` unit tests (fixes `#197`).
- **Windows DirectML Workflow Visual Studio Auto-Detection (`.github/workflows/sherpa-directml-win.yml`)**: Replaced hardcoded `Visual Studio 17 2022` CMake generator with dynamic `vswhere`/`cmake --help` detection, added `-DCMAKE_POLICY_VERSION_MINIMUM=3.5` for CMake 4.x compatibility on `windows-latest`, and patched `espeak-ng`'s `compat/*.h` `__has_include_next` guard for VS 2026 MSVC compatibility.
- **Release Workflow DirectML Permissions & Cache Path (`.github/workflows/release.yml`)**: Added job-scoped `contents: write` permission to the `sherpa-directml` reusable workflow caller job and set `TOWNCRIER_BUILD_CACHE` on `build-linux-windows` so `build.sh` consumes the downloaded DirectML DLL artifact.
- **Flaky CI Test Stability (`build.sh`, `internal/app`, `internal/ui`)**: Cached compiled test plugin binaries via `sync.Once` across `TestHandlePluginQueryEventLogs_ShowSTTAndOverlayWidgetClamp`, `TestSessionMicActivityPluginDispatch`, and `TestSessionSTTDispatchesVoiceTranscriptToSubscribedPlugin`, subtest-gated the WASM E2E portion (`OverlayWidgetClamp`) with `testing.Short()`, and passed `-short` to `build.sh`'s `stress-core` `-count=5` pass (matching `stress-plugin`, while keeping full `-race` execution of all WASM E2E tests in the non-UI unit test pass); serialized headless `test.Tap`/`test.TapCanvas` calls with `uiRenderMu` plus `isClosed()` guards in `LogsView.resolveHeldMessage` to fix the Fyne theme-override data race in `TestLogsViewHeldQueueButtonsTapAndDeduplication`.
- **Single-Plugin Lifecycle Isolation & Per-Plugin Reload (`internal/pluginhost`, `internal/ui`)**: Updated `SetPluginEnabled`, `TrustNativePlugin`, `RevokeNativeTrust`, and `RestartPlugin` to reload only the targeted plugin via `reloadPlugin(uuid)` instead of calling `Reload()` (which previously stopped and restarted every other running plugin), and added a per-plugin **Reload** button on running plugin cards in **Settings → Plugins**.
- **Plugin Overlay Default Size Clamping (`internal/app`)**: Clamped `ListPluginOverlayWidgets()` default width/height up to at least each widget's `MinW`/`MinH` so plugins declaring sub-minimum dimensions cannot collapse to tiny boxes on `/overlay`.
- **Twitch AutoMod Held-for-Review Moderation Buttons (`pkg/platform/twitch`, `internal/app`, `internal/ui`)**: Replaced static SVG `<text>` hover icons in the **Held for Review** banner with real Fyne `widget.Button` controls (**Allow**, **Deny**, **Timeout**, **Ban**) and a two-line row header layout so buttons stay readable, clickable, and within narrow pop-out window bounds; added signature-based queue deduplication (`heldQueueSignature`) so incoming chat/TTS updates no longer destroy buttons mid-click; added structured `[Moderation]` logging, in-window error toasts (`showErrorToastWithTitle`), button disable/re-enable feedback, and automatic stale-row/DB cleanup when Twitch Helix returns `404` (`ErrAutoModMessageNotFound`).
- **Twitch `/me` (`CTCP ACTION`) Parsing & Italic Formatting (`pkg/chat`, `pkg/platform/twitch`, `internal/eventlog`, `internal/app`, `internal/ui`, `internal/ws`)**: Added `IsAction` flag and `StripCTCPAction` / `ShiftEmoteSpans` helpers to strip `\x01ACTION ...\x01` framing across Twitch EventSub and IRC while preserving aligned emote spans, persisted `is_action` in SQLite `event_logs`, italicized action messages in the Log Window and OBS Chat/Unified overlays (omitting the trailing username colon in overlays), and cleaned up legacy raw `\x01ACTION ...\x01` rows at display time.
- **STT Event Logging Mute & Wake Word Filtering (`internal/app`)**: Suppressed persistent `eventlog` STT recording (`recordSTTEventLog`) whenever the microphone is muted (`IsMicMuted()`) or when a standalone wake word arming event occurs (`WakeState == "armed"`), while continuing to pass the full transcript to wake-word / voice-command evaluation.

### Changed
- **Upgrade GitHub Actions to Native Node.js 24 Releases & Stagger Nightly Cron (`.github/workflows/*`, `.github/actions/setup-go-env`, `#209`)**: Upgraded workflow actions to Node.js 24 major versions (`actions/checkout@v7`, `actions/setup-go@v7`, `actions/upload-artifact@v7`, `actions/download-artifact@v8`, `actions/configure-pages@v6`, `actions/upload-pages-artifact@v5`, `actions/deploy-pages@v5`) to eliminate Node.js 20 deprecation warnings, and staggered `nightly.yml`'s daily cron schedule off the `:00` UTC spike (`17 23 * * *`).
- **Parallelize CI Quality Gate Workflow (`.github/workflows/ci.yml`, `.github/actions/setup-go-env`, `build.sh`)**: Extracted shared Go/CGO setup into a reusable composite action (`.github/actions/setup-go-env`) and split the CI Quality Gate into 6 concurrent jobs (`lint`, `test-pkg`, `test-internal`, `test-pluginhost`, `test-ui`, `test-stress`) backed by dedicated `build.sh` shard targets (`test-pkg`, `test-internal`, `test-pluginhost`, `test-ui`, `test-stress`) while preserving `Lint & Pre-Commit Quality Gate` as the branch-protection aggregator job.
- **Extract PoundControl WASM Plugin to Standalone Repository (`mrpoundsign/PoundControl-TownCrier`)**: Removed the bundled `integrations/poundcontrol-wasm` plugin source, `internal/poundcontrol` sidecar installer, installer `poundcontrol_plugin` component, Settings install button, and `poundcontrol-towncrier.wasm` release/CI build targets from `TownCrier`; the plugin now builds and releases independently from `mrpoundsign/PoundControl-TownCrier` and is installed via PoundControl's Curated Plugins catalog (`PoundControl-Plugins`).
- **Skip CI Tests on No-Code PRs (`.github/workflows/ci.yml`)**: Added a changed-file gate inside `Lint & Pre-Commit Quality Gate` so documentation, changelog, and non-CI workflow PRs pass the required status check immediately without running Go lint/tests.
- **Live-Only Curated Plugin Catalog (`internal/pluginhost`, `internal/ui`)**: Removed the embedded fallback `catalog.json` so **Browse Plugins** always fetches and Ed25519-verifies the live `TownCrier-Plugins` catalog and surfaces fetch errors cleanly instead of serving stale bundled plugin versions.
- **Dead Code Cleanup (`internal/app`, `internal/bot`, `internal/compat/streamerbot`, `internal/ui`, `pkg/platform/youtube`, `pkg/translate`, `pkg/tts`)**: Removed verified unused helpers (`linkUserTheme`, `timeMutedTheme`, `FormatSpokenLangOption`, `EncodeSBAE`, `DetectSentenceLang`, `IgnoreMatcher.ExpandedPhrases`, `IsBlendFamilySupported`, `ComputeModeNeedsFP32`) and superseded one-line legacy wrappers (`processUtteranceSamples`, `formatFollowAgeDuration`, `NewBackupImportDialog`, `declared*ConditionPresets`, `computeLogTableColumns`, `buildLogRowWithRef`, `discoverAuthenticatedBroadcast`, `NewFamilySherpaEngine`, `selectKokoroModelAndProvider`).
- **Architectural & Code-Quality Refactor (`pkg/stt`, `pkg/tts`, `internal/netguard`, `internal/backup`, `internal/app`, `internal/logging`, `cmd/towncrier`, `cmd/towncrier-worker-gui`)**: Unified Whisper STT language detection onto `lingua-go` and dropped `whatlanggo` from `go.mod`, isolated CLI `flag.NewFlagSet` parsing so `-test.*` flags no longer leak into production `--help`, re-exported `ParseLogCWDFlag` through `internal/logging`, consolidated host/origin/subpath/download-client helpers into `internal/netguard` and `tts.NewDownloadHTTPClient`, extracted pure-Go `.zip` backup parsing/writing into `internal/backup`, and split `internal/app/session.go` into cohesive `session_remote.go`, `session_ws.go`, `session_platform_actions.go`, and `session_plugins.go` files.

### Security
- **Bot Automation Sub-Action Hardening (`internal/bot`)**: Confined relative and templated `file_io` paths within `BotDataDir` or their static template base directory (`resolveBotFilePath`), pinned `run_program` executable/working-directory paths without variable interpolation while splitting `ProgramArgs` before per-token interpolation (`splitAndInterpolateProgramArgs`), and validated `http_request` URLs against control-character injection and authority/host overrides (`validateBotHTTPURL`).
- **WASM Plugin `allowed_hosts` Redirect Enforcement (`internal/pluginhost`)**: Updated `ExecuteHTTP` to enforce `IsHostAllowed` on every HTTP redirect hop via `CheckRedirect` instead of validating only the initial request URL.
- **Local Control, `/sb-ws`, `/debug/pprof` & Worker Auth Hardening (`internal/ws`, `internal/compat/streamerbot`, `internal/worker`)**: Removed wildcard CORS headers from `/debug/pprof/*`, rejected non-local cross-origin HTTP and WebSocket requests on `/api/*`, `/ws`, and `/sb-ws` when no auth token or password is configured, and logged a startup warning when `worker.Runner` binds to a non-loopback address without a bearer token.
- **SQLite Query & Plugin KV Quota Hygiene (`internal/eventlog`, `internal/pluginhost`)**: Escaped SQL `LIKE` wildcards (`\`, `%`, `_`) with `ESCAPE '\'` on short (<3 rune) event log searches, validated internal SQL table/column identifiers via `validateSQLIdentifier`, and wrapped `KVStore.Set` quota checks and upserts in a single SQLite transaction with `SetMaxOpenConns(1)`.
- **Windows DLL Search-Path, Backup ZIP Bounds, WS Frame Limits & HTTP Transport Timeouts (`pkg/tts`, `pkg/stt`, `internal/ui`, `internal/ws`, `internal/compat/streamerbot`, `internal/pluginhost`)**: Moved Windows `SetDllDirectoryW` CWD probing from production `pkg/tts` `init()` into test-only `dll_dir_windows_test.go`, bounded `.zip` backup entry reads in `ParseBackupArchiveBytes` (`16 MiB` config/manifest, `512 MiB` DB, skip reading log entries), capped incoming WebSocket frame sizes (`1 MiB` on `/ws`, `4 MiB` on `/sb-ws`), and replaced unbounded `http.DefaultClient` usage in curated plugin and TTS/STT model downloaders with timeout-hardened transports.

### Added
- **Nightly Builds of `main` & Discord Release Notifications (`.github/workflows/nightly.yml`, `.github/workflows/release.yml`)**: Added a scheduled (`23:00 UTC`) and manually dispatchable (`force` override) GitHub Actions workflow that runs lint, WASM, full race tests, and cross-platform builds (`Windows`, `Linux`, `macOS`, `WASM`) when `main` has new commits, publishing a rolling `nightly` pre-release with consolidated SHA-256 checksums, SLSA OIDC provenance attestation, zero-downtime stale asset cleanup, and `DISCORD_WEBHOOK_URL` embed notifications (with compare/changelog/download links) on both tagged releases and nightly builds.
- **Plugin API `v1.5.0` Speech-to-Text (`stt.v1`) & `QueryEventLogs.show_stt` (`proto/plugin/v1`, `pkg/pluginsdk`, `internal/pluginhost`, `internal/app`)**:
  - Bumped Plugin Host API to `v1.5.0` (`HostAPIMinor = 5`), added `VoiceTranscriptEvent` (`OnEventRequest.voice_transcript`), `pluginsdk.VoiceTranscriptPlugin` (`OnVoiceTranscript`), and `Manager.DispatchVoiceTranscript` for plugins subscribing to `"stt_transcript"` with `read_events` permission, dispatching finalized unmuted STT transcripts (with matching `stt-...` event IDs, skipping standalone wake-word arming).
  - Added `bool show_stt` to `QueryEventLogsRequest` (`eventlog.proto`) and forwarded it in `handlePluginQueryEventLogs` so plugins can query combined chat + STT event history.
- **Unified Overlay Object Visibility Bot Sub-Action (`pkg/config`, `internal/bot`, `internal/app`, `internal/ui`)**: Added the `overlay_visibility` (**Unified Overlay Object (Show / Hide)**) bot sub-action so any action, command, hotkey, voice command, or deck trigger can show, hide, or toggle built-in (`tts`, `chat`, `subtitles`) or plugin (`plugin:<uuid>:<widget>`) widgets in the Unified OBS Overlay (`/overlay`), persisting to `UnifiedLayoutJSON` and syncing the live overlay and Settings Canvas Editor (plus `%overlay.visible(<key>)%` and `%overlayObjectVisible%` template tokens).
- **Searchable Bot Actions Sidebar (`internal/ui`)**: Added a live multi-word search bar at the top of the **Bot → Actions & Sub-Actions** sidebar (`actionSearchEntry`) filtering by action name, group, and ID with auto-expanded matching categories, `"X of Y Matching"` summary badge, Enter-to-select top match, Escape/clear button reset, and preserved collapse/expand state.
- **Sub-Action Duplicate, Copy & Paste (`pkg/config`, `internal/ui`)**:
  - Added **Duplicate**, **Copy Step** / **Copy Comment**, and **Paste Step After** actions alongside **Edit…** and **Delete** in a compact `⋯` overflow menu and right-click context menu on every sub-action row and grouped comment card (removing the redundant inline Edit icon to keep rows slim), plus **Paste Step** in action headers and **Paste** on `If / Else` `Then` and `Else` branch headers.
  - Serializes copied steps as deep-cloned `towncrier.subactions.v1` JSON to the OS clipboard (with an in-memory fallback) for cross-action and external sharing, assigns monotonic unique IDs to all cloned nodes, enforces the maximum `If / Else` nesting depth guard on paste, clones `run_csharp_script` definitions with new `script_id`s while preserving shared `run_csharp_method` script references (and bundling C# scripts in clipboard JSON for cross-config paste).
- **Persistent Speech-to-Text (STT) Event Logging & Log View Controls (`pkg/config`, `internal/eventlog`, `internal/app`, `internal/ui`, `internal/ws`)**:
  - Recorded finalized microphone Whisper utterances (`kind = "stt"`, `platform = "stt"`, `outcome = "stt"`) to the SQLite event log with detected source language, decode latency, fired voice-command metadata, active stream session ID, and Voice Subtitles translations (when enabled), controlled by a new **Log STT Transcripts** setting in **Settings → Log Retention Policy** (`LoggingConfig.LogSTT`, enabled by default).
  - Kept STT entries hidden from default chat/alert feeds, Alerts Summary totals, and OBS `/overlay/chat` by default, while adding opt-in **Show STT** checkboxes and **Voice (STT)** event-type filters to **Logs → Search History** and **Logs → Live Logs** cards/pop-out windows (including alongside single-platform filters).
  - Added dedicated STT microphone SVG icons, `STT` platform/message badges, `Voice Cmd` status pills when voice commands fire, click-to-toggle subtitle translations, and `🎙️` indicators in the OBS Chat & Unified overlays.
- **Plugin API `v1.4.0`, `min_towncrier_version`, `eventlog.v1` Query RPCs, `exports.v1`, Native `SaveFileOp` & `stream_offline` Dispatch (`proto/plugin/v1`, `pkg/pluginsdk`, `internal/pluginhost`, `internal/ui`)**:
  - Bumped Plugin Host API to `v1.4.0` (`HostAPIMinor = 4`) and added backward-compatible `min_towncrier_version` / `min_version` SemVer enforcement in `Manifest` (`proto/plugin/v1/manifest.proto`) and native `plugin.json` (`internal/pluginhost/version.go`, `native_provider.go`, `manager.go`).
  - Added read-only `QueryEventLogs` (with `emote_spans` + `has_more`/`next_offset` pagination), `ListSessions`, and `GetChatFilterConfig` (exposing TownCrier's configured bot command prefixes, triggers, custom bots, and broadcaster accounts) host RPCs gated by `read_events` permission (`proto/plugin/v1/eventlog.proto`, `pkg/pluginsdk`, `internal/pluginhost`, `internal/app`).
  - Added native **Save As...** dialog support (`SaveFileOp` in `ui.proto` + `ui.SaveFile` SDK helper + `PluginUIReconciler`), sandboxed plugin disk auto-exports (`exports.v1` / `SaveExportFile` writing under `plugins/exports/<plugin-uuid>/`), `stream_offline` event dispatch when live streams end, and automatic SVG resource detection (`applyPluginImageData`) for `ImageNode`.
  - Moved the standalone Chat Word Cloud WASM plugin (`towncrier-wordcloud.wasm`) to its own repository (`github.com/mrpoundsign/TownCrier-WordCloud`) and curated catalog entry (`TownCrier-Plugins`).
- **Editable Bot C# Scripts & Unified Multi-Line Comments (`internal/app`, `internal/ui`)**:
  - Replaced the read-only C# step inspector with a full **Edit C# Script / Step** dialog (accessible from both action step pencil icons and a new **Edit** button in **Bot → Streamer.bot → Imported C# Scripts**) supporting editing Script Name, Entry Method (`run_csharp_method`), Save Result Variable, Assembly References, and monospace multi-line C# source, plus live **Verify Compile** against the unsaved editor buffer (`Session.CompileCSharpSource`).
  - Grouped consecutive plain `//` Comment sub-actions and multi-line comments into a unified, collapsible single-comment card (`// <first line> (+N more lines)` when collapsed, `// <all lines>` in one card when expanded, with sequential numbering `1.`, `2.`, … on executable steps), complete with unit `↑` / `↓` / Delete controls and a single-comment **Edit Comment** multi-line editor + highlight color picker that consolidates edits cleanly.
- **Windows GUI Remote Processing Worker (`internal/worker`, `cmd/towncrier-worker-gui`, `cmd/worker-launcher`, `cmd/worker-installer`)**:
  - Extracted shared worker configuration, backends, bounded `LogRing`, OS-hidden `nvidia-smi`/Ollama subprocess helpers, and `Runner` lifecycle management into `internal/worker`, shared by both the headless CLI (`cmd/towncrier-worker`) and the new Obsidian Slate Fyne GUI (`cmd/towncrier-worker-gui`).
  - Added a Windows desktop control panel with system tray (**Show Window**, **Start/Stop Worker**, **Quit**), minimize-to-tray on close, prioritized multi-IP bound URL listing with per-interface copy buttons (sorting physical LAN adapters ahead of virtual/WSL/VPN interfaces), HTTP/UDP Discovery ports, optional Bearer token (**Generate** / **Copy**), optional **Start at Windows login** (`HKCU` Run), GPU/VRAM/client/blend telemetry, live Ollama reachability + optional local `ollama serve` auto-start, accurate per-model status/provider reporting (`On disk (loads on demand)` for idle Whisper weights), update triggers, and a scrollable activity log tail.
  - Added `./build.sh worker-win` packaging both the single-file portable `TownCrier-Worker.exe` and the zero-external-DLL guided setup wizard `TownCrier-Worker-Setup.exe` (`-tags nosherpa` via `appinstaller`).
- **Windows DirectML & NVIDIA CUDA 12 GPU Acceleration (`pkg/tts`, `internal/worker`, `cmd/worker-installer`, `.github/workflows/sherpa-directml-win.yml`)**:
  - Added `.github/workflows/sherpa-directml-win.yml` (and wired it into `release.yml` + `build.sh` `fetch_dlls()`) to compile and bundle DirectML-enabled Windows x64 `sherpa-onnx` + `onnxruntime` + `DirectML.dll` libraries on `windows-latest`, giving both `TownCrier.exe` and `TownCrier-Worker.exe` real GPU acceleration across NVIDIA, AMD, and Intel GPUs on Windows.
  - Added SHA-256 verified **NVIDIA CUDA 12 + cuDNN 9 GPU Acceleration** (`internal/worker/cuda_runtime.go`), surfaced as an auto-detected optional component in `TownCrier-Worker-Setup.exe` and buildable locally via `./build.sh worker-win-cuda` (`build/bin/worker-cuda/TownCrier-Worker.exe`).
  - Added `tts.DetectRuntimeGPUProvider()` probing `onnxruntime_providers_cuda.dll`, `OrtSessionOptionsAppendExecutionProvider_DML` + `DirectML.dll`, and Linux `libonnxruntime_providers_cuda.so`, automatically using GPU for Kokoro-82M whenever a GPU runtime and FP32 GPU weights exist (regardless of client GPU toggle), preferring faster FP32 on x86 AVX2 CPUs when CPU-only DLLs are bundled, and displaying active execution providers directly in the worker GUI.
- **Unified Remote Processing Offload (TTS, Whisper STT & Translation, `pkg/remote`, `cmd/towncrier-worker`)**:
  - Added `cmd/towncrier-worker` (with multi-stage CUDA `Dockerfile`, GPU `docker-compose.yml` pairing Ollama + healthcheck, and `./build.sh worker`) to host neural TTS (`sherpa-onnx` CUDA/CPU multi-model), Whisper STT (CUDA `towncrier-whisper`, CUDA/CPU `sherpa-onnx`, or `--whisper-url` sidecar), and Ollama translation behind one authenticated HTTP/LAN-discovery API (`:8770/tcp`, `:8771/udp`).
  - Added client-driven on-demand model installation (`POST /v1/models/ensure`) that automatically resolves all TTS model families referenced by existing global, platform, notification, viewer, and custom voice blend mappings (`tts.CollectRequiredTTSModels`), isolates multi-client custom blends via content-hashed IDs (`remote.BlendContentID`), enforces a hard **100-blend** cap with configurable no-reference idle eviction (`--blend-idle`, default `24h`), tracks live per-model download/load/update state, and waits for Ollama readiness + pre-warms translation models into VRAM (`keep_alive: "30m"`) on worker boot.
  - Added safe automatic model updates gated on 1 hour of zero active clients (`active_clients == 0` and idle `>= 1h`) alongside manual check/apply triggers (`POST /v1/models/check-updates`, `POST /v1/models/apply-updates`).
  - Added `tts.FailoverEngine`, `stt.FailoverEngine`, and `translate.ProviderRemote` with **Hybrid Local + Remote TTS routing** (`RemoteConfig.TTSModels`, defaulting to GPU `kokoro` remote while keeping CPU models local), letting users pick per-model checkboxes for which TTS families run over LAN vs locally while waiting seamlessly on remote downloads/updates and falling back to installed local models only when the server is offline, and extended live chat translation timeout to `15s` when Remote, Ollama, or LibreTranslate is in the chain.
  - Added **Settings → Remote Processing** (`internal/ui/remote_settings.go`) with LAN worker scanning (always requiring explicit confirmation via the worker selector dialog with GPU, capability, auth, and `(Current)` status labels, plus automatic auth-token clearing when switching hosts), connection testing, keyring-backed Bearer token storage (`remote_auth_token`), per-model LAN TTS checkboxes (`GPU Only (Kokoro)` / `All TTS Models`), STT/Translate offload & offline-fallback toggles, live GPU/VRAM and per-model download progress rows, and inline active/hybrid mode banners on the TTS, Speech Recognition, and Translation tabs.
  - Fixed `TranslationProviderShortName` / `FormatTranslationProviderOption` to label the LAN worker as **Remote Processing (LAN / Cloud)** instead of falling back to `"MyMemory Translated API (Free)"` in translation test traces, made the Translation Remote Processing banner explicitly call out **Primary Translation via LAN Ollama**, and pinned a live **`Primary` `LAN`** row at the top of the Translation routing chain (`internal/ui/settings.go`).
- **Voice Subtitles & Silero VAD Pre-Roll (`pkg/stt`)**: Added a sample-accurate **300 ms pre-roll ring buffer** (`vadPreRollRing`) for finalized Silero VAD utterances in `SherpaSegmenter` and lowered `DefaultMinSpeechMs` from `250 ms` to `150 ms` so Whisper preserves opening words after quiet pauses without clipping.
- **Client Memory, Render & Churn Optimizations (`internal/ui`, `internal/pluginhost`, `internal/app`, `cmd/towncrier`, `cmd/launcher`, `pkg/tts`)**:
  - Guarded `refreshRemoteStatusUI`, `refreshSingleRemoteModeBannerLocked`, and `MainWindow` LAN pill updates against rebuilding unchanged widgets on 15s heartbeats, reused singleton theme instances across `container.NewThemeOverride`, prevented `PluginsTabView.Build()` from triggering a duplicate `Manager.Reload()` on startup, released raw `.wasm` byte slices after WASM instantiation, defaulted `GOGC=50` + `FYNE_CACHE=15s`, and added `tts.ReclaimOSMemory()` after initial window render, on runtime remote-TTS switches, and on `tts.FailoverEngine.Close()`.
  - Added immutable read-only `Session.ConfigSnapshot()` with copy-on-write updates in `SaveWindowGeometry`/`SetAudioVolume` plus `SettingsView.readConfig()` to stop deep-cloning `BotAutomationConfig` on bot timers, HTTP overlay reads, and UI banner checks.
  - Added shared decoded `image.Image` caching and no-op `Refresh()` short-circuiting in `AvatarCache`/`avatarIconRenderer`, bilinear `256px` thumbnail downscaling in `PluginImageCache`, zero-alloc `AllModelFamilies` voice lookups in `pkg/tts`, initial form-build `syncing` guards in `pluginOverlayStyleEditor`, and lazy building of `BotTabView` on first tab selection.
  - Replaced UI-chrome Unicode emojis and system-fallback symbols with bundled font glyphs, SVG status dots, and `theme.*Icon()` buttons so startup avoids parsing Windows `seguiemj.ttf` COLRv1 tables while keeping Fyne's embedded `EmojiOneColor.otf` for viewer chat messages.
- **Version (`v0.5.0-beta2`)**: Bumped application, installer, launcher, and plugin version constants to `0.5.0-beta2`.

### Fixed
- **Translation Language Detection & Ollama `SKIP` Safety Net (`pkg/translate`)**:
  - Replaced `whatlanggo` with `lingua-go` (`v1.4.0`), stripped universal chat slang before the short-message length gate, expanded `isUnambiguousEnglishToken` with common chat words and contractions, and removed the 2-language whitelist confidence boost on short Latin probes to eliminate English-as-foreign false positives.
  - Updated `translateOllama` (when `ForceTranslate` is unset) to instruct the LLM to reply `SKIP` when a message is already in the target language or needs no translation, treating `SKIP` as a no-op.
- **Twitch Outgoing Raid Speech Formatting (`pkg/chat`, `pkg/config`, `internal/app`, `internal/ui`)**: Added `EventKindOutgoingRaid` formatting (`"Raiding {user} with {count} viewers!"`) in `Router.formatEventText`, a configurable **Outgoing Raid** (`outgoing_raid`) notification entry in `DefaultConfig()` and **Settings → Twitch**, and outgoing raid log/threshold handling so outgoing raids no longer fall back to `"{user}: {message}"` (e.g. `"Peeper 49: raided Peeper49 with 4 viewers!"`).
- **Local TTS 3-Mode Kokoro Compute Selector, Hardware Awareness & Plain-English Controls (`pkg/config`, `pkg/tts`, `internal/ui`, `cmd/towncrier`)**: Added `TTSConfig.KokoroComputeMode` (`"gpu"`, `"cpu_fast"`, `"cpu_low_ram"`) and replaced the single Kokoro checkbox with a plain-English **Kokoro Speed & Memory** selector (`Graphics Card (GPU)`, `CPU (Faster)`, `CPU (Low RAM)`), fixed `selectKokoroModelAndProviderForMode` so CPU modes stay strictly on CPU (`0 MB VRAM`) even when GPU DLLs and `model.onnx` are present, added `DetectLocalHardware()` + `EstimateHardwareImpactForMode` to show RAM/VRAM/CPU impact relative to the user's actual PC without technical jargon, and added a live `Running on GPU` / `Running on CPU (Faster)` / `Running on CPU (Low RAM)` / `Offloaded to LAN` status badge on the Kokoro-82M card.
- **Server-Owned Remote Translation Model (`pkg/remote`, `pkg/translate`, `internal/worker`, `internal/app`, `internal/ui`, `cmd/towncrier-worker`, `cmd/towncrier-worker-gui`)**: Moved Ollama translation model configuration to the remote processing worker (`--translate-model` flag, `worker.Config.TranslateModel`, and worker GUI **Translate Model** field), reported the active model via `InfoResponse.TranslateModel`, ignored client-supplied translation model overrides in `/v1/translate` and `/v1/models/ensure`, and replaced the client's editable **Remote Translate Model** input in **Settings → Remote Processing** with a read-only server-managed indicator.

---

## v0.5.0-beta1 — 2026-12-07

### Added
- **Streamer.bot Compatibility Suite (`internal/compat/streamerbot`, `internal/bot`, `internal/pluginhost`, `internal/app`, `internal/ui`, `pkg/config`, `pkg/platform/twitch`)**:
  - **`.sb` (`SBAE` / `SBE1` / `NS4E`) Export Importer & Preview Modal**: Pure-Go decoder supporting `SBAE`, `SBE1`, legacy `NS4E` (`TlM0...`), `H4sI...` Gzip, raw JSON, and v0.1/v0.2 `"actions"` exports; interactive **Import .sb…** preview modal with compatibility badges (`Supported`, `Partial`, `C# Code`, `Unsupported`), unsupported-step counts, selection checkboxes, ID remapping (`set_action_enabled`, `set_command_enabled`, `set_timer_enabled`), and 50+ numeric sub-actions and triggers.
  - **WebSocket Server Compat, Outbound Bridge & Remote Actions**: Inbound Streamer.bot-compatible WebSocket server at `/sb-ws` (plus optional dedicated `127.0.0.1:8080` listener) supporting `Hello`/SHA-256 auth, `@streamerbot/client` queries (`GetInfo`, `GetEvents`, `GetActions`, `DoAction`, `GetGlobals`, `GetUserGlobals`, `GetBroadcaster`, `GetCommands`, `GetCodeTriggers`, `ExecuteCodeTrigger`, `GetActiveViewers`), live normalized events, optional debug logging, outbound `WSBridge`, **Streamer.bot Remote Action** (`streamerbot_action`) sub-action, and **Bot → Streamer.bot** configuration tab.
  - **Optional `.NET 8` C# Sidecar (`compat.streamerbot.v1`) & Dedicated `bot-data` Folder**: Persisted C# scripts/methods with auto-binding on `.sb` import, read-only **Inspect C# Step** dialog (**Copy C# Code**, **Verify Compile**), dedicated `%APPDATA%\com.github.mrpoundsign.towncrier\bot-data` working directory (**Open Bot Data Folder**), preserved caller `%actionName%`/`%actionId%` across nested `run_action`, and host `PlatformAction` RPCs (`send_notification`, `discord_webhook`, `quote_*`, `deck_visual_set`, `increment_*_users_var`, `reward_user_counters`, `toggle_reward_group`).
- **Bot Automation Runtime, Sub-Actions, Variables & Tracer (`pkg/config`, `internal/bot`, `internal/app`, `internal/ui`)**:
  - **New Sub-Actions & Control Flow**: Added **Repeat Action** (`repeat`, up to 250 runs), **While Loop** (`while`, up to 1000 iterations), **Random Group** (`random_group`), **File I/O** (`file_io` including `file_exists`/`folder_exists`/read/write/append), **Bot Control** (`bot_control` for actions/commands/timers/groups/queues), **OS Desktop Notification** (`notification`), **Run a Program** (gated behind `AllowRunProgram` + per-step approval), interactive **Prompt Input** dialog, SQLite-backed **Quotes CRUD**, styled literal **Comment** note cards with highlight colors (`CommentColor`), dynamic `DelayExpr` on `delay`, and `DefaultValue` on `set_var`.
  - **Expressions, Regex & Template Tokens**: Added `If / Else` `regex`/`not_regex` operators (with `.NET` `(?<name>...)` named capture groups exported to `%match[N]%` and named vars), inline `$math(...)$` expressions, `~globalVar~` shorthand, date/time tokens (`%date%`, `%time:<fmt>%`, `%utcDate%`, `%utcTime%`, `%unixtime%`, etc.), Twitch reply `@mention` command stripping + `%reply.*%` tokens, `first_words` and `outgoing_raid` triggers, JSON-aware template interpolation for HTTP/OBS/overlay payloads, and live `%obs.streaming%`, `%obs.recording%`, and `%obs.muted(<InputName>)%` tokens plus OBS `Connected` trigger.
  - **Type-Aware Variables, Sensitive Masking & Refactoring**: Replaced the variable grid with full-width expandable cards across Declared (`Global`/`Session`), `Runtime`, and `Per-User` variables, per-action variable editing, automatic rename/scope refactoring across steps and templates, and **Sensitive** variable masking (`••••••••`) with per-field Show/Hide toggles and trace redaction.
  - **Action `Test Run Results` Tracer**: Live execution tracer dialog showing running/cancel controls, indented step traces, resolved outputs/errors, `before → after` variable mutations, and test args.
  - **Interval Timer Pacing & Live Anchoring**: Added global **Min Gap Between Timers**, per-timer **Initial Delay**, **Reset cooldown on manual run**, **Ignore min gap**, and offline-to-live anchoring for `LiveOnly` timers.
  - **Wake Phrase & Voice Command Choice Expansion (`pkg/phrase`, #179, #180)**: Added parenthesized choice-group expansion (`(activate, switch to) desktop`) for Whisper Voice Commands and Wake Phrases with live expansion counts and hover match tooltips, and renamed user-visible "wake word" labels to "wake phrase".
- **Named Additional Audio Outputs & Built-In Alert Tones (`pkg/audio`, `pkg/config`, `pkg/queue`, `internal/app`, `internal/bot`, `internal/ui`)**:
  - Added private WASAPI **Additional Audio Outputs** (`AudioConfig.Outputs`, strict fail-closed isolation so disconnected private devices never leak to the stream bus), 8 synthesized built-in alert tones, and per-step `Audio Output`, `Sound Source`, `Volume`, and `Test Sound` controls on `play_sound` and `speak_tts`.
- **Live Bot Deck Visuals & Schema-Driven Plugin Action Forms (`pkg/config`, `internal/bot`, `internal/ws`, `internal/ui`, `integrations/poundcontrol-wasm`)**:
  - Added resting **Deck Button Appearance** on Bot Actions and **Set Deck Button Visual** (`deck_visual`) with interpolated titles/subtitles, colors, and 14 vector icons, schema-driven Plugin Action parameter forms (`ParamsSchema`/`SettingsSchema`), and 500ms PoundControl WASM polling with per-slot deduplication.
- **Plugin Platform `v1.2.0` / `v1.3.0` & Curated Browse Plugins Catalog (`proto/plugin/v1`, `pkg/pluginsdk`, `internal/pluginhost`, `internal/ui`)**:
  - Added **Browse Plugins** curated catalog modal with verified `https://` metadata, `48×48` icon cards, descriptions, author/homepage links, **Refresh**, SHA-256 verified native and `.wasm` (`platform: "wasm"`) plugin installs, and automatic manual-install backups.
  - Extended the Plugin ABI with host-managed WebSockets (`ws.v1`, `v1.3.0`), `mic_activity` events for plugin music ducking (e.g., CrowdDJ), and bot bridge capabilities (`bot.obs.v1`, `bot.groups.v1`, `bot.sound.v1`, `bot.platform.v1`, `bot.control.v1`).
- **Unified vs. Individual Overlays, Colorization, Avatars & TikTok Likes (`pkg/config`, `internal/ws`, `internal/app`, `internal/ui`, #178)**:
  - Added explicit **Unified Canvas** vs. **Individual Browser Sources** overlay mode switching with route gating, shared **Global Overlay Colors & Theme** with per-source overrides, embedded Unified Canvas layout editor, and per-overlay **Open Live Preview**.
  - Added **Per-Platform Message Backgrounds**, 3-category **Event Colors** (**Positive**, **Actionable**, **Moderation** — Global or Per-Enabled-Platform), circular **User Avatars** (with monogram fallbacks and caching), **Platform Badge** modes, **Chatter Platform Name Colors**, **Events & Likes Bar** position, **Chat Scroll Direction**, **Group Consecutive Messages from Same User**, and overlay-only **TikTok Live Likes**.
  - Added configurable per-language **Lines** (`OverlayMaxLines`, `?lines=N`) with smooth roll-up scrolling and soft edge fade across both solo `/overlay/subtitles` and Unified `/overlay`.
- **Desktop Log Appearance, Grouping, Scroll Direction & Optional Chat Send Bar (`pkg/config`, `internal/ui`)**:
  - Added **Log Appearance & Colors** synced 1:1 with Live Chat Overlay styling by default (with independent override), circular avatars, consecutive message grouping against a crisp `#FFFFFF` viewport, configurable scroll direction and alerts summary position (global and per Live Log preset), and an opt-in multi-platform **Send Chat** bar with error toaster across Search History, Dashboard Activity Feed, and Live Log windows.
- **Multi-Platform Bot Actions, OAuth Permission Upgrades & TikFinity Outbound Chat (`pkg/platform/*`, `internal/app`, `internal/bot`, `internal/ui`)**:
  - Expanded **Platform Action** across **Twitch** (polls, predictions, whispers, warnings, mods/VIPs, clips, reward updates/toggles, clear chat, chat modes, shield mode, commercials, raids, announcements, broadcaster/follow-age/team/viewer/chatter lookups), **YouTube** (broadcast metadata, ad cuepoints), and **Kick** (channel lookup/update, reward toggle, unban, ad breaks, avatar lookup).
  - Added a 4-layer OAuth permission upgrade flow (`Update Permissions` header pill, review dialog, platform banners, and inline editor warnings) with **Copy Activation Link** for bot sign-in.
  - Added **TikTok Outbound Chat via TikFinity Bridge** over TownCrier's Streamer.bot WebSocket server (`TikFinityOutboundEnabled`, TikTok tab card, and Bot **Send Chat** target).
- **Session-Aware Chatter Voice Collision Avoidance & Pre-Compiled Auto-Blend Pool (`pkg/chat`, `pkg/tts`, `internal/app`, `internal/ui`)**:
  - Added `chat.ChatterVoiceTracker`, opt-in **Avoid assigning default & saved viewer voices to newcomers**, **Prefer Neutral / Blended Voices**, and a `0–100` **Pre-Compiled Blended Pool** slider with live RAM/disk estimates and a **View Blends...** preview modal.
- **Rotating `.zip` Application Logging (`pkg/logging`, `internal/logging`, `cmd/towncrier`)**:
  - Added 10 MB rollover to `.zip` archives (retaining 5 archives / 30 days) with crash recovery and `-log-cwd` / `--log-cwd` opt-in mirroring.

### Changed
- **Compact Bot Automation Master–Detail UI & Grouped Search Pickers (`internal/ui`)**: Redesigned **Bot → Actions & Sub-Actions** into a collapsible category sidebar + step inspector wrapped in `compactActionsTheme`, added inline expandable `If / Else` branches, drop-on-release drag reordering + branch-crossing `↑`/`↓` / `⇄` moves, destructive delete confirmations, grouped searchable pickers, and multi-word type-ahead dropdowns.
- **Sub-100% Display Scaling (`internal/ui`)**: Added `75%`, `85%`, and `90%` UI scale options in **Settings → Display & Scaling**.
- **App-Wide OBS Mic Mute Sync (`pkg/audio`, `pkg/config`, `internal/app`, `internal/ui`)**: Upgraded OBS Mic Mute Sync from subtitles-only to an app-wide microphone mute across Mic Gate, plugin `mic_activity`, Live Subtitles, and Bot Voice Commands (keeping keyword voice commands live as configured), moved it to **Settings → Audio & Devices → Input**, and added manual **Mute Mic / Unmute Mic** header/settings overrides.
- **Multi-Platform `Send Chat` Targets & Twitch Announcements (`pkg/config`, `internal/bot`, `internal/ui`)**: Upgraded **Send Chat Message** with multi-select platform targets and auto-broadcast on platform-less triggers, and moved Twitch `/announce` into **Platform Action (Twitch) → Send Announcement**.
- **Logging Storage & Support Backup Archives (`internal/logging`, `internal/ui`)**: Removed the default duplicate `./towncrier.log` mirror in CWD (logs now live solely in `%APPDATA%\com.github.mrpoundsign.towncrier\logs\` unless `-log` / `-log-cwd` is passed) and included rotated `logs/towncrier-*.zip` archives in Support Backup exports.

### Fixed
- **YouTube Private OAuth Live-Status Race (`pkg/platform/youtube`)**: Published `StatusConnected` before starting chat workers so `CheckLiveTarget` no longer returns `false` for active private OAuth streams.
- **Windows Launch Foreground Focus & Single-Instance Restoration (`internal/ui`, `internal/app`, `go.mod`)**: Promoted splash and main windows to the foreground on launch, restored/focused existing instances on relaunch, and updated `appinstaller` to `v0.2.1` so launcher/installer/updater hand off foreground activation cleanly.
- **Window Close Deadlock & Background Exit Hang (`internal/ui`, `cmd/towncrier`)**: Moved subsystem shutdown off the synchronous GLFW `WM_CLOSE` callback with a 4-second watchdog so `towncrier-core.exe` exits cleanly instead of hanging invisibly in the background.
- **SSE Overlay Shutdown Race, Overlay Editor Timer Cleanup & Config Update Serialization (`internal/ws`, `internal/ui`, `internal/app`)**: Registered SSE subscribers before flushing, fixed nil-channel shutdown races across overlay streams, stopped pending debounce timers on `SettingsView.Close()`, and serialized `Session.UpdateConfig` with `configUpdateMu`.
- **Advanced Color Picker Alpha Channel Reset (`internal/ui`, `internal/ws`)**: Preserved `#rrggbbaa` alpha on save across desktop log styles, OBS overlay CSS, and the Web Overlay Designer instead of resetting alpha to `255`.
- **Standalone Chat & Now-Speaking Overlay Font Scaling (`/overlay/chat`, `/overlay/tts`)**: Fixed inline `--font-scale` overriding **Chat & Now-Speaking Style**, decoupled overlay chat scale from desktop Live Log zoom, and wired `--font-scale` and `--card-radius` into `/overlay/tts`.
- **Desktop Log Scrolling Lag & Live Log Preset Filtering (`internal/ui`, `pkg/config`)**: Replaced per-row `container.NewThemeOverride` wrappers with direct `canvas.Text` renderers and cached style/column state to eliminate scrolling lag, fixed `DefaultLiveLogPresets` `Outcome` (`"All Statuses"`), and hardened Live Log pop-out filter initialization and focus-preserving singleton re-open.
- **Twitch Bot Account OAuth Scopes & Kick Token Refresh (`pkg/platform/twitch`, `pkg/platform/kick`)**: Stopped secondary Twitch Bot Account Device Code OAuth from requesting broadcaster/Affiliate-only scopes, handled string/array `"scope"` responses, and preserved Kick OAuth scopes when omitted on token refresh.

---
## v0.4.2 — 2026-12-02

### Added
- **Custom Voice Blending Slider (Kokoro-82M & Supertonic INT8, #18)**:
  - Implemented pure-Go style-vector linear interpolation (`pkg/tts/blend.go`) supporting both **Kokoro-82M** (via a lightweight streaming ONNX `EXTERNAL`-data wrapper updating `n_speakers` paired with `voices.blended.bin`, without duplicating or modifying upstream `model*.onnx`/`voices.bin`) and **Supertonic INT8** (dynamic `voice.blended.bin`), with `blends.manifest.json` cache invalidation and automatic cleanup when no blends remain.
  - Added **Settings → Text-to-Speech → Voice Blender** (`internal/ui/voice_blender.go`) with model family selection, Voice A/B pickers, `Swap A ⇄ B`, blend ratio slider, live sample & speed preview (`SynthesizeBlendPreview`), custom name & gender tagging, and Saved Custom Voices management (**Play**, **Edit**, and **Delete** with assignment checks).
  - Integrated custom blended voices across `config.TTSConfig.CustomBlends`, the **Custom Blends** voice picker group, global/viewer/platform/alert/bot voice assignments, Permitted Chatter Voices, Smart Gender auto-voices (`pkg/chat/gender.go`), and Settings Search.
- **Native OBS Overlay Layout & Style Editors + Live Browser Preview (`/overlay/preview`)**:
  - Moved OBS Unified Canvas layout and visual style configuration into native Fyne sections inside **Settings → OBS & Overlays** (**Canvas Layout**, **Chat & TTS Style**, **Subtitles Style**, and auto-hiding **Plugin Styles**), backed by a shared pure-Go CSS & layout engine (`internal/ws/overlay_style.go`), an interactive drag/resize/snap-grid canvas stage (`internal/ui/overlay_canvas_editor.go`), native color/opacity pickers (`internal/ui/overlay_color_picker.go`), and schema-driven style editors (`internal/ui/overlay_style_editors.go`).
  - Added a maximized, Unified-Canvas-only live browser preview at `/overlay/preview` (`internal/ws/overlays/preview.html`) with `localStorage`-persisted **Checkerboard / Dark / Light** background switching and `/overlay?preview=1` sample data for Now Speaking, Live Chat (with emotes, cheermotes, and translations), Voice Subtitles, and plugin widgets.
  - Gated the legacy web overlay designer (`/overlay/designer`) behind an opt-in `WebSocketConfig.OverlayDesignerEnabled` toggle (disabled by default, returning `404` unless enabled under **Core Overlays**), and relabeled the standalone Now-Speaking position selector (`Standalone Anchor`) with live reload broadcasting.
- **Bot Automation: Lazy Stream Title & Category Tokens (`%user.streamTitle%`, `%user.category%`, `%targetUser.streamTitle%`, `%targetUser.category%`)**:
  - Added on-demand Twitch Helix `GET /channels` metadata lookup (`Connector.GetChannelInfo`) with bounded in-memory TTL caching (60s hit / 30s missing) and per-action-run memoization, resolving a broadcaster's current or most recent stream title and category only when referenced (direct by user ID on raids, or via cached `LookupUser` by login for `!so` commands).
  - Added realistic `Test Trigger` preview values (`"Test Stream Title"` / `"Just Chatting"`) with zero network calls, exposed all four canonical tokens in the `?` Template Variables modal under **Trigger & Event** and **If / Else** presets, and documented them in `docs/actions.html`.

### Changed
- **Voice Picker & Permitted Voices Gender Pills, Search, and Filtering**:
  - Added color-coded gender pills (`Feminine`, `Masculine`, `Neutral`) across the **Edit Voice & Speed** modal, **Permitted Chatter Voices** modal, and **Voice Blender → Saved Custom Voices** cards, along with larger, more readable modal dimensions and labeled `Preview` buttons.
  - Added live multi-term search (matching voice names, model families, languages, and exact region/language codes like `uk`, `us`, `ja`, `es`, `fr`, `hi`, `it`, `pt`, `zh`) and an `All Genders` / `Feminine` / `Masculine` / `Neutral` filter dropdown to both **Edit Voice & Speed** and **Permitted Chatter Voices** (with filter-aware `Select All` / `Deselect All` and accurate neutral voice counts).

### Fixed
- **Kokoro International Speaker Mapping & Runtime ONNX Metadata Lookup**:
  - Added a pure-Go ONNX `metadata_props` reader (`pkg/tts/onnx_metadata.go`) wired into `SherpaEngine` so Kokoro speaker IDs are resolved directly from the loaded model's embedded `speaker2id` / `id2speaker` / `speaker_names` metadata (falling back cleanly to built-in tables when unavailable).
  - Fixed the +1 speaker ID shift across 22 Kokoro International voices (`ff_siwis`..`zm_yunxi` at `30..50`, `em_santa` at `53` with `em_alex` fallback on older 53-speaker models) and added the missing `zm_yunxia` Mandarin Male voice (`51`, bringing the International pack to 26 voices).
- **Bot Stacked Section Card Layout Refresh**:
  - Added `refreshPanelVScroll` and wired it into **Bot** sub-tab list refreshes (**Triggers & Timers**, **Commands & Voice**, **Queues & Variables**, and **Actions & Sub-Actions**) and the **Declare Variable** drawer toggle so adding or deleting items immediately resizes the upper section card and repositions lower cards without overlapping or requiring a window resize.
- **PoundControl Wasm & `/api/bot/run` Delay-Step Blocking**:
  - Removed `"run_immediately": true` from dynamic Bot Action calls in the PoundControl Wasm plugin (`integrations/poundcontrol-wasm/main.go`) so actions dispatch onto their configured queue instead of blocking the HTTP response and hitting the 5s Wasm timeout.
  - Added `Engine.RunActionAsync` (`internal/bot/engine.go`) and wired `POST /api/bot/run` (`Session.RunExternalBotAction`) and plugin RPC `OnRunBotAction` (`internal/app/session.go`) to dispatch asynchronously—routing `run_immediately: true` onto the built-in non-blocking `"concurrent"` queue so callers return immediately while preserving Panic Mute (`ClearQueues`) and shutdown cancellation.
  - Added disconnected-OBS logging in `execOBSSubAction` (`internal/bot/subactions.go`) when an OBS sub-action is skipped because OBS is not connected.
- **Unified Overlay Now-Speaking Display & Preview Reload Hangs**:
  - Fixed `/overlay` (`internal/ws/overlays/unified.html`) checking nonexistent `se.started` / `se.spokenText` protobuf fields instead of `se.finished` / `se.text`, restoring live Now-Speaking cards and `msg.state` hydration on the Unified Canvas.
  - Eliminated `/overlay/preview` reload hangs caused by HTTP/1.1 6-connection-per-origin exhaustion by removing `preview.html`'s duplicate `EventSource` (relaying canvas size and sync status via `postMessage`), closing all SSE/WebSocket connections on `beforeunload`/`pagehide` across overlays and `sdk.js`, deduplicating live `/overlay` reload/style events onto `/api/overlay/stream`, and returning immediately on Go SSE write errors (`internal/ws/overlay.go`, `internal/ws/overlay_subtitles.go`, `internal/ws/plugin_overlay.go`).
- **Raid & Gift Sub `%targetUser%` and Blank Shoutout Target Resolution**:
  - Stopped splitting synthetic event text (`"raided with N viewers!"`, `"gifted a subscription to ..."`) into `%arg0%` / `%targetUser%` on non-message, non-redemption platform triggers so `%targetUser%` preserves the raiding streamer on Raid events (and the recipient on Gift Sub events) and blank **Send Shoutout** / **Lookup User** targets resolve cleanly to the raider.

---

## v0.4.1 — 2026-12-01

### Added
- **Bot Automation: `Lookup User` Platform Action**:
  - Added Twitch Helix user-existence lookup with a bounded in-memory TTL cache (10m found / 60s missing; transient network/HTTP errors not cached), populating `%lookupExists%`, `%lookupUser%`, `%lookupDisplayName%`, and `%lookupUserId%` so **If / Else** steps can branch cleanly without aborting when a user does not exist.
- **Bot Automation: Action `Test Run Variables`**:
  - Added an optional per-action **Test Run Variables** table in **Edit Action** injected only when pressing **Test Run**, automatically deriving `%targetUser%` (with leading `@` stripped), `%rawInput%`, and `%displayName%` unless explicitly overridden.
- **Bot Automation: Foldable Action Groups**:
  - Added an optional **Group** field on Actions to organize them into collapsible sections on **Bot → Actions & Sub-Actions** (with **Expand All / Collapse All**, `Ungrouped` bucket when mixed, and `Group / Action` display in sub-action target selectors).
- **Bot Variable Helper Category Filter**:
  - Added a category pulldown (`All Categories`, `Global`, `Session`, `Action`, `User`, `Arguments`, `Lookup`, `Loop`, `OBS`, `Plugin`, `Event & Chat`) next to the search filter in the `?` Template Variables dialog, along with widened token chips so long list expressions fit cleanly.
- **Bot Variable Reset & Delete Confirmation Gates**:
  - Added confirmation dialogs with current/default value previews before resetting a declared variable, clicking **Reset Session Vars**, or deleting declared, runtime, or per-user variables.
- **Documentation & Guides (`docs/actions.html`, `docs/getting-started.html`, `docs/automation.html`)**:
  - Added a dedicated **Bot Actions, Arguments, Variables & Recipes** guide (linked from `README.md` and site navigation), streamlined cross-platform Getting Started steps for Windows, macOS, and Linux, added verified-user `!addstreamer` / `!so` recipes, and added new Settings and Bot screenshots (`settings-audio-input.png`, `settings-audio-output.png`, `settings-audio-sounds.png`, `settings-speech-recognition.png`, `bot-action-edit.png`, `bot-vars-helper.png`).

### Changed
- **Settings Navigation Redesign & Audio/Speech Consolidation**:
  - Redesigned the Settings sidebar into grouped sections (`General`, `Audio & Speech`, `Chat & Rules`, `Platforms`, `Integrations`, `Plugin Settings`), added a breadcrumb header bar (`Settings › Group › Section`) with an auto-save indicator, replaced heavy pill sub-tabs with clean underline tabs, added a dimmed backdrop scrim for the type-ahead Settings search overlay, tightened header-only `SectionCard` spacing, and increased muted slate text contrast.
  - Added a dedicated **Audio & Devices** Settings tab consolidating shared **Microphone Input** (with active consumer badges for Mic Ducking Gate, Speech Recognition, Live Subtitles, and Bot Voice Commands), **Audio Output Device**, and **Sounds & Alerts** (offline alert chime, wake activation beep with test button, translation chime, and ignored-mention chime) with quick-jump summary strips from dependent tabs.
  - Renamed **TTS & Audio** to **Text-to-Speech** and split **Speech Recognition** (Whisper & Voice Detection) into its own dedicated Settings tab separate from **Subtitles** (OBS overlay captions).
- **TikTok Connector Typed Events & Graceful Client Lifecycle (`gotiktoklive v0.0.5-tc.3`)**:
  - Upgraded `gotiktoklive` to `v0.0.5-tc.3` for HTTP keep-alive connection reuse, first-class typed `EmoteChatEvent`, `SubNotifyEvent`, and `BarrageEvent` handling (removing raw debug-handler protobuf decoding), and graceful shutdown via `DisableInterruptHandler` and explicit `tt.Close()` on disconnect.

### Fixed
- **Clean Shutdown & Exit Deadlock Prevention**:
  - Fixed microphone capture (`CaptureMonitor`) exit deadlocks by moving `malgo` device and context teardown out from under `CaptureMonitor.mu`.
  - Made `Session.Close()` idempotent, closed the STT/Whisper helper engine before waiting on `sttWg` so in-flight transcriptions unblock immediately, switched `MainWindow` cleanup to non-blocking `atomic.Bool`, and added a 3-second final subsystem shutdown timeout so closing TownCrier never hangs.
- **Invisible Display-Name Fallback for TTS & TikTok**:
  - Added `chat.HasVisibleText` filtering to reject whitespace, control characters, combining marks, zero-width format runes, and invisible Hangul/Braille blank fillers (`U+3164`, `U+2800`) so TTS spoken-name resolution and TikTok user extraction fall back cleanly to the viewer's username/handle.
- **Bot Typed Variable, List Accessor & Condition Selectors**:
  - Auto-promoted misclassified JSON-array bot variables to `list` on config load and normalization.
  - Fixed the **Set Variable** editor top-to-bottom layout, restricted **For Each** `List Source` and **Set Variable** editors to typed variable selectors (locking variable types against accidental changes), added human-readable list accessors (`.join`, `.count`, `.first`, `.last`) and typed token lists in the variable helper modal, and added `true` / `false` suggestions for `%lookupExists%` in **If / Else**.
- **Bot Chat Command Trigger Width & Compact Voice Command Wake Badge**:
  - Replaced the fixed `82` px trigger column in **Bot → Commands & Voice → Chat Commands** with a dynamic minimum-width column (`minWidthLayout`) so longer triggers (such as `!addstreamer`) never overlap the command name while keeping rows aligned.
  - Replaced the full comma-separated wake keyword list on each **Whisper Voice Commands** row with a compact **Requires Wake Word** badge.

---

## v0.4.0 — 2026-11-30

### Added
- **Type-Ahead Settings Search (`Ctrl+K` / `Ctrl+F`)**:
  - Added a live sidebar search bar across all enabled Settings tabs, subsections, cards, and controls with multi-token ranked matching, keyword aliases, direct jump-to-subsection scrolling, and temporary Sky Blue card highlighting.
- **Bot Automation: `For Each` Loops, List Variables & Twitch Platform Actions (#168, #169, #172, #174)**:
  - Added **For Each (Loop Over List)** sub-action (#174) and **List / Array** variables with atomic **Set Variable** mutations and **If/Else** item membership checks (#172).
  - Added `Argument` scope and regex extract/replace transforms in **Set Variable** (#168).
  - Added **Platform Action** sub-action with Twitch shoutout, clip creation, stream marker, and channel info updates, including stop-on-error validation (#169).
  - Added a **Case-Insensitive** comparison option to **If/Else** conditions and fixed `!=` evaluation consistency (#167).
- **Ignore-Translation Phrases**:
  - Added configurable ignore-translation phrases with `[a,b]` array expansion and repeated-letter elongation matching in **Settings → Translation** so slang, emotes, and recurring catchphrases aren't unnecessarily translated.
- **Chat Overlay Session Auto-Clear & Auto-Fade**:
  - Automatically clears standalone (`/overlay/chat`) and unified (`/overlay`) chat overlays when a new livestream session starts or rolls over, and adds a configurable **Auto-Fade** timer in **Settings → OBS & Overlays → Live Chat**.
- **Ignore Broadcaster Filter**:
  - Restored the **Ignore Broadcaster** toggle in **Settings → Rules & Safety → Bot Filtering** to mute broadcaster self-chat from TTS while preserving bot commands and plugin dispatch.

### Fixed
- **Bot Queues & Variables Live Refresh (#173)**:
  - Automatically refreshes **Bot → Queues & Variables** whenever bot variables change or the sub-tab is selected.
- **Bot Sub-Action Summary Wrapping (#166)**:
  - Wraps long Bot sub-action step summaries cleanly without overlapping row action buttons.
- **Logs Wrapping, Unmounted Settings Layout & Concurrency Races (#170, #171)**:
  - Fixed multi-line clipping and long-token column overflow in Logs, replaced unmounted Settings `AppTabs` to prevent layout corruption when toggling subsystems, serialized `MainWindow` and platform tab UI updates under `uiRenderMu` (#171), and cleanly tracked/drained coalesced live log render timers (#170).
- **In-App Update Dialog & Launch Window Stability**:
  - Sanitized Markdown images and image-comparison tables in the **Update Available** dialog so release notes never overflow the footer or action buttons.
  - Kept the startup Launch Status checklist compact (`✓ Neural TTS: Ready` with ellipsis truncation) so multi-engine setups do not stretch the splash window.

---

## v0.3.1 — 2026-11-29

### Fixed
- **Live Log Pop-Out Pagination & Chunked History Loading**:
  - Replaced the hardcoded 50-row query limit in zero-chrome `"All Events"` / Live Log pop-out windows with automatic scroll-triggered chunked loading (`100` rows per chunk) and a fallback **Load Older Events** footer control, while preserving user-scrolled history during live tail updates.
  - Added a configurable page-size selector (`50 / 100 / 250 / 500` per page) and `Page X of Y` indicator to **Logs → Search History**.
- **Summary Totals Banner Scope & Gift Currency Guard**:
  - Updated the Live Log summary totals banner label to display `All Sessions:` instead of `This Session:` when viewing all sessions.
  - Tightened `QuerySummary.AccumulateRow()` so non-TikTok `gift` events without `DIAMONDS`/`DIAMOND` currency no longer increment `TotalDiamonds`.
- **Chat Panel UI Scaling (200%–300%) & Viewport-Aware Table Columns**:
  - Updated `timeMutedTheme` and `linkUserTheme` to inherit `ScaledChatTheme`, scaled summary/alert/translation/`TTS Status` pills and `userBadgeCellLayout` spacing (wrapping role badges cleanly below usernames on tight widths), and clamped fixed table column widths proportionally so `Message` and `TTS Status` stay visible without horizontal overflow on `860×514` and `1280×720` windows.
- **Compact Chatter Moderation Modal Layout**:
  - Removed the redundant `"Chatter Moderation"` title header and empty top padding, switched the modal to a responsive `widget.NewModalPopUp` border layout so recent messages fill available space cleanly on smaller pop-out windows, and kept modal role badges at `100%` scale.

---

## v0.3.0 — 2026-11-29

### Added
- **Dual-PC LAN Interface Binding, Stream-Safe Overlay URLs & Keyring Auth Tokens**:
  - Added dual-PC LAN interface binding and stream-safe overlay URL selection for the local control/overlay server, plus an alphanumeric auth token generator backed by OS keyring storage.
- **Chatter Moderation & Profile Modal**:
  - Replaced the inline chat Mod Controls column with clickable sky-tinted usernames that open a Twitch-style Chatter Moderation & Profile modal showing recent messages with **Delete**, **Timeout...**, **Ban User...**, **Local TTS Mute/Unmute**, **Assign Voice**, and **Open Profile** actions.
- **OBS Mic Mute Sync for Voice Subtitles & Bot Automation**:
  - Added automatic OBS microphone mute synchronization for offline voice subtitles, OBS mute bot triggers, and a Closed Captions (CC) bot sub-action.
- **Unified OBS Canvas Z-Index Reordering, Optional Borders & Live Reload**:
  - Added drag-to-reorder canvas layer z-index controls, optional card borders, and a live OBS reload stream across the Unified OBS Canvas and Visual Style Designer.
- **Channel Points, Bits Power-Ups & Cross-Platform Bot Trigger Reactions**:
  - Added Twitch Channel Points custom reward listing, Bits Power-Ups (`channel.bits.use` / `automatic_reward_redemption.add` with dedup fallback), Kick Kicks currency & custom rewards, TikTok gift catalog & Like events, and YouTube membership tier enrichment for bot triggers.
  - Added `any_paid`, min/max amount ranges, item filter modes, per-user cooldowns, `ConsumeTTS`, `redemption_status` sub-actions, a dynamic Trigger Editor with a live **Test** button, alphabetical sorting for Actions & Whisper Voice Commands, and default-collapsed Action steps with **Expand/Collapse All**.
- **Live Partial Voice Subtitles & Overlay Styling Controls**:
  - Added real-time partial caption streaming for offline Whisper subtitles with provisional display modes, progressive stabilization, and rolling box scroll, along with text outline, alignment, overflow controls, and canvas centering across the Unified OBS Canvas (`/overlay`), Subtitles Overlay (`/overlay/subtitles`), and Visual Style Designer (`/overlay/designer`).
- **Isolated Documentation Screenshot Generator (`./build.sh screenshots`)**:
  - Added a `docshots`-tagged UI screenshot generator (`internal/ui/docshots_test.go`) to capture and refresh website documentation screenshots cleanly.

### Changed
- **Major Desktop UI Redesign & Visual Polish**:
  - Redesigned TownCrier's Obsidian Slate desktop interface across multiple passes with elevated section cards, high-contrast color tokens, crisp SVG icons (including fixed top-nav Bot icon polarity), status pills, Super Chat left stripe, distinct `⇄` translation & `⊘ Filtered` badges, a refined live pop-out activity table, a live system overview on the Dashboard, centered OBS overlay links, an unclipped Bot variable grid & collapsible declaration drawer, and layout/truncation fixes across Dashboard, Logs, Bot, Viewers, Plugins, Rules & Safety, Template Variables, and Settings tabs.
- **Documentation (`mrpoundsign.com/TownCrier`, #160)**:
  - Updated `README.md`, GitHub Pages (`docs/index.html`, `docs/getting-started.html`, `docs/features.html`, `docs/api.html`, `docs/automation.html`), and regenerated all 23 documentation screenshots in `docs/screenshots/` covering Plugin ABI `v1.1.0`, `overlay.widgets.v1`, emote overlays, and the redesigned UI.

### Fixed
- **Unified OAuth Token Lifecycle & Twitch EventSub Hardening**:
  - Added a shared `pkg/platform/oauth.TokenManager` across Twitch (broadcaster & bot), Kick, and YouTube to serialize concurrent token refreshes, deduplicate stale 401 retries, preserve credentials on transient errors, and run proactive background refresh plus Twitch `/oauth2/validate` checks, alongside EventSub 401 recovery, keepalive read deadlines, revocation handling, and Helix 401 retries.
- **Plugin Event Dispatch Bot & Ignored Viewer Filtering**:
  - Filtered known bots and ignored viewers before dispatching platform events to plugins.
- **TikTok Viewer Handles & Profile URLs (#162)**:
  - Extracted viewer `DisplayId` (`@handle`) on TikTok events and validated TikTok profile URLs so clickable viewer profile links resolve reliably.
- **External URL Opening on Windows (#161)**:
  - Switched external link opening in the UI to Win32 `ShellExecuteW` on Windows so browser links open reliably without spawning console windows or failing on special URL characters.

---

## v0.2.0 — 2026-11-27

### Added
- **Unified Canvas & Style Designer Plugin Widgets (`overlay.widgets.v1`, #158)**:
  - Added the `overlay.widgets.v1` ABI across `proto/plugin/v1` and `sdk.js` so plugins (such as **CrowdDJ**) can render, style, and position custom widgets directly inside TownCrier's Unified OBS Canvas (`/overlay`) and Visual Style Designer (`/overlay/designer`).

### Changed
- **Compressed Setup & Portable Payloads (`appinstaller@v0.2.0`) & Windows Metadata**:
  - Switched build-time embedded payloads to zstd-compressed archives (`TownCrier-Setup.exe` reduced from ~139.5 MB to ~54.4 MB) with `.payload-sha256` fast-path caching for portable launches.
  - Migrated Windows executables to `go-winres` (embedding application icon, GUI DPI manifest, and version metadata) and added an OBS Studio Mode *Duplicate Scene* tip to the Zoom editor and `docs/automation.html`.

### Fixed
- **Native Emotes, Twitch Cheermotes & Embedded Overlay Assets (#157)**:
  - Fixed native platform emote and Twitch cheermote rendering across chat and overlays, and embedded overlay web assets directly into the binary.

---

## v0.1.1 — 2026-11-26

### Fixed
- **GitHub Actions Release Publishing**:
  - Added `GH_REPO` to the `Publish GitHub Release` step in `.github/workflows/release.yml` so checkoutless release publication runs cleanly on tag pushes.

### Changed
- **Documentation (`mrpoundsign.com/TownCrier`)**:
  - Expanded GitHub Pages (`index.html`, `features.html`, `api.html`) with configuration guides for the **Bot Automation Core**, **Voice Detection & Offline Whisper Subtitles**, **Plugin Platform** (sandboxed WASM & `.link.json` native plugins), **Unified OBS Canvas Overlay** (`/overlay`), and external deck endpoints (`/api/actions`, `/api/bot/run`, `/api/plugins/run`).

---

## v0.1.0 — 2026-11-26

### Added
- **Dual-Backend Protobuf Plugin Platform (`proto/plugin/v1`, `v1.0.0`)**:
  - Added pure-Go `wazero` sandboxed WebAssembly plugin hosting (`plugins/wasm/`) and loopback TCP native subprocess plugins (`plugins/native/` plus drop-in `.link.json` descriptors for companion apps like **CrowdDJ**) with SHA-256 trust gating in **Settings → Plugins**.
  - Added a Declarative Native Fyne UI engine (`ui.proto` keyed reconciler restoring `TextInput` focus/cursors), plugin-scoped OBS web overlays (`/plugins/<uuid>/*`), SQLite plugin KV persistence, and exported plugin actions for hardware decks.
- **Streamer.bot-Class Bot Automation Core (`Bot` Tab)**:
  - Added **Triggers → Execution Queues → Sub-Actions**, keyword & voice command matching, outbound chat/channel actions, explicitly declared **Global / Session / Per-Action** SQLite variables with a `%values%` Variable Reference pop-out, **If/Else** branch controls, **OBS Scene Conditions**, and live OBS WebSocket v5 discovery with cascading scene/source pickers.
  - Added friendly Action/Voice pickers (#150), configurable response voices for command speak actions (#153), and external automation endpoints (`GET /api/actions`, `POST /api/bot/run`, `POST /api/plugins/run`).
- **Voice Detection & Whisper Enhancements (#149, #151)**:
  - Consolidated Voice Detection master controls in **Settings → General → Voice Detection**, added a live **Whisper Transcript Tester**, phonetic voice matching, and **Wake Word** detection with audio chime feedback.
- **PoundControl WASM Bridge (`com.github.mrpoundsign.towncrier.wasm`)**:
  - Added a dynamic WebAssembly plugin distributed in release assets and PoundControl's Curated Catalog that discovers TownCrier Bot Automation and native plugin actions at startup, renders borderless 144×144 SVG deck tiles, and reports live state and Wear OS labels.
- **Dashboard Live Activity Feed & Application Log Viewer (#152)**:
  - Embedded a zero-chrome live activity feed directly on the Dashboard and added an **App Log** diagnostic viewer tab under **Logs**.
- **Concurrent Vertical & Horizontal YouTube Live Streams**:
  - Added simultaneous tracking for horizontal and vertical YouTube Live broadcasts with a stream-count badge and hover tooltips.
- **Component-Preserving Installer & Updater (`appinstaller@v0.1.0`)**:
  - Remember selected optional components across silent self-updates and added clean uninstall hooks.

### Changed
- **Layout, Toolkit & Release Pipeline**:
  - Set a larger default window size that remembers user dimensions across restarts, added section quick-links to Settings (#148), upgraded Fyne to v2.8.3, and unified GitHub Actions CI & SLSA OIDC release workflows.

### Fixed
- **WASAPI Playback Stall Auto-Recovery**:
  - Detects stalled Windows WASAPI output streams and automatically re-initializes playback without dropping chat continuity.
- **Concurrency & UI Stability (#147, #152)**:
  - Eliminated a mic-gate lost-wakeup race in `Queue.popNext()`, serialized OBS and condition editor `fyne.Do` UI updates to eliminate data races, fixed `logTableLayout` invalidation on in-place TTS status updates, and fixed license scrolling in the **About** dialog.

---

## v0.0.15 — 2026-11-22

### Added
- **Offline Voice Subtitles & Multi-Language OBS Overlay (#136, #137, #138, #139)**:
  - Added a bundled Vulkan-accelerated `whisper.cpp` helper (`towncrier-whisper.exe` on Windows, `towncrier-whisper` on Linux) supporting NVIDIA, AMD (including Ryzen Radeon Vega iGPUs), and Intel (HD/UHD iGPUs) adapters with zero runtime executable downloads, plus `GGML_VK_VISIBLE_DEVICES` isolation so **Integrated iGPU Only** mode never allocates VRAM on a discrete gaming GPU.
  - Added a shared microphone PCM sample tap (`CaptureMonitor.SetOnSamples`), offline Silero VAD neural speech segmentation, and 4 selectable quantized GGML Whisper models (**Whisper Large-v3-Turbo ~547 MB**, **Whisper Small ~181 MB**, **Whisper Base ~57 MB**, **Whisper Tiny ~31 MB**) with strict fail-closed SHA-256 verification and background upstream update detection via HuggingFace Git-LFS `X-Linked-Etag`.
  - Added concurrent multi-target translation (`TranslateMulti`) and bilingual/Taglish code-switching detection (`IsMixedTaglish`) so spoken utterances stream live stacked multi-language captions to `GET /overlay/subtitles`.
  - Added dedicated **OBS & Overlays**, shared **Translation**, and **Voice Subtitles** Settings sub-tabs with a Compute Device selector (locked with a callout until a GPU-ready GGML model is downloaded), CPU thread cap controls, and live subtitle preview.
- **Unified OBS Canvas Overlay (`/overlay`) & Tabbed Visual Style Designer (`/overlay/designer`)**:
  - Added `GET /overlay` combining the TTS "Now Speaking" card, Live Chat feed, and Voice Subtitles onto a single transparent OBS Browser Source with interactive drag/resize layout editing and live SSE updates.
  - Upgraded `GET /overlay/designer` into a module-aware tabbed style designer with per-module scoped CSS and unclipped live status badges.
- **Animated GIF & WebP Emotes in Event Logs and Dashboard**:
  - Upgraded Twitch emote URLs to `/default/dark/1.0` (with automatic normalization of legacy `/static/` SQLite entries) and added animated GIF and WebP (`VP8X`/`ANIM`/`ANMF`) decoding into pre-composited RGBA frames with 64px, 120-frame, and 32 MiB LRU caps plus `_v2` disk caching.
  - Added a single lockstep <=20 FPS animation coordinator strictly gated on viewport intersection, active tab, and pop-out window visibility, controlled by **Animate Emotes** (`Logging.AnimateEmotes`, enabled by default).
- **Punctuation Pause Handling & Ellipsis Speech Normalization**:
  - Preserved multi-dot ellipses (`…`) in `Sanitizer` so text like `all...blah` no longer collapses to `all.blah` and speaks `"dot"`.
  - Added calibrated mid-sentence pause handling for `—`, `…`, `--`, `..`/`...`, and spaced ` – ` across espeak-ng engines (Kokoro, Kitten, Piper) with 5ms fade ramps and speed-scaled 220ms seam pauses, inline `... ` markers for Supertonic, and a 120ms silent fallback for pure-punctuation utterances.
- **Local Control API Documentation & Live `pprof` Diagnostics**:
  - Added a Local Control API, WebSocket, and OBS overlay documentation reference for the website (`docs/`).
  - Exposed `/debug/pprof/*` endpoints (including on-demand mutex and block profiling) on the local HTTP control server.

### Changed
- **Per-User Voice Speed Multiplier (#140)**:
  - Changed per-user viewer voice speed overrides from absolute values into multipliers applied on top of the active global/platform default speed so adjusting global speech speed scales custom viewer speeds proportionally.
- **CI & Developer Workflow**:
  - Split rolling Go build caches in GitHub Actions, skipped pre-commit Go quality gates on non-Go commits, and configured `.github/workflows/release.yml` to automatically mark hyphenated version tags as GitHub Pre-releases.

### Fixed
- **UI Responsiveness & Instant Shutdown During Speech Transcription**:
  - Eliminated Windows `"Not Responding"` freezes after speaking by making `STT.Provider()` lock-free (`atomic.Value`), moving `syncVoiceSubtitles` engine initialization and teardown off the Fyne UI thread, coalescing 100 Hz WASAPI microphone level updates to 20 Hz, and terminating the `towncrier-whisper` helper immediately on `Close()`.
- **Re-Enabling Text-to-Speech in General Settings**:
  - Removed a duplicate `enableTTSCheck` widget assignment in `SettingsView` that prevented re-checking **Enable Text-to-Speech (TTS)** on the General tab from initializing the neural TTS engine when TownCrier launched with TTS disabled.
- **Event Log Query Timestamps**:
  - Preserved custom `Now` timestamps in `eventlog.Manager.Query` and updated UI log tests to use relative timestamps.

---

## v0.0.14 — 2026-11-14

### Added
- **Immediate Mid-Speech Pause, Resume & Sentence-Boundary Rewind**:
  - Added non-destructive WASAPI playback pause (`DevicePlayer.Pause`, `Resume`, `ResumeFromSentenceStart`, `RewindSentence`, and `MarkSentenceBoundary` in `pkg/audio/player.go`) that outputs silence immediately without dropping the active utterance buffer or causing audio clicks.
  - Added per-clause sentence boundary tracking across streaming and non-streaming synthesis (`pkg/queue/queue.go` and Voice Preview in `internal/ui/voice_picker.go`) so resuming speech automatically rewinds to the start of the interrupted sentence, while `RewindSentence` steps back across earlier sentences.
  - Background ONNX clause synthesis continues pre-buffering remaining clauses of the active message while paused for zero-latency resumption.

### Changed
- **Microphone VAD Gate Immediate Mid-Speech Pause Mode**:
  - Upgraded Microphone Priority Pause Mode (`pkg/queue/queue.go`) from holding between clauses to pausing active speech immediately mid-sentence as soon as microphone voice activity is detected, then resuming cleanly from the beginning of the interrupted sentence once the hold release timer expires.
  - Updated **Settings → TTS & Hardware → Microphone Priority** label to **Pause Speech While Speaking (Resume Sentence)** (with backwards-compatible parsing of legacy labels) and live status indicator to `• Speech Paused` (`internal/ui/settings.go`).
  - Updated **Dashboard** playback controls (`Pause Speech` / `Resume Speech` / `Unmute & Resume`) and live status display (`⏸️ Paused` and `🎙️ Paused (Mic Active)`) to reflect real-time manual and microphone-gated pause states (`internal/ui/dashboard.go`, `internal/ui/main_window.go`).

---

## v0.0.13 — 2026-11-12

### Fixed
- **YouTube Live Chat Moderation**:
  - Automatically normalize InnerTube short chat message IDs (`LCC.EhwKGk...` / `ChwKGk...`) into full YouTube Data API v3 message IDs (`LCC.Cjg...EhwKGk...`) when calling `DELETE /liveChat/messages`, allowing the Event Log "Delete Message" action to work seamlessly on Public and Unlisted livestreams.
  - Automatically invalidate stale cached `liveChatId` references on HTTP 404 responses during live chat moderation requests.
- **Live Log Pop-Out Tooltips & Chatter Name Hover Styling**:
  - Fixed an issue where floating mouseover tooltips in secondary/pop-out Live Log windows would not render until a chatter name was moused over, caused by Fyne skipping initial canvas caching for hidden container elements.
  - Fixed chatter name hover styling in the Event Log and Activity Feed so names preserve their base text style, underline on hover with pointer cursor, and revert cleanly to normal weight rather than getting permanently stuck bold.
  - Hardened database pre-migration backup rotation sorting to ensure chronological ordering across multi-backup bursts within the same second.

### Added
- **Detailed Moderation Error Logging**:
  - Added structured error logging in `towncrier.log` for chat message deletion, user timeout, and user ban actions across Twitch, YouTube, and Kick.
- **Privacy Policy & Google OAuth Security Disclosures**:
  - Added explicit data protection disclosures for sensitive Google OAuth data, covering HTTPS/TLS 1.2+ with PKCE S256 in transit, Windows Credential Manager DPAPI encryption at rest, and local memory lifecycle protection.

---

## v0.0.12 — 2026-11-10

### Added
- **OBS Browser Source Overlays & Visual Style Designer (#123)**:
  - Added `GET /overlay/tts` ("Now Speaking" Caption Overlay) with transparent Obsidian Slate styling, platform badges, voice tags, animated audio equalizer bars, and live position switching (`Bottom` / `Top`).
  - Added `GET /overlay/chat` (Filtered Live Chat & Alerts Overlay) powered by Server-Sent Events (`GET /api/overlay/stream`) and initial snapshot hydration (`GET /api/overlay/chat`), supporting live selection of any saved Live Log preset, optional Events Summary bar, and primary translated text with `🌐` original foreign text subtitle.
  - Added an interactive **Visual Overlay Style Designer** (`GET /overlay/designer`) with color pickers, opacity sliders, element visibility toggles (platform tags, platform-colored usernames, TTS status icons `🗣️`/`⏳`, original foreign text line `🌐`, voice badge, card borders), font scale, and corner radius — auto-saving directly to `config.json` and live-refreshing open OBS Browser Sources on the fly.
  - Added granular local web server feature toggles (`TTSOverlayEnabled`, `ChatOverlayEnabled`, and `Enabled` for External Control API & Elgato Stream Deck) so the local HTTP/WS server only runs when at least one feature is enabled and enforces strict route-level access control.
- **Anti-Spam & Chat Hygiene Filters (#126)**:
  - Added **Strip Zalgo & Excessive Combining Marks** (`strip_zalgo`) to remove stacked Unicode combining diacritics while preserving normal accented characters.
  - Added **Strip Braille & ASCII Art Spam** (`strip_ascii_art`) to strip Braille blank/dot art (`U+2800`–`U+28FF`), box-drawing/block art (`U+2500`–`U+259F`), and repeated symbol art before TTS synthesis.
  - Added **Multi-User Copypasta Deduplication** (`deduplicate_copypasta_window_seconds`: `Off`, `15s`, `30s`, `45s`, `60s`, `90s`, `2m`, `5m`, default `30s`) to suppress identical normalized chat messages repeated across multiple chatters while never dropping paid or alert events.
- **Clickable Chatter Profile Links**:
  - Made chatter usernames clickable with hover underlines across the Dashboard and Event Logs to open the viewer's Twitch, YouTube, Kick, or TikTok channel profile in the browser.

### Changed
- **Settings Tab Reorganization**:
  - Reorganized **Settings** into clearer sub-tabs: moved **Global Default Voice**, **TTS Output Mode & Auto-AFK**, and **Audio Output & Microphone Priority** into **TTS & Hardware**, and created a dedicated **OBS Overlays & External Control** card on **General**.

---

## v0.0.11 — 2026-11-09

### Added
- **Microphone Voice Activity (VAD) Gate & Audio Ducking (#124)**:
  - Added a low-latency WASAPI/miniaudio microphone capture monitor (`pkg/audio/capture.go`) with real-time RMS level metering, threshold detection (`-60 dB` to `0 dB`, default `-35 dB`), and configurable hold release delay (`100ms` to `2000ms`, default `400ms`).
  - Added two streamer speech priority modes in **Settings → Audio Output → Microphone Priority (Duck / Pause While Speaking)**:
    - **Duck TTS Volume**: Smoothly attenuates TTS output volume to a configurable ducking level (`5%`–`80%`, default `20%`) using click-free exponential per-sample smoothing (`pkg/audio/player.go`) whenever the streamer speaks into their microphone.
    - **Pause TTS Queue**: Holds new TTS messages from starting while the streamer is actively speaking (and pauses active playback buffer output) until the hold timer expires.
  - Added a live microphone dB meter and **🎙️ Speaking — Gating TTS** status indicator in the Settings tab.
- **Automatic Username Naturalizer (#121)**:
  - Added `chat.NaturalizeUsername` (`pkg/chat/filter.go`) to convert screen-name syntax into natural, human-sounding speech before TTS synthesis: strips decorative wrapper borders (`xX_ShadowWolf_Xx` → `Shadow Wolf`), splits `snake_case`, `kebab-case`, and `dot.separated` handles, splits `CamelCase` and acronym boundaries (`DarkKnight`, `TVGuy`), strips clan tags (`[CLAN]`, `{VIP}`), and drops trailing 3+ digit discriminators (`Wolf1998` → `Wolf`, `Alex_9821` → `Alex`) while preserving meaningful numbers (`Agent007`, `Player1`, `Wolf2`) and custom Pronunciation Dictionary overrides.
  - Added global and per-service **Naturalize Usernames** checkboxes (`speak_natural_names`, enabled by default).
- **Permitted Chatter Voices Selector & Per-Service Auto-Gender Overrides**:
  - Added an interactive **Permitted Auto-Assign Voices** checklist (`AllowedChatterVoices`) with **All**, **None**, **♀ Feminine**, and **♂ Masculine** quick-filter buttons, search filtering, and inline **🔊** voice preview buttons so streamers can curate the exact pool of voices used for deterministic chatter assignment.
  - Added per-service **Smart Gender Voice Matching** override controls on all platform tabs (Twitch, YouTube, Kick, and TikTok).
- **Voice Model Update Detection & 1-Click Updating in TTS Settings**:
  - Added `CheckInstalledModelsWithUpdates` (`pkg/tts/model_manager.go`) comparing installed `<modelDir>/.manifest.json` archive SHA-256 digests against the latest upstream GitHub Release digests (`k2-fsa/sherpa-onnx@tts-models`).
  - Added an **🔄 Update Available** status badge and **🔄 Check for Model Updates / ⬇ Install Model Updates** button in **Settings → TTS Engine & Model Management** to download, verify, extract, and hot-reload updated voice model packs in-place.

### Fixed
- **WASAPI Audio Output & Microphone Capture Device Routing**:
  - Fixed a device ID matching bug (`pkg/audio/device.go`) where `malgo.DeviceID` (which implements `fmt.Stringer` returning hex) was double-hex-encoded by `fmt.Sprintf("%x", dev.ID)` during device enumeration while `DevicePlayer` and `CaptureMonitor` compared against single-hex `hex.EncodeToString(dev.ID[:])`, causing selected non-default output/capture devices to silently fall back to the OS default device. Includes full backwards-compatible matching for existing saved `config.json` device IDs.

---

## v0.0.10 — 2026-11-09

### Added
- **Smart Gender Voice Matching & Viewer Pronoun Cache**:
  - Added shared viewer pronoun & gender inference (`pkg/chat/gender.go`, `pkg/chat/pronouns.go`) combining an asynchronous Alejo.io Twitch Pronoun API lookup cache, self-referential pronoun regex scanning, and an offline 360+ common first-name lexicon to automatically assign matching feminine, masculine, or neutral TTS voices to chatters.
- **Launch Window `"Skip & Launch App"` Recovery Option**:
  - Added a **Skip & Launch App** button on the Launch Status Window whenever an optional TTS model download fails at startup so users are never trapped in a `Retry / Quit` loop and can immediately enter the main application with their installed fallback models.
- **macOS `TownCrier.app` Application Bundle Packaging**:
  - Updated macOS release packaging (`./build.sh package-mac`) to assemble a complete, ad-hoc signed `TownCrier.app` bundle (`Contents/MacOS/TownCrier`, `Contents/Resources/icon.icns`, and `Contents/Info.plist`) inside `TownCrier-v0.0.10-darwin-arm64.tar.gz`.

### Fixed
- **Dynamic GitHub Release SHA-256 Digest Verification for Voice Models**:
  - Removed fragile hardcoded SHA-256 constants for `k2-fsa/sherpa-onnx` voice model archives (`tts-models` mutable release tag) in favor of querying GitHub's official Release API asset `digest` (`sha256:...`) dynamically during download and recording verified archive hashes in `<modelDir>/.manifest.json`. This fixes the Kokoro-82M SHA-256 mismatch caused by upstream re-uploading `kokoro-multi-lang-v1_0.tar.bz2` and `kokoro-int8-multi-lang-v1_0.tar.bz2` in-place.

---

## v0.0.9 — 2026-11-09

### Added
- **Automatic Foreign Chat Language Detection, Cascading Translation & `文A` Toggle (#119)**:
  - Added multi-provider foreign chat translation (`MyMemory`, `Google Cloud Translation`, `DeepL`, `LibreTranslate`, and `Local LLM / Ollama`) with automatic source language detection, configurable priority failover / round-robin load balancing, exponential backoff, and two-tier sentence caching (LRU memory + SQLite).
  - Added optional pre-speech translation indicator chime and inline `文A` original/translated text toggle in the Dashboard and Event Logs.
- **Coalesce Consecutive Spoken Messages from the Same Viewer (#122)**:
  - Added configurable **Coalesce Consecutive Messages** window (`Off`, `15s`, `30s`, `60s`, `90s`, `2m`, `5m`, default `45s`) globally and per platform so follow-up messages from the same uninterrupted speaker omit repeating `"<user> says"` while resetting automatically on intervening speakers, stream alerts, moderation events, or Panic Mute.
- **Guided Replacement Voice Assignment Wizard (#44)**:
  - Added an interactive **Reassign Voices to Disable Model Pack** wizard modal when unchecking an in-use TTS model pack or switching to a Performance Preset that disables an in-use pack, supporting quick bulk reassignment, voice previewing, per-item voice selection, and clearing custom overrides to inherit the Global Default Voice.
- **Portable `.zip` Backup Export, Selective Import & Schema Snapshots (#129)**:
  - Added unified `.zip` backup export (`towncrier-backup-YYYY-MM-DD-HHMMSS-v<version>.zip`) packaging scrubbed configuration (`config-backup.json`), WAL-checkpointed SQLite Event Log database (`events.db`), and optional application logs (`towncrier.log`).
  - Added `.zip` and `.json` backup import supporting Selective Merge (per-section toggles), Full Restore (with local PC audio device, hardware preset, and file path preservation), and in-place `events.db` restoration.
  - Added automatic schema-versioned snapshots (`config.YYYY-MM-DD-HHMMSS-v<schema>.json` and `events.YYYY-MM-DD-HHMMSS-v<schema>.db`) and startup schema regression detection for safe downgrades.
- **Documentation & Privacy Disclosures**:
  - Added comprehensive Features & Configuration Guide (`docs/features.html`), sticky left sidebar navigation across the documentation site, and updated Privacy Policy disclosures covering optional translation providers and local backups.

### Changed & Optimized
- **Event Log Scrolling, `Config.Clone` & UI Hot-Path Optimizations (#130)**:
  - Replaced JSON marshal/unmarshal round-tripping in `(*Config).Clone()` with a native deep copy (`slices.Clone` / `maps.Clone`) and added zero-allocation `Session.ChatScale()`, eliminating 87% of UI thread CPU time when scrolling the Event Logs.
  - Cached row geometry and `MinSize` on `*logTableLayout` and skipped redundant `Move`/`Resize` passes in `panelWidthClampLayout` during scroll ticks.
  - Added thread-safe in-memory read caching to `secrets.KeyringStore` to avoid repeated OS Credential Manager syscalls when rendering log moderation icons.
  - Debounced master volume slider config persistence and avoided re-synchronizing platform connectors on volume adjustments.
  - Eliminated redundant synchronous SQLite queries when switching to the Settings or Logs tabs, and deferred `DashboardView` activity feed widget rebuilds while the Dashboard tab is inactive.
  - Added `-pprof` and `-cpuprofile` CLI flags to `cmd/towncrier` for runtime performance profiling.

---

## v0.0.8 — 2026-11-06

### Added
- **TTS Output Modes, Auto-AFK Detection & Global Mode Toggle Hotkey (#109)**:
  - Added three TTS Output Modes (`Always On`, `Auto-AFK`, and `Always Off`) selectable from the Dashboard header and Settings.
  - Added cross-platform OS input inactivity detection (`GetLastInputInfo` on Windows, X11/idle fallback on Linux/macOS) to automatically enable TTS while away from keyboard (`Auto-AFK`) and immediately silence/flush pending speech when returning to the keyboard/mouse.
  - Added configurable global hotkey (`Ctrl+Shift+T` by default) to cycle TTS Output Modes from anywhere.
- **Alert Sound Engine for Inactive TTS (#110)**:
  - Added built-in 24kHz harmonic chime synthesizer, native RIFF/WAVE decoder, and pure-Go MP3 decoder (`github.com/yatagai-mm/byrd`) with 3-second cooldown protection to play a subtle audio notification when chat messages arrive while TTS speech is inactive (`Always Off` or `Auto-AFK` while active at desk).
- **Dual-Mode Protocol Buffers WebSocket & HTTP REST Control Server (#111)**:
  - Added local control server (`internal/ws`) supporting both binary Protocol Buffers (`proto/control/v1/control.proto` via `/ws?format=protobuf`) and JSON (`/ws`), plus HTTP REST endpoints (`/api/status`, `/api/speak`, `/api/mode`, `/api/panic`, `/api/queue`, `/api/volume`) with optional Bearer token authentication.
- **Elgato Stream Deck Plugin, Version Checking & 1-Click Installer (#112)**:
  - Added native TypeScript Elgato Stream Deck plugin (`com.github.mrpoundsign.towncrier.sdPlugin`) communicating over binary Protocol Buffers WebSocket with 5 hardware actions (`TTS Output Mode`, `Emergency Panic Mute`, `Speech Queue Control`, `Custom TTS Announcement`, and `TTS Master Volume` with Stream Deck + rotary dial support) and dynamic Obsidian Slate SVG key rendering.
  - Added 1-click **Install / Update Elgato Stream Deck Plugin** button with installed version checking in Settings > General & Audio and as an optional component in `TownCrier-Setup.exe`.
- **Unified Setup Installer, Uninstaller & SHA-256 Self-Updater (#113)**:
  - Integrated `github.com/mrpoundsign/appinstaller` to build `TownCrier-Setup.exe` (`-tags nosherpa`) with optional TTS voice model pre-downloading and SHA-256 verified GitHub Release self-updates.
- **Optional `@mention` & Reply Filtering with Alert Sound (#116)**:
  - Added global and per-platform filtering to ignore `@mentions` and replies directed at other users (`Off`, `Ignore Replies Only`, `Ignore Replies & Leading @Mentions`, `Ignore All @Mentions & Replies`) while still speaking messages mentioning the streamer's own channel name.
  - Added an optional toggle to play the notification alert sound when a message is skipped by the `@mention`/reply filter.
- **Granular Per-Setting Global vs. Override Pulldowns on Platform Tabs (#118)**:
  - Replaced the single all-or-nothing platform override checkbox across Twitch, YouTube, Kick, and TikTok tabs with individual `Use Global (...)` / `Override` pulldowns for each chat rule (`Speak Names`, `Speak Platform Name`, `Speak Emotes & Emojis`, `Deduplicate Emotes`, `Max Duplicate Words`, and `Ignore @Mentions & Replies`).
- **Redesigned Application, Website & Stream Deck Icons**:
  - Updated `assets/icon.svg`, `assets/icon.png`, `assets/icon.ico`, `docs/icon.png`, and the Stream Deck plugin icon to a high-contrast Obsidian Slate & Electric Sky Blue vintage analog megaphone with conically-skewed Varsity `TC` lettering.

### Fixed
- **YouTube Private & Testing Stream Support via OAuth (#117)**:
  - Added YouTube Data API v3 `liveBroadcasts.list(mine=true)` fallback and `liveChat/messages` polling when OAuth is connected so private and unlisted testing streams are detected and read aloud alongside public InnerTube streams.
- **TikTok Live Offline Polling Quota Protection (#114)**:
  - Added lightweight HTML room status pre-check before invoking `gotiktoklive.TrackUser` so offline polling does not consume EulerStream sign API quota, plus detailed WebCast diagnostics.

---

## v0.0.7 — 2026-10-25

### Added
- **Live Stream Detection & Session Resumption (#102)**:
  - Added proactive live stream checking on startup across Twitch, Kick, and YouTube with a 5-second launch timeout.
  - Automatically resumes recent stream log sessions if within a configurable window (default 60 minutes) of the last recorded log entry.
  - Automatically finalizes dangling / crashed sessions older than 1 hour upon stream offline confirmation.

### Changed & Optimized
- **Chat Log Row Rendering Widget Caching (#103)**:
  - Cached parsed row widgets in the Live Log panel to eliminate redundant widget allocations and UI thread lag during chat bursts.

---

## v0.0.6 — 2026-10-25

### Added
- **Cross-Platform macOS (OSX) Support (#105)**:
  - Added native macOS build automation (`./build.sh mac` and `./build.sh package-mac`) and GitHub Actions release jobs on `macos-latest` (arm64 Apple Silicon and x86_64 Intel) using `github.com/k2-fsa/sherpa-onnx-go-macos`.
  - Added `DYLD_LIBRARY_PATH` runtime library resolution to the standalone single-file launcher (`cmd/launcher/main.go`).
  - Implemented dynamic, sorted checksum generation matching `InkAnim` (`checksums.txt` and `SHA256SUMS.txt`).
  - Added automated GitHub Pages (`docs/`) deployment on merges to `main` (`.github/workflows/pages.yml`).
- **Duplicate Word Limit & Once-Per-Sentence Emote/Emoji Spam Protection (#100)**:
  - Grouped Unicode emojis under the "Speak Emotes & Emojis" rule (`SpeakEmotes`); disabling it strips both platform emotes and Unicode emojis from TTS.
  - Enforced strict once-per-sentence deduplication for emotes and emojis to collapse bursts (`"😂😂😂😂"`) and repeating patterns (`"😂🔥😂🔥"`, `"Kappa LUL Kappa LUL"`) to a single occurrence while allowing fresh occurrences in subsequent sentences.
  - Added consecutive duplicate words capping (default max 2 repeats, e.g. `"what what what what"` &rarr; `"what what"`), preserving sentence punctuation.
  - Added `DeduplicateEmotes` and `MaxDuplicateWords` controls in Settings > Global Chat Rules with full per-platform override support across Twitch, Kick, YouTube, and TikTok tabs.
- **Chat Log Moderation Controls across Twitch, YouTube & Kick (Epic #90, #91, #92, #93)**:
  - **Twitch**: Added Delete Message, Timeout Chatter (1m, 5m, 10m, 1h, 24h), and Permanent Ban actions directly from Chat Log hover icons and context menus. Integrated Twitch AutoMod Held-for-Review queue with Approve/Deny buttons, automatic local TTS speech purging, and auto-disconnection on 401 token invalidation.
  - **YouTube**: Added YouTube Desktop OAuth 2.0 PKCE with local loopback callback, multi-profile selector with Google avatar and channel name display, and Chat Log moderation (Delete Message, Timeout 5m, Permanent Ban/Hide Chatter).
  - **Kick**: Added Kick OAuth 2.1 PKCE authorization with PKCE code challenge and token persistence in Windows Credential Manager. Added Kick Public API v1 channel and live stream detection (`/public/v1/channels/{slug}` and `/public/v1/livestreams`), plus Chat Log moderation (Delete Message, Timeout Chatter, Ban User).
  - **Local TTS Mute**: Added a one-click local TTS mute toggle per chatter to immediately silence and drop future speech without affecting platform moderation.
- **Twitch Full Helix & EventSub WebSocket Mode (#95)**:
  - Added authenticated Twitch Helix API integration and EventSub WebSocket connection when OAuth is connected, automatically resolving broadcaster channel name and hiding manual channel input.
- **YouTube Gifts (Jewels) Support (#94)**:
  - Added YouTube Gift (Jewels) detection and parsing in the InnerTube chat parser (`liveChatSponsorshipsGiftPurchaseAnnouncementRenderer` / jewels payload), with notification alerts, speech templating, and live log rendering.
- **Independent Chat Panel Scaling (#89)**:
  - Added independent chat panel scaling controls (`ChatScale`) with quick presets (`80%`, `100%`, `125%`, `150%`) and custom percentage adjustment for Dashboard and Pop-out Live Log windows.

### Fixed
- **Thread Safety in Emote Widgets (#105)**:
  - Added read-write mutex synchronization to `emoteInlineWidget` to eliminate data races between asynchronous emote downloads and concurrent Fyne widget layout passes.
- **Shutdown Deadlock, UI Live-Tail Storm & Single-Instance Guard (#96)**:
  - Released `Session.mu` before invoking connector and queue `Start`/`Stop`/`Close` methods to eliminate lock-inversion deadlocks during application shutdown and config reloads.
  - Coalesced live-tail UI rebuilds with a 15ms debounce window and deferred widget rebuilds while the Logs tab is hidden to eliminate UI thread lockups during chat bursts.
  - Added a 3-second shutdown watchdog in `MainWindow.SetCloseIntercept` to guarantee window close never hangs.
  - Added an OS-level single-instance process guard (`Local\TownCrier_SingleInstance_Mutex` on Windows, flock on Unix) to prevent accidental duplicate running instances.
  - Fixed Kick Pusher error 4001 loops with exponential backoff, updated Pusher app key, and added channel ID lookup link.
- **Strict Configuration Test Isolation & Explicit Locations (#87)**:
  - Replaced implicit empty string (`""`) path fallbacks with an explicit `config.Store` interface and `config.Locations` type (`ProductionLocations()`, `TestLocations()`, `NewMemoryStore()`).
  - Added strict test-time protections preventing tests from ever accessing or overwriting the host user's production configuration in `%APPDATA%` / `~/.config`.
  - Wired `config.Store` into `app.NewSession` and `cmd/towncrier/main.go`, and updated all unit tests across the repository to execute in isolated temporary directories or in-memory stores.

---

## v0.0.5 — 2026-10-22

### Added
- **Stream Event Notifications & Watch Streaks across Platforms (#81)**:
  - **Twitch**: Added event capture and speech synthesis for Watch Streaks (`viewermilestone`), Automatic Channel Point Rewards (`highlighted-message`, `gigantified-emote-message`, `animated-message`), Sub Upgrades & Pay-It-Forward (`primepaidupgrade`, `giftpaidupgrade`, `anongiftpaidupgrade`, `standardpayforward`, `communitypayforward`, `extendsub`), Bits Badge Tier milestones (`bitsbadgetier`), Charity Donations (`charity_donation`), and Chat Announcements (`/announce`).
  - **Twitch EventSub v1 Notifications**: Integrated EventSub `channel.chat.notification` v1 alongside IRC with automatic message ID deduplication to ensure zero duplicated alerts.
  - **YouTube**: Added incoming Raids / Live Redirects (`liveChatBannerRedirectRenderer`), Gift Membership Recipient notices (`liveChatSponsorshipsGiftRedemptionAnnouncementRenderer`), and YouTube Giving Charity Donations (`liveChatDonationAnnouncementRenderer`).
  - **TikTok**: Added Subscription, Resubscription, and Gifted Subscription notification rows in the TikTok tab UI, and captured Stream Shares (`USER_SHARE`).
  - **Kick**: Added Channel Reward Redemptions (`RewardRedeemedEvent` / `ChannelPointRedemptionEvent`) and expanded multi-recipient usernames in `GiftedSubscriptionsEvent`.
  - **Template Help Reference Dialog**: Added `(?)` interactive help buttons next to all notification speech template fields opening a full template variables reference and example preview modal.
- **Blocking Modal Dialog for Voice Model Downloads (#83)**:
  - Added a full-window modal blocking dialog that disables user clicks and keyboard navigation across the entire application while downloading and unpacking voice model packs or switching hardware presets.
  - Features real-time multi-model step tracking (e.g. `Model 1 of 2`), determinate progress bar with downloaded MB / total MB and percentage, clean cancellation/abort handling, automatic dialog dismissal, and seamless TTS multi-engine reload.
- **Optional Text-to-Speech (TTS) & Fast Launch (#84)**:
  - Made neural TTS an optional, independently toggleable subsystem (`config.TTSConfig.Enabled`). When disabled at launch, Kokoro download checks and ONNX neural model RAM allocation are completely skipped (<100ms startup, near-zero baseline RAM footprint).
- **Optional Event Logging (#84)**:
  - Made Event Logging an optional, independently toggleable subsystem (`config.LoggingConfig.Enabled`). When disabled, SQLite event logging and broadcast stream session tracking are bypassed while fully preserving retention policies and database history.
- **TTS-Disabled Outcome Status (#84)**:
  - Inbound chat and alerts arriving while TTS is disabled are logged with outcome `OutcomeTTSDisabled` (`🔇 TTS Disabled`) and surfaced in the live activity feed without entering the speech synthesis queue.
- **Application Features Card & Dynamic UI Removal (#84)**:
  - Added master toggles for TTS and Event Logging in **Settings → General & Audio** that cleanly remove (rather than grey out) non-applicable UI components:
    - Disabling TTS dynamically removes the *TTS & Hardware* and *Rules & Safety* sub-tabs, hides *Global Default Voice* and *Audio Output Device* cards, hides header volume controls and the emergency panic mute button, hides Dashboard playback controls, and hides platform read rules and notification speech templates.
    - Disabling Event Logging dynamically removes the *Event Logs* settings sub-tab and hides the top-level *Logs* header navigation button.

### Changed
- **Memory Impact Graph & Realistic Base App Calibration**:
  - Calibrated the base application memory baseline to 450 MB (accounting for Go runtime, Fyne/OpenGL windowing, Miniaudio WASAPI contexts, and SQLite cache).
  - Recalibrated additive per-model RAM numbers (Kokoro GPU ~850 MB active, Supertonic ~150 MB, Kitten Mini ~170 MB, Kitten Nano ~95 MB, Piper ~115 MB) so stacked memory breakdown graphs and preset labels accurately represent real-world Windows process working set.
- **Relocated Bot Filters to General & Audio (#84)**:
  - Moved the **Bot Filters** card (Ignore Known Stream Bots + Custom Bot Usernames) into **Settings → General & Audio** so bot management remains accessible even when TTS is disabled, ensuring full support for the **🤖 Hide Bots** filter in Event Logs.

---

## v0.0.4 — 2026-10-20

### Added
- **Saved Live Logs & Zero-Chrome Pop-Out Windows**: Added a **Live Logs** sub-tab under **Logs** with savable filter cards (pre-seeded with **Latest Session** and **All Events** defaults) that launch dedicated zero-chrome floating windows with real-time live tail updates and optional per-view Alerts Summary banners.
- **Latest Session Auto-Switching & Multi-Session Search**: Added a **Latest Session** filter option that automatically switches to newly started broadcast sessions as messages arrive, plus multi-session selection (`☑`) in **Search History** to filter across any combination of recorded streams.
- **Stream Sessions & Automatic Live Detection**: Automatically tracks broadcast sessions for Twitch and Kick streams with session start and end times, duration, message volume, alert totals, and unique chatter counts. Existing historical events are automatically grouped into past sessions based on a 4-hour inactivity gap, backed by automated pre-migration database backups (`events.db.bak`).
- **Chat Logs Stream Session Selector & Totals Banner**: Added a **Stream Session** selector dropdown to the **Logs** tab to jump directly between past broadcasts or the current live session, an **HH:MM:SS** stream-elapsed time range filter to isolate specific moments, and a sticky summary banner displaying total events, chat messages, stream alerts, and unique chatter counts.
- **Platform Connection Badges**: Added live platform icons in the top application header with crisp vector status indicator dots and hover tooltips showing real-time connection state for Twitch, YouTube, TikTok, and Kick.
- **Expanded Twitch & Kick Stream Events**: Added full speech synthesis and event logging for Twitch Raids, Channel Points redemptions, Charity donations, and Hype Trains, as well as Kick Subscriptions, Gifted Subs, and Channel Hosts.
- **TikTok & YouTube Gift and Sticker Rendering**: Displays YouTube Super Stickers and TikTok gifts (including Heart Me and Barrage gifts) as inline graphics in the **Dashboard** and **Logs**, powered by automatic TikTok gift catalog synchronization and disk caching.
- **Kokoro v1.0 Voices & International Pack**: Added all Kokoro v1.0 English voices (34 voices across American and British accents) and an optional Kokoro International voice pack supporting Japanese, Mandarin, Spanish, French, Hindi, Italian, and Brazilian Portuguese.
- **Built-in Profanity Filter**: Added a built-in bad words list in **Settings → Rules & Safety** with a single toggle checkbox ("Block common profanity & slurs") to easily suppress inappropriate language without manual entry.
- **TikTok Fan Club Filter & Super Fan Support**: Added a configurable minimum Fan Club level threshold and Super Fan role option in the **TikTok** tab to allow streamers to restrict TTS to loyal community members.
- **Twitch & Kick Follower Role Gating**: Added a **Follower** role checkbox under **Role Gated** on the **Twitch** and **Kick** tabs, backed by an on-demand per-chatter follower status check with a 30-minute TTL cache and instant live follow event promotion.

### Changed
- **Unified Top Navigation Bar & Relocated Emergency Stop**: Consolidated platform connection badges, primary navigation (**Dashboard**, **Viewers**, **Logs**, and **⚙️ Settings**), volume control, and **About** into a single compact header bar, relocated the **Emergency Stop** button to the bottom-right status bar, and moved platform configuration tabs (**Twitch**, **YouTube**, **TikTok**, **Kick**) into **Settings** sub-tabs.
- **High-Contrast Filter Controls & Field Labels**: Updated the Obsidian theme with recessed input wells, crisp control borders, elevated dropdown surfaces, and muted slate field labels so filter inputs and dropdowns clearly stand out from their labels.
- **Modal Voice & Speed Picker**: Replaced wide inline voice dropdowns and speed sliders across the Viewers, Dashboard, and Platform tabs with a compact button (e.g. `Bella · 1.00x`) that opens a dedicated dialog featuring voice search, speed control, and preview audio testing.
- **Streamlined Platform Settings**: Moved the Global Default Voice to **Settings → Rules & Safety** and tucked platform-specific override settings behind their toggle checkboxes across all platform tabs, keeping tabs clean and focused.
- **Sub-Role Visual Hierarchy**: Indented subscriber, moderator, and fan club role options under their parent settings in platform tabs for clearer visual grouping.

### Fixed
- **Chat Logs Platform Filter & Retention Query Plan**: Fixed platform filtering returning no results in **Logs** by normalizing platform names and optimizing the SQLite retention cutoff query plan.
- **Settings Minimum Width, UI Scale Resizing & Windows Maximize**: Clamped horizontal `MinSize` across scrollable panels so the window can be resized freely and maximized on Windows, and preserved physical window dimensions when changing **UI Scale** (`100%`–`150%`).
- **YouTube Live Stream Discovery**: Verified `videoDetails.isLive` during YouTube `/live` channel discovery so archived VODs or premieres are not mistaken for active live broadcasts.
- **Live-Updating Alerts Summary Banner**: Updated the **Logs** Alerts Summary banner in real time as incoming cheers, subscriptions, gifts, and raids arrive.

### Performance
- **Instant Chat Log Search (FTS5 Trigram)**: Upgraded chat log search with an SQLite FTS5 trigram full-text search index, query fast-paths, and debounced asynchronous background execution for instantaneous filtering across tens of thousands of archived messages.

---

## v0.0.3 — 2026-10-18

### Added
- **Chat Logs Tab & Local Event History**: Added a top-level **Chat Logs** tab backed by a local SQLite database (`events.db`) that records chat messages, stream alerts, moderation events, filter outcomes, and speech playback status across Twitch, YouTube, TikTok, and Kick. Includes a compact **Live Tail** mode, a **Hide Bots** filter (enabled by default), date separator banners, hoverable status/badge/platform icons, and a collapsible search and filter drawer.
- **Custom Bot Usernames**: Added a custom bot list in **Settings → Rules & Safety → Bot Filters** so streamers can add custom bot accounts that are ignored by TTS and hidden when **Hide Bots** is active.
- **Inline Platform Emotes**: Renders custom Twitch, YouTube, and Kick emotes as inline `20×20` images in both the **Dashboard** recent messages feed and the **Chat Logs** table, with automatic memory and disk caching (`cache/emotes/`).
- **Configurable Log Retention**: Added customizable retention windows (`0–365 days`, defaulting to `30 days` for chat and `90 days` for stream alerts) in **Settings → Event Logs** with automatic background pruning and one-click manual pruning.
- **Linux Desktop Support**: Added single-file portable Linux (`amd64`) builds with PipeWire, PulseAudio, and ALSA audio output support and standard XDG config/cache paths (`~/.config/com.github.mrpoundsign.towncrier/`).
- **Multi-Model Voice Engine**: Run up to five local TTS voice packs at the same time—Supertonic (new default, 10 voices), Kokoro-82M (11 voices), Kitten Mini (8 voices), Kitten Nano (8 voices), and Piper LibriTTS-High (904 speakers)—and assign voices from any loaded pack to chatters, alerts, or platforms.
- **Hardware Presets & Resource Impact Meters**: Added one-click presets (*Ultra-Light*, *Fast & Lean*, *Studio Quality*, *Crowd Mode*, and *Full Arsenal*) in **Settings**, paired with color-coded stacked bars showing each model pack's share of RAM, CPU, and GPU usage.
- **Optional Kokoro GPU Acceleration**: Moved DirectML GPU acceleration to a dedicated sub-option under **Kokoro-82M**. The larger FP32 GPU model now downloads only when GPU acceleration is turned on.
- **In-Use Voice Pack Protection**: Unchecking a voice pack in **Settings** now checks whether any of its voices are assigned to chatters, alerts, or platform defaults and prevents unloading the pack while its voices are in use.
- **Idle Model Auto-Unload**: Added an **Idle Model Auto-Unload** setting (`0–60 min`) to automatically release TTS models from RAM during quiet periods and reload them on the next message.
- **Display & UI Scale Selector**: Added a **UI Scale** setting (`100%`, `115%`, `125%`, `150%`, or `Auto`) in **Settings → General & Audio** that resizes the interface immediately without restarting.

### Changed
- **Settings Sub-Tabs**: Organized **Settings** into four sub-tabs (*General & Audio*, *TTS & Hardware*, *Rules & Safety*, and *Event Logs*) for easier navigation.
- **Lower Memory Footprint**: Reclaims unused OS working set memory after model loads and unloads old models before loading replacements when applying changes in **Settings**.
- **Natural Sentence Streaming**: TTS streaming now splits text only on complete sentences instead of mid-sentence word counts, fixing unnatural pauses and clipped words in Supertonic and Kitten voices.

### Fixed
- **Multi-Monitor DPI Scaling**: Locked default DPI scaling so dragging the TownCrier window between monitors with different screen sizes or DPI settings (such as a laptop screen and an external desktop monitor) no longer triggers unexpected zoom or font size jumps.

---

## v0.0.2 — 2026-10-16

### Added
- **YouTube Live Support**: Connect to YouTube streams by `@handle`, channel URL, or video URL to read live chat, Super Chats, Super Stickers, and New Member events without an API key.
- **TikTok Live Support**: Connect to live TikTok rooms by `@username` to read chat, follows, shares, and gifts, with automatic 2-second gift streak grouping.
- **Kick Support**: Connect to Kick channels to read live chat, subscriptions, gifted subscriptions, and moderation events.
- **Platform Tab Toggles**: Show or hide individual streaming platform tabs from **Settings**.
- **Automatic First-Launch Model Download**: Downloads and verifies voice models automatically in the startup window on first run.

### Fixed
- Fixed mouse wheel scrolling getting stuck when hovering over unfocused text fields.

---

## v0.0.1 — 2026-10-15

### Added
- Initial Windows release featuring Twitch chat and EventSub channel alerts, offline neural TTS (Kokoro-82M), WASAPI audio output selection, global Panic Mute hotkey, two-tier priority speech queue, bot filtering, and per-viewer custom voices.
