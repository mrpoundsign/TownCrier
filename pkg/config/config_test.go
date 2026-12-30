package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Version != CurrentVersion {
		t.Errorf("expected version %d, got %d", CurrentVersion, cfg.Version)
	}
	if !cfg.GlobalChatRules.SpeakNames {
		t.Error("expected speak_names to be true by default")
	}
	if cfg.GlobalChatRules.SpeakEmotes {
		t.Error("expected speak_emotes to be false by default")
	}
	if cfg.GlobalChatRules.DefaultVoice != "supertonic:f1" {
		t.Errorf("expected default voice 'supertonic:f1', got %q", cfg.GlobalChatRules.DefaultVoice)
	}
	if cfg.GlobalChatRules.DefaultSpeed != 1.0 {
		t.Errorf("expected default speed 1.0, got %f", cfg.GlobalChatRules.DefaultSpeed)
	}
	if !cfg.Platforms["twitch"].EverEnabled {
		t.Error("expected Twitch EverEnabled to be true by default")
	}
	if !cfg.Bots.IgnoreKnownBots {
		t.Error("expected IgnoreKnownBots to be true by default")
	}
	if cfg.Bots.IgnoreBroadcaster {
		t.Error("expected IgnoreBroadcaster to be false by default")
	}
	if !cfg.TTS.Enabled {
		t.Error("expected TTS.Enabled to be true by default")
	}
	if cfg.Logging.ChatScale != 100 {
		t.Errorf("expected Logging.ChatScale 100 by default, got %d", cfg.Logging.ChatScale)
	}
	if !cfg.Logging.AnimateEmotes {
		t.Error("expected Logging.AnimateEmotes to be true by default")
	}
}

func TestAnimateEmotesPersistenceAndLegacyDefault(t *testing.T) {
	tmpDir := t.TempDir()
	legacyPath := filepath.Join(tmpDir, "legacy.json")
	if err := os.WriteFile(legacyPath, []byte(`{"version": 1, "logging": {"enabled": true}}`), 0o600); err != nil {
		t.Fatalf("WriteFile legacy config: %v", err)
	}
	legacyLoaded, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("Load legacy config failed: %v", err)
	}
	if !legacyLoaded.Logging.AnimateEmotes {
		t.Error("expected legacy config missing animate_emotes to default to true")
	}

	disabledPath := filepath.Join(tmpDir, "disabled.json")
	cfg := DefaultConfig()
	cfg.Logging.AnimateEmotes = false
	if err := Save(disabledPath, cfg); err != nil {
		t.Fatalf("Save disabled config: %v", err)
	}
	disabledLoaded, err := Load(disabledPath)
	if err != nil {
		t.Fatalf("Load disabled config failed: %v", err)
	}
	if disabledLoaded.Logging.AnimateEmotes {
		t.Error("expected disabled AnimateEmotes=false to persist across Save/Load")
	}
}

func TestLoggingConfigLogSTTAndLiveLogPresetShowSTT(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")

	cfg := DefaultConfig()
	if !cfg.Logging.EffectiveLogSTT() {
		t.Fatal("expected EffectiveLogSTT() to default to true")
	}
	if cfg.Logging.LogSTTWhenOffline {
		t.Fatal("expected LogSTTWhenOffline to default to false")
	}
	cfg.Logging.SetLogSTT(false)
	cfg.Logging.LogSTTWhenOffline = true
	cfg.Logging.LiveLogs = []LiveLogPreset{
		{
			ID:        "stt-on",
			Name:      "With STT",
			ShowSTT:   true,
			EventType: "All Types",
		},
		{
			ID:        "stt-off",
			Name:      "Without STT",
			ShowSTT:   false,
			EventType: "Chat Only",
		},
	}

	if err := Save(configPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if loaded.Logging.EffectiveLogSTT() {
		t.Error("expected LogSTT=false to persist across Save/Load")
	}
	if !loaded.Logging.LogSTTWhenOffline {
		t.Error("expected LogSTTWhenOffline=true to persist across Save/Load")
	}
	if len(loaded.Logging.LiveLogs) != 2 {
		t.Fatalf("expected 2 presets, got %d", len(loaded.Logging.LiveLogs))
	}
	if !loaded.Logging.LiveLogs[0].ShowSTT {
		t.Error("expected preset 0 ShowSTT=true to persist")
	}
	if loaded.Logging.LiveLogs[1].ShowSTT {
		t.Error("expected preset 1 ShowSTT=false to persist")
	}
}

func TestChatScalePersistenceAndClamping(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")

	cfg := DefaultConfig()
	cfg.Logging.ChatScale = 145
	cfg.Logging.LiveLogs = []LiveLogPreset{
		{
			ID:        "preset-inherit",
			Name:      "Inherit",
			ChatScale: 0,
		},
		{
			ID:        "preset-custom",
			Name:      "Custom 180",
			ChatScale: 180,
		},
		{
			ID:        "preset-low",
			Name:      "Too Low",
			ChatScale: 20,
		},
		{
			ID:        "preset-high",
			Name:      "Too High",
			ChatScale: 500,
		},
	}

	if err := Save(configPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if loaded.Logging.ChatScale != 145 {
		t.Errorf("expected Logging.ChatScale 145, got %d", loaded.Logging.ChatScale)
	}
	if len(loaded.Logging.LiveLogs) != 4 {
		t.Fatalf("expected 4 LiveLogPresets, got %d", len(loaded.Logging.LiveLogs))
	}
	if loaded.Logging.LiveLogs[0].ChatScale != 0 {
		t.Errorf("expected preset 0 ChatScale 0 (inherit), got %d", loaded.Logging.LiveLogs[0].ChatScale)
	}
	if loaded.Logging.LiveLogs[1].ChatScale != 180 {
		t.Errorf("expected preset 1 ChatScale 180, got %d", loaded.Logging.LiveLogs[1].ChatScale)
	}
	if loaded.Logging.LiveLogs[2].ChatScale != 50 {
		t.Errorf("expected preset 2 ChatScale clamped to 50, got %d", loaded.Logging.LiveLogs[2].ChatScale)
	}
	if loaded.Logging.LiveLogs[3].ChatScale != 300 {
		t.Errorf("expected preset 3 ChatScale clamped to 300, got %d", loaded.Logging.LiveLogs[3].ChatScale)
	}
}

func TestTTSConfigEnabledRetention(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")

	cfg := DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.TTS.UseGPU = true
	cfg.TTS.NumThreads = 6
	cfg.TTS.ModelFamily = "kokoro"
	cfg.TTS.Preset = "balanced"
	cfg.GlobalChatRules.DefaultVoice = "af_bella"

	if err := Save(configPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if loaded.TTS.Enabled {
		t.Error("expected loaded.TTS.Enabled to remain false")
	}
	if !loaded.TTS.UseGPU {
		t.Errorf("expected TTS.UseGPU true, got %v", loaded.TTS.UseGPU)
	}
	if loaded.TTS.NumThreads != 6 {
		t.Errorf("expected TTS.NumThreads 6, got %d", loaded.TTS.NumThreads)
	}
	if loaded.TTS.ModelFamily != "kokoro" {
		t.Errorf("expected TTS.ModelFamily 'kokoro', got %q", loaded.TTS.ModelFamily)
	}
	if loaded.TTS.Preset != "balanced" {
		t.Errorf("expected TTS.Preset 'balanced', got %q", loaded.TTS.Preset)
	}
	if loaded.GlobalChatRules.DefaultVoice != "af_bella" {
		t.Errorf("expected DefaultVoice 'af_bella', got %q", loaded.GlobalChatRules.DefaultVoice)
	}
}

func TestSaveAndLoadAtomic(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "sub", "config.json")

	cfg := DefaultConfig()
	cfg.Audio.DeviceName = "Virtual Cable A"
	cfg.GlobalChatRules.DefaultVoice = "am_adam"
	cfg.GlobalChatRules.DefaultSpeed = 1.15

	if err := Save(configPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if loaded.Audio.DeviceName != "Virtual Cable A" {
		t.Errorf("expected device name 'Virtual Cable A', got %q", loaded.Audio.DeviceName)
	}
	if loaded.GlobalChatRules.DefaultVoice != "am_adam" {
		t.Errorf("expected voice 'am_adam', got %q", loaded.GlobalChatRules.DefaultVoice)
	}
	if loaded.GlobalChatRules.DefaultSpeed != 1.15 {
		t.Errorf("expected speed 1.15, got %f", loaded.GlobalChatRules.DefaultSpeed)
	}
}

func TestLoadNonExistent(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "missing.json")

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("expected nil error on missing config, got %v", err)
	}
	if cfg.Version != CurrentVersion {
		t.Errorf("expected default version, got %d", cfg.Version)
	}
}

func TestLoadCorrupt(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "corrupt.json")

	if err := os.WriteFile(configPath, []byte("invalid json {{"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := Load(configPath)
	if err == nil {
		t.Fatal("expected error when loading corrupt JSON")
	}
}

func TestEffectiveChatRules(t *testing.T) {
	cfg := DefaultConfig()
	cfg.GlobalChatRules.SpeakNames = true
	cfg.GlobalChatRules.SpeakEmotes = false
	cfg.GlobalChatRules.DeduplicateEmotes = true
	cfg.GlobalChatRules.MaxDuplicateWords = 2
	cfg.GlobalChatRules.DefaultVoice = "af_bella"
	cfg.GlobalChatRules.DefaultSpeed = 1.0

	// Case 1: Platform without overrides inherits global
	names, emotes, dedupe, maxDup, platformName, voice, speed := cfg.EffectiveChatRules("twitch")
	if !names || emotes || !dedupe || maxDup != 2 || platformName || voice != "af_bella" || speed != 1.0 {
		t.Errorf("unexpected global inheritance: names=%v, emotes=%v, dedupe=%v, maxDup=%d, platformName=%v, voice=%s, speed=%f",
			names, emotes, dedupe, maxDup, platformName, voice, speed)
	}

	// Case 2: Platform with legacy OverrideRules enabled
	p := cfg.Platforms["twitch"]
	p.Overrides.OverrideRules = true
	p.Overrides.SpeakNames = false
	p.Overrides.SpeakEmotes = true
	p.Overrides.DeduplicateEmotes = false
	p.Overrides.MaxDuplicateWords = 1
	p.Overrides.DefaultVoice = "am_michael"
	p.Overrides.DefaultSpeed = 1.25
	cfg.Platforms["twitch"] = p

	names, emotes, dedupe, maxDup, platformName, voice, speed = cfg.EffectiveChatRules("twitch")
	if names || !emotes || dedupe || maxDup != 1 || platformName || voice != "am_michael" || speed != 1.25 {
		t.Errorf("unexpected platform override: names=%v, emotes=%v, dedupe=%v, maxDup=%d, platformName=%v, voice=%s, speed=%f",
			names, emotes, dedupe, maxDup, platformName, voice, speed)
	}

	// Case 3: Per-setting overrides (independent without master checkbox)
	yt := cfg.Platforms["youtube"]
	yt.Overrides.SpeakNamesMode = OverrideModeOff
	yt.Overrides.SpeakPlatformNameMode = OverrideModeOn
	yt.Overrides.MaxDuplicateWordsMode = "3"
	yt.Overrides.VoiceOverrideMode = OverrideModeCustom
	yt.Overrides.DefaultVoice = "bf_emma"
	yt.Overrides.DefaultSpeed = 1.1
	cfg.Platforms["youtube"] = yt

	names, emotes, dedupe, maxDup, platformName, voice, speed = cfg.EffectiveChatRules("youtube")
	if names || emotes || !dedupe || maxDup != 3 || !platformName || voice != "bf_emma" || speed != 1.1 {
		t.Errorf("unexpected per-setting override: names=%v, emotes=%v, dedupe=%v, maxDup=%d, platformName=%v, voice=%s, speed=%f",
			names, emotes, dedupe, maxDup, platformName, voice, speed)
	}
}

func TestMigrateLegacyOverrideRulesToPerSettingModes(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")

	cfg := DefaultConfig()
	tw := cfg.Platforms["twitch"]
	tw.Overrides.OverrideRules = true
	tw.Overrides.SpeakNames = false
	tw.Overrides.SpeakEmotes = true
	tw.Overrides.DeduplicateEmotes = false
	tw.Overrides.MaxDuplicateWords = -1
	tw.Overrides.SpeakPlatformName = true
	tw.Overrides.IgnoreMentionsMode = IgnoreMentionsAll
	tw.Overrides.AllowBroadcasterMentions = true
	tw.Overrides.PlayAlertOnIgnoredMention = true
	tw.Overrides.DefaultVoice = "am_adam"
	tw.Overrides.DefaultSpeed = 1.2
	cfg.Platforms["twitch"] = tw

	if err := Save(configPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	ov := loaded.Platforms["twitch"].Overrides
	if ov.OverrideRules {
		t.Error("expected legacy OverrideRules to be cleared to false after migration")
	}
	if ov.SpeakNamesMode != OverrideModeOff || ov.SpeakEmotesMode != OverrideModeOn || ov.DeduplicateEmotesMode != OverrideModeOff {
		t.Errorf("unexpected migrated bool modes: names=%q, emotes=%q, dedupe=%q", ov.SpeakNamesMode, ov.SpeakEmotesMode, ov.DeduplicateEmotesMode)
	}
	if ov.MaxDuplicateWordsMode != OverrideModeOff {
		t.Errorf("expected MaxDuplicateWordsMode='off', got %q", ov.MaxDuplicateWordsMode)
	}
	if ov.SpeakPlatformNameMode != OverrideModeOn {
		t.Errorf("expected SpeakPlatformNameMode='on', got %q", ov.SpeakPlatformNameMode)
	}
	if ov.IgnoreMentionsOverride != IgnoreMentionsAll || ov.AllowBroadcasterMentionsMode != OverrideModeOn || ov.PlayAlertOnIgnoredMentionMode != OverrideModeOn {
		t.Errorf("unexpected migrated mention modes: mode=%q, broadcaster=%q, alert=%q",
			ov.IgnoreMentionsOverride, ov.AllowBroadcasterMentionsMode, ov.PlayAlertOnIgnoredMentionMode)
	}
	if ov.VoiceOverrideMode != OverrideModeCustom {
		t.Errorf("expected VoiceOverrideMode='custom', got %q", ov.VoiceOverrideMode)
	}

	// Verify unoverridden platform (youtube) kept all modes as global
	ytOv := loaded.Platforms["youtube"].Overrides
	if NormalizeBoolOverrideMode(ytOv.SpeakNamesMode) != OverrideModeGlobal || NormalizeVoiceOverrideMode(ytOv.VoiceOverrideMode) != OverrideModeGlobal {
		t.Errorf("expected unoverridden youtube to stay global, got %+v", ytOv)
	}
}

func TestClone(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Audio.DeviceName = "Original"

	clone := cfg.Clone()
	clone.Audio.DeviceName = "Modified"

	if cfg.Audio.DeviceName != "Original" {
		t.Errorf("modifying clone mutated original config: %s", cfg.Audio.DeviceName)
	}
}

func TestLegacyMigration(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("APPDATA", tmpDir)

	legacyDir := filepath.Join(tmpDir, "OctochorpeBot")
	if err := os.MkdirAll(legacyDir, 0700); err != nil {
		t.Fatalf("failed to create legacy dir: %v", err)
	}

	legacyCfg := DefaultConfig()
	legacyCfg.GlobalChatRules.DefaultVoice = "af_nicole"
	legacyCfg.Audio.DeviceName = "Migrated Device"

	legacyPath := filepath.Join(legacyDir, "config.json")
	if err := Save(legacyPath, legacyCfg); err != nil {
		t.Fatalf("failed to save legacy config: %v", err)
	}

	newPath := filepath.Join(tmpDir, "com.github.mrpoundsign.towncrier", "config.json")

	// Calling Load with non-existent newPath should detect legacy config and migrate to newPath
	migrated, err := Load(newPath)
	if err != nil {
		t.Fatalf("Load with legacy migration failed: %v", err)
	}

	if migrated.GlobalChatRules.DefaultVoice != "af_nicole" {
		t.Errorf("expected migrated voice 'af_nicole', got %q", migrated.GlobalChatRules.DefaultVoice)
	}
	if migrated.Audio.DeviceName != "Migrated Device" {
		t.Errorf("expected migrated device 'Migrated Device', got %q", migrated.Audio.DeviceName)
	}

	if _, err := os.Stat(newPath); err != nil {
		t.Errorf("expected migrated config at %s, got error: %v", newPath, err)
	}
}

func TestLookupViewerCaseInsensitive(t *testing.T) {
	viewers := map[string]ViewerConfig{
		"twitch:mrpoundsign": {
			Platform: "twitch",
			UserID:   "MrPoundSign",
			Voice:    "am_adam",
			Speed:    1.2,
		},
		"twitch:mixedcaseuser": {
			Platform: "twitch",
			UserID:   "MixedCaseUser",
			Voice:    "af_bella",
			Allowed:  true,
		},
		"Twitch:OldLegacyUser": {
			Platform: "Twitch",
			UserID:   "OldLegacyUser",
			Voice:    "am_michael",
			Ignored:  true,
		},
	}

	// 1. Lowercase lookup matching mixed-case UserID
	vc, ok := LookupViewer(viewers, "twitch", "mrpoundsign", "mrpoundsign")
	if !ok || vc.Voice != "am_adam" {
		t.Errorf("expected to find twitch:mrpoundsign with voice am_adam, got %v (ok=%v)", vc, ok)
	}

	// 2. Uppercase platform and username lookup
	vc, ok = LookupViewer(viewers, "TWITCH", "12345", "MRPOUNDSIGN")
	if !ok || vc.Voice != "am_adam" {
		t.Errorf("expected to find MRPOUNDSIGN by username, got %v (ok=%v)", vc, ok)
	}

	// 3. MixedCaseUser lookup with lowercase
	vc, ok = LookupViewer(viewers, "twitch", "", "mixedcaseuser")
	if !ok || !vc.Allowed {
		t.Errorf("expected to find mixedcaseuser, got %v (ok=%v)", vc, ok)
	}

	// 4. Legacy unnormalized key
	vc, ok = LookupViewer(viewers, "twitch", "oldlegacyuser", "oldlegacyuser")
	if !ok || !vc.Ignored {
		t.Errorf("expected to find OldLegacyUser, got %v (ok=%v)", vc, ok)
	}

	// 5. Non-existent viewer
	_, ok = LookupViewer(viewers, "twitch", "unknown", "unknown")
	if ok {
		t.Error("expected non-existent viewer to return false")
	}
}

func TestLookupViewerMultiPlatform(t *testing.T) {
	viewers := map[string]ViewerConfig{
		"twitch:mrpoundsign": {
			Platform: "twitch",
			UserID:   "mrpoundsign",
			Accounts: []ViewerAccount{
				{Platform: "twitch", UserID: "mrpoundsign"},
				{Platform: "youtube", UserID: "@MrPoundSignYT"},
				{Platform: "tiktok", UserID: "poundsign_tt"},
			},
			Voice:    "am_adam",
			Speed:    1.25,
			Nickname: "Pound",
		},
	}

	// Match Twitch account
	vc, ok := LookupViewer(viewers, "twitch", "mrpoundsign", "mrpoundsign")
	if !ok || vc.Nickname != "Pound" || vc.Voice != "am_adam" {
		t.Fatalf("expected Twitch match, got %+v (ok=%v)", vc, ok)
	}

	// Match YouTube account with or without leading '@'
	vc, ok = LookupViewer(viewers, "youtube", "UC12345", "@mrpoundsignyt")
	if !ok || vc.Nickname != "Pound" || vc.Speed != 1.25 {
		t.Fatalf("expected YouTube match with @handle, got %+v (ok=%v)", vc, ok)
	}
	vc, ok = LookupViewer(viewers, "youtube", "", "MrPoundSignYT")
	if !ok || vc.Nickname != "Pound" {
		t.Fatalf("expected YouTube match without @ prefix, got %+v (ok=%v)", vc, ok)
	}

	// Match TikTok account
	key, vc, ok := LookupViewerWithKey(viewers, "tiktok", "poundsign_tt", "poundsign_tt")
	if !ok || key != "twitch:mrpoundsign" || vc.Voice != "am_adam" {
		t.Fatalf("expected TikTok match with key 'twitch:mrpoundsign', got key=%q vc=%+v (ok=%v)", key, vc, ok)
	}
}

func TestEffectiveMentionRules(t *testing.T) {
	cfg := DefaultConfig()

	// Default is "off", false, false
	mode, allowBroadcaster, playAlert := cfg.EffectiveMentionRules("twitch")
	if mode != IgnoreMentionsOff || allowBroadcaster || playAlert {
		t.Fatalf("expected default ('off', false, false), got (%q, %v, %v)", mode, allowBroadcaster, playAlert)
	}

	// Set global rules
	cfg.GlobalChatRules.IgnoreMentionsMode = IgnoreMentionsRepliesAndLeading
	cfg.GlobalChatRules.AllowBroadcasterMentions = true
	cfg.GlobalChatRules.PlayAlertOnIgnoredMention = true

	mode, allowBroadcaster, playAlert = cfg.EffectiveMentionRules("twitch")
	if mode != IgnoreMentionsRepliesAndLeading || !allowBroadcaster || !playAlert {
		t.Fatalf("expected inherited ('replies_and_leading', true, true), got (%q, %v, %v)", mode, allowBroadcaster, playAlert)
	}

	// Enable platform override on twitch
	p := cfg.Platforms["twitch"]
	p.Overrides.OverrideRules = true
	p.Overrides.IgnoreMentionsMode = IgnoreMentionsAll
	p.Overrides.AllowBroadcasterMentions = false
	p.Overrides.PlayAlertOnIgnoredMention = false
	cfg.Platforms["twitch"] = p

	mode, allowBroadcaster, playAlert = cfg.EffectiveMentionRules("twitch")
	if mode != IgnoreMentionsAll || allowBroadcaster || playAlert {
		t.Fatalf("expected twitch override ('all', false, false), got (%q, %v, %v)", mode, allowBroadcaster, playAlert)
	}

	// YouTube still inherits global
	mode, allowBroadcaster, playAlert = cfg.EffectiveMentionRules("youtube")
	if mode != IgnoreMentionsRepliesAndLeading || !allowBroadcaster || !playAlert {
		t.Fatalf("expected youtube inherited ('replies_and_leading', true, true), got (%q, %v, %v)", mode, allowBroadcaster, playAlert)
	}
}

func TestTranslationConfigAndOverrides(t *testing.T) {
	store := NewMemoryStore(nil)
	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.Translation.Enabled {
		t.Fatalf("expected default Translation.Enabled=false")
	}
	if cfg.Translation.Provider != TranslationProviderMyMemory {
		t.Fatalf("expected default Translation.Provider=%q, got %q", TranslationProviderMyMemory, cfg.Translation.Provider)
	}
	if cfg.Translation.TargetLang != DefaultTranslationTargetLang {
		t.Fatalf("expected default Translation.TargetLang=%q, got %q", DefaultTranslationTargetLang, cfg.Translation.TargetLang)
	}
	if NormalizeTranslationTargetLang("tl") != "tl" {
		t.Fatalf("expected NormalizeTranslationTargetLang('tl')='tl', got %q", NormalizeTranslationTargetLang("tl"))
	}
	if NormalizeTranslationProvider("deepl") != TranslationProviderDeepL {
		t.Fatalf("expected NormalizeTranslationProvider('deepl')=%q", TranslationProviderDeepL)
	}
	if NormalizeTranslationProvider("google") != TranslationProviderGoogle {
		t.Fatalf("expected NormalizeTranslationProvider('google')=%q", TranslationProviderGoogle)
	}
	if NormalizeTranslationRoutingMode("round_robin") != TranslationRoutingRoundRobin {
		t.Fatalf("expected NormalizeTranslationRoutingMode('round_robin')=%q", TranslationRoutingRoundRobin)
	}
	if NormalizeTranslationRoutingMode("invalid") != TranslationRoutingPriority {
		t.Fatalf("expected NormalizeTranslationRoutingMode('invalid')=%q", TranslationRoutingPriority)
	}
	if !cfg.Translation.PlayChimeBeforeSpeak {
		t.Fatalf("expected default PlayChimeBeforeSpeak=true")
	}
	if len(cfg.Translation.Providers) != len(AllTranslationProviders) {
		t.Fatalf("expected %d providers by default, got %d", len(AllTranslationProviders), len(cfg.Translation.Providers))
	}
	if cfg.Translation.Providers[0].Provider != TranslationProviderMyMemory || !cfg.Translation.Providers[0].Enabled {
		t.Fatalf("expected MyMemory enabled at #1 by default, got %+v", cfg.Translation.Providers[0])
	}

	// Verify legacy single-provider migration populates Providers with legacy primary #1 and MyMemory #2
	legacy := TranslationConfig{
		Enabled:      true,
		Provider:     TranslationProviderOllama,
		EndpointURL:  "http://127.0.0.1:11434",
		Model:        "llama3.2",
		ContactEmail: "test@example.com",
	}
	NormalizeTranslationProviders(&legacy)
	if len(legacy.Providers) != len(AllTranslationProviders) {
		t.Fatalf("expected %d providers after migration, got %d", len(AllTranslationProviders), len(legacy.Providers))
	}
	if legacy.Providers[0].Provider != TranslationProviderOllama || !legacy.Providers[0].Enabled || legacy.Providers[0].Model != "llama3.2" {
		t.Fatalf("expected migrated #1 to be Ollama enabled with model llama3.2, got %+v", legacy.Providers[0])
	}
	if legacy.Providers[1].Provider != TranslationProviderMyMemory || !legacy.Providers[1].Enabled || legacy.Providers[1].ContactEmail != "test@example.com" {
		t.Fatalf("expected migrated #2 to be MyMemory enabled with ContactEmail, got %+v", legacy.Providers[1])
	}

	if cfg.EffectiveTranslationEnabled("twitch") {
		t.Fatalf("expected EffectiveTranslationEnabled('twitch')=false by default")
	}

	// Enable globally
	cfg.Translation.Enabled = true
	if !cfg.EffectiveTranslationEnabled("twitch") {
		t.Fatalf("expected EffectiveTranslationEnabled('twitch')=true when enabled globally")
	}

	// Override off on twitch, on on youtube
	pTw := cfg.Platforms["twitch"]
	pTw.Overrides.TranslateMode = OverrideModeOff
	cfg.Platforms["twitch"] = pTw

	pYt := cfg.Platforms["youtube"]
	pYt.Overrides.TranslateMode = OverrideModeOn
	cfg.Platforms["youtube"] = pYt

	if cfg.EffectiveTranslationEnabled("twitch") {
		t.Fatalf("expected EffectiveTranslationEnabled('twitch')=false when overridden off")
	}
	cfg.Translation.Enabled = false
	if !cfg.EffectiveTranslationEnabled("youtube") {
		t.Fatalf("expected EffectiveTranslationEnabled('youtube')=true when overridden on")
	}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
}

func TestEffectiveCoalesceSecondsAndOverrides(t *testing.T) {
	store := NewMemoryStore(nil)
	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if cfg.GlobalChatRules.CoalesceConsecutiveSeconds != DefaultCoalesceConsecutiveSeconds {
		t.Fatalf("expected default CoalesceConsecutiveSeconds=%d, got %d", DefaultCoalesceConsecutiveSeconds, cfg.GlobalChatRules.CoalesceConsecutiveSeconds)
	}
	if got := cfg.EffectiveCoalesceSeconds("twitch"); got != 20 {
		t.Fatalf("expected EffectiveCoalesceSeconds('twitch')=20 by default, got %d", got)
	}

	// Global Off (-1) disables coalescing
	cfg.GlobalChatRules.CoalesceConsecutiveSeconds = -1
	if got := cfg.EffectiveCoalesceSeconds("twitch"); got != 0 {
		t.Fatalf("expected EffectiveCoalesceSeconds('twitch')=0 when global is -1, got %d", got)
	}

	// Per-platform override via CoalesceConsecutiveMode
	pTw := cfg.Platforms["twitch"]
	pTw.Overrides.CoalesceConsecutiveMode = "30"
	cfg.Platforms["twitch"] = pTw
	if got := cfg.EffectiveCoalesceSeconds("twitch"); got != 30 {
		t.Fatalf("expected EffectiveCoalesceSeconds('twitch')=30 when overridden to '30', got %d", got)
	}

	// Per-platform override to 'off' when global is 15s
	cfg.GlobalChatRules.CoalesceConsecutiveSeconds = 15
	pYt := cfg.Platforms["youtube"]
	pYt.Overrides.CoalesceConsecutiveMode = OverrideModeOff
	cfg.Platforms["youtube"] = pYt
	if got := cfg.EffectiveCoalesceSeconds("youtube"); got != 0 {
		t.Fatalf("expected EffectiveCoalesceSeconds('youtube')=0 when overridden to off, got %d", got)
	}
	if got := cfg.EffectiveCoalesceSeconds("kick"); got != 15 {
		t.Fatalf("expected EffectiveCoalesceSeconds('kick')=15 inheriting global, got %d", got)
	}

	// SpeakNames disabled on platform forces EffectiveCoalesceSeconds to 0
	pKick := cfg.Platforms["kick"]
	pKick.Overrides.SpeakNamesMode = OverrideModeOff
	cfg.Platforms["kick"] = pKick
	if got := cfg.EffectiveCoalesceSeconds("kick"); got != 0 {
		t.Fatalf("expected EffectiveCoalesceSeconds('kick')=0 when SpeakNames is off, got %d", got)
	}
}

func TestEffectiveNaturalizeNames(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.EffectiveNaturalizeNames("twitch") {
		t.Fatal("expected EffectiveNaturalizeNames('twitch')=true by default")
	}

	// Global off
	cfg.GlobalChatRules.NaturalizeNames = false
	if cfg.EffectiveNaturalizeNames("twitch") {
		t.Fatal("expected EffectiveNaturalizeNames('twitch')=false when global is false")
	}

	// Platform override On
	pTw := cfg.Platforms["twitch"]
	pTw.Overrides.NaturalizeNamesMode = OverrideModeOn
	cfg.Platforms["twitch"] = pTw
	if !cfg.EffectiveNaturalizeNames("twitch") {
		t.Fatal("expected EffectiveNaturalizeNames('twitch')=true when overridden to On")
	}

	// Platform override Off when global is On
	cfg.GlobalChatRules.NaturalizeNames = true
	pYt := cfg.Platforms["youtube"]
	pYt.Overrides.NaturalizeNamesMode = OverrideModeOff
	cfg.Platforms["youtube"] = pYt
	if cfg.EffectiveNaturalizeNames("youtube") {
		t.Fatal("expected EffectiveNaturalizeNames('youtube')=false when overridden to Off")
	}
}

func TestEffectiveStripEmotePrefixes(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.EffectiveStripEmotePrefixes("twitch") {
		t.Fatal("expected EffectiveStripEmotePrefixes('twitch')=true by default")
	}

	// Global off
	cfg.GlobalChatRules.StripEmotePrefixes = false
	if cfg.EffectiveStripEmotePrefixes("twitch") {
		t.Fatal("expected EffectiveStripEmotePrefixes('twitch')=false when global is false")
	}

	// Platform override On
	pTw := cfg.Platforms["twitch"]
	pTw.Overrides.StripEmotePrefixesMode = OverrideModeOn
	cfg.Platforms["twitch"] = pTw
	if !cfg.EffectiveStripEmotePrefixes("twitch") {
		t.Fatal("expected EffectiveStripEmotePrefixes('twitch')=true when overridden to On")
	}

	// Platform override Off when global is On
	cfg.GlobalChatRules.StripEmotePrefixes = true
	pTw.Overrides.StripEmotePrefixesMode = OverrideModeOff
	cfg.Platforms["twitch"] = pTw
	if cfg.EffectiveStripEmotePrefixes("twitch") {
		t.Fatal("expected EffectiveStripEmotePrefixes('twitch')=false when overridden to Off")
	}

	// Legacy config JSON with override_rules=true and absent strip_emote_prefixes inherits global (true)
	legacyPath := filepath.Join(t.TempDir(), "legacy_override.json")
	legacyJSON := `{
		"platforms": {
			"twitch": {
				"overrides": {
					"override_rules": true,
					"speak_emotes": true
				}
			}
		}
	}`
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	loaded, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if mode := NormalizeBoolOverrideMode(loaded.Platforms["twitch"].Overrides.StripEmotePrefixesMode); mode != OverrideModeGlobal {
		t.Errorf("expected StripEmotePrefixesMode='global', got %q", mode)
	}
	if !loaded.EffectiveStripEmotePrefixes("twitch") {
		t.Error("expected legacy override_rules=true without strip_emote_prefixes to inherit global=true")
	}
}

func TestEffectiveAntiSpamRulesAndOverrides(t *testing.T) {
	store := NewMemoryStore(nil)
	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	zalgo, ascii, windowSec := cfg.EffectiveAntiSpamRules("twitch")
	if !zalgo || !ascii || windowSec != DefaultCopypastaWindowSeconds {
		t.Fatalf("expected default (true, true, %d), got (%v, %v, %d)", DefaultCopypastaWindowSeconds, zalgo, ascii, windowSec)
	}

	// Override Twitch: disable Zalgo & Copypasta, keep ASCII Art
	pTw := cfg.Platforms["twitch"]
	pTw.Overrides.StripZalgoMode = OverrideModeOff
	pTw.Overrides.DeduplicateCopypastaMode = OverrideModeOff
	cfg.Platforms["twitch"] = pTw

	zalgo, ascii, windowSec = cfg.EffectiveAntiSpamRules("twitch")
	if zalgo || !ascii || windowSec != 0 {
		t.Fatalf("expected twitch override (false, true, 0), got (%v, %v, %d)", zalgo, ascii, windowSec)
	}

	// Override YouTube to 60s window
	pYt := cfg.Platforms["youtube"]
	pYt.Overrides.DeduplicateCopypastaMode = "60"
	cfg.Platforms["youtube"] = pYt

	_, _, ytWin := cfg.EffectiveAntiSpamRules("youtube")
	if ytWin != 60 {
		t.Fatalf("expected youtube override window 60, got %d", ytWin)
	}
}

func TestVoiceSubtitlesConfigAndOverlayFeatureGating(t *testing.T) {
	store := NewMemoryStore(nil)
	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if cfg.VoiceSubtitles.Enabled {
		t.Fatal("expected VoiceSubtitles.Enabled=false by default")
	}
	if !slices.Equal(cfg.VoiceSubtitles.SpokenLanguages, []string{"en", "tl"}) {
		t.Fatalf("expected default spoken languages [en tl], got %v", cfg.VoiceSubtitles.SpokenLanguages)
	}
	if !slices.Equal(cfg.VoiceSubtitles.TargetLanguages, []string{"en", "tl", "ja"}) {
		t.Fatalf("expected default target languages [en tl ja], got %v", cfg.VoiceSubtitles.TargetLanguages)
	}
	if cfg.VoiceSubtitles.OverlayMaxLines != DefaultVoiceSubtitleMaxLines {
		t.Fatalf("expected default OverlayMaxLines=%d, got %d", DefaultVoiceSubtitleMaxLines, cfg.VoiceSubtitles.OverlayMaxLines)
	}

	// Verify EffectiveWebSocketFeatures runs server when ONLY VoiceSubtitles + SubtitlesOverlayEnabled are on
	cfg.TTS.Enabled = false
	cfg.Logging.Enabled = false
	cfg.WebSocket.Enabled = false
	cfg.WebSocket.SubtitlesOverlayEnabled = true
	cfg.VoiceSubtitles.Enabled = false
	if cfg.EffectiveSubtitlesOverlayEnabled() {
		t.Fatal("expected EffectiveSubtitlesOverlayEnabled()=false while VoiceSubtitles.Enabled=false")
	}
	_, _, _, anyOn := cfg.EffectiveWebSocketFeatures()
	if anyOn {
		t.Fatal("expected anyEnabled=false when VoiceSubtitles.Enabled=false")
	}

	cfg.VoiceSubtitles.Enabled = true
	if !cfg.EffectiveSubtitlesOverlayEnabled() {
		t.Fatal("expected EffectiveSubtitlesOverlayEnabled()=true when both flags enabled")
	}
	_, _, _, anyOn = cfg.EffectiveWebSocketFeatures()
	if !anyOn {
		t.Fatal("expected anyEnabled=true when SubtitlesOverlay is active even with TTS & Logging off")
	}

	// Verify Save + Load round-trip in isolated temp dir preserves custom ordered target & spoken language lists
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg.VoiceSubtitles.SpokenLanguages = []string{"FIL", "en", "tl"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"tl", "ja"}
	cfg.VoiceSubtitles.OverlayFadeSeconds = -1 // never fade
	cfg.VoiceSubtitles.OverlayMaxLines = -1    // unlimited
	cfg.VoiceSubtitles.OverlayPosition = "TOP"
	cfg.VoiceSubtitles.OverlayAlign = "left"
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save() failed: %v", err)
	}

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	if !slices.Equal(loaded.VoiceSubtitles.SpokenLanguages, []string{"tl", "en"}) {
		t.Fatalf("expected spoken languages [tl en], got %v", loaded.VoiceSubtitles.SpokenLanguages)
	}
	if !slices.Equal(loaded.VoiceSubtitles.TargetLanguages, []string{"tl", "ja"}) {
		t.Fatalf("expected target languages [tl ja] (without re-adding default en), got %v", loaded.VoiceSubtitles.TargetLanguages)
	}
	if loaded.VoiceSubtitles.OverlayFadeSeconds != -1 || loaded.VoiceSubtitles.OverlayMaxLines != -1 || loaded.VoiceSubtitles.OverlayPosition != "top" || loaded.VoiceSubtitles.OverlayAlign != "left" {
		t.Fatalf("unexpected overlay properties after round-trip: %+v", loaded.VoiceSubtitles)
	}

	vsNorm := VoiceSubtitlesConfig{OverlayMaxLines: 0}
	NormalizeVoiceSubtitlesConfig(&vsNorm)
	if vsNorm.OverlayMaxLines != DefaultVoiceSubtitleMaxLines {
		t.Fatalf("expected OverlayMaxLines=0 to normalize to %d, got %d", DefaultVoiceSubtitleMaxLines, vsNorm.OverlayMaxLines)
	}
	vsNorm.OverlayMaxLines = 99
	NormalizeVoiceSubtitlesConfig(&vsNorm)
	if vsNorm.OverlayMaxLines != 12 {
		t.Fatalf("expected OverlayMaxLines=99 to clamp to 12, got %d", vsNorm.OverlayMaxLines)
	}
	cfg.VoiceSubtitles.OverlayMaxLines = 4
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save() with OverlayMaxLines=4 failed: %v", err)
	}
	loaded4, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() with OverlayMaxLines=4 failed: %v", err)
	}
	if loaded4.VoiceSubtitles.OverlayMaxLines != 4 {
		t.Fatalf("expected OverlayMaxLines=4 after round-trip, got %d", loaded4.VoiceSubtitles.OverlayMaxLines)
	}

	// Verify LivePartials defaults to true, persists false, and Clone isolates pointer
	if !DefaultConfig().VoiceSubtitles.EffectiveLivePartials() {
		t.Fatal("expected VoiceSubtitles.EffectiveLivePartials() to default to true")
	}
	cfg.VoiceSubtitles.SetLivePartials(false)
	cfg.VoiceSubtitles.PartialIntervalMs = 100 // should clamp to 350
	cloned := cfg.Clone()
	cloned.VoiceSubtitles.SetLivePartials(true)
	if cfg.VoiceSubtitles.EffectiveLivePartials() {
		t.Fatal("expected Clone() to isolate VoiceSubtitles.LivePartials pointer")
	}
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save() with LivePartials=false failed: %v", err)
	}
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() with LivePartials=false failed: %v", err)
	}
	if reloaded.VoiceSubtitles.EffectiveLivePartials() {
		t.Fatal("expected LivePartials=false to persist across Save/Load")
	}
	if reloaded.VoiceSubtitles.EffectivePartialMode() != SubtitlePartialModeOff {
		t.Fatalf("expected EffectivePartialMode()=%q when LivePartials=false, got %q", SubtitlePartialModeOff, reloaded.VoiceSubtitles.EffectivePartialMode())
	}
	if reloaded.VoiceSubtitles.PartialIntervalMs != 350 {
		t.Fatalf("expected PartialIntervalMs to clamp to 350, got %d", reloaded.VoiceSubtitles.PartialIntervalMs)
	}

	// Verify PartialMode normalization, SetPartialMode sync, and Save/Load round-trip
	if NormalizeVoiceSubtitlePartialMode("GARBLED") != SubtitlePartialModeGarbled ||
		NormalizeVoiceSubtitlePartialMode("blocks") != SubtitlePartialModeBlocks ||
		NormalizeVoiceSubtitlePartialMode("confirmed") != SubtitlePartialModeConfirmed ||
		NormalizeVoiceSubtitlePartialMode("hidden") != SubtitlePartialModeOff ||
		NormalizeVoiceSubtitlePartialMode("italics") != SubtitlePartialModeItalic ||
		NormalizeVoiceSubtitlePartialMode("unknown") != "" {
		t.Fatal("unexpected NormalizeVoiceSubtitlePartialMode result")
	}
	for _, mode := range []string{SubtitlePartialModeBlocks, SubtitlePartialModeGarbled, SubtitlePartialModeConfirmed, SubtitlePartialModeOff, SubtitlePartialModeItalic} {
		cfg.VoiceSubtitles.SetPartialMode(mode)
		if err := Save(cfgPath, cfg); err != nil {
			t.Fatalf("Save() with PartialMode=%q failed: %v", mode, err)
		}
		gotCfg, err := Load(cfgPath)
		if err != nil {
			t.Fatalf("Load() with PartialMode=%q failed: %v", mode, err)
		}
		if gotCfg.VoiceSubtitles.EffectivePartialMode() != mode {
			t.Fatalf("expected EffectivePartialMode()=%q after round-trip, got %q", mode, gotCfg.VoiceSubtitles.EffectivePartialMode())
		}
		wantLive := mode != SubtitlePartialModeOff
		if gotCfg.VoiceSubtitles.EffectiveLivePartials() != wantLive {
			t.Fatalf("expected EffectiveLivePartials()=%v for PartialMode=%q", wantLive, mode)
		}
	}

	// Legacy config with LivePartials=false and empty PartialMode maps to "off"
	legacyOff := VoiceSubtitlesConfig{}
	offVal := false
	legacyOff.LivePartials = &offVal
	if legacyOff.EffectivePartialMode() != SubtitlePartialModeOff || legacyOff.EffectiveLivePartials() {
		t.Fatalf("expected legacy LivePartials=false to map to off, got %q (live=%v)", legacyOff.EffectivePartialMode(), legacyOff.EffectiveLivePartials())
	}
}

func TestPluginsConfigDefaultsCloneAndLegacyLoad(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.Plugins.Enabled {
		t.Fatal("expected Plugins.Enabled to be true by default")
	}

	cfg.Plugins.ExtraPaths = []string{"/tmp/extra"}
	cfg.Plugins.DisabledPlugins = []string{"com.example.off"}
	cfg.Plugins.TrustedNative["com.example.nat"] = TrustedNativePlugin{SHA256: "abc123"}
	cfg.Plugins.PluginSettings["com.example.nat"] = map[string]any{"k": "v"}

	cloned := cfg.Clone()
	cloned.Plugins.ExtraPaths[0] = "/tmp/mutated"
	cloned.Plugins.DisabledPlugins[0] = "mutated"
	cloned.Plugins.TrustedNative["com.example.nat"] = TrustedNativePlugin{SHA256: "mutated"}
	cloned.Plugins.PluginSettings["com.example.nat"]["k"] = "mutated"

	if cfg.Plugins.ExtraPaths[0] != "/tmp/extra" ||
		cfg.Plugins.DisabledPlugins[0] != "com.example.off" ||
		cfg.Plugins.TrustedNative["com.example.nat"].SHA256 != "abc123" ||
		cfg.Plugins.PluginSettings["com.example.nat"]["k"] != "v" {
		t.Fatal("expected Clone() to deep-copy PluginsConfig slices and maps")
	}

	legacyPath := filepath.Join(t.TempDir(), "legacy_no_plugins.json")
	if err := os.WriteFile(legacyPath, []byte(`{"version": 2}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	loaded, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !loaded.Plugins.Enabled {
		t.Fatal("expected legacy config missing plugins section to default Plugins.Enabled=true")
	}
}

func TestWindowGeometryDefaultsNormalizeAndRoundTrip(t *testing.T) {
	def := DefaultConfig()
	if def.WindowWidth != DefaultWindowWidth || def.WindowHeight != DefaultWindowHeight {
		t.Fatalf("expected default window size %dx%d, got %dx%d", DefaultWindowWidth, DefaultWindowHeight, def.WindowWidth, def.WindowHeight)
	}
	if def.WindowWidth != 1200 || def.WindowHeight != 820 {
		t.Fatalf("expected 1200x820 defaults, got %dx%d", def.WindowWidth, def.WindowHeight)
	}
	if def.WindowMaximized {
		t.Fatal("expected WindowMaximized=false by default")
	}

	if w, h := NormalizeWindowSize(0, -10); w != DefaultWindowWidth || h != DefaultWindowHeight {
		t.Fatalf("expected zero/negative to normalize to %dx%d, got %dx%d", DefaultWindowWidth, DefaultWindowHeight, w, h)
	}
	if w, h := NormalizeWindowSize(320, 240); w != MinWindowWidth || h != MinWindowHeight {
		t.Fatalf("expected tiny sizes to clamp to %dx%d, got %dx%d", MinWindowWidth, MinWindowHeight, w, h)
	}
	if w, h := NormalizeWindowSize(99999, 99999); w != MaxWindowWidth || h != MaxWindowHeight {
		t.Fatalf("expected huge sizes to clamp to %dx%d, got %dx%d", MaxWindowWidth, MaxWindowHeight, w, h)
	}

	loc := TestLocations(t.TempDir())
	store, err := NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	cfg := DefaultConfig()
	cfg.WindowWidth = 1440
	cfg.WindowHeight = 900
	cfg.WindowMaximized = true
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.WindowWidth != 1440 || loaded.WindowHeight != 900 || !loaded.WindowMaximized {
		t.Fatalf("unexpected window geometry after round-trip: %dx%d max=%v", loaded.WindowWidth, loaded.WindowHeight, loaded.WindowMaximized)
	}
}

func TestTrayConfigDefaultsCloneAndRoundTrip(t *testing.T) {
	def := DefaultConfig()
	if !def.Tray.EffectiveKeepInTrayOnClose() {
		t.Fatal("expected EffectiveKeepInTrayOnClose to default to true")
	}
	if def.Tray.StartMinimizedToTray {
		t.Fatal("expected StartMinimizedToTray to default to false")
	}

	var zero TrayConfig
	if !zero.EffectiveKeepInTrayOnClose() {
		t.Fatal("expected zero-value TrayConfig to default EffectiveKeepInTrayOnClose to true")
	}

	cloned := def.Clone()
	cloned.Tray.SetKeepInTrayOnClose(false)
	cloned.Tray.StartMinimizedToTray = true
	if !def.Tray.EffectiveKeepInTrayOnClose() {
		t.Fatal("expected Clone() to isolate Tray.KeepInTrayOnClose pointer")
	}
	if def.Tray.StartMinimizedToTray {
		t.Fatal("expected Clone() to isolate Tray.StartMinimizedToTray")
	}

	loc := TestLocations(t.TempDir())
	store, err := NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	if err := store.Save(cloned); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Tray.EffectiveKeepInTrayOnClose() {
		t.Fatal("expected KeepInTrayOnClose=false after round-trip")
	}
	if !loaded.Tray.StartMinimizedToTray {
		t.Fatal("expected StartMinimizedToTray=true after round-trip")
	}
}

func TestVoiceDetectionMasterToggleAndGating(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.VoiceDetection.Enabled != nil {
		t.Fatal("expected VoiceDetection.Enabled=nil by default for auto-derivation")
	}
	if cfg.EffectiveVoiceDetectionEnabled() {
		t.Fatal("expected EffectiveVoiceDetectionEnabled()=false when no consumers are enabled")
	}

	// Auto-derives true when VoiceSubtitles or Bot VoiceCommands are enabled and VoiceDetection.Enabled is nil
	cfg.VoiceSubtitles.Enabled = true
	cfg.WebSocket.SubtitlesOverlayEnabled = true
	if !cfg.EffectiveVoiceDetectionEnabled() || !cfg.EffectiveVoiceSubtitlesEnabled() || !cfg.EffectiveSubtitlesOverlayEnabled() {
		t.Fatal("expected Voice Detection & Subtitles to auto-derive enabled when VoiceSubtitles.Enabled=true")
	}

	cfg.VoiceSubtitles.Enabled = false
	cfg.Bot.Enabled = true
	cfg.Bot.VoiceCommands = []BotVoiceCommandDef{
		{ID: "vc-1", Name: "Hi", Enabled: true, Phrase: "hello world", ActionID: "act-1"},
	}
	if !cfg.EffectiveVoiceDetectionEnabled() || !cfg.EffectiveVoiceCommandsEnabled() {
		t.Fatal("expected Voice Detection to auto-derive enabled when an enabled Bot VoiceCommand exists")
	}

	// Explicit master disable gates Subtitles, Overlay, and Voice Commands while preserving saved rules
	cfg.WebSocket.Enabled = false
	cfg.VoiceSubtitles.Enabled = true
	cfg.SetVoiceDetectionEnabled(false)
	if cfg.EffectiveVoiceDetectionEnabled() {
		t.Fatal("expected EffectiveVoiceDetectionEnabled()=false after master disable")
	}
	if cfg.EffectiveVoiceSubtitlesEnabled() {
		t.Fatal("expected EffectiveVoiceSubtitlesEnabled()=false after master disable")
	}
	if cfg.EffectiveSubtitlesOverlayEnabled() {
		t.Fatal("expected EffectiveSubtitlesOverlayEnabled()=false after master disable")
	}
	if cfg.EffectiveVoiceCommandsEnabled() {
		t.Fatal("expected EffectiveVoiceCommandsEnabled()=false after master disable")
	}
	_, _, _, anyWS := cfg.EffectiveWebSocketFeatures()
	if anyWS {
		t.Fatal("expected EffectiveWebSocketFeatures() anyEnabled=false when VoiceDetection is disabled")
	}

	// Clone deep-copies the pointer
	cloned := cfg.Clone()
	cloned.SetVoiceDetectionEnabled(true)
	if cfg.EffectiveVoiceDetectionEnabled() {
		t.Fatal("expected Clone() to deep-copy VoiceDetection.Enabled pointer")
	}

	// JSON round-trip preserves explicit false and re-enabling restores consumers
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.VoiceDetection.Enabled == nil || *loaded.VoiceDetection.Enabled {
		t.Fatal("expected loaded VoiceDetection.Enabled to remain explicit false")
	}
	if !loaded.VoiceSubtitles.Enabled || !loaded.Bot.HasEnabledVoiceCommands() {
		t.Fatal("expected saved VoiceSubtitles and VoiceCommands rules to be preserved when VoiceDetection is off")
	}
	loaded.SetVoiceDetectionEnabled(true)
	if !loaded.EffectiveVoiceSubtitlesEnabled() || !loaded.EffectiveSubtitlesOverlayEnabled() || !loaded.EffectiveVoiceCommandsEnabled() {
		t.Fatal("expected re-enabling VoiceDetection to restore all saved consumers")
	}

	// WakeWord & WakeWindowSec normalization and round-trip
	vd := VoiceDetectionConfig{WakeWord: "  octo  ", WakeWindowSec: 1}
	NormalizeVoiceDetectionConfig(&vd)
	if vd.WakeWord != "octo" {
		t.Fatalf("expected trimmed WakeWord 'octo', got %q", vd.WakeWord)
	}
	if vd.WakeWindowSec != 2 || vd.EffectiveWakeWindowSec() != 2 {
		t.Fatalf("expected WakeWindowSec clamped to 2, got %d", vd.WakeWindowSec)
	}
	if (VoiceDetectionConfig{}).EffectiveWakeWindowSec() != DefaultVoiceWakeWindowSec {
		t.Fatalf("expected zero WakeWindowSec to default to %d", DefaultVoiceWakeWindowSec)
	}
	if !(VoiceDetectionConfig{}).EffectiveWakeSoundEnabled() {
		t.Fatalf("expected WakeSoundEnabled to default to true when nil")
	}

	cfg.VoiceDetection.WakeWord = "  octo  "
	cfg.VoiceDetection.WakeWindowSec = 10
	cfg.VoiceDetection.SetWakeSoundEnabled(false)
	cfg.VoiceDetection.ResponseVoiceID = "  bm_lewis  "
	cfg.VoiceDetection.ResponseSpeed = 3.5
	cfg.VoiceDetection.ResponseOutputID = "  hp  "
	cfg.Bot.VoiceCommands[0].IgnoreWakeWord = true
	wakeClone := cfg.Clone()
	if wakeClone.VoiceDetection.WakeWord != "  octo  " || wakeClone.VoiceDetection.WakeWindowSec != 10 {
		t.Fatalf("expected Clone() to copy WakeWord and WakeWindowSec")
	}
	if wakeClone.VoiceDetection.ResponseVoiceID != "  bm_lewis  " || wakeClone.VoiceDetection.ResponseSpeed != 3.5 || wakeClone.VoiceDetection.ResponseOutputID != "  hp  " {
		t.Fatalf("expected Clone() to copy ResponseVoiceID, ResponseSpeed, and ResponseOutputID")
	}
	if wakeClone.VoiceDetection.EffectiveWakeSoundEnabled() {
		t.Fatalf("expected Clone() to deep-copy WakeSoundEnabled=false")
	}
	wakeClone.VoiceDetection.SetWakeSoundEnabled(true)
	if cfg.VoiceDetection.EffectiveWakeSoundEnabled() {
		t.Fatalf("expected mutating cloned WakeSoundEnabled not to mutate original")
	}
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save with wake word: %v", err)
	}
	loadedWake, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load with wake word: %v", err)
	}
	if loadedWake.VoiceDetection.WakeWord != "octo" || loadedWake.VoiceDetection.WakeWindowSec != 10 || loadedWake.VoiceDetection.EffectiveWakeSoundEnabled() {
		t.Fatalf("expected trimmed WakeWord='octo', WakeWindowSec=10, and WakeSoundEnabled=false after Load, got %+v", loadedWake.VoiceDetection)
	}
	if loadedWake.VoiceDetection.ResponseVoiceID != "bm_lewis" || loadedWake.VoiceDetection.ResponseSpeed != 2.0 || loadedWake.VoiceDetection.ResponseOutputID != "hp" {
		t.Fatalf("expected trimmed ResponseVoiceID='bm_lewis', clamped ResponseSpeed=2.0, and trimmed ResponseOutputID='hp' after Load, got %+v", loadedWake.VoiceDetection)
	}
	vdNeg := VoiceDetectionConfig{ResponseSpeed: -0.5}
	NormalizeVoiceDetectionConfig(&vdNeg)
	if vdNeg.ResponseSpeed != 0 {
		t.Fatalf("expected negative ResponseSpeed clamped to 0, got %v", vdNeg.ResponseSpeed)
	}
	vdLow := VoiceDetectionConfig{ResponseSpeed: 0.2}
	NormalizeVoiceDetectionConfig(&vdLow)
	if vdLow.ResponseSpeed != 0.5 {
		t.Fatalf("expected low non-zero ResponseSpeed clamped to 0.5, got %v", vdLow.ResponseSpeed)
	}
	if len(loadedWake.Bot.VoiceCommands) == 0 || !loadedWake.Bot.VoiceCommands[0].IgnoreWakeWord {
		t.Fatalf("expected IgnoreWakeWord=true to survive JSON round-trip")
	}

	// OBS Mute Sync and OBS trigger filter round-trip & normalization
	vsSync := VoiceSubtitlesConfig{
		OBSMuteSyncEnabled: true,
		OBSMuteSyncInput:   "  Mic/Aux  ",
	}
	NormalizeVoiceSubtitlesConfig(&vsSync)
	if !vsSync.OBSMuteSyncEnabled || vsSync.OBSMuteSyncInput != "Mic/Aux" {
		t.Fatalf("expected trimmed OBSMuteSyncInput='Mic/Aux', got %+v", vsSync)
	}

	cfg.VoiceSubtitles.OBSMuteSyncEnabled = true
	cfg.VoiceSubtitles.OBSMuteSyncInput = "  Shure MV7  "
	cfg.Bot.Triggers = append(cfg.Bot.Triggers, BotTriggerDef{
		ID:             "tr-obs-mute",
		Name:           "Mic Mute",
		Enabled:        true,
		Source:         "obs_event",
		EventKind:      "InputMuteStateChanged",
		OBSInputFilter: "Mic/Aux",
		OBSMuteState:   "muted",
		ActionID:       "act-1",
	})
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save with OBS mute sync: %v", err)
	}
	loadedSync, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load with OBS mute sync: %v", err)
	}
	if !loadedSync.Audio.OBSMicMuteSyncEnabled || loadedSync.Audio.OBSMicMuteSyncInput != "Shure MV7" {
		t.Fatalf("expected legacy VoiceSubtitles OBS mute sync to migrate into AudioConfig, got %+v", loadedSync.Audio)
	}
	if loadedSync.VoiceSubtitles.OBSMuteSyncEnabled || loadedSync.VoiceSubtitles.OBSMuteSyncInput != "" {
		t.Fatalf("expected legacy VoiceSubtitles OBS mute sync fields cleared after migration, got %+v", loadedSync.VoiceSubtitles)
	}
	if !loadedSync.EffectiveOBSMicMuteSyncEnabled() || loadedSync.EffectiveOBSMicMuteSyncInput() != "Shure MV7" {
		t.Fatalf("expected EffectiveOBSMicMuteSync helpers to return migrated values")
	}
	if len(loadedSync.Bot.Triggers) == 0 || loadedSync.Bot.Triggers[0].OBSInputFilter != "Mic/Aux" || loadedSync.Bot.Triggers[0].OBSMuteState != "muted" {
		t.Fatalf("expected OBS trigger filter fields to round-trip, got %+v", loadedSync.Bot.Triggers)
	}
}

func TestBotOBSSubActionCloneAndRoundTrip(t *testing.T) {
	posX := 120.5
	scaleX := 1.75
	cropTop := 12.0
	cfg := DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []BotActionDef{
		{
			ID:      "act-obs",
			Name:    "Enhance",
			Enabled: true,
			SubActions: []BotSubActionDef{
				{
					ID:             "sa-obs-1",
					Kind:           "obs",
					Enabled:        true,
					OBSOperation:   "set_transform",
					OBSMode:        "show",
					OBSScene:       "Main",
					OBSSource:      "Camera",
					OBSFilter:      "ColorGrade",
					OBSInput:       "Mic/Aux",
					OBSVolumePct:   65.5,
					OBSTransition:  "Fade",
					OBSDurationMs:  450,
					OBSZoomFactor:  1.5,
					OBSRequestType: "TriggerHotkeyByName",
					OBSRequestData: `{"hotkeyName":"OBSBasic.Screenshot"}`,
					OBSTransform: &BotOBSTransform{
						PositionX: &posX,
						ScaleX:    &scaleX,
						CropTop:   &cropTop,
					},
				},
			},
		},
	}

	cloned := cfg.Clone()
	*cloned.Bot.Actions[0].SubActions[0].OBSTransform.PositionX = 999.0
	*cloned.Bot.Actions[0].SubActions[0].OBSTransform.ScaleX = 3.0
	if *cfg.Bot.Actions[0].SubActions[0].OBSTransform.PositionX != 120.5 ||
		*cfg.Bot.Actions[0].SubActions[0].OBSTransform.ScaleX != 1.75 {
		t.Fatal("expected Clone() to deep-copy BotOBSTransform float pointers")
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sa := loaded.Bot.Actions[0].SubActions[0]
	if sa.OBSOperation != "set_transform" ||
		sa.OBSMode != "show" ||
		sa.OBSScene != "Main" ||
		sa.OBSSource != "Camera" ||
		sa.OBSFilter != "ColorGrade" ||
		sa.OBSInput != "Mic/Aux" ||
		sa.OBSVolumePct != 65.5 ||
		sa.OBSTransition != "Fade" ||
		sa.OBSDurationMs != 450 ||
		sa.OBSZoomFactor != 1.5 ||
		sa.OBSRequestType != "TriggerHotkeyByName" ||
		sa.OBSRequestData != `{"hotkeyName":"OBSBasic.Screenshot"}` {
		t.Fatalf("unexpected OBS fields after round-trip: %+v", sa)
	}
	if sa.OBSTransform == nil ||
		sa.OBSTransform.PositionX == nil || *sa.OBSTransform.PositionX != 120.5 ||
		sa.OBSTransform.ScaleX == nil || *sa.OBSTransform.ScaleX != 1.75 ||
		sa.OBSTransform.CropTop == nil || *sa.OBSTransform.CropTop != 12.0 ||
		sa.OBSTransform.PositionY != nil {
		t.Fatalf("unexpected OBSTransform after round-trip: %+v", sa.OBSTransform)
	}
}

func TestBotVariableDeclarationsNormalizeCloneAndRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []BotVariableDef{
		{Name: "  ", Scope: "global", Kind: "string", DefaultValue: "ignored"},
		{Name: " totalHugs ", Scope: "global", Kind: "integer", DefaultValue: "10"},
		{Name: "streamDeaths", Scope: "global_ephemeral", Kind: "int", DefaultValue: "0"},
		{Name: "streamDeaths", Scope: "session", Kind: "int", DefaultValue: "5"},
	}
	cfg.Bot.Actions = []BotActionDef{
		{
			ID:      "act-vars",
			Name:    "Local Test",
			Enabled: true,
			Variables: []BotVariableDef{
				{Name: " localStep ", Scope: "global", Kind: "float", DefaultValue: "1.5"},
				{Name: "", Scope: "action", Kind: "string", DefaultValue: "skip"},
			},
		},
	}

	NormalizeBotAutomationConfig(&cfg.Bot)
	if len(cfg.Bot.Variables) != 2 {
		t.Fatalf("expected 2 normalized Bot.Variables, got %+v", cfg.Bot.Variables)
	}
	if cfg.Bot.Variables[0].Name != "totalHugs" || cfg.Bot.Variables[0].Scope != "global" || cfg.Bot.Variables[0].Kind != "int" {
		t.Fatalf("unexpected normalized global var: %+v", cfg.Bot.Variables[0])
	}
	if cfg.Bot.Variables[1].Name != "streamDeaths" || cfg.Bot.Variables[1].Scope != "session" || cfg.Bot.Variables[1].DefaultValue != "5" {
		t.Fatalf("unexpected normalized session var: %+v", cfg.Bot.Variables[1])
	}
	if len(cfg.Bot.Actions[0].Variables) != 1 || cfg.Bot.Actions[0].Variables[0].Scope != "action" || cfg.Bot.Actions[0].Variables[0].Name != "localStep" {
		t.Fatalf("unexpected normalized action var: %+v", cfg.Bot.Actions[0].Variables)
	}

	cloned := cfg.Clone()
	cloned.Bot.Variables[0].DefaultValue = "999"
	cloned.Bot.Actions[0].Variables[0].DefaultValue = "9.9"
	if cfg.Bot.Variables[0].DefaultValue != "10" || cfg.Bot.Actions[0].Variables[0].DefaultValue != "1.5" {
		t.Fatal("expected Clone() to isolate Bot.Variables and Action.Variables slices")
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Bot.Variables) != 2 || len(loaded.Bot.Actions[0].Variables) != 1 {
		t.Fatalf("expected declared variables to survive JSON round-trip: %+v / %+v", loaded.Bot.Variables, loaded.Bot.Actions[0].Variables)
	}
}

func TestNormalizeBotVariablesAutoPromotesJSONArrayList(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bot.Variables = []BotVariableDef{
		{Name: "streamers", Scope: "global", Kind: "string", DefaultValue: "[]"},
		{Name: "vips", Scope: "session", Kind: "string", DefaultValue: `["Alice"]`},
		{Name: "tag", Scope: "global", Kind: "string", DefaultValue: "[VIP]"},
		{Name: "empty", Scope: "global", Kind: "string", DefaultValue: ""},
	}
	NormalizeBotAutomationConfig(&cfg.Bot)

	got := make(map[string]BotVariableDef, len(cfg.Bot.Variables))
	for _, dv := range cfg.Bot.Variables {
		got[dv.Name] = dv
	}
	if got["streamers"].Kind != "list" {
		t.Errorf("expected streamers kind=list, got %+v", got["streamers"])
	}
	if got["vips"].Kind != "list" {
		t.Errorf("expected vips kind=list, got %+v", got["vips"])
	}
	if got["tag"].Kind != "string" {
		t.Errorf("expected tag kind=string, got %+v", got["tag"])
	}
	if got["empty"].Kind != "string" {
		t.Errorf("expected empty kind=string, got %+v", got["empty"])
	}
}

func TestBotActionTestArgsNormalizeCloneAndRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []BotActionDef{
		{
			ID:      "act-test",
			Name:    "Lookup Test",
			Group:   "  Shoutouts  ",
			Enabled: true,
			TestArgs: map[string]string{
				" %arg0% ":   "@KarenChauDesigns",
				"targetUser": "KarenChauDesigns",
				"   ":        "ignored",
				"%%":         "ignored",
			},
		},
	}

	NormalizeBotAutomationConfig(&cfg.Bot)
	if cfg.Bot.Actions[0].Group != "Shoutouts" {
		t.Fatalf("expected trimmed Group %q, got %q", "Shoutouts", cfg.Bot.Actions[0].Group)
	}
	want := map[string]string{
		"arg0":       "@KarenChauDesigns",
		"targetUser": "KarenChauDesigns",
	}
	if len(cfg.Bot.Actions[0].TestArgs) != len(want) {
		t.Fatalf("unexpected normalized TestArgs: %+v", cfg.Bot.Actions[0].TestArgs)
	}
	for k, v := range want {
		if cfg.Bot.Actions[0].TestArgs[k] != v {
			t.Fatalf("TestArgs[%q] = %q, want %q", k, cfg.Bot.Actions[0].TestArgs[k], v)
		}
	}

	cloned := cfg.Clone()
	cloned.Bot.Actions[0].TestArgs["arg0"] = "@Other"
	if cfg.Bot.Actions[0].TestArgs["arg0"] != "@KarenChauDesigns" {
		t.Fatal("expected Clone() to isolate BotActionDef.TestArgs")
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Bot.Actions[0].Group != "Shoutouts" || loaded.Bot.Actions[0].TestArgs["arg0"] != "@KarenChauDesigns" || loaded.Bot.Actions[0].TestArgs["targetUser"] != "KarenChauDesigns" {
		t.Fatalf("expected Group and TestArgs to survive JSON round-trip: %+v", loaded.Bot.Actions[0])
	}
}

func TestPluginOverlayStylesCloneAndRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.WebSocket.PluginOverlayStyles == nil {
		t.Fatal("expected DefaultConfig().WebSocket.PluginOverlayStyles to be initialized")
	}
	const key = "com.example.dj:now_playing"
	cfg.WebSocket.PluginOverlayStyles[key] = PluginOverlayStyle{
		Values: map[string]any{
			"accent_color":   "#38BDF8",
			"opacity":        90.0,
			"show_thumbnail": true,
		},
		CustomCSS:    ".card { border-radius: 16px; }",
		UseHostTheme: true,
	}

	cloned := cfg.Clone()
	clonedEntry := cloned.WebSocket.PluginOverlayStyles[key]
	clonedEntry.Values["accent_color"] = "#FF0000"
	clonedEntry.CustomCSS = ".card { opacity: 0; }"
	cloned.WebSocket.PluginOverlayStyles[key] = clonedEntry

	origEntry := cfg.WebSocket.PluginOverlayStyles[key]
	if origEntry.Values["accent_color"] != "#38BDF8" {
		t.Fatalf("expected Clone() to deep-copy Values map, got %v", origEntry.Values["accent_color"])
	}
	if origEntry.CustomCSS != ".card { border-radius: 16px; }" {
		t.Fatalf("expected Clone() to isolate CustomCSS, got %q", origEntry.CustomCSS)
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got, ok := loaded.WebSocket.PluginOverlayStyles[key]
	if !ok {
		t.Fatalf("expected %q to survive JSON round-trip", key)
	}
	if !got.UseHostTheme || got.CustomCSS != origEntry.CustomCSS || got.Values["accent_color"] != "#38BDF8" || got.Values["show_thumbnail"] != true {
		t.Fatalf("unexpected round-tripped PluginOverlayStyle: %+v", got)
	}
}

func TestBotTriggerAndRedemptionSubActionCloneAndRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Triggers = []BotTriggerDef{
		{
			ID:              "tr-1",
			Name:            "Hydrate",
			Enabled:         true,
			Source:          "platform_event",
			EventKind:       "redemption",
			Platform:        "twitch",
			MinAmount:       100,
			MaxAmount:       500,
			RewardFilter:    "Hydrate",
			ItemFilterMode:  "contains",
			CooldownSec:     15,
			UserCooldownSec: 60,
			ConsumeTTS:      true,
			ActionID:        "act-1",
		},
	}
	cfg.Bot.Actions = []BotActionDef{
		{
			ID:      "act-1",
			Name:    "Handle Redemption",
			Enabled: true,
			SubActions: []BotSubActionDef{
				{
					ID:               "sa-1",
					Kind:             "redemption_status",
					Enabled:          true,
					Platform:         "twitch",
					RedemptionStatus: "CANCELED",
					RewardID:         "rew-custom",
					RedemptionID:     "%redemptionId%",
				},
			},
		},
	}

	cloned := cfg.Clone()
	cloned.Bot.Triggers[0].MaxAmount = 999
	cloned.Bot.Triggers[0].ConsumeTTS = false
	cloned.Bot.Actions[0].SubActions[0].RedemptionStatus = "FULFILLED"
	if cfg.Bot.Triggers[0].MaxAmount != 500 || !cfg.Bot.Triggers[0].ConsumeTTS {
		t.Fatal("expected Clone() to isolate Bot.Triggers")
	}
	if cfg.Bot.Actions[0].SubActions[0].RedemptionStatus != "CANCELED" {
		t.Fatal("expected Clone() to isolate Bot.Actions.SubActions")
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	tr := loaded.Bot.Triggers[0]
	if tr.MinAmount != 100 || tr.MaxAmount != 500 || tr.ItemFilterMode != "contains" || tr.UserCooldownSec != 60 || !tr.ConsumeTTS {
		t.Fatalf("unexpected round-tripped BotTriggerDef: %+v", tr)
	}
	sa := loaded.Bot.Actions[0].SubActions[0]
	if sa.RedemptionStatus != "CANCELED" || sa.RewardID != "rew-custom" || sa.RedemptionID != "%redemptionId%" {
		t.Fatalf("unexpected round-tripped BotSubActionDef: %+v", sa)
	}
}

func TestChatOverlayFadeSecondsNormalizationAndPersistence(t *testing.T) {
	if got := NormalizeChatOverlayFadeSeconds(-10); got != 0 {
		t.Fatalf("expected negative fade seconds to clamp to 0, got %d", got)
	}
	if got := NormalizeChatOverlayFadeSeconds(0); got != 0 {
		t.Fatalf("expected 0 fade seconds to stay 0, got %d", got)
	}
	if got := NormalizeChatOverlayFadeSeconds(45); got != 45 {
		t.Fatalf("expected 45 fade seconds, got %d", got)
	}
	if got := NormalizeChatOverlayFadeSeconds(9999); got != 3600 {
		t.Fatalf("expected >3600 fade seconds to clamp to 3600, got %d", got)
	}

	cfg := DefaultConfig()
	if cfg.WebSocket.ChatOverlayFadeSeconds != 0 {
		t.Fatalf("expected default ChatOverlayFadeSeconds=0, got %d", cfg.WebSocket.ChatOverlayFadeSeconds)
	}
	cfg.WebSocket.ChatOverlayFadeSeconds = 120
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.WebSocket.ChatOverlayFadeSeconds != 120 {
		t.Fatalf("expected round-tripped ChatOverlayFadeSeconds=120, got %d", loaded.WebSocket.ChatOverlayFadeSeconds)
	}

	cfg.WebSocket.ChatOverlayFadeSeconds = 7200
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save clamped: %v", err)
	}
	loadedClamped, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load clamped: %v", err)
	}
	if loadedClamped.WebSocket.ChatOverlayFadeSeconds != 3600 {
		t.Fatalf("expected clamped ChatOverlayFadeSeconds=3600 after Load, got %d", loadedClamped.WebSocket.ChatOverlayFadeSeconds)
	}

	cfg.WebSocket.ChatOverlayShowTikTokLikesCounter = true
	cfg.WebSocket.ChatOverlayShowTikTokLikesFeed = true
	cfg.WebSocket.ChatOverlaySummaryPosition = "TOP"
	cfg.WebSocket.ChatOverlayScrollDirection = "DOWN"
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save likes flags: %v", err)
	}
	loadedLikes, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load likes flags: %v", err)
	}
	if !loadedLikes.WebSocket.ChatOverlayShowTikTokLikesCounter || !loadedLikes.WebSocket.ChatOverlayShowTikTokLikesFeed {
		t.Fatalf("expected TikTok likes overlay flags to round-trip as true, got counter=%v feed=%v",
			loadedLikes.WebSocket.ChatOverlayShowTikTokLikesCounter,
			loadedLikes.WebSocket.ChatOverlayShowTikTokLikesFeed)
	}
	if loadedLikes.WebSocket.ChatOverlaySummaryPosition != SummaryPositionTop {
		t.Fatalf("expected normalized ChatOverlaySummaryPosition=%q, got %q", SummaryPositionTop, loadedLikes.WebSocket.ChatOverlaySummaryPosition)
	}
	if loadedLikes.WebSocket.ChatOverlayScrollDirection != ScrollDirectionDown {
		t.Fatalf("expected normalized ChatOverlayScrollDirection=%q, got %q", ScrollDirectionDown, loadedLikes.WebSocket.ChatOverlayScrollDirection)
	}
}

func TestChatOverlayTikTokLikesModeNormalizerAndMigration(t *testing.T) {
	cases := map[string]string{
		"":        TikTokLikesModeOff,
		"off":     TikTokLikesModeOff,
		"unknown": TikTokLikesModeOff,
		"ticker":  TikTokLikesModeTicker,
		"POPUP":   TikTokLikesModeTicker,
		"bottom":  TikTokLikesModeTicker,
		"compact": TikTokLikesModeTicker,
		"feed":    TikTokLikesModeFeed,
		"ROWS":    TikTokLikesModeFeed,
		"chat":    TikTokLikesModeFeed,
	}
	for in, want := range cases {
		if got := NormalizeChatOverlayTikTokLikesMode(in); got != want {
			t.Fatalf("NormalizeChatOverlayTikTokLikesMode(%q) = %q, want %q", in, got, want)
		}
	}

	// Legacy flag migration: unset mode + feed=true -> ticker
	var legacy WebSocketConfig
	legacy.ChatOverlayShowTikTokLikesFeed = true
	if got := legacy.EffectiveChatOverlayTikTokLikesMode(); got != TikTokLikesModeTicker {
		t.Fatalf("legacy EffectiveChatOverlayTikTokLikesMode() = %q, want %q", got, TikTokLikesModeTicker)
	}

	// Explicit "off" overrides legacy feed=true
	legacy.ChatOverlayTikTokLikesMode = TikTokLikesModeOff
	if got := legacy.EffectiveChatOverlayTikTokLikesMode(); got != TikTokLikesModeOff {
		t.Fatalf("explicit off EffectiveChatOverlayTikTokLikesMode() = %q, want %q", got, TikTokLikesModeOff)
	}

	// Round-trip explicit modes through Save/Load with normalization
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{raw: "POPUP", want: TikTokLikesModeTicker},
		{raw: "ROWS", want: TikTokLikesModeFeed},
		{raw: "off", want: TikTokLikesModeOff},
	} {
		cfg := DefaultConfig()
		cfg.WebSocket.ChatOverlayTikTokLikesMode = tc.raw
		if err := Save(cfgPath, cfg); err != nil {
			t.Fatalf("Save mode %q: %v", tc.raw, err)
		}
		loaded, err := Load(cfgPath)
		if err != nil {
			t.Fatalf("Load mode %q: %v", tc.raw, err)
		}
		if loaded.WebSocket.ChatOverlayTikTokLikesMode != tc.want {
			t.Fatalf("loaded ChatOverlayTikTokLikesMode for %q = %q, want %q", tc.raw, loaded.WebSocket.ChatOverlayTikTokLikesMode, tc.want)
		}
		if loaded.WebSocket.EffectiveChatOverlayTikTokLikesMode() != tc.want {
			t.Fatalf("effective mode for %q = %q, want %q", tc.raw, loaded.WebSocket.EffectiveChatOverlayTikTokLikesMode(), tc.want)
		}
	}
}

func TestOverlayAndLogLayoutNormalizersAndRoundTrip(t *testing.T) {
	if got := NormalizeChatOverlaySummaryPosition(""); got != SummaryPositionBottom {
		t.Fatalf("NormalizeChatOverlaySummaryPosition(\"\") = %q, want %q", got, SummaryPositionBottom)
	}
	if got := NormalizeChatOverlaySummaryPosition("TOP"); got != SummaryPositionTop {
		t.Fatalf("NormalizeChatOverlaySummaryPosition(\"TOP\") = %q, want %q", got, SummaryPositionTop)
	}
	if got := NormalizeChatOverlayScrollDirection(""); got != ScrollDirectionUp {
		t.Fatalf("NormalizeChatOverlayScrollDirection(\"\") = %q, want %q", got, ScrollDirectionUp)
	}
	if got := NormalizeChatOverlayScrollDirection("DOWN"); got != ScrollDirectionDown {
		t.Fatalf("NormalizeChatOverlayScrollDirection(\"DOWN\") = %q, want %q", got, ScrollDirectionDown)
	}

	if got := NormalizeLogScrollDirection(""); got != ScrollDirectionDown {
		t.Fatalf("NormalizeLogScrollDirection(\"\") = %q, want %q", got, ScrollDirectionDown)
	}
	if got := NormalizeLogScrollDirection("UP"); got != ScrollDirectionUp {
		t.Fatalf("NormalizeLogScrollDirection(\"UP\") = %q, want %q", got, ScrollDirectionUp)
	}
	if got := NormalizeLogSummaryPosition(""); got != SummaryPositionTop {
		t.Fatalf("NormalizeLogSummaryPosition(\"\") = %q, want %q", got, SummaryPositionTop)
	}
	if got := NormalizeLogSummaryPosition("BOTTOM"); got != SummaryPositionBottom {
		t.Fatalf("NormalizeLogSummaryPosition(\"BOTTOM\") = %q, want %q", got, SummaryPositionBottom)
	}

	if got := NormalizePresetScrollDirection("invalid"); got != "" {
		t.Fatalf("NormalizePresetScrollDirection(\"invalid\") = %q, want \"\"", got)
	}
	if got := NormalizePresetScrollDirection("UP"); got != ScrollDirectionUp {
		t.Fatalf("NormalizePresetScrollDirection(\"UP\") = %q, want %q", got, ScrollDirectionUp)
	}
	if got := NormalizePresetSummaryPosition("invalid"); got != "" {
		t.Fatalf("NormalizePresetSummaryPosition(\"invalid\") = %q, want \"\"", got)
	}
	if got := NormalizePresetSummaryPosition("BOTTOM"); got != SummaryPositionBottom {
		t.Fatalf("NormalizePresetSummaryPosition(\"BOTTOM\") = %q, want %q", got, SummaryPositionBottom)
	}
	if got := NormalizePresetGroupMessages("invalid"); got != "" {
		t.Fatalf("NormalizePresetGroupMessages(\"invalid\") = %q, want \"\"", got)
	}
	for _, raw := range []string{"on", "ON", "true", "1", "yes"} {
		if got := NormalizePresetGroupMessages(raw); got != PresetToggleOn {
			t.Fatalf("NormalizePresetGroupMessages(%q) = %q, want %q", raw, got, PresetToggleOn)
		}
	}
	for _, raw := range []string{"off", "OFF", "false", "0", "no"} {
		if got := NormalizePresetGroupMessages(raw); got != PresetToggleOff {
			t.Fatalf("NormalizePresetGroupMessages(%q) = %q, want %q", raw, got, PresetToggleOff)
		}
	}

	cfg := DefaultConfig()
	if cfg.WebSocket.ChatOverlayGroupMessages {
		t.Fatal("expected default WebSocket.ChatOverlayGroupMessages to be false")
	}
	if cfg.Logging.GroupConsecutiveMessages {
		t.Fatal("expected default Logging.GroupConsecutiveMessages to be false")
	}
	cfg.WebSocket.ChatOverlaySummaryPosition = "bogus"
	cfg.WebSocket.ChatOverlayScrollDirection = "bogus"
	cfg.WebSocket.ChatOverlayGroupMessages = true
	cfg.Logging.ChatScrollDirection = "UP"
	cfg.Logging.SummaryPosition = "BOTTOM"
	cfg.Logging.GroupConsecutiveMessages = true
	cfg.Logging.LiveLogs = []LiveLogPreset{
		{
			ID:              "p1",
			Name:            "Preset 1",
			SessionMode:     "latest",
			ScrollDirection: "DOWN",
			SummaryPosition: "TOP",
			GroupMessages:   "TRUE",
		},
		{
			ID:              "p2",
			Name:            "Preset 2",
			SessionMode:     "all",
			ScrollDirection: "weird",
			SummaryPosition: "weird",
			GroupMessages:   "weird",
		},
		{
			ID:            "p3",
			Name:          "Preset 3",
			SessionMode:   "all",
			GroupMessages: "OFF",
		},
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if loaded.WebSocket.ChatOverlaySummaryPosition != SummaryPositionBottom {
		t.Fatalf("loaded ChatOverlaySummaryPosition = %q, want %q", loaded.WebSocket.ChatOverlaySummaryPosition, SummaryPositionBottom)
	}
	if loaded.WebSocket.ChatOverlayScrollDirection != ScrollDirectionUp {
		t.Fatalf("loaded ChatOverlayScrollDirection = %q, want %q", loaded.WebSocket.ChatOverlayScrollDirection, ScrollDirectionUp)
	}
	if !loaded.WebSocket.ChatOverlayGroupMessages {
		t.Fatal("expected loaded WebSocket.ChatOverlayGroupMessages to round-trip as true")
	}
	if loaded.Logging.ChatScrollDirection != ScrollDirectionUp {
		t.Fatalf("loaded Logging.ChatScrollDirection = %q, want %q", loaded.Logging.ChatScrollDirection, ScrollDirectionUp)
	}
	if loaded.Logging.SummaryPosition != SummaryPositionBottom {
		t.Fatalf("loaded Logging.SummaryPosition = %q, want %q", loaded.Logging.SummaryPosition, SummaryPositionBottom)
	}
	if !loaded.Logging.GroupConsecutiveMessages {
		t.Fatal("expected loaded Logging.GroupConsecutiveMessages to round-trip as true")
	}
	if len(loaded.Logging.LiveLogs) != 3 {
		t.Fatalf("expected 3 live logs, got %d", len(loaded.Logging.LiveLogs))
	}
	if loaded.Logging.LiveLogs[0].ScrollDirection != ScrollDirectionDown || loaded.Logging.LiveLogs[0].SummaryPosition != SummaryPositionTop || loaded.Logging.LiveLogs[0].GroupMessages != PresetToggleOn {
		t.Fatalf("unexpected p1 layout fields: %+v", loaded.Logging.LiveLogs[0])
	}
	if loaded.Logging.LiveLogs[1].ScrollDirection != "" || loaded.Logging.LiveLogs[1].SummaryPosition != "" || loaded.Logging.LiveLogs[1].GroupMessages != "" {
		t.Fatalf("expected p2 invalid layout fields to normalize to inherit (empty), got %+v", loaded.Logging.LiveLogs[1])
	}
	if loaded.Logging.LiveLogs[2].GroupMessages != PresetToggleOff {
		t.Fatalf("expected p3 GroupMessages=%q, got %q", PresetToggleOff, loaded.Logging.LiveLogs[2].GroupMessages)
	}
}

func TestTranslationIgnorePhrasesConfig(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Translation.IgnorePhrases = []string{"  (hi, hello) nana ", "", "HI, HELLO) NANA", "(HI, HELLO) NANA", "nana"}
	NormalizeTranslationProviders(&cfg.Translation)

	want := []string{"(hi, hello) nana", "HI, HELLO) NANA", "nana"}
	if !slices.Equal(cfg.Translation.IgnorePhrases, want) {
		t.Fatalf("normalized IgnorePhrases = %#v, want %#v", cfg.Translation.IgnorePhrases, want)
	}

	cloned := cfg.Clone()
	cloned.Translation.IgnorePhrases[0] = "mutated"
	if cfg.Translation.IgnorePhrases[0] != "(hi, hello) nana" {
		t.Fatalf("expected Clone() to isolate Translation.IgnorePhrases, got %#v", cfg.Translation.IgnorePhrases)
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !slices.Equal(loaded.Translation.IgnorePhrases, want) {
		t.Fatalf("round-tripped IgnorePhrases = %#v, want %#v", loaded.Translation.IgnorePhrases, want)
	}
}

func TestIgnoreBroadcasterPersistenceAndBackup(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bots.IgnoreBroadcaster = true

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !loaded.Bots.IgnoreBroadcaster {
		t.Fatal("expected IgnoreBroadcaster=true to persist across Save/Load")
	}

	cur := DefaultConfig()
	bundle := &BackupBundle{Config: loaded}
	opts := ImportOptions{IncludeBlockedWordsAndBots: true}
	merged, err := ApplyBackup(cur, bundle, opts)
	if err != nil {
		t.Fatalf("ApplyBackup: %v", err)
	}
	if !merged.Bots.IgnoreBroadcaster {
		t.Fatal("expected ApplyBackup to restore Bots.IgnoreBroadcaster=true")
	}
}

func TestCustomVoiceBlendsNormalizeCloneAndMigrate(t *testing.T) {
	raw := []CustomVoiceBlend{
		{
			Name:    "  Warm Narrator  ",
			Family:  "kokoro_intl",
			VoiceA:  "af_bella",
			VoiceB:  "am_adam",
			WeightB: 1.5,
			Gender:  "F",
		},
		{
			Name:    "Warm Narrator",
			Family:  "kokoro",
			VoiceA:  "af_sarah",
			VoiceB:  "am_michael",
			WeightB: -0.2,
			Gender:  "invalid",
		},
		{
			ID:      "supertonic_blend:calm_host",
			Name:    "Calm Host",
			Family:  "supertonic",
			VoiceA:  "supertonic:f1",
			VoiceB:  "supertonic:m2",
			WeightB: 0.35,
			Gender:  "n",
		},
		{
			Name:   "Ignored Unsupported",
			Family: "piper",
			VoiceA: "piper:spk_0",
			VoiceB: "piper:spk_1",
		},
	}

	norm := NormalizeCustomVoiceBlends(raw)
	if len(norm) != 3 {
		t.Fatalf("expected 3 normalized blends, got %d: %+v", len(norm), norm)
	}
	if norm[0].ID != "kokoro_blend:warm_narrator" || norm[0].Family != "kokoro" || norm[0].WeightB != 1.0 || norm[0].Gender != "f" {
		t.Fatalf("unexpected norm[0]: %+v", norm[0])
	}
	if norm[1].ID != "kokoro_blend:warm_narrator_2" || norm[1].WeightB != 0.0 || norm[1].Gender != "" {
		t.Fatalf("unexpected norm[1]: %+v", norm[1])
	}
	if norm[2].ID != "supertonic_blend:calm_host" || norm[2].Family != "supertonic" || norm[2].Gender != "n" {
		t.Fatalf("unexpected norm[2]: %+v", norm[2])
	}

	if got := voiceFamilyFromID("kokoro_blend:warm_narrator"); got != "kokoro" {
		t.Fatalf("expected voiceFamilyFromID(kokoro_blend) = kokoro, got %q", got)
	}
	if got := voiceFamilyFromID("supertonic_blend:calm_host"); got != "supertonic" {
		t.Fatalf("expected voiceFamilyFromID(supertonic_blend) = supertonic, got %q", got)
	}

	cfg := DefaultConfig()
	cfg.TTS.EnabledModels = []string{"supertonic"}
	cfg.TTS.CustomBlends = raw
	cfg.GlobalChatRules.DefaultVoice = "kokoro_blend:warm_narrator"
	cfg.Viewers["twitch:alice"] = ViewerConfig{
		Platform: "twitch",
		UserID:   "alice",
		Voice:    "supertonic_blend:calm_host",
	}

	cloned := cfg.Clone()
	cloned.TTS.CustomBlends[0].Name = "Mutated"
	if cfg.TTS.CustomBlends[0].Name != "  Warm Narrator  " {
		t.Fatalf("expected Clone() to isolate TTS.CustomBlends, got %q", cfg.TTS.CustomBlends[0].Name)
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.TTS.CustomBlends) != 3 {
		t.Fatalf("expected 3 round-tripped blends, got %d", len(loaded.TTS.CustomBlends))
	}
	if !slices.Contains(loaded.TTS.EnabledModels, "kokoro") {
		t.Fatalf("expected migrate() to auto-enable kokoro for kokoro_blend default voice, got %v", loaded.TTS.EnabledModels)
	}
	if !slices.Contains(loaded.TTS.EnabledModels, "supertonic") {
		t.Fatalf("expected migrate() to keep supertonic enabled, got %v", loaded.TTS.EnabledModels)
	}
}

func TestAutoBlendAndReservedVoiceConfigNormalization(t *testing.T) {
	if got := NormalizeAutoBlendCount(-5); got != 0 {
		t.Fatalf("NormalizeAutoBlendCount(-5) = %d, want 0", got)
	}
	if got := NormalizeAutoBlendCount(40); got != 40 {
		t.Fatalf("NormalizeAutoBlendCount(40) = %d, want 40", got)
	}
	if got := NormalizeAutoBlendCount(250); got != MaxAutoBlendCount {
		t.Fatalf("NormalizeAutoBlendCount(250) = %d, want %d", got, MaxAutoBlendCount)
	}

	cfg := DefaultConfig()
	cfg.GlobalChatRules.AutoBlendCount = 150
	cfg.GlobalChatRules.AvoidReservedChatterVoices = true

	cloned := cfg.Clone()
	if cloned.GlobalChatRules.AutoBlendCount != 150 || !cloned.GlobalChatRules.AvoidReservedChatterVoices {
		t.Fatalf("expected Clone() to preserve auto-blend/reserved fields, got %+v", cloned.GlobalChatRules)
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.GlobalChatRules.AutoBlendCount != MaxAutoBlendCount {
		t.Fatalf("expected Load() to clamp AutoBlendCount to %d, got %d", MaxAutoBlendCount, loaded.GlobalChatRules.AutoBlendCount)
	}
	if !loaded.GlobalChatRules.AvoidReservedChatterVoices {
		t.Fatalf("expected Load() to round-trip AvoidReservedChatterVoices=true")
	}
}

func TestAudioOutputsNormalizationLookupCloneAndBackup(t *testing.T) {
	norm := NormalizeAudioOutputs([]AudioOutputDef{
		{ID: "", Name: ""},
		{ID: " ", Name: "Headphones", DeviceID: " dev-hp ", DeviceName: " GoXLR Headphones ", Volume: 1.5},
		{ID: "hp", Name: "Stream Alerts", Volume: 0.5},
		{ID: "HP", Name: "Duplicate Ignored", Volume: 0.9},
		{ID: "", Name: "", DeviceName: "Empty Dropped"},
	})
	if len(norm) != 2 {
		t.Fatalf("expected 2 normalized outputs, got %d (%+v)", len(norm), norm)
	}
	if norm[0].ID != "out-2" || norm[0].Name != "Headphones" || norm[0].DeviceID != "dev-hp" || norm[0].Volume != 1.0 {
		t.Fatalf("unexpected first normalized output: %+v", norm[0])
	}
	if norm[1].ID != "hp" || norm[1].Name != "Stream Alerts" || norm[1].Volume != 0.5 {
		t.Fatalf("unexpected second normalized output: %+v", norm[1])
	}

	cfg := DefaultConfig()
	cfg.Audio.Outputs = []AudioOutputDef{
		{ID: "hp", Name: "Private Headphones", DeviceID: "wasapi-hp", DeviceName: "Headphones (GoXLR)", Volume: 0.75},
	}
	cfg.Bot.Actions = []BotActionDef{
		{
			ID:      "a1",
			Name:    "Mute Reminder",
			Enabled: true,
			SubActions: []BotSubActionDef{
				{ID: "s1", Kind: "play_sound", Enabled: true, SoundPreset: "double_beep", SoundVolume: 0.85, AudioOutputID: "hp"},
				{ID: "s2", Kind: "speak_tts", Enabled: true, Text: "Hello", VoiceMode: TTSVoiceModeBot, AudioOutputID: BotVoiceAudioOutputSentinel},
			},
		},
	}

	cloned := cfg.Clone()
	cloned.Audio.Outputs[0].Name = "Mutated"
	if cfg.Audio.Outputs[0].Name != "Private Headphones" {
		t.Fatalf("expected Clone() to isolate Audio.Outputs slice")
	}
	if cloned.Bot.Actions[0].SubActions[1].VoiceMode != TTSVoiceModeBot || cloned.Bot.Actions[0].SubActions[1].AudioOutputID != BotVoiceAudioOutputSentinel {
		t.Fatalf("expected Clone() to preserve VoiceMode and AudioOutputID sentinel, got %+v", cloned.Bot.Actions[0].SubActions[1])
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	foundByID, ok := loaded.Audio.FindAudioOutput("HP")
	if !ok || foundByID.DeviceID != "wasapi-hp" || foundByID.Volume != 0.75 {
		t.Fatalf("FindAudioOutput by ID failed: ok=%v def=%+v", ok, foundByID)
	}
	foundByName, ok := loaded.Audio.FindAudioOutput("private headphones")
	if !ok || foundByName.ID != "hp" {
		t.Fatalf("FindAudioOutput by Name failed: ok=%v def=%+v", ok, foundByName)
	}
	sa := loaded.Bot.Actions[0].SubActions[0]
	if sa.SoundPreset != "double_beep" || sa.SoundVolume != 0.85 || sa.AudioOutputID != "hp" {
		t.Fatalf("unexpected round-tripped BotSubActionDef audio fields: %+v", sa)
	}
	saTTS := loaded.Bot.Actions[0].SubActions[1]
	if saTTS.VoiceMode != TTSVoiceModeBot || saTTS.AudioOutputID != BotVoiceAudioOutputSentinel {
		t.Fatalf("unexpected round-tripped BotSubActionDef TTS fields: %+v", saTTS)
	}
	if NormalizeTTSVoiceMode(" BOT ") != TTSVoiceModeBot || NormalizeTTSVoiceMode("Default") != TTSVoiceModeDefault || NormalizeTTSVoiceMode("custom") != TTSVoiceModeCustom || NormalizeTTSVoiceMode("") != "" {
		t.Fatalf("unexpected NormalizeTTSVoiceMode behavior")
	}

	cur := DefaultConfig()
	cur.Audio.Outputs = []AudioOutputDef{
		{ID: "hp", Name: "Headphones", DeviceID: "local-dev-id", DeviceName: "Local GoXLR", Volume: 0.6},
	}
	incoming := DefaultConfig()
	incoming.Audio.Outputs = []AudioOutputDef{
		{ID: "hp", Name: "Private Phones", DeviceID: "remote-dev-id", DeviceName: "Remote Audio", Volume: 0.9},
	}
	restoreMachineSpecificSettings(cur, incoming)
	if incoming.Audio.Outputs[0].DeviceID != "local-dev-id" || incoming.Audio.Outputs[0].DeviceName != "Local GoXLR" || incoming.Audio.Outputs[0].Volume != 0.9 {
		t.Fatalf("expected restoreMachineSpecificSettings to preserve local device mapping while keeping incoming name/volume: %+v", incoming.Audio.Outputs[0])
	}
}

func TestNormalizeCustomVoiceBlendsCapsAt100(t *testing.T) {
	many := make([]CustomVoiceBlend, MaxCustomVoiceBlends+15)
	for i := range many {
		many[i] = CustomVoiceBlend{
			Name:    fmt.Sprintf("Blend %03d", i),
			Family:  "kokoro",
			VoiceA:  "af_bella",
			VoiceB:  "am_adam",
			WeightB: 0.5,
		}
	}
	norm := NormalizeCustomVoiceBlends(many)
	if len(norm) != MaxCustomVoiceBlends {
		t.Fatalf("expected %d normalized blends, got %d", MaxCustomVoiceBlends, len(norm))
	}
	if norm[0].Name != "Blend 000" || norm[MaxCustomVoiceBlends-1].Name != "Blend 099" {
		t.Fatalf("unexpected first/last normalized blend: %q / %q", norm[0].Name, norm[MaxCustomVoiceBlends-1].Name)
	}
}

func TestSpatialAudioConfigDefaultsNormalizationAndRoundTrip(t *testing.T) {
	def := DefaultConfig()
	if def.Audio.SpatialAudio.Enabled {
		t.Fatal("expected SpatialAudio.Enabled false by default")
	}
	if def.Audio.SpatialAudio.StageWidthDeg != DefaultSpatialStageWidthDeg {
		t.Fatalf("expected default StageWidthDeg %v, got %v", DefaultSpatialStageWidthDeg, def.Audio.SpatialAudio.StageWidthDeg)
	}
	if def.Audio.SpatialAudio.DistanceM != DefaultSpatialDistanceM {
		t.Fatalf("expected default DistanceM %v, got %v", DefaultSpatialDistanceM, def.Audio.SpatialAudio.DistanceM)
	}
	if def.Audio.SpatialAudio.RoomAmbience != DefaultSpatialRoomAmbience {
		t.Fatalf("expected default RoomAmbience %v, got %v", DefaultSpatialRoomAmbience, def.Audio.SpatialAudio.RoomAmbience)
	}
	if def.Audio.SpatialAudio.SpatializeAlerts {
		t.Fatal("expected SpatializeAlerts false by default")
	}

	// Range clamping
	clamped := NormalizeSpatialAudioConfig(SpatialAudioConfig{
		Enabled:          true,
		StageWidthDeg:    120,
		DistanceM:        12.0,
		RoomAmbience:     1.8,
		SpatializeAlerts: true,
	})
	if clamped.StageWidthDeg != MaxSpatialStageWidthDeg || clamped.DistanceM != MaxSpatialDistanceM || clamped.RoomAmbience != 1.0 {
		t.Fatalf("unexpected upper clamp: %+v", clamped)
	}
	clampedLow := NormalizeSpatialAudioConfig(SpatialAudioConfig{
		StageWidthDeg: 10,
		DistanceM:     0.2,
		RoomAmbience:  -0.5,
	})
	if clampedLow.StageWidthDeg != MinSpatialStageWidthDeg || clampedLow.DistanceM != MinSpatialDistanceM || clampedLow.RoomAmbience != 0.0 {
		t.Fatalf("unexpected lower clamp: %+v", clampedLow)
	}

	// Legacy JSON without spatial_audio key inherits defaults.
	tmpDir := t.TempDir()
	legacyPath := filepath.Join(tmpDir, "legacy_spatial.json")
	if err := os.WriteFile(legacyPath, []byte(`{"version": 1, "audio": {"volume": 0.9}}`), 0o600); err != nil {
		t.Fatalf("WriteFile legacy: %v", err)
	}
	legacyLoaded, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("Load legacy failed: %v", err)
	}
	if legacyLoaded.Audio.SpatialAudio.StageWidthDeg != DefaultSpatialStageWidthDeg || legacyLoaded.Audio.SpatialAudio.DistanceM != DefaultSpatialDistanceM || legacyLoaded.Audio.SpatialAudio.RoomAmbience != DefaultSpatialRoomAmbience {
		t.Fatalf("expected legacy config to inherit spatial defaults, got %+v", legacyLoaded.Audio.SpatialAudio)
	}

	// RoomAmbience == 0.0 must persist (not revert to default).
	dryPath := filepath.Join(tmpDir, "dry_spatial.json")
	cfg := DefaultConfig()
	cfg.Audio.SpatialAudio = SpatialAudioConfig{
		Enabled:          true,
		StageWidthDeg:    85,
		DistanceM:        4.5,
		RoomAmbience:     0.0,
		SpatializeAlerts: true,
	}
	if err := Save(dryPath, cfg); err != nil {
		t.Fatalf("Save dry spatial config: %v", err)
	}
	dryLoaded, err := Load(dryPath)
	if err != nil {
		t.Fatalf("Load dry spatial config: %v", err)
	}
	if !dryLoaded.Audio.SpatialAudio.Enabled || dryLoaded.Audio.SpatialAudio.StageWidthDeg != 85 || dryLoaded.Audio.SpatialAudio.DistanceM != 4.5 || dryLoaded.Audio.SpatialAudio.RoomAmbience != 0.0 || !dryLoaded.Audio.SpatialAudio.SpatializeAlerts {
		t.Fatalf("unexpected round-tripped spatial config: %+v", dryLoaded.Audio.SpatialAudio)
	}
}

func TestBotItemGroupNormalizationRoundTripAndClone(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bot.Commands = []BotCommandDef{{ID: "c1", Name: "Hi", Group: "  Chat  ", Trigger: "!hi", Enabled: true}}
	cfg.Bot.Triggers = []BotTriggerDef{{ID: "t1", Name: "Sub", Group: "  Alerts  ", Source: "platform_event", EventKind: "sub", Enabled: true}}
	cfg.Bot.Timers = []BotTimerDef{{ID: "tm1", Name: "Socials", Group: "  Reminders  ", IntervalSeconds: 300, Enabled: true}}
	cfg.Bot.VoiceCommands = []BotVoiceCommandDef{{ID: "vc1", Name: "Mute", Group: "  Audio  ", Phrase: "mute mic", Enabled: true}}
	cfg.Bot.Variables = []BotVariableDef{{Name: "deaths", Group: "  Counters  ", Scope: "global", Kind: "int", DefaultValue: "0"}}
	cfg.Bot.Actions = []BotActionDef{{
		ID:        "a1",
		Name:      "Act",
		Group:     "  Core  ",
		Variables: []BotVariableDef{{Name: "local", Group: "  ShouldClear  ", Scope: "action", Kind: "string"}},
	}}

	NormalizeBotAutomationConfig(&cfg.Bot)
	if cfg.Bot.Commands[0].Group != "Chat" ||
		cfg.Bot.Triggers[0].Group != "Alerts" ||
		cfg.Bot.Timers[0].Group != "Reminders" ||
		cfg.Bot.VoiceCommands[0].Group != "Audio" ||
		cfg.Bot.Variables[0].Group != "Counters" ||
		cfg.Bot.Actions[0].Group != "Core" {
		t.Fatalf("expected trimmed Group fields, got cmd=%q trig=%q tm=%q vc=%q var=%q act=%q",
			cfg.Bot.Commands[0].Group,
			cfg.Bot.Triggers[0].Group,
			cfg.Bot.Timers[0].Group,
			cfg.Bot.VoiceCommands[0].Group,
			cfg.Bot.Variables[0].Group,
			cfg.Bot.Actions[0].Group)
	}
	if cfg.Bot.Actions[0].Variables[0].Group != "" {
		t.Fatalf("expected per-action variable Group to be cleared, got %q", cfg.Bot.Actions[0].Variables[0].Group)
	}

	cloned := cloneBotAutomationConfig(cfg.Bot)
	cloned.Commands[0].Group = "Other"
	if cfg.Bot.Commands[0].Group != "Chat" {
		t.Fatalf("clone mutated original command group")
	}

	path := filepath.Join(t.TempDir(), "bot_groups.json")
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Bot.Commands[0].Group != "Chat" ||
		loaded.Bot.Triggers[0].Group != "Alerts" ||
		loaded.Bot.Timers[0].Group != "Reminders" ||
		loaded.Bot.VoiceCommands[0].Group != "Audio" ||
		loaded.Bot.Variables[0].Group != "Counters" {
		t.Fatalf("unexpected round-tripped bot groups: cmd=%q trig=%q tm=%q vc=%q var=%q",
			loaded.Bot.Commands[0].Group,
			loaded.Bot.Triggers[0].Group,
			loaded.Bot.Timers[0].Group,
			loaded.Bot.VoiceCommands[0].Group,
			loaded.Bot.Variables[0].Group)
	}
}

func TestTwitchGiftRedemptionDefaultAndMigration(t *testing.T) {
	// 1. DefaultConfig includes twitch gift_redemption disabled by default
	def := DefaultConfig()
	gr, ok := def.Platforms["twitch"].Notifications["gift_redemption"]
	if !ok {
		t.Fatal("expected DefaultConfig twitch notifications to include gift_redemption")
	}
	if gr.Enabled {
		t.Errorf("expected twitch gift_redemption to default to Enabled=false")
	}
	if gr.Template != "{user} received a gift subscription from {recipient}!" {
		t.Errorf("unexpected twitch gift_redemption template: %q", gr.Template)
	}

	// 2. Existing user config missing twitch gift_redemption gets backfilled with Enabled=false
	legacyPath := filepath.Join(t.TempDir(), "config.json")
	legacyJSON := `{
		"version": 2,
		"platforms": {
			"twitch": {
				"enabled": true,
				"notifications": {
					"gift_sub": {
						"enabled": true,
						"template": "{user} gifted {count} subscriptions!",
						"threshold": 1
					}
				}
			}
		}
	}`
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0600); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	loaded, err := Load(legacyPath)
	if err != nil {
		t.Fatalf("Load legacy config: %v", err)
	}
	migratedGR, ok := loaded.Platforms["twitch"].Notifications["gift_redemption"]
	if !ok {
		t.Fatal("expected Load/migrate to backfill twitch gift_redemption")
	}
	if migratedGR.Enabled {
		t.Errorf("expected backfilled twitch gift_redemption Enabled=false, got true")
	}
	if migratedGR.Template != "{user} received a gift subscription from {recipient}!" {
		t.Errorf("unexpected backfilled template: %q", migratedGR.Template)
	}

	// 3. Existing user config that explicitly enabled twitch gift_redemption is preserved
	customPath := filepath.Join(t.TempDir(), "custom-config.json")
	customJSON := `{
		"version": 2,
		"platforms": {
			"twitch": {
				"enabled": true,
				"notifications": {
					"gift_redemption": {
						"enabled": true,
						"template": "Welcome {user}, gifted by {recipient}!"
					}
				}
			}
		}
	}`
	if err := os.WriteFile(customPath, []byte(customJSON), 0600); err != nil {
		t.Fatalf("write custom config: %v", err)
	}
	customLoaded, err := Load(customPath)
	if err != nil {
		t.Fatalf("Load custom config: %v", err)
	}
	customGR := customLoaded.Platforms["twitch"].Notifications["gift_redemption"]
	if !customGR.Enabled || customGR.Template != "Welcome {user}, gifted by {recipient}!" {
		t.Errorf("expected explicit user gift_redemption config preserved, got %+v", customGR)
	}
}

