package config

import (
	"slices"
	"testing"
)

func TestRemoteConfigDefaultsAndNormalization(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Remote.Enabled {
		t.Fatal("expected Remote.Enabled to default to false")
	}
	if !cfg.Remote.OffloadTTS || !cfg.Remote.OffloadSTT || !cfg.Remote.OffloadTranslate {
		t.Fatalf("expected all offload flags true by default, got %+v", cfg.Remote)
	}
	if !slices.Equal(cfg.Remote.TTSModels, []string{"kokoro"}) {
		t.Fatalf("expected default Remote.TTSModels=[kokoro], got %v", cfg.Remote.TTSModels)
	}
	if !cfg.Remote.FallbackToLocal {
		t.Fatal("expected FallbackToLocal to default to true")
	}
	if cfg.Remote.TranslateModel != DefaultOllamaModel {
		t.Fatalf("expected default TranslateModel %q, got %q", DefaultOllamaModel, cfg.Remote.TranslateModel)
	}

	// Legacy zero-value struct upgrades cleanly to defaults
	var legacy RemoteConfig
	NormalizeRemoteConfig(&legacy)
	if !legacy.OffloadTTS || !legacy.FallbackToLocal || legacy.TranslateModel != DefaultOllamaModel {
		t.Fatalf("expected legacy zero RemoteConfig to receive defaults, got %+v", legacy)
	}

	// Explicit false flags remain false once configured
	configured := RemoteConfig{
		Enabled:          true,
		EndpointURL:      "  http://192.168.86.50:8770/  ",
		AuthToken:        "  secret-token ",
		OffloadTTS:       true,
		OffloadSTT:       false,
		OffloadTranslate: false,
		FallbackToLocal:  false,
	}
	NormalizeRemoteConfig(&configured)
	if configured.OffloadSTT || configured.OffloadTranslate || configured.FallbackToLocal {
		t.Fatalf("expected explicit false flags preserved, got %+v", configured)
	}
	if configured.EndpointURL != "http://192.168.86.50:8770/" || configured.AuthToken != "secret-token" {
		t.Fatalf("expected trimmed strings, got %+v", configured)
	}
	if configured.TranslateModel != DefaultOllamaModel {
		t.Fatalf("expected empty TranslateModel filled with default, got %q", configured.TranslateModel)
	}

	cfg.Remote = configured
	if !cfg.EffectiveRemoteTTSEnabled() {
		t.Fatal("expected EffectiveRemoteTTSEnabled true")
	}
	if cfg.EffectiveRemoteSTTEnabled() || cfg.EffectiveRemoteTranslateEnabled() {
		t.Fatal("expected STT and Translate remote flags false")
	}

	// Empty endpoint disables effective remote even if Enabled=true
	cfg.Remote.EndpointURL = "  "
	if cfg.EffectiveRemoteEnabled() || cfg.EffectiveRemoteTTSEnabled() {
		t.Fatal("expected empty endpoint to disable effective remote flags")
	}
}

func TestScrubSecretsClearsRemoteAuthToken(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Remote.Enabled = true
	cfg.Remote.EndpointURL = "http://192.168.86.50:8770"
	cfg.Remote.AuthToken = "super-secret-remote-token"

	scrubbed := ScrubSecrets(cfg)
	if scrubbed.Remote.AuthToken != "" {
		t.Fatalf("expected ScrubSecrets to clear Remote.AuthToken, got %q", scrubbed.Remote.AuthToken)
	}
	if cfg.Remote.AuthToken != "super-secret-remote-token" {
		t.Fatal("expected ScrubSecrets not to mutate input cfg")
	}
}

func TestNormalizeTranslationProviderRemote(t *testing.T) {
	if got := NormalizeTranslationProvider("REMOTE"); got != TranslationProviderRemote {
		t.Fatalf("expected %q, got %q", TranslationProviderRemote, got)
	}
}

func TestPerModelRemoteTTSRoutingAndClone(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Remote.Enabled = true
	cfg.Remote.EndpointURL = "http://192.168.86.50:8770"
	cfg.Remote.OffloadTTS = true

	// Default splits GPU Kokoro (and kokoro_intl alias) to remote, CPU models to local.
	req := []string{"kokoro", "kokoro_intl", "supertonic", "piper"}
	if got := cfg.EffectiveRemoteTTSModels(req); !slices.Equal(got, []string{"kokoro"}) {
		t.Fatalf("EffectiveRemoteTTSModels default=%v want [kokoro]", got)
	}
	if got := cfg.EffectiveLocalTTSModels(req); !slices.Equal(got, []string{"supertonic", "piper"}) {
		t.Fatalf("EffectiveLocalTTSModels default=%v want [supertonic piper]", got)
	}
	if !cfg.IsTTSModelOffloaded("kokoro_intl") || cfg.IsTTSModelOffloaded("supertonic") {
		t.Fatal("expected kokoro_intl offloaded and supertonic local by default")
	}

	// Custom selection allows picking e.g. kokoro + piper on LAN while keeping supertonic local.
	cfg.Remote.TTSModels = NormalizeRemoteTTSModels([]string{"KOKORO_INTL", "piper", "unknown_model", "piper"})
	if got := cfg.EffectiveRemoteTTSModels(req); !slices.Equal(got, []string{"kokoro", "piper"}) {
		t.Fatalf("EffectiveRemoteTTSModels custom=%v want [kokoro piper]", got)
	}
	if got := cfg.EffectiveLocalTTSModels(req); !slices.Equal(got, []string{"supertonic"}) {
		t.Fatalf("EffectiveLocalTTSModels custom=%v want [supertonic]", got)
	}

	cloned := cfg.Clone()
	cloned.Remote.TTSModels[0] = "kitten_nano"
	if cfg.Remote.TTSModels[0] != "kokoro" {
		t.Fatal("expected Clone() to isolate Remote.TTSModels")
	}
}
