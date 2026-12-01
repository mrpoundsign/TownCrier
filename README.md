# TownCrier

**TownCrier** is an open-source Windows, Linux, and macOS desktop application that combines offline neural Text-to-Speech (TTS), multi-platform chat aggregation, **hands-free Whisper voice control**, **Streamer.bot-class OBS Studio automation**, and a **WASM + Native plugin platform**.

Audio routes directly to any selected playback device—such as a virtual audio cable, PipeWire/PulseAudio sink, or dedicated monitor output—allowing OBS Studio to capture TTS on an isolated audio track. All core features—neural TTS, Whisper voice commands, OBS automation, and SQLite logs—run completely offline on your PC with zero developer servers or TTS character limits (optional live translation can use cloud providers like MyMemory, Google, or DeepL—or stay 100% local via Ollama or self-hosted LibreTranslate).

<p align="center">
  <img src="docs/screenshots/dashboard.png" alt="TownCrier Dashboard" width="800">
</p>

---

## Features

### Hands-Free Voice Control, OBS Studio & Bot Automation
- **Offline Whisper Voice Commands (Independent of Subtitles)**: Trigger multi-step automations and OBS controls completely hands-free using local Silero VAD + Vulkan `whisper.cpp` (with **Integrated iGPU Only** isolation). Supports **Same-Utterance** and **Two-Step Armed Window** wake words (with chime cue), **Phonetic / Sound-Alike** proper-noun tolerance, a **Live Transcript Tester**, and per-command cooldowns.
- **18 Built-In OBS Studio (WebSocket v5) Operations**: Switch Program/Preview or Previous scenes, toggle sources/filters, apply **Zoom Source** & **Set Source Transform** (with 1-click *Snapshot Current from OBS*), reset transforms, mute/adjust perceptual 0–100% input audio, update OBS Text sources with `%variables%`, control media, refresh browsers, save replay buffers, run custom OBS JSON RPCs, and react to live **OBS Studio Event** triggers.
- **7 Trigger Sources & 18 Sub-Action Types**: Combine Chat `!commands`, Channel Point Redemptions, Stream Alerts, Timers (`Live Only` + `Min Chat Lines`), Plugin triggers, and **PoundControl / Elgato Stream Deck** buttons with 11-operator `If / Else` branching, **List / Array** variables, **For Each** loops, native **Twitch Platform Actions** (`/shoutout`, Clip, Marker, Channel Info), and Global/Session/Per-Action/Per-User/Argument variables. See the [Voice Control, OBS & Automation Guide](https://mrpoundsign.com/TownCrier/automation.html) and [Bot Actions, Variables & Recipes](https://mrpoundsign.com/TownCrier/actions.html).

### Modular Application Features & Smart TTS Output Modes
- **Independent Subsystem Toggles**: Toggle **Text-to-Speech (TTS)**, **Event Logging**, **Bot Automation**, and **Voice Detection** independently in **Settings → General**. When TTS is disabled, TownCrier skips ONNX initialization (<40 MB RAM, <100 ms launch) and hides unused audio controls cleanly while retaining your saved settings.
- **TTS Output Modes & Auto-AFK Detection**: Switch between **Always On**, **Auto-AFK**, and **Always Off** from the Dashboard header, Settings, or global hotkey (`Ctrl+Shift+T`), with optional custom WAV/MP3 or harmonic chime alerts when speech is inactive.
- **Elgato Stream Deck Plugin, PoundControl & Control API**: Built-in local WebSocket (binary Protocol Buffers & JSON) and HTTP REST control server (`127.0.0.1:8765`), plus a 1-click native **Elgato Stream Deck** installer and curated **PoundControl** WASM integration. See the [Control API Reference](https://mrpoundsign.com/TownCrier/api.html).
- **Unified Setup Installer, Self-Updater & Isolated Profiles**: Standalone `TownCrier-Setup.exe` wizard with optional voice model pre-downloading and SHA-256 verified GitHub Release updates. Launch with `--config-dir <path>` (or `TOWNCRIER_CONFIG_DIR`) to run isolated profiles without touching your main setup.
- **Portable `.zip` Backups & Schema Snapshots**: Export versioned `.zip` backups (`config-backup.json` with credentials scrubbed + WAL-checkpointed `events.db` + optional logs) in **Settings → General (Backups)**, selectively merge or full-restore onto another PC, and rely on automatic pre-upgrade schema snapshots for 1-click rollbacks. See [Backups & Snapshots](https://mrpoundsign.com/TownCrier/features.html#backups).

<p align="center">
  <img src="docs/screenshots/settings-general.png" alt="TownCrier Application Features and Settings" width="750">
</p>

### Multi-Platform Stream Support
- **Twitch**: Connect immediately with just a channel name via IRC, or connect via OAuth for comprehensive EventSub alerts (Subscriptions, Resubs, Gift Subs, Bits, Raids, Follows, Watch Streaks, Sub Upgrades, Channel Point Redemptions, Bits Badge Milestones, Charity Donations, and Announcements) with IRC/EventSub message deduplication and live moderation sync.
- **YouTube Live**: Read live chat, Super Chats, Super Stickers (rendered inline), New Members, Incoming Raids / Live Redirects, Gift Membership redemptions, and YouTube Giving Charity donations using a channel `@handle`, channel URL, or live video URL—no Google Cloud API keys required.
- **TikTok Live**: Connect to any live `@username` to read chat, follows, stream shares, Super Fan subscriptions/resubs, and gifts (rendered inline). Rapid gift combos are automatically grouped and announced when finished.
- **Kick**: Read live chat, subscriptions, multi-recipient gifted subscriptions, channel reward redemptions, and moderation actions by channel name.
- **Platform Connection Badges**: Real-time vector indicator badges in the top application header display live connection and streaming status for each service.
- **Show or Hide Platforms**: Toggle individual streaming services in **Settings** to keep only active platform tabs visible.

### Local Neural Voice Packs & Hardware Presets
- **Five Offline Voice Models**: Load a single lightweight model or run multiple voice engines simultaneously:
  - **Supertonic (Default)**: Ultra-fast 66M-parameter flow-matching model (10 voices) with near-instant speech start (~0.2s) and light CPU usage.
  - **Kokoro-82M**: Natural voices with all 34 US & UK English voices, featuring optional DirectML GPU acceleration on Windows (~0.3s speech start).
  - **Kokoro International**: Optional multilingual pack adding 25 international voices (Japanese, Mandarin, Spanish, French, Hindi, Italian, and Brazilian Portuguese) sharing the Kokoro engine at 0 MB extra RAM.
  - **Kitten Mini & Kitten Nano**: Ultra-compact distilled voice packs (8 voices each) designed for minimal RAM on single-PC streaming rigs.
  - **Piper LibriTTS-High**: Massive 904-speaker voice catalog for giving every regular chatter a distinct voice.
- **Hardware Presets & Stacked Impact Meters**: Choose a one-click preset (*Ultra-Low Resource*, *Fast & Lean*, *Studio Quality*, *Crowd Mode*, or *Full Arsenal*) or customize voice packs manually. Color-coded stacked bars display real-world process RAM, CPU math, and GPU acceleration usage.
- **Modal Download Progress Dialog**: Seamless in-app downloads with full-window modal interaction locking, determinate progress bars (`Model X of Y`, downloaded MB / total MB, percentage), safe cancellation, and automatic multi-engine hot-reloading.

<p align="center">
  <img src="docs/screenshots/settings-tts-hardware.png" alt="TownCrier Voice Packs and Hardware Presets" width="750">
</p>

### Chat Logging, Stream Sessions & Live Overlay Pop-Outs
- **Centralized Live Logs**: High-performance unified live tail feed aggregating Twitch, YouTube Live, Kick, and TikTok into a single chronological stream.
- **Rich Inline Emotes, Stickers & Badges**: Native inline rendering of Twitch emotes, YouTube custom emotes and Super Stickers, Kick emotes, and animated TikTok gifts (with automatic rapid combo grouping). Chatter badges (Broadcaster, Mod, VIP, Subscriber, Founder, Fan Club) appear alongside usernames.
- **Independent Chat Scaling**: Custom zoom and font scaling for the chat feed with instant one-click presets (**80%**, **100%**, **125%**, **150%**) and a smooth percentage slider to match any monitor DPI or streaming setup.
- **Streamlined Pop-Out Windows**: Launch distraction-free floating windows stripped of toolbars and filter panels—displaying only the live event feed and sticky session totals. Perfect for placing on a secondary monitor or window-capturing directly in OBS Studio.
- **Broadcast Stream Sessions**: Automatic session tracking for live broadcasts with session start/end timestamps, elapsed `HH:MM:SS` duration counters, and sticky summary metrics (total message volume, alert counts, and unique chatter counts).
- **Session-Bound Filtering**: Instantly filter live logs to the current broadcast session or isolate specific elapsed time ranges.

<p align="center">
  <img src="docs/screenshots/live-popout.png" alt="TownCrier Streamlined Live Log Pop-Out Window" width="700">
</p>

### Search History & Local SQLite Database
- **Instant FTS5 Trigram Full-Text Search**: Embedded local SQLite database with full-text search indexing across millions of chat messages and stream events with instant, typo-tolerant search results.
- **Multi-Session Selection & Date Ranges**: Filter historical chat records by calendar date ranges, multi-session broadcast selections, specific streaming services, event kinds (chat, subscriptions, raids, bits/super chats), or specific usernames.
- **Automated Retention Management**: Configurable local retention policies with automatic pruning by age (e.g. 30, 60, 90 days) or max database row counts to preserve disk space while retaining essential stream records.
- **Zero Cloud Storage**: Chat logs, sessions, and search indexes remain strictly on your local PC in `%LOCALAPPDATA%\com.github.mrpoundsign.towncrier\` (Windows) or `~/.local/share/towncrier/` (Linux).

### In-Log Streamer Moderation & Safety Controls
- **Chatter Moderation Modal**: Click any username in the Dashboard, Live Logs, Search History, or Pop-Out to inspect recent chat messages, open their platform profile, delete spam, timeout/ban (Twitch, YouTube, and Kick OAuth), mute local TTS, or assign a custom voice.
- **Local TTS Mute**: Instantly silence irritating or spammy chatters from text-to-speech with a single click—without having to ban or timeout the viewer on the stream platform.
- **Twitch Held-for-Review AutoMod Queue**: Review AutoMod held messages in a dedicated real-time queue with one-click approval or denial before messages reach the stream.
- **Instant Emergency Panic Stop**: Click **PANIC MUTE** in the bottom-right footer, press `Esc` inside the app, or trigger the global hotkey (`Ctrl+Shift+M` default on Windows) to immediately zero audio output buffers in under 50µs and flush all pending speech.
- **Live Moderation Sync**: Message deletions or timeouts/bans on Twitch and Kick immediately purge queued speech items and halt audio playback mid-sentence.
- **Bot & Profanity Filtering**: Built-in one-click profanity filter toggle ("Block common profanity & slurs"), custom blocked words/phrases, and known stream bot filtering (`Nightbot`, `StreamElements`, `Fossabot`, `Moobot`, `Sery_Bot`, etc.) with per-viewer allow/ignore overrides.

<p align="center">
  <img src="docs/screenshots/viewer-mod-modal.png" alt="TownCrier Chatter Moderation Modal" width="700">
</p>

<p align="center">
  <img src="docs/screenshots/template-help-modal.png" alt="TownCrier Stream Alert Template Variables Modal" width="700">
</p>

---

## Getting Started

1. **Download and Launch**:
   - Download `TownCrier-Setup.exe` (or the portable binary) from [Releases](https://github.com/mrpoundsign/TownCrier/releases), or follow the [5-Minute Getting Started Guide](https://mrpoundsign.com/TownCrier/getting-started.html).
   - Need an isolated test profile without touching your live setup? Run `TownCrier.exe --config-dir .\sandbox-profile` (or regenerate documentation screenshots cleanly from source with `./build.sh screenshots`).
2. **Configure Audio Output**:
   - Open **Settings → TTS & Hardware** and select your playback device (e.g., a virtual audio cable configured as an Audio Output Capture source in OBS) and voice pack.
3. **Connect Your Stream**:
   - In the **Platforms** section of the Settings sidebar, open **Twitch**, **YouTube**, **TikTok**, or **Kick**, enter your channel username or connect OAuth, and click **Enable**.
   - Watch the platform connection badge in the top header illuminate when connected.
4. **Monitor & Manage**:
   - Use the **Dashboard** to monitor active speech, skip or pause messages, and inspect **Live Viewers**.
   - Use **Logs → Live Logs** to pop out real-time chat overlay windows or review past broadcasts in **Logs → Search History**.

---

## License & Legal

TownCrier is licensed under the **GNU Affero General Public License v3.0 (AGPL-3.0)**. See [`LICENSE`](LICENSE) for the full license text and [`THIRDPARTY_NOTICES.md`](THIRDPARTY_NOTICES.md) for third-party library and model attributions.

- [Official Website & Documentation](https://mrpoundsign.com/TownCrier/)
- [Getting Started in 5 Minutes](https://mrpoundsign.com/TownCrier/getting-started.html)
- [Features & Configuration Guide](https://mrpoundsign.com/TownCrier/features.html)
- [Voice Control, OBS Studio & Bot Automation Guide](https://mrpoundsign.com/TownCrier/automation.html)
- [Bot Actions, Arguments, Variables & Recipes](https://mrpoundsign.com/TownCrier/actions.html)
- [Live Chat Translation Setup Guides](https://mrpoundsign.com/TownCrier/translation-guides.html)
- [Local Control API & WebSocket Reference](https://mrpoundsign.com/TownCrier/api.html)
- [Privacy Policy](https://mrpoundsign.com/TownCrier/privacy.html)
- [Terms of Service](https://mrpoundsign.com/TownCrier/terms.html)
