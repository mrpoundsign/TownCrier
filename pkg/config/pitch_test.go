package config

import (
	"math"
	"path/filepath"
	"testing"
)

func TestClampPitchSemitonesAndEffectiveChatPitch(t *testing.T) {
	t.Parallel()

	if got := ClampPitchSemitones(float32(math.NaN())); got != 0 {
		t.Errorf("ClampPitchSemitones(NaN) = %v, want 0", got)
	}
	if got := ClampPitchSemitones(float32(math.Inf(-1))); got != 0 {
		t.Errorf("ClampPitchSemitones(-Inf) = %v, want 0", got)
	}
	if got := ClampPitchSemitones(-20); got != MinPitchSemitones {
		t.Errorf("ClampPitchSemitones(-20) = %v, want %v", got, MinPitchSemitones)
	}
	if got := ClampPitchSemitones(18); got != MaxPitchSemitones {
		t.Errorf("ClampPitchSemitones(18) = %v, want %v", got, MaxPitchSemitones)
	}
	if got := ClampPitchSemitones(0.01); got != 0 {
		t.Errorf("ClampPitchSemitones(0.01) = %v, want 0", got)
	}

	cfg := DefaultConfig()
	cfg.GlobalChatRules.DefaultPitch = 3.5
	if got := cfg.EffectiveChatPitch("twitch"); got != 3.5 {
		t.Errorf("EffectiveChatPitch inherited global = %v, want 3.5", got)
	}

	// Custom platform override explicitly forcing 0 st overrides non-zero global default.
	tw := cfg.Platforms["twitch"]
	tw.Overrides.VoiceOverrideMode = OverrideModeCustom
	tw.Overrides.DefaultPitch = 0
	cfg.Platforms["twitch"] = tw
	if got := cfg.EffectiveChatPitch("twitch"); got != 0 {
		t.Errorf("EffectiveChatPitch custom 0 st = %v, want 0", got)
	}

	// Custom platform override with negative pitch.
	tw.Overrides.DefaultPitch = -4.5
	cfg.Platforms["twitch"] = tw
	if got := cfg.EffectiveChatPitch("twitch"); got != -4.5 {
		t.Errorf("EffectiveChatPitch custom -4.5 st = %v, want -4.5", got)
	}
}

func TestConfigLoadAndBackupPreservesAndClampsPitch(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.json")

	cfg := DefaultConfig()
	cfg.GlobalChatRules.DefaultPitch = 19.0 // should clamp to +12
	tw := cfg.Platforms["twitch"]
	tw.Overrides.VoiceOverrideMode = OverrideModeCustom
	tw.Overrides.DefaultPitch = -15.0 // should clamp to -12
	subNotif := tw.Notifications["sub"]
	subNotif.Pitch = 5.5
	tw.Notifications["sub"] = subNotif
	cfg.Platforms["twitch"] = tw

	cfg.Viewers["twitch:alice"] = ViewerConfig{
		Platform: "twitch",
		UserID:   "alice",
		Voice:    "af_bella",
		Speed:    1.0,
		Pitch:    -22.0, // should clamp to -12
	}
	cfg.TTS.CustomBlends = []CustomVoiceBlend{
		{
			ID:      "kokoro_blend:chipmunk",
			Name:    "Chipmunk",
			Family:  "kokoro",
			VoiceA:  "af_bella",
			VoiceB:  "af_sky",
			WeightB: 0.5,
			Pitch:   6.5,
		},
	}
	cfg.VoiceDetection.ResponseVoiceID = "bm_lewis"
	cfg.VoiceDetection.ResponsePitch = -3.0
	cfg.Bot.Actions = []BotActionDef{
		{
			ID:      "act-1",
			Name:    "Pitched Speak",
			Enabled: true,
			SubActions: []BotSubActionDef{
				{ID: "sa-1", Kind: "speak_tts", Enabled: true, Text: "Hello", VoiceMode: TTSVoiceModeCustom, VoiceID: "af_bella", Pitch: 16.0},
			},
		},
	}

	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if loaded.GlobalChatRules.DefaultPitch != MaxPitchSemitones {
		t.Errorf("GlobalChatRules.DefaultPitch = %v, want %v", loaded.GlobalChatRules.DefaultPitch, MaxPitchSemitones)
	}
	if loaded.Platforms["twitch"].Overrides.DefaultPitch != MinPitchSemitones {
		t.Errorf("Platforms[twitch].Overrides.DefaultPitch = %v, want %v", loaded.Platforms["twitch"].Overrides.DefaultPitch, MinPitchSemitones)
	}
	if loaded.Platforms["twitch"].Notifications["sub"].Pitch != 5.5 {
		t.Errorf("Platforms[twitch].Notifications[sub].Pitch = %v, want 5.5", loaded.Platforms["twitch"].Notifications["sub"].Pitch)
	}
	if loaded.Viewers["twitch:alice"].Pitch != MinPitchSemitones {
		t.Errorf("Viewers[twitch:alice].Pitch = %v, want %v", loaded.Viewers["twitch:alice"].Pitch, MinPitchSemitones)
	}
	if len(loaded.TTS.CustomBlends) != 1 || loaded.TTS.CustomBlends[0].Pitch != 6.5 {
		t.Errorf("CustomBlends[0].Pitch = %+v, want 6.5", loaded.TTS.CustomBlends)
	}
	if loaded.VoiceDetection.ResponsePitch != -3.0 {
		t.Errorf("VoiceDetection.ResponsePitch = %v, want -3.0", loaded.VoiceDetection.ResponsePitch)
	}
	if len(loaded.Bot.Actions) != 1 || loaded.Bot.Actions[0].SubActions[0].Pitch != MaxPitchSemitones {
		t.Errorf("Bot sub-action pitch = %+v, want %v", loaded.Bot.Actions, MaxPitchSemitones)
	}

	// Verify backup export/import preserves pitch settings cleanly.
	rawBackup, err := ExportBackup(loaded, "v0.5.0-test")
	if err != nil {
		t.Fatalf("ExportBackup failed: %v", err)
	}
	bundle, err := ParseBackup(rawBackup)
	if err != nil {
		t.Fatalf("ParseBackup failed: %v", err)
	}
	restored, err := ApplyBackup(DefaultConfig(), bundle, ImportOptions{
		Mode:                         ImportModeFullRestore,
		IncludeViewers:               true,
		IncludeBlockedWordsAndBots:   true,
		IncludeChatRulesAndPlatforms: true,
	})
	if err != nil {
		t.Fatalf("ApplyBackup failed: %v", err)
	}
	if restored.Viewers["twitch:alice"].Pitch != MinPitchSemitones ||
		restored.Platforms["twitch"].Notifications["sub"].Pitch != 5.5 ||
		restored.VoiceDetection.ResponsePitch != -3.0 {
		t.Errorf("backup round-trip lost pitch fields: viewer=%v notif=%v bot=%v",
			restored.Viewers["twitch:alice"].Pitch,
			restored.Platforms["twitch"].Notifications["sub"].Pitch,
			restored.VoiceDetection.ResponsePitch)
	}
}
