# Changelog

## [Unreleased]

### Added
- **Streamer.bot Community Import & Runtime Parity (`internal/compat/streamerbot`, `internal/bot`, `pkg/platform/twitch`, `internal/app`, `internal/ui`, `pkg/config`)**:
  - **Decoder & Legacy Format Support**: Added `NS4E` legacy magic header (`TlM0...`) decoding (`EncodeNS4E`), legacy `"actions": [...]` sub-action fallback on both `SBAction` and nested `SBSubAction` (v0.1.x / v0.2.x exports), and v0.2 `If/Else` (`type: 120`) `actionId` / nil-GUID (`00000000-0000-0000-0000-000000000000`) / `afterAction: 0` break handling.
  - **Numeric Sub-Actions & ID Remapping**: Added 40+ Streamer.bot numeric sub-action mappings (`1` Play Sound, `5` Read Random Line(s), `6` Run a Program gated behind `BotAutomationConfig.AllowRunProgram` + per-step `Approved`, `9` Set Command State, `12/13/14/28` Twitch Chat Modes with `0=Enable`/`1=Disable` polarity, `16` Set Channel Game, `17` Create Stream Marker, `19` Run Commercial, `20` Timeout User, `22` Add Random Users, `24` Add Viewer Count, `29` Send Shoutout, `34/39/43/46` OBS scene/GDI text/current scene/raw JSON, `52` Get Team Info, `211` Reward Group Set Enabled, `500` Start Raid, `506` Get Follower Count, `550` Add Present User, `553/558` Group Add/Check, `560` Reply to Message preserving `ReplyToMessageID`, `601` Speaker.bot Speak, `1000/1036/1037` SQLite-backed Quotes CRUD, `1004` Set Action State, `1006/1021` File I/O Read Lines/Line, `1007` Fetch URL with `ParseJSON` flattening, `1013` Get Commands, `1023` interactive Fyne Input Dialog via `HostBridge.PromptInput` with headless fallback, and `11001/11002/11008` Stream Deck visuals), plus `ApplySelection` ID remapping for `set_action_enabled` and `set_command_enabled`.
  - **Numeric Triggers & Runtime Events**: Mapped `702` Core Test Trigger variables directly into `BotActionDef.TestArgs`, Twitch (`108, 111, 118, 124, 136, 139, 145, 154, 155, 173`), YouTube (`4017`), Kick (`35009`), Donations (`201, 1201, 7001`), Command Cooldown (`402`), File Watcher (`504`), Quote Show (`602`), WebSocket Client (`803–805`), OBS Connected/Disconnected (`14001/14002`), and Trovo (`25009` as `StatusPartial`).
  - **Twitch Helix, SQLite Store & Sidecar RPCs**: Added `bot_quotes` and `reward_user_counters` tables, batch user variable increment helpers (`IncrementUsersVar`, `IncrementAllUsersVar`), Twitch Helix endpoints (`GetStreamViewerCount`, `GetFollowerCount`, `GetChannelTeams`, `GetChatters`, `AddBlockedTerm`, `AddChannelTag`, `RemoveChannelTag`, `sub_on`/`sub_off` chat settings), and host `PlatformAction` RPCs for `TownCrier-SBCompat` (`send_notification`, `discord_webhook`, `quote_*`, `deck_visual_set`, `increment_*_users_var`, `reward_user_counters`, `toggle_reward_group`).
- **Obsidian Slate Browse Plugins Catalog Cards with Icons, Descriptions & Refresh (`internal/pluginhost`, `internal/ui`)**:
  - Extended `CuratedRelease` with optional verified metadata fields (`description`, `author`, `icon_url`, `homepage`) and strict `https://` validation for `icon_url` and `homepage` in `verifyCatalog`.
  - Redesigned **Browse Plugins** (`browseCurated`) into a `660×480` scrollable modal using `NewRowCard` entries with `48×48` rounded icon tiles (async HTTPS PNG/JPEG/GIF/WebP/SVG fetching with built-in WASM & Native vector fallbacks), runtime/install status badges (`WASM • Sandboxed`, `Native • Unsandboxed`, `Installed`, `Update Available`), wrapped descriptions, author credits, clickable `Project Page ↗` links, and a header **Refresh** control.

### Fixed
- Fixed **Browse Plugins** staying visually stuck on `Loading catalog…` after the catalog finished loading (`internal/ui`, `internal/pluginhost`): called `body.Refresh()`, `pane.Resize(...)`, and `pane.Refresh()` after asynchronously populating the curated catalog dialog, hoisted installed-plugin/config snapshots out of the entry loop, and added concise error/fallback logging for curated catalog fetches.

---

## v0.5.0-beta1 — 2026-12-06

### Added
- **Persistent `bot-data` Working Directory & Open Bot Data Folder Control (`internal/bot`, `internal/pluginhost`, `internal/app`, `internal/ui`)**:
  - Dedicated `%APPDATA%\com.github.mrpoundsign.towncrier\bot-data` as the working directory for the `TownCrier.SBCompat` C# sidecar plugin (`PluginWorkDirs`) and relative `file_io` sub-action paths (`HostBridge.BotDataDir`), preventing helper configs (like Stream Notes' `config\Stream Notes with Discord.config`) from landing inside plugin binary directories.
  - Added an **Open Bot Data Folder** button on **Bot → Streamer.bot** and preserved caller/root `%actionName%` and `%actionId%` across nested `run_action` calls so Streamer.bot utility actions like `[Utilities] Configuration Helper` name config files after the calling action.
- **Sensitive Bot Variables with Show/Hide Masking & Trace Redaction (`pkg/config`, `internal/bot`, `internal/ui`)**:
  - Added `BotVariableDef.Sensitive` (`sensitive`) for Global, Session, and Per-Action variables, plus runtime variable card promotion directly to a declared Sensitive variable.
  - Masked sensitive values (`••••••••`) by default across variable cards, confirmation prompts, Action `Action Vars:` summaries, `Set Variable` step summaries, `Test Run Results` (`VarChanges`, step traces, and `FinalActionVars`), and editing controls, with per-field Show/Hide eye toggles (`VisibilityIcon` / `VisibilityOffIcon`).
- **First-Class Bot Comment Styling, Highlight Colors & Zero-Overhead Literal Execution (`pkg/config`, `internal/bot`, `internal/compat/streamerbot`, `internal/ui`)**:
  - Added `CommentColor` (`comment_color` + `config.NormalizeCommentColor` supporting `#RGB`, `#RRGGBB`, and `#AARRGGBB`) on Comment sub-actions, mapped automatically from Streamer.bot `type: 1009` `"color"` highlights and editable via a color swatch picker + clear action inside the Comment step dialog (hidden when `Log Message` mode is active).
  - Rendered plain Comments in Bot step lists as italicized `// ...` note cards with a left accent bar and soft highlight tint (`buildCommentStepRow`) while preserving drag-and-drop, arrow reordering, edit, and delete controls.
  - Kept plain Comment text literal (preserving `%var%` and `$math(...)` documentation examples without template rewriting) and skipped runtime work completely when tracing is disabled.
- **Streamer.bot Runtime Parity Sub-Actions, Triggers, Tokens & Twitch Outgoing Raid (`pkg/chat`, `pkg/config`, `pkg/platform/twitch`, `internal/bot`, `internal/app`, `internal/ui`)**:
  - Added the **While Loop** (`while`) sub-action (with `1000`-iteration safety cap), **OS Desktop Notification** (`notification`) sub-action wired to `fyne.App.SendNotification`, `file_exists` / `folder_exists` File I/O checks, dynamic `DelayExpr` (`%var%` / `$math(...)$`) support on `delay`, `DefaultValue` fallback on `set_var`, OBS `StartStream` / `StopStream` (`toggle_stream` modes), and `#` modulo alias inside `$math(...)$`.
  - Added `first_words` (session-first message trigger) and Twitch `outgoing_raid` (`EventKindOutgoingRaid`, subscribed via EventSub `channel.raid` `from_broadcaster_user_id`), plus IRC/EventSub `ReplyToText` capture and built-in bot variables `%triggerName%`, `%userGroups%`, `%reply.userName%`, `%reply.msgBody%`, and regex capture tokens (`%match[0]%`, `%match[1]%`, plus C# `(?<name>...)` named captures).
- **Bot Action Repeat Sub-Action, Drag-and-Drop / Arrow Nested Reordering & Delete Confirmations (`pkg/config`, `internal/bot`, `internal/ui`)**:
  - Added the **Repeat Action (Loop N Times)** (`repeat`) sub-action supporting literal counts or `%variable%` counts (capped safely at `250` runs), inter-iteration delays (`DelayMs`), `StopOnBreak`, and loop tokens `%loopIndex%` (0-based), `%loopIteration%` (1-based), and `%loopCount%` across both `repeat` and `foreach`.
  - Upgraded Bot step reordering with a drop-on-release drag handle (`≡` with a live Sky Blue insertion bar & destination badge), boundary-crossing `↑` / `↓` buttons that step directly into/between/out of `Then` and `Else` branches, and a `⇄` quick branch picker (`Move Step To...`) with cycle and max-nesting depth protection.
  - Added destructive confirmation prompts (`DangerImportance`) before deleting Actions (listing step count and referencing Commands, Triggers, Timers, Voice Commands, and caller Actions), Sub-Action steps (warning on nested child steps), Chat Commands, Event Triggers, Timers, Voice Commands, and Custom Execution Queues.
- **Named Additional Audio Outputs & Built-In Alert Tones (`pkg/audio`, `pkg/config`, `pkg/queue`, `internal/app`, `internal/bot`, `internal/ui`)**:
  - Added `AudioConfig.Outputs` (`AudioOutputDef`) and Settings → Audio **Additional Audio Outputs** CRUD management (`Test`, `Edit`, `Delete`) for defining private WASAPI playback devices alongside the Primary Output Device without breaking existing configs or backups.
  - Added strict fail-closed secondary player isolation (`audio.NewStrictPlayer`) and `Session` extra output pool management (`SyncAudioOutputs`, panic stop/reset, shutdown cleanup) so disconnected private devices never leak reminders onto the primary stream bus.
  - Added 8 synthesized built-in notification/alert presets (`audio.BuiltinSoundPresets`, `SynthesizeSoundPreset`) including Soft Beep, Double Beep, Gentle Chime, Triple Chime, Soft Glass Bell, Descending Cue, Subtle Sonar Ping, and Woodblock Double-Tap.
  - Wired per-step `Audio Output`, `Sound Source` (built-in preset or custom `.wav`/`.mp3` file), `Volume` slider (`10%–200%`), and `Test Sound` auditioning into Bot `play_sound` and `speak_tts` sub-actions, serializing routed TTS cleanly through `pkg/queue` (`Item.OutputID`).
- **Consecutive Chat Message Grouping & White Log Viewport Background (`pkg/config`, `internal/ui`, `internal/ws`, `internal/app`)**:
  - Added independent **Group Consecutive Messages from Same User** toggles for Desktop Log Views (`LoggingConfig.GroupConsecutiveMessages` under **Settings → General → Display & Appearance → Chat Feed Display**, plus per-preset `LiveLogPreset.GroupMessages` `Default / On / Off` overrides) and OBS Chat Overlays (`WebSocketConfig.ChatOverlayGroupMessages` under **Settings → OBS & Overlays → Live Chat**, plus `?group=1|0` URL overrides).
  - Desktop log views (`Search History`, `Dashboard Live Activity Feed`, and `Live Log` windows) omit repeated Service badges, Usernames, Role tags, and Avatars on consecutive messages from the same `(Platform, User)` while sharing the group's zebra row color, hiding internal dividers, and removing inter-row spacing (`logListLayout`) against a crisp `#FFFFFF` log viewport background (`colorLogViewportBg`) with contrast-safe `#475569` empty/load-more controls.
  - OBS Chat Overlays (`/overlay/chat` and `/overlay/unified`) stack consecutive messages from the same user inside a single merged `.msg.msg-grouped` card (`TownCrierOverlay.appendChatMessage`), supporting both scroll directions, independent per-line auto-fade with automatic header promotion, and total message cap trimming.
- **Compact Bot Automation UI, Grouped Pulldown Pickers & Type-Ahead Dropdowns (`internal/ui`)**:
  - Applied `compactActionsTheme` (with compact inner text/pill variants) consistently across all Bot Automation sub-tabs, dialogs, variable editors, C# inspector, and test results, with window-aware modal sizing (`fitBotDialogSize`) and relaxed scroll bounds.
  - Replaced long ungrouped pulldowns (`searchableSelectTrigger`) so clicking the pulldown directly opens the grouped searchable picker (`openSearchablePickerDialog`) for Sub-Action Step Kind, OBS Operation, Platform Operations, Bot Control Operations, cross-plugin Plugin Action selection, Plugin Triggers, Streamer.bot Remote Actions, Bot Action selectors, and Condition Left Value (`%var%` presets).
  - Updated grouped pickers and the Bot Template Variables (`?`) modal to open with no group selected and no items rendered until a category is chosen or multi-word search text is entered (`Enter` picks/inserts the top match).
  - Added live multi-word type-ahead option filtering (`filterSelectOptions`) on Condition Right Value, OBS Scene/Source/Filter/Input/Transition, and Trigger OBS/Reward `SelectEntry` fields.
- **OBS Streaming & Recording Status Tokens (`internal/bot/obs`, `internal/bot`, `internal/ui`)**:
  - Cached live OBS streaming and recording state (`GetStreamStatus`, `GetRecordStatus`, `StreamStateChanged`, `RecordStateChanged`, `ToggleStream`, `ToggleRecord`, hydrated before `Connected`) and exposed `%obs.streaming%` / `%obs.recording%` boolean condition presets, template help tokens, and `true`/`false` Right Value suggestions.
- **Live Bot Action Deck Visuals, Plugin Action Parameters & OBS Mute/Connect Caching (`pkg/config`, `internal/bot`, `internal/bot/obs`, `internal/ws`, `internal/app`, `internal/ui`, `integrations/poundcontrol-wasm`)**:
  - Added optional resting **Deck Button Appearance** (`BotDeckVisualDef` on `BotActionDef`) and **Set Deck Button Visual** (`deck_visual` sub-action + `botDeckVisualEditor` + `botActionDefaultDeckEditor`) with interpolated titles, subtitles, accent/background colors, 14 vector icon presets defaulting to the TownCrier megaphone emblem (`RenderBotDeckTileSVG`), active/normal state selection, and reset-to-default support.
  - Added schema-driven Plugin Action parameter forms (`botPluginParamsEditor` rendering `ActionDescriptor.ParamsSchema` with `%variable%` helpers and fallback/preserving `__tc_*` internal metadata) plus readable non-internal param summaries in `BotTabView`, and forwarded `SettingsSchema` in `/api/actions` and the PoundControl WASM bridge (`settingsSchema` + keypad/encoder args).
  - Added OBS audio input mute state caching (`inputMuted` hydrated across initial discovery, `GetInputMute`/`SetInputMute`/`SetInputMuteMode`, and live `InputMuteStateChanged`/`InputNameChanged`/`InputRemoved` events), `%obs.muted(<InputName>)%` template/condition resolution (`isBooleanConditionToken` support), and a post-discovery `Connected` OBS trigger event (`TestTrigger` + presets).
  - Surfaced undeclared runtime Global and Session `bot.Store` variables (such as plugin-published `%global.goxlr.mic_muted%`) in the `%var%` Template Variables picker (`BotTemplateVarsWithDeclared`) and If/Else Condition Left Value presets (`declaredConditionPresetsWithStore`), with automatic `true`/`false` Right Value suggestions for `bool`-typed variables (`isBooleanLHS`).
  - Tightened `integrations/poundcontrol-wasm` polling from `2000ms` to `500ms` with per-slot visual deduplication (`lastSlotPatch`), TownCrier megaphone fallback tiles, and live Bot Action visual rendering (`DefaultTitle`/`DefaultColor`/`DefaultImage`/`HideTitle`/`Visual`).
- **Host-Managed WebSocket Capability (`ws.v1`) & Curated WASM Installer Support (`proto/plugin/v1`, `pkg/pluginsdk`, `internal/pluginhost`, `internal/ui`)**:
  - Bumped Plugin API to `v1.3.0` (`HostAPIMinor = 3`) with `ws.v1` (`WSConnectRequest`, `WSSendRequest`, `WSCloseRequest`, `WSEvent` open/message/closed/error lifecycle) across both sandboxed WASM and Native Subprocess plugins, enforcing `permissions.allowed_hosts` (`ws://` / `wss://`), connection caps, payload limits, and automatic socket cleanup on plugin reload/shutdown.
  - Added cross-platform curated `.wasm` plugin support (`platform: "wasm"`) in Browse Plugins (`internal/pluginhost/curated.go`, `internal/ui/curated_plugins.go`) with SHA-256 archive verification, embedded WASM manifest verification, and automatic manual-install backups.
- **Wake Phrase Hover Preview & Rename (`internal/bot`, `internal/ui`) (#180)**:
  - Added info hover icons next to both wake-phrase entries listing live-expanded triggers; renamed user-visible "wake word" wording to "wake phrase" (config keys and identifiers unchanged).
- **Voice Command Trigger Expansion with Hover Match Preview (`pkg/phrase`, `pkg/translate`, `internal/bot`, `internal/ui`) (#179)**:
  - Added shared parenthesized choice-group expansion (`pkg/phrase.Expand`, extracted from `translate.ExpandIgnorePhrase` with identical semantics and caps): `(activate, switch to) desktop` now matches either phrase in `contains` / `phonetic` / `exact` voice modes (`regex` keeps raw regex semantics).
  - Added a syntax placeholder and live "Expands to N phrases" preview in the Whisper Voice Command dialog, `(N phrases)` badges on multi-phrase rows, and hover tooltips listing every expanded match (reusing the MainWindow tooltip layer).
  - Extended expansion to the global wake word (`octo, (hey, ok) buddy`): top-level commas still separate aliases while each alias supports choice groups; enlarged the Whisper Voice Command dialog to 520x420.
- **Streamer.bot Numeric `GlobalSet` (`122`) & Host ChatRD Bridge (`internal/compat/streamerbot`, `internal/app`)**:
  - Mapped numeric Streamer.bot `Core.Globals.GlobalSet` (`type: 122`) sub-actions in the `.sb` importer with `destination` (`0` = global, `1` = user) and `persisted` (`global_persistent` vs. `global_ephemeral`) scope detection plus readable `Set Global Variable (<name>)` step labels, and removed internal `(Part 4c)` tags from C# preview notes.
  - Added host `PlatformAction` handlers for Twitch `automod_resolve` (`ResolveAutoModMessage`), `oauth_credentials` (`TwitchOAuthToken` / `TwitchClientId`), and YouTube `monitored_broadcasts` (`ActiveStreams` JSON snapshot).
  - Updated `mapChatEventToSB` (`Twitch.ChatMessage`, `Kick.ChatMessage`, `YouTube.Message`) to emit Streamer.bot 1.0 `messageId`/`eventId`, structured `parts`, `badges`, `role`, `meta`, Kick `sender`/`profilePicture`, and YouTube string `message` + `broadcast` payloads, added an **Enable Streamer.bot Debug Logging** toggle (`bot.streamerbot.debug_logging`) on **Bot → Streamer.bot**, and enriched Kick `AvatarURL` via Public API v1 (`GET /public/v1/users?id=...`) with 1-hour caching (`LookupAvatarByUserID`).
- **Optional Chat Send Bar & Error Toaster in Chat Log Windows (`pkg/config`, `internal/ui`)**:
  - Added opt-in **Show Send Chat Bar in Chat Log Windows** (`LoggingConfig.ShowChatInput` under **Settings → General → Display & Appearance → Chat Feed Display**) and per-window **Send Chat Bar** (`LiveLogPreset.ShowChatInput` in Live Log preset dialogs) for Search History, Dashboard Activity Feed, and detached Live Log windows.
  - Added a platform-icon target pulldown filtered to configured enabled platforms (`All Enabled Platforms` with best-effort delivery, or individual enabled platforms) and an in-window error toaster showing the failure reason whenever sending fails.
- **Streamer.bot ABI Expansion — Phase 5: Deep Twitch Helix & Kick API Additions (`proto/plugin/v1`, `pkg/platform/twitch`, `pkg/platform/kick`, `internal/bot`, `internal/app`, `internal/compat/streamerbot`)**:
  - Extended `proto/plugin/v1/bot.proto` (`PlatformActionRequest` with `choices`, `cost`, `prompt`, `additive`, `extra_id`; `PlatformActionResponse` with `json_result`) and added `pkg/platform/kick.Connector.UnbanUser` (`DELETE /moderation/bans`) wired into `ModeratePlatformUser("kick", "unban", ...)`.
  - Added Twitch Helix actions (`CreatePoll`, `EndPoll`, `CreatePrediction`, `EndPrediction`, `SendWhisperAs`, `WarnUserAs`, `AddModerator`/`RemoveModerator`, `AddVIP`/`RemoveVIP`/`ListVIPs`, `GetClips`, `UpdateCustomReward` with additive cost/cooldown/redemption-limit support) and corresponding OAuth scopes (`channel:manage:polls`, `channel:manage:predictions`, `user:manage:whispers`, `moderator:manage:warnings`, `channel:manage:moderators`, `channel:manage:vips`).
  - Wired all new Twitch operations through `ExecutePlatformAction`, `handlePluginPlatformAction`, `execPlatformActionSubAction`, and `.sb` importer (`Twitch.Chat.SendWhisper`, `Twitch.Moderation.WarnUser/AddVip/RemoveVip/AddModerator/RemoveModerator`, `Twitch.Polls.*`, `Twitch.Predictions.*`, `Twitch.Rewards.Update*`).
- **Streamer.bot ABI Expansion — Phase 4: `.sb` (`SBAE`/`SBE1`) Importer & Native `file_io`, `bot_control`, `random_group`, `comment` Sub-Actions (`pkg/config`, `internal/compat/streamerbot`, `internal/bot`, `internal/app`, `internal/ui`)**:
  - Expanded numeric `.sb` trigger mapping (`mapNumericTrigger`) across Twitch (`101`–`141`), YouTube (`4003`–`4015`), Kick (`35010`–`35025`), OBS (`14003`–`14008`), and Core (`401`, `701`, `1`, `18001`, `18002`) alongside expanded template aliases and C# `saveResultToVariable`/`saveToVariable` handling (`internal/bot/subactions.go`).
  - Mapped `Core.Globals.GlobalGet`/`UserGlobalGet`, `Core.Arguments.Math`/`RandomNumber`/`Remove`, `Core.Logic.Comment`/`Core.System.Log` (`comment`), `Core.FileIO.*` (`file_io`), `Core.Actions.*`/`Core.Commands.*`/`Core.Timers.*`/`Core.Groups.*` (`bot_control`), `Discord.SendWebhook` (`http_request`), weighted random sub-action groups (`99900` with `random: true` → `random_group`), expanded Twitch/YouTube/Kick platform actions and moderation, and OBS v5 sub-actions (`SetPreviewScene`, `SetTransition`, `SetStudioMode`, `SetBrowserSourceUrl`, transforms).
  - Added native `file_io`, `bot_control`, `random_group`, and `comment` execution in `internal/bot/subactions.go`, `HostBridge.BotControl` wiring in `internal/app/session.go`, and readable UI labels/summaries/forms in `internal/ui/bot_labels.go` and `bot_tab.go`.
- **Streamer.bot ABI Expansion — Phase 3: WebSocket Server & `@streamerbot/client` Parity (`internal/compat/streamerbot`, `internal/bot`, `internal/app`)**:
  - Extended `WSServer` (`internal/compat/streamerbot/ws_server.go`) and `sessionSBBackend` (`internal/app/streamerbot_compat.go`) with `GetGlobals`, `GetGlobal`, `GetUserGlobals` (`Twitch`/`YouTube`/`Kick`), `GetBroadcaster`, `GetCommands`, `GetCodeTriggers`, `ExecuteCodeTrigger`, `GetActiveViewers` (tracked from live chat activity), and `"mode": "normal"` on `GetInfo`.
  - Expanded `sbSupportedEvents`, enriched `mapChatEventToSB` event payloads (Twitch announcements, roles/badges/emotes/reply/action metadata, follow/raid/sub/redemption fields), and added live event broadcasts for `Command.Triggered`, `Misc.GlobalVariableUpdated` (via `Store.SetOnGlobalVarChange`), `Obs.*`, `Raw.Action`/`Raw.ActionCompleted`, and moderation events.
  - Added matching `WSBridge` query/trigger helpers (`GetGlobals`, `GetGlobal`, `GetBroadcaster`, `GetCommands`, `ExecuteCodeTrigger`) in `internal/compat/streamerbot/ws_bridge.go`.
- **Streamer.bot ABI Expansion — Phase 2: Plugin ABI `v1.2.0` Bridge (`proto/plugin/v1`, `internal/pluginhost`, `pkg/pluginsdk`, `internal/bot`, `pkg/platform/twitch`, `internal/app`)**:
  - Extended `proto/plugin/v1` (`HostAPIMinor = 2`) with `OBSRequest`/`OBSResponse`, `PlaySoundRequest`/`PlaySoundResponse`, `GroupRequest`/`GroupResponse`, `ListVarsRequest`/`ListVarsResponse`, `PlatformActionRequest`/`PlatformActionResponse`, and `BotControlRequest`/`BotControlResponse`, declaring `"bot.obs.v1"`, `"bot.groups.v1"`, `"bot.sound.v1"`, `"bot.platform.v1"`, and `"bot.control.v1"`.
  - Added explicit `bot_groups` table and group/bulk-var helpers in `internal/bot/store.go`, queue pause/resume (`PauseQueue`/`ResumeQueue`/`PauseAllQueues`/`ResumeAllQueues`) in `internal/bot/queues.go`, expiry-based command cooldown management in `internal/bot/triggers.go` & `engine.go`, and `LookupUserByID` in `pkg/platform/twitch/actions.go`.
  - Wired `PlaySoundFileWithOptions`, `lookup_user_by_id` / `by_id` / `game_id` platform routing, and all six `v1.2.0` plugin host callbacks in `internal/app/session.go`.
- **Streamer.bot ABI Expansion — Phase 1: Built-In Variables, `~global~` Shorthand & Date/Time Tokens (`internal/bot`, `internal/app`, `pkg/platform/twitch`)**:
  - Added single-pass `~globalVar~` shorthand (including list accessors) and `%date%`, `%date:<fmt>%`, `%time%`, `%longtime%`, `%unixtime%`, `%filedatetime%`, `%utcDate%`, `%utcTime%`, `%currentScene%`, and `%previousScene%` template tokens in `internal/bot/template.go`.
  - Enriched `buildEventArgs` and runtime execution (`internal/bot/triggers.go`, `engine.go`, `subactions.go`, `internal/app/session.go`) with additive Streamer.bot-standard arguments (`userName`, `userType`, `msgId`, `color`, `role`, `isBroadcaster`, `isModerator`, `isVip`, `isSubscribed`, `isFounder`, `isReply`, `replyUser`, `rawInputEscaped`, `rawInputUrlEncoded`, `input0..N`, `inputUrlEncoded0..N`, `bits`, `tier`, `cumulativeMonths`, `monthsSubscribed`, `streakMonths`, `recipientUser`, `recipientUserName`, `gifts`, `viewers`, `rewardName`, `rewardCost`, `input`, `actionId`, `actionName`, `commandId`, `commandName`, `timerId`, cached `broadcastUser*`, granular `followAgeYears..Seconds`, and extended `lookup_user` target metadata).
  - Expanded `mapCSharpEventType` (`internal/bot/csharp_subaction.go`) for `TimedAction`, `Obs*` state/scene events, `TwitchAnnouncement`/`TwitchAdRun`, and YouTube/Kick sub-event types.
- **Unified Chat Overlay & Desktop Log Colorization, Platform Backgrounds & Circular Avatars (`pkg/config`, `internal/ws`, `internal/ui`)**:
  - Extended `ChatTTSOverlayStyle` (`internal/ws/overlay_style.go`, `internal/ws/overlays/chat.html`, `unified.html`, `designer.html`, `emotes.js`) and the Settings Chat Style editor (`internal/ui/overlay_style_editors.go`) with opt-in **Per-Platform Message Backgrounds** (Twitch, YouTube, Kick, TikTok) and customizable **Per-Event-Type Colors** + **Row Tint Intensity** across 9 categories (`follow`/`share`, `sub`/`resub`/`gift_sub`, `cheer`/`gift`, `super_chat`/`charity`, `raid`/`announcement`, `redemption`, `watch_streak`, `like`, `moderation`/`held`).
  - Added **Log Appearance & Colors** (`BuildLogAppearanceCard` in `internal/ui/log_style_editor.go` under **General → Display & Appearance**) synced 1:1 with the Live Chat Overlay style by default (`LoggingConfig.UseChatOverlayStyle`), with an independent override mode for Event Logs, Dashboard Activity Feed, and detached Live Log pop-outs (`LogsView.ApplyLogStyle()`).
  - Added circular user avatars with deterministic monogram fallbacks and bounded LRU memory/disk caching (`internal/ui/avatar_cache.go`), contrast-safe chatter/platform username colors (`ensureReadableOnDark`), custom message/translation text colors, and configurable Service badge modes (`tag`, `icon`, `both`, `off`) and TTS Status column visibility (`computeLogTableColumnsWithOpts`).
- **TikTok Outbound Chat via TikFinity Bridge (`pkg/config`, `pkg/platform/tiktok`, `internal/app`, `internal/ui`)**:
  - Added `PlatformConfig.TikFinityOutboundEnabled` and `tiktok.Connector.SetOutboundChatSender` / `SendChatMessage`, wiring `Session.SendPlatformChat("tiktok", ...)` and `ConnectedOutboundChatPlatforms()` to dispatch `sendChatbotMessage` (`General.Custom`) payloads over TownCrier's Streamer.bot WebSocket server (`internal/compat/streamerbot`).
  - Added the **Outbound Chat (TikFinity Bridge)** card (enable toggle, Streamer.bot WebSocket status, one-click **Start SB WebSocket**, setup/bot-account guidance, and **Send Test**) on the **TikTok** tab and added **TikTok (TikFinity)** as a target in the Bot **Send Chat** editor.
- **Bot Automation UI: Expandable Nested `If / Else` Steps & Read-Only C# Step Inspector (`internal/ui`)**:
  - Made `If / Else` sub-action steps expandable inline (`▸` / `▾`) under **Bot → Actions & Sub-Actions** to view, add (`+ Step`), reorder (`↑` / `↓`), edit, and delete nested `Then` and `Else` steps (including nested `If / Else` blocks).
  - Replaced the generic plugin-action editor on imported `C# Script` / `C# Method` steps with a dedicated **Inspect C# Step (Read-Only)** dialog (`openCSharpStepViewerDialog`) displaying step metadata, scrollable monospace C# source, **Copy C# Code**, and **Verify Compile**.
- **Streamer.bot Compatibility (Part 4c): `compat.streamerbot.v1` Capability & Optional `.NET 8` Roslyn C# Sidecar Support**:
  - Registered `"compat.streamerbot.v1"` in `internal/pluginhost` alongside `FindRunningPluginByCapability` / `FindPluginByCapability` and a 30s `RunAction` dispatch timeout for cold Roslyn compilation.
  - Added persisted `BotAutomationConfig.CSharpScripts` (`pkg/config`), automatic `Execute C# Code` (`99999`) / `Execute C# Method` (`99998`) script storage and auto-binding during `.sb` import (`internal/compat/streamerbot`, `internal/ui/sb_import_dialog.go`), `commandSource` / `eventType` / `__tc_*` execution context round-tripping + `CPH.UnsetArgument` delta handling in `internal/bot`, Streamer.bot `user`/optional `targetUser` parity, Twitch **Get Broadcaster Info** (`type: 21`) & **Get Follow Age Info** (`type: 51`) + target lookup (`type: 50`) support (`pkg/platform/twitch`, `internal/bot`, `internal/compat/streamerbot`), and a **C# Script Sidecar** management card (**Verify Compile**, live status, script list) in **Bot → Streamer.bot**.
- **Streamer.bot Compatibility (Part 4b): WebSocket Server Compat, Outbound Bridge & Remote Action Sub-Action**:
  - Added an inbound Streamer.bot-compatible WebSocket server (`internal/compat/streamerbot/ws_server.go`) mounted at `/sb-ws` on TownCrier's control server plus an optional dedicated listener (`127.0.0.1:8080`), supporting `Hello` + SHA-256 `Authenticate`, `GetInfo`, `GetEvents`, `GetActions`, `DoAction`, `Subscribe`/`UnSubscribe`, and live normalized `Twitch.*`, `YouTube.*`, `Kick.*`, and `General.Custom` events for `@streamerbot/client` widgets.
  - Added an outbound Streamer.bot WebSocket bridge client (`internal/compat/streamerbot/ws_bridge.go`, wired via `internal/app/streamerbot_compat.go`), a **Streamer.bot Remote Action** (`streamerbot_action`) sub-action kind (`internal/bot`), optional forwarding of remote SB events into TownCrier triggers, a **Bot → Streamer.bot** configuration sub-tab (`internal/ui/sb_compat_tab.go`), and a standalone browser test client (`examples/streamerbot/ws_test_client.html`).
- **Streamer.bot Compatibility (Part 4a): Pure-Go `.sb` (`SBAE` / `SBE1`) Importer & Import Preview Modal**:
  - Added `internal/compat/streamerbot` decoder (`Decode`, `DecodeString`, `DecodeFile`, `EncodeSBAE`, `EncodeSBE1`) supporting `SBAE` (Streamer.bot 1.0.x) and `SBE1` Base64+Gzip, `H4sI...` Gzip, and raw JSON Streamer.bot exports (including bitmask `sources`, float `weight`, `exportedFrom`), plus mapper (`MapPackage`, `NormalizeTemplate`, `ApplySelection`) translating actions, sub-action groups (`99900`), numeric sub-actions (`120` If/Else `99901`/`99902` with native `regex` mapping, `123` Set Argument, `124` Break, `99998` C# Method, `99999` C# Code with Base64 `byteCode`), chat commands (`401`), triggers, timers, and `%variable%` syntax into native TownCrier `BotAutomationConfig` definitions without overwriting existing items.
  - Added the **Import Streamer.bot Export (`.sb / SBAE / SBE1`)** preview dialog (`internal/ui/sb_import_dialog.go`) launched via **Import .sb…** in **Bot → Actions & Sub-Actions**, displaying per-action and per-step compatibility badges (`Supported`, `Partial`, `C# Code`, `Unsupported`), selection checkboxes (with **Enable imported commands immediately** defaulting to unchecked), and a ready-to-test showcase fixture (`examples/streamerbot/towncrier_sample.sb`).
- **Bot Automation: `If / Else` Regex Operators & Inline `$math(...)$` Templates (`internal/bot`, `internal/ui`)**:
  - Added **Matches Regex** (`regex`) and **Does Not Match Regex** (`not_regex`) operators to `If / Else` conditions (`evalCondition` in `internal/bot/subactions.go`, `botConditionOperatorOptions` in `internal/ui/bot_labels.go`) with automatic `(?I)` → `(?i)` normalization.
  - Added pure-Go Streamer.bot-compatible inline `$math(...)$` expression evaluation (`internal/bot/math.go`, `Interpolate` in `internal/bot/template.go`) supporting arithmetic, parentheses, `^`, `%`, and `round`/`floor`/`ceil`/`abs`/`sqrt`/`min`/`max`/`pow`.
- **Unified vs. Individual Overlay Modes, Global Overlay Theme & Per-Source Previews (`pkg/config`, `internal/ws`, `internal/app`, `internal/ui`)**:
  - Added an explicit **Overlay Mode** switcher (`Unified Canvas` vs. `Individual Browser Sources`) in **Settings → OBS & Overlays → Core Overlays** (`WebSocketConfig.OverlayMode`) with strict server-side route gating so Unified mode disables standalone `/overlay/tts`, `/overlay/chat`, `/overlay/subtitles`, and standalone plugin HTML routes (`404`), while Individual mode disables `/overlay` (`404`).
  - Added a shared **Global Overlay Colors & Theme** folding section at the top of **Core Overlays** (`ChatTTSOverlayStyle` + `SubtitlesOverlayStyle.UseGlobalTheme`) with independent **Override Global Colors & Style** toggles for **Live Chat**, **Now Speaking**, and **Voice Subtitles**.
  - Embedded the **Unified Canvas Layout** editor directly inside **Core Overlays** when Unified mode is selected, with module enable checkboxes and folding **Style & Options** accordions inside each module card (Unified) and each browser source card (Individual), eliminating the separate style/canvas sub-tabs.
  - Updated individual overlays (`tts.html`, `chat.html`, `subtitles.html`) to fill 100% of their browser source window without unified positioning or box-overflow constraints, excluded mode-irrelevant controls (`Max Lines` in Individual only; `Box Overflow`, `Overflow Direction`, and `Soft Scroll Edge Fade` in Unified only), and added per-overlay **Open Live Preview** support (`/overlay/preview?target=...`) with sample preview data.
- **Session-Aware Chatter Voice Collision Avoidance & Pre-Compiled Auto-Blend Pool (`pkg/chat`, `pkg/tts`, `internal/app`, `internal/ui`)**:
  - Added `chat.ChatterVoiceTracker` (`pkg/chat/voice_tracker.go`) so unique chatter voices use each user's deterministic FNV-1a hash as their preferred home slot while probing forward in the same gender pool when another active chatter in the session already holds that voice (falling back to least-used / least-recently-used only when the pool is saturated).
  - Added an opt-in **Avoid assigning default & saved viewer voices to newcomers** setting (`GlobalChatRules.AvoidReservedChatterVoices`) in **Settings → Chat Rules**.
  - Added an opt-in **Pre-Compiled Blended Pool** slider (`0–100`, step `10`, default `0`; `GlobalChatRules.AutoBlendCount`) with live RAM/disk estimates and a **View Blends...** modal (`ShowAutoBlendsDialog` with search, gender filter, and audio preview) that deterministically pre-compiles a 3-way split across Feminine (`F×F`), Masculine (`M×M`), and Neutral (`50/50 M×F`, Male then Neutral tie-break) blends across enabled Kokoro (including Kokoro International) and Supertonic voice packs without cluttering manual voice pickers or the Voice Blender, plus a **Prefer Neutral / Blended Voices** option for unknown-gender chatters (`they/them` also prefers Neutral when available).
- **OBS Chat Overlay: Events & Likes Summary Position (Default Bottom) & Chat Scroll Direction**:
  - Added **Events & Likes Bar** (`WebSocketConfig.ChatOverlaySummaryPosition`: `Bottom (Default)` or `Top`, plus `?summary_pos=` URL override) and **Chat Scroll Direction** (`WebSocketConfig.ChatOverlayScrollDirection`: `Scroll Up (Newest at Bottom)` or `Scroll Down (Newest at Top)`, plus `?scroll=` URL override) in **Settings → OBS & Overlays → Chat & TTS Style** across `/overlay/chat`, Unified `/overlay`, and Live Preview.
- **Log Windows: Configurable Scroll Direction & Alerts Summary Position**:
  - Added global **Default Chat Scroll Direction** (`Scroll Down` default or `Scroll Up` with bottom-pinned auto-tail and top-edge infinite scroll) and **Default Alerts Summary Position** (`Top` default or `Bottom`) in **Settings → General → Display & Appearance → Chat Feed Display** (`LoggingConfig.ChatScrollDirection`, `LoggingConfig.SummaryPosition`), plus per-preset overrides on **Live Log** cards (`LiveLogPreset.ScrollDirection`, `LiveLogPreset.SummaryPosition`) across Dashboard, Search History, and pop-out Live Log windows.
- **App-Wide Microphone Mute & OBS Mic Mute Sync (`pkg/audio`, `pkg/config`, `internal/app`, `internal/ui`)**:
  - Upgraded OBS Mic Mute Sync from subtitles-only to an app-wide microphone mute (`AudioConfig.OBSMicMuteSyncEnabled` / `OBSMicMuteSyncInput`, migrating legacy `VoiceSubtitles.OBSMuteSync*` settings automatically) so muting the synced OBS source ignores the microphone across Mic Gate, Plugin `mic_activity` ducking (e.g. CrowdDJ), Live Subtitles, and Bot Voice Commands.
  - Moved **OBS Mic Mute Sync (App-Wide)** into **Settings → Audio & Devices → Input** and added manual **Mute Mic / Unmute Mic** controls in both **Audio & Devices → Input** and the main header bar so you can temporarily unmute TownCrier for testing while keeping OBS muted (automatically re-syncing on the next OBS mute/unmute event).
- **Plugin Microphone Activity Events (`mic_activity`) for Music Ducking (`proto/plugin/v1`, `pkg/pluginsdk`, `internal/pluginhost`, `internal/app`, `internal/ui`)**:
  - Added `MicActivityEvent` (`active`, `level_db`, `timestamp_unix_ms`) to `OnEventRequest`, optional `pluginsdk.MicActivityPlugin` (`OnMicActivity`) interface, and `Manager.DispatchMicActivity` / `Manager.HasRunningMicActivitySubscribers`.
  - Automatically starts `Session.micMonitor` when any running plugin explicitly subscribes to `"mic_activity"` (even if TTS or TownCrier's own Mic Gate is Off), dispatches active/inactive transitions on RMS gate changes and clean `active=false` resets on stop, and moves the shared **Voice Threshold**, **Release Hold Delay**, and **Gate Status** controls alongside the `Plugins (Mic Ducking)` consumer badge in **Settings → Audio & Devices → Input**.
- **Bot Automation: Expanded Multi-Platform Actions & OAuth Re-Authorization Notifications**:
  - Generalized `Platform Action` across **Twitch**, **YouTube**, and **Kick** (`BotSubActionDef.Mode`, `internal/bot`, `internal/app/session.go`, `internal/ui/bot_platform_editor.go`):
    - **Twitch**: Added **Toggle Channel Reward** (`enable`/`disable`/`pause`/`unpause`), **Clear Chat**, **Chat Mode** (`slow`, `subscribers`, `followers`, `emote_only`, `unique`), **Shield Mode**, **Run Commercial**, **Start / Cancel Raid**, and **Send Announcement (`/announce`)**.
    - **YouTube**: Added **Update Broadcast Metadata** (title & description) and **Insert Ad Break (Cuepoint)**.
    - **Kick**: Added **Lookup Channel** (populating `%lookupStreamTitle%`, `%lookupCategory%`, and viewer vars), **Update Channel Info** (title, category name/ID, tags), **Toggle Channel Reward** (`enable`/`disable`), and **Run Ad Break** (`POST /public/v1/ads/ad-break`, `ads:write`).
  - Added a 4-layer OAuth permission upgrade flow for existing signed-in **Twitch** (broadcaster + secondary Bot Account), **Twitch Bot** (`BotAccountTwitchScopes`), and **Kick** tokens missing newly added Bot Action scopes: a non-intrusive header **`Update Permissions`** pill and review dialog in `MainWindow` (`openPlatformPermissionsDialog`) that refreshes automatically via `NotifyAuthChange`, dedicated **`Re-authorize Bot Account`** and scope banners inside **Settings → Platforms → Twitch / Kick**, and inline missing-scope warnings inside the Bot **Platform Action** editor.
  - Fixed secondary Twitch Bot Account Device Code OAuth requesting broadcaster/Affiliate-only scopes, added flexible `"scope"` string/array decoding and diagnostic logging to `twitch.OAuthManager`, added a **Copy Activation Link** option for incognito/bot browser sign-in, and preserved Kick OAuth scopes if omitted on token refresh.
- **Bot Automation: Multi-Platform `Send Chat` Targets & Twitch `Send Announcement` Platform Action**:
  - Upgraded **Send Chat Message** sub-actions (`BotSubActionDef.Platforms`, `botSendChatEditor`) with multi-select target checkboxes (**Triggering Platform (Auto)**, **Twitch**, **YouTube**, **Kick**) plus dynamic **Twitch Send As** options (`Auto`, `Bot`, `Broadcaster`).
  - Moved Twitch chat announcements into **Platform Action (Twitch) → Send Announcement (`/announce`)** with **Announcement Color** (`Primary`, `Blue`, `Green`, `Orange`, `Purple`) and **Send As** controls (while preserving runtime compatibility for existing legacy `as_announcement` chat steps).
  - Updated **Triggering Platform (Auto)** so platform-less triggers (Timers, Voice Commands, OBS/Hotkeys, and Deck buttons) broadcast to all currently connected outbound chat platforms instead of skipping silently, while chat-triggered commands still reply strictly on their originating platform, and added diagnostic `[Bot]` timer and skip/failure logs.
- **Voice Subtitles: Configurable Per-Language Line Limit on Solo `/overlay/subtitles`**:
  - Added `VoiceSubtitlesConfig.OverlayMaxLines` (`1`–`12` lines per language, defaulting to `2`, or `-1` for `Unlimited`) exposed in `/api/overlay/subtitles` (`max_lines`) and configurable via **Settings → Voice Subtitles → Lines** and **Settings → OBS & Overlays → Voice Subtitles Style → Solo Max Lines**, plus a per-URL `?lines=N` override (`?lines=unlimited` / `0` / `-1` for uncapped).
  - Updated the standalone `/overlay/subtitles` overlay (`internal/ws/overlays/subtitles.html`) to clamp each language row to the configured line count with smooth roll-up scrolling and soft edge fade without affecting the Unified Canvas (`/overlay`).
- **Rotating `.zip` Application Logging (`pkg/logging`, `internal/logging`, `cmd/towncrier`)**:
  - Added a zero-dependency rotating log writer (`pkg/logging`) that rolls `towncrier.log` over at 10 MB into timestamped `.zip` archives (`towncrier-YYYY-MM-DDTHH-MM-SS.000.zip`), retaining up to 5 rotated archives and 30 days of history with startup crash recovery for stale temp/uncompressed rotated files.
  - Added `-log-cwd` / `--log-cwd` CLI flag for tests/debugging to opt back into mirroring rotating logs to `towncrier.log` in the current working directory.
- **Bot Automation: Interval Timer Pacing, Initial Delay, Live Anchoring & Manual-Run Cooldown Reset**:
  - Added a **Min Gap Between Timers (sec)** setting (`BotAutomationConfig.TimerMinGapSeconds`) in **Bot → Triggers & Timers → Interval Timers** that spaces eligible timers across fixed intervals using a fair round-robin cursor without delaying user `!commands` or event triggers.
  - Added per-timer **Initial Delay (sec)** (`BotTimerDef.InitialDelaySeconds`), **Reset cooldown when action runs manually** (`BotTimerDef.ResetOnManualRun`, ignored by **Test Run**), **Ignore global min gap between timers** (`BotTimerDef.IgnoreMinGap`), and offline-to-live stream anchoring for `LiveOnly` timers so multiple timers do not burst on launch or when going live.
- **OBS Chat Overlay: TikTok Live Likes, Platform Icons, User Avatars & Chatter Name Colors (#178)**:
  - Added overlay-only TikTok Live Likes tracking (`internal/app/tiktok_likes.go`) with a live room total likes counter chip (`❤️ ... Likes`) and debounced chat feed rows (`Liked the stream (×N)`), independently toggleable without writing likes to SQLite event logs or queuing TTS.
  - Added **Platform Badge** mode selection (`Text Tag`, `Platform Icon`, `Icon + Text Tag`, `Hidden`), circular **User Avatars** (inline for YouTube/TikTok and lazy TTL-cached `/api/overlay/avatar` for Twitch/Kick with monogram fallback), and **Chatter Platform Name Colors** (Twitch/Kick) across `/overlay/chat`, `/overlay/tts`, `/overlay`, and `/overlay/designer`.
  - Added `avatar_url` and `user_color` SQLite columns with automatic schema migration.
- **Bot Automation: Expandable Type-Aware Variable Editing & Automatic Rename Refactoring**:
  - Replaced the 2-column variable grid in **Bot → Queues & Variables** with full-width stacked expandable cards unifying Declared (`Global` / `Session`), `Runtime`, and `Per-User` variables (`internal/ui/bot_var_editor.go`, `internal/ui/bot_tab.go`).
  - Added inline type-aware editors (`buildBotVarValueEditor`): numbered item lists with **Add** / remove (`✕`) and bounded scroll for **List / Array**, word-wrapped multi-line entries for **Text**, numeric inputs for **Int / Float**, and `true` / `false` selectors for **Bool**, while pausing background store refreshes during unsaved edits (`dirtyVarKeys`).
  - Added an **Edit** dialog for **Per-Action** variables inside **Edit Bot Action** (`openEditActionVarDialog`).
  - Added automatic variable usage refactoring on save (`pkg/config/bot_var_refactor.go`): renaming a variable or moving it between `Global` and `Session` migrates live values in `bot.Store` and updates matching `set_var` / `inc_var` steps, `SaveVar` targets, and `%global.*%` / `%session.*%` / `%action.*%` / `%local.*%` tokens and list accessors (`.count`, `.length`, `.join`, `.random`, `[N]`) recursively through `if_else` branches.
- **Bot Automation: Action `Test Run Results` Execution Tracer & Modal Dialog**:
  - Added opt-in execution tracing (`internal/bot/trace.go`, `Engine.TestActionByID` in `internal/bot/engine.go` and `internal/bot/subactions.go`) that executes real sub-action steps with the action's configured `TestArgs` (`isTest = true`, default `userId = "test-user-1"`).
  - Clicking **Test Run** now opens a **Test Run Results** dialog (`internal/ui/bot_test_results.go`) showing live running/cancel controls, status and duration badges, **Run Again**, indented step-by-step execution traces with resolved outputs/warnings/errors, `before → after` variable mutations, and a collapsible **Test Variables Used** section.
- **Documentation & Screenshots (`docs/actions.html`, `docs/automation.html`)**:
  - Documented expandable type-aware variable editing, automatic rename/scope refactoring, and the **Test Run Results** dialog; refreshed `bot-queues-vars.png` and `bot-action-edit.png` and added `bot-var-edit.png` and `bot-test-results.png` via `internal/ui/docshots_test.go`.

### Changed
- **Simplified 3-Category Event Colorization (Global or Per-Enabled-Platform) Paired with Platform Row Backgrounds (`internal/ws`, `internal/ui`)**:
  - Replaced the 9 granular per-event color pickers with 3 urgency/sentiment categories: **Positive** (`follow`/`share`, `like`, `watch_streak`, `sub`/`resub`/`gift_sub`/`membership`, `cheer`/`bits`/`gift`, `super_chat`/`super_sticker`/`charity_donation`, `raid`; default `#34d399`), **Actionable** (`redemption`, `held_for_review`; default `#f59e0b`), and **Moderation** (`moderation`; default `#ef4444`), while keeping announcements uncolored like normal chat.
  - Added an optional **Per-Platform Event Colors (by Enabled Platform)** toggle (`EventColorsByPlatform` + `PlatformEventColors` in `ChatTTSOverlayStyle`) across Desktop Log Appearance, Live Chat Overlay settings, and the Web Overlay Designer, filtering Desktop pickers to currently enabled platforms alongside the existing Global mode.
  - Updated OBS overlay CSS generation (`internal/ws/overlay_style.go`, `internal/ws/overlays/designer.html`, `internal/ws/overlays/emotes.js`) to apply per-platform event accents and blend event tint colors on top of per-platform row backgrounds (`.msg.plat-<platform>.ev-<category>`) when **Color Message Background by Platform** and/or **Per-Platform Event Colors** are enabled, matching desktop logs.
- **Compact Bot Actions Master–Detail Layout & Sub-100% Display Scaling (`internal/ui`, `build.sh`)**:
  - Redesigned **Bot → Actions & Sub-Actions** into a collapsible left-hand category/action sidebar (collapsed by default, with flush-left bold category headers and indented smaller-font action items) + right-hand selected-action step inspector (`container.NewHSplit`) wrapped in a denser `compactActionsTheme` (~0.84x typography and tighter padding) so large action lists and multi-step workflows are easy to scan without bloat.
  - Added sub-100% UI scale options (`75%`, `85%`, `90%`) to **Settings → Display & Scaling** (`UIScaleOptions` / `NormalizeUIScale`).
  - Parallelized `./build.sh test` across sharded `internal/ui` and concurrent `-count=5` stress suites.
- **Support Backup & Logging Storage (`internal/ui/backup_dialog.go`, `internal/logging`)**:
  - Removed the default duplicate `./towncrier.log` mirror in the current working directory; logs now persist exclusively in `%APPDATA%\com.github.mrpoundsign.towncrier\logs\` (unless `-log` or `-log-cwd` is passed) alongside `stderr`.
  - Updated Support Backup `.zip` exports (`WriteSupportBackupZip` / `NewSupportBackupDialog`) to include rotated `logs/towncrier-*.zip` archives alongside `towncrier.log` and display combined archived log counts and sizes.
- **Settings → OBS & Overlays Reorganization**:
  - Simplified **Core Overlays** to show only overlay enable toggles, clickable URLs, Copy URL buttons, and layout/style shortcuts; moved `Live Log`, `Auto-Fade`, `Now-Speaking Anchor`, `Show Events Summary`, and TikTok Likes toggles into **Chat & TTS Style** under **Chat Feed & Now-Speaking Options** and removed the duplicate Canvas Resolution dropdown already owned by **Canvas Layout**.
  - Moved the solo Voice Subtitles overlay (`/overlay/subtitles`) into **Core Overlays → Individual Browser Sources** alongside `/overlay/tts` and `/overlay/chat` (matching their compact Copy/Customize Style row layout), and converted the remaining section into an auto-hiding **Plugin Overlays** section that hides when no plugin overlay routes are registered.

### Fixed
- Fixed a YouTube connector race (`pkg/platform/youtube`) where chat workers could deliver events before `StatusConnected` was published, causing `CheckLiveTarget` to return `false` for active private OAuth streams.
- Fixed Streamer.bot command, variable, and template parity issues discovered against PhaiTing `.sb` workflows (`internal/bot`, `internal/compat/streamerbot`):
  - Translated `.NET` named capture groups (`(?<name>...)`) in regex chat commands and exported `%match[N]%` plus named capture variables into command action args (`matchCommandPattern` / `OnEvent`).
  - Stripped Twitch reply `@replyUser ` mention prefixes before matching chat commands while preserving the full raw `%message%`.
  - Populated `%broadcaster%`, `%broadcasterId%`, `%category%`, and `%isSubscriber%` aliases across event triggers, `broadcaster_info`, `lookup_user`, `TestActionByID`, voice triggers, and timers.
  - Seeded empty `%reply.userName%`, `%reply.msgBody%`, `%userGroups%`, and non-user `%user%`/`%displayName%` args and treated unresolved single `%token%` LHS values as empty for `empty`/`not_empty` conditions.
  - Added custom `%time:<fmt>%`, `%utcdate:<fmt>%`, and `%utctime:<fmt>%` layout formatting (`internal/bot/template.go`) and stopped flattening `%rawInputEscaped%` in `.sb` template normalization (`internal/compat/streamerbot`).
  - Added JSON-aware template interpolation (`interpolateJSONAware`) for `http_request` bodies (including imported Discord webhooks), `obs` `custom_request` payloads (such as browser source URLs), and `overlay_broadcast` events so quotes, backslashes, and newlines inside variables never produce malformed JSON.
- Expanded Streamer.bot `.sb` importer coverage so numeric sub-actions (`3`, `4`, `8`, `23` with numeric announcement colors, `30`, `33`, `38`, `121` default `global_<var>` + session scope + default value, `128`, dynamic `1002`, `1020`, `1024`, `1039`, `1040`, `7001`), numeric `If/Else` operators (`6`–`9`), numeric triggers (`120`, `159`), linked `pkg.Data.Timers` (`701`), and `set_timer_enabled` timer ID remapping import cleanly (`internal/compat/streamerbot`).
- Fixed Streamer.bot `.sb` importer showing numeric sub-actions `10` (Twitch Send Message) and `1009` (Core Comment) as unsupported and fixed the Import Preview header `Unsupported Steps` summary pill (`internal/compat/streamerbot`, `internal/ui`): mapped `type: 10` to `send_chat` (`Twitch: Send Message`) and `type: 1009` to `comment` (`Comment (<preview>)`), tracked `ImportSummary.UnsupportedSteps` across top-level and nested `If / Else` / `Random Group` steps, and updated the preview summary badge to report unsupported steps instead of only 100%-unsupported actions.
- Fixed username/timestamp vertical misalignment in tall multi-line chat log rows and hardened Live Log preset initialization and filtering (`internal/ui/logs_icons.go`, `internal/ui/logs_view.go`, `internal/ui/live_log_window.go`, `pkg/config/config.go`): top-aligned single-line `hoverCellLabel` and `userBadgeCellLayout` renderers instead of stretching `canvas.Text` to cell height (fixing Fyne's vertical-centering behavior while fixing `syncText` size/style line-height cache invalidation and balancing `13pt` timestamp top padding), corrected `DefaultLiveLogPresets` `Outcome` to `"All Statuses"`, and switched zero-chrome Live Log windows to direct `eventlog.FilterFromPreset` state with canonicalized legacy labels, initialization-safe callbacks, focus-preserving singleton re-open, and cancellable `RefreshQuery` sequence/close guards.
- Fixed TownCrier opening behind other Windows applications on launch (`internal/ui/window_windows.go`, `internal/ui/main_window.go`, `cmd/towncrier/main.go`, `internal/app/singleinstance_windows.go`, `go.mod`): both the launch splash and main window (normal or maximized) now actively promote to the foreground using Win32 Z-order elevation when Windows' foreground lock blocks `SetForegroundWindow`, relaunching while an instance is already running focuses/restores the existing TownCrier window instead of exiting silently, and `appinstaller` was bumped to `v0.2.1` so the portable launcher, installer, and auto-updater grant Windows foreground activation permission and stop hiding GUI children.
- Fixed the advanced color picker's alpha channel resetting to 255 on save (`internal/ui/overlay_color_picker.go`, `internal/ws/overlay_style.go`, `internal/ui/logs_view.go`, `internal/ui/theme.go`, `internal/ws/overlays/designer.html`): style colors now round-trip as `#rrggbbaa` (opaque colors stay `#rrggbb`), are honored by desktop log rows, usernames, text and OBS overlay CSS (color alpha × opacity slider), fields with a dedicated opacity slider map picker alpha onto that slider, and the Web Overlay Designer preserves existing alpha when editing.
- Fixed Voice Subtitles in the Unified OBS Overlay (`internal/ws/overlays/unified.html`, `internal/ws/overlay.go`, `internal/ui/overlay_style_editors.go`) ignoring the `Lines` (`OverlayMaxLines`) limit and pushing top language rows out of the box when multiple languages/translations grow; ported per-language `--sub-max-lines` clamping, edge fade, and smooth per-language scrolling to `unified.html` and exposed `Max Lines:` in Unified mode.
- Fixed cached event/alert rows in `LogsView.renderEntries()` losing their row tint across subsequent live-tail ticks and aligned `gift_sub`, `watch_streak`, `like`, and `moderation` badge labels.
- Eliminated desktop log scrolling and layout lag by replacing per-row `container.NewThemeOverride` label wrappers with direct `canvas.Text` renderers (`hoverCellLabel`, `wrappedCellLabel`) to prevent Fyne `ResetThemeCaches()` thrashing, caching resolved log styles/column options/scroll direction/emote-row subsets on `LogsView`, memoizing `AvatarCache` disk misses, hiding hover tooltips while scrolling, and deferring inactive-tab style rebuilds.
- **Window Close Deadlock & Background Process Exit Hang (`internal/ui/main_window.go`, `cmd/towncrier/main.go`)**:
  - Moved subsystem shutdown off the synchronous GLFW `WM_CLOSE` callback thread onto a background goroutine before dispatching `w.Close()` / `fyneApp.Quit()`, and added a 4-second post-`Quit()` watchdog that logs a goroutine stack dump and forces clean exit if Fyne's event loop stalls so `towncrier-core.exe` and the launcher do not remain running invisibly in the background.
- **SSE Overlay Shutdown Race & Overlay Editor Timer Cleanup (`internal/ws`, `internal/ui`, `internal/app`)**:
  - Fixed a nil-channel shutdown race in `/api/overlay/stream`, `/api/overlay/events`, `/api/overlay/subtitles/stream`, and `/plugins/<uuid>/events` where `Server.Stop()` clearing `stopCh` could leave SSE handlers unable to observe server shutdown.
  - Stopped pending 150ms debounce timers on `SettingsView.Close()` across all overlay style/canvas editors (`chatTTSStyleEditor`, `subtitlesStyleEditor`, `pluginOverlayStyleEditor`, `overlayCanvasEditor`) and routed sessionless async `updateConfig` calls onto the Fyne UI thread via `fyne.Do`.
  - Serialized `Session.UpdateConfig` with `configUpdateMu` to prevent lost read-modify-write updates and overlapping subsystem reloads under concurrent overlay/config changes.
  - Expanded race-detector stress coverage (`-race -count=5`) in `./build.sh test` across `internal/ws`, `internal/bot`, `internal/pluginhost`, `internal/ui`, `pkg/audio`, `pkg/stt`, `pkg/tts`, and `pkg/translate`, and added missing session/view cleanups in UI tests.
- **Standalone Chat & Now-Speaking OBS Overlay Font Scaling (`/overlay/chat`, `/overlay/tts`)**:
  - Fixed `/overlay/chat` (`internal/ws/overlays/chat.html`) setting an inline `--font-scale` on `<html>` that overrode `:root` CSS from **Chat & Now-Speaking Style**, and decoupled `Session.QueryOverlayChat` (`internal/app/session.go`) from in-app Live Log zoom (`Logging.ChatScale` / `preset.ChatScale`) so explicit `?scale=` URL overrides take precedence over the overlay style's `FontScale`.
  - Wired `--font-scale`, `em`-based typography, and `--card-radius` into `/overlay/tts` (`internal/ws/overlays/tts.html`) so standalone Now-Speaking overlays respect **Chat & Now-Speaking Style** font scale and corner radius while preserving explicit `?scale=` URL zoom.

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
