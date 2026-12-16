package stt

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestSanitizePromptAndBuildPrompt(t *testing.T) {
	dirty := "  MrPoundsign,\n\tTownCrier\x00   CrowdDJ  "
	if got := SanitizePrompt(dirty); got != "MrPoundsign, TownCrier CrowdDJ" {
		t.Fatalf("unexpected SanitizePrompt result: %q", got)
	}

	// Multibyte UTF-8 truncation must stay valid UTF-8 and <= MaxPromptBytes.
	longJP := strings.Repeat("こんにちは世界 ", 40)
	trunc := SanitizePrompt(longJP)
	if !utf8.ValidString(trunc) {
		t.Fatalf("expected valid UTF-8 after truncation, got %q", trunc)
	}
	if len(trunc) > MaxPromptBytes {
		t.Fatalf("expected len <= %d, got %d", MaxPromptBytes, len(trunc))
	}

	prompt, echoTerms := BuildPrompt(PromptBuildInput{
		CustomTerms:          []string{"MrPoundsign", "TownCrier", "mrpoundsign"},
		CanonicalAliases:     []string{"CrowdDJ", "Proxmox"},
		AutoSeedVoicePhrases: []string{"octo", "say hello", "TownCrier"},
		AutoSeedChatters:     []string{"@ab", "12345", "@viewerOne", "ViewerOne", "p2"},
		RecentSpeech:         "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty twentyone twentytwo",
	})

	wantEchoTerms := []string{"MrPoundsign", "CrowdDJ", "Proxmox", "viewerOne"}
	if !slices.Equal(echoTerms, wantEchoTerms) {
		t.Fatalf("unexpected echoTerms: got %v, want %v", echoTerms, wantEchoTerms)
	}
	if len(prompt) > MaxPromptBytes {
		t.Fatalf("expected prompt <= %d bytes, got %d: %q", MaxPromptBytes, len(prompt), prompt)
	}
	if !strings.HasPrefix(prompt, "MrPoundsign, TownCrier, CrowdDJ, Proxmox, octo, say hello, viewerOne.") {
		t.Fatalf("unexpected prompt prefix: %q", prompt)
	}
	if IsPromptEcho("octo, say hello.", echoTerms) {
		t.Fatal("wake phrase + voice command should never be rejected by IsPromptEcho")
	}
	if IsPromptEcho("TownCrier, say hello.", echoTerms) {
		t.Fatal("overlapping custom/voice phrase TownCrier must remain exempted from IsPromptEcho")
	}
	if strings.Contains(prompt, " one ") || strings.Contains(prompt, " two ") {
		t.Fatalf("expected rolling speech tail trimmed to last 20 words, got %q", prompt)
	}
	if !strings.Contains(prompt, "three four") || !strings.HasSuffix(prompt, "twentyone twentytwo") {
		t.Fatalf("expected tail words preserved, got %q", prompt)
	}
}

func TestIsPromptEcho(t *testing.T) {
	glossary := []string{"MrPoundsign", "TownCrier", "CrowdDJ", "hey octo"}

	// Single spoken term must NEVER be rejected.
	if IsPromptEcho("TownCrier", glossary) {
		t.Fatal("single glossary word should not be treated as prompt echo")
	}
	if IsPromptEcho("hey octo", glossary) {
		t.Fatal("single wake phrase should not be treated as prompt echo")
	}

	// Normal speech mentioning glossary terms must NOT be rejected.
	if IsPromptEcho("Shoutout to MrPoundsign for building TownCrier!", glossary) {
		t.Fatal("normal speech mentioning glossary terms should not be treated as echo")
	}

	// Verbatim multi-term regurgitation on silence MUST be caught.
	if !IsPromptEcho("MrPoundsign, TownCrier, CrowdDJ.", glossary) {
		t.Fatal("expected comma-separated multi-term glossary regurgitation to be rejected")
	}
	if !IsPromptEcho("hey octo, TownCrier", glossary) {
		t.Fatal("expected multi-word + single-word glossary regurgitation to be rejected")
	}
}

func TestApplyVocabularyAliases(t *testing.T) {
	aliases := []config.STTVocabularyAlias{
		{Spoken: "cryer", Canonical: "Crier"},
		{Spoken: "town cryer", Canonical: "TownCrier"},
		{Spoken: "procks mocks", Canonical: "Proxmox"},
	}

	in := "Welcome to town cryer and procks mocks on Town Cryer's PC, cryers!"
	got := ApplyVocabularyAliases(in, aliases)
	want := "Welcome to TownCrier and Proxmox on TownCrier's PC, cryers!"
	if got != want {
		t.Fatalf("ApplyVocabularyAliases got %q, want %q", got, want)
	}
}

func TestSplitAndDeriveCamelCaseAliasesAndPrecedence(t *testing.T) {
	if got := SplitCamelCase("TownCrier"); !slices.Equal(got, []string{"Town", "Crier"}) {
		t.Fatalf("SplitCamelCase(TownCrier) = %v", got)
	}
	if got := SplitCamelCase("CrowdDJ"); !slices.Equal(got, []string{"Crowd", "DJ"}) {
		t.Fatalf("SplitCamelCase(CrowdDJ) = %v", got)
	}
	if got := SplitCamelCase("OBSStudio"); !slices.Equal(got, []string{"OBS", "Studio"}) {
		t.Fatalf("SplitCamelCase(OBSStudio) = %v", got)
	}
	if got := SplitCamelCase("MrPoundsign"); !slices.Equal(got, []string{"Mr", "Poundsign"}) {
		t.Fatalf("SplitCamelCase(MrPoundsign) = %v", got)
	}
	if got := SplitCamelCase("iPhone"); !slices.Equal(got, []string{"i", "Phone"}) {
		t.Fatalf("SplitCamelCase(iPhone) = %v", got)
	}
	for _, nonCamel := range []string{"Proxmox", "Go", "Rust", "USB", "Foo Bar"} {
		if got := SplitCamelCase(nonCamel); got != nil {
			t.Fatalf("expected nil SplitCamelCase(%q), got %v", nonCamel, got)
		}
	}

	eff := EffectiveVocabularyAliases(
		[]string{"TownCrier", "CrowdDJ", "OBSStudio", "MrPoundsign", "iPhone", "Proxmox", "Go", "Rust"},
		nil,
	)
	got := ApplyVocabularyAliases(
		"Using town crier, town-crier, crowd dj, crowd-dj, obs-studio, OBS studio, mr poundsign, Mr. Poundsign, i phone; go proxmox!",
		eff,
	)
	want := "Using TownCrier, TownCrier, CrowdDJ, CrowdDJ, OBSStudio, OBSStudio, MrPoundsign, MrPoundsign, iPhone; go proxmox!"
	if got != want {
		t.Fatalf("EffectiveVocabularyAliases got %q, want %q", got, want)
	}

	// Explicit user alias overrides derived CamelCase alias on collision.
	override := EffectiveVocabularyAliases(
		[]string{"TownCrier"},
		[]config.STTVocabularyAlias{{Spoken: "town crier", Canonical: "TownCrierCustom"}},
	)
	if res := ApplyVocabularyAliases("Welcome to town crier and town-crier!", override); res != "Welcome to TownCrierCustom and TownCrier!" {
		t.Fatalf("expected explicit alias override, got %q", res)
	}
}
