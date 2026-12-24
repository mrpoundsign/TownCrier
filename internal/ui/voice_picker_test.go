package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func TestVoiceSpeedFieldAndSummary(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test VoiceSpeedField")

	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	field := NewVoiceSpeedField(win, session, "Edit Voice", "af_bella", 1.25, nil, nil)
	if field.VoiceID() != "af_bella" {
		t.Errorf("VoiceID() = %q, want %q", field.VoiceID(), "af_bella")
	}
	if field.Speed() != 1.25 {
		t.Errorf("Speed() = %v, want 1.25", field.Speed())
	}
	if !strings.Contains(field.Label.Text, "Bella") || !strings.Contains(field.Label.Text, "1.25x") {
		t.Errorf("unexpected summary label: %q", field.Label.Text)
	}

	field.SetVoiceAndSpeed("supertonic:m2", 1.5)
	if field.VoiceID() != "supertonic:m2" {
		t.Errorf("VoiceID() after update = %q, want %q", field.VoiceID(), "supertonic:m2")
	}
	if field.Speed() != 1.5 {
		t.Errorf("Speed() after update = %v, want 1.5", field.Speed())
	}
	if !strings.Contains(field.Label.Text, "Supertonic M2") || !strings.Contains(field.Label.Text, "1.50x") {
		t.Errorf("unexpected summary label after update: %q", field.Label.Text)
	}

	// When configured as a per-user multiplier on a 1.20x base speed, 1.00x shows "(1.20x effective)"
	field.SetVoiceAndSpeed("supertonic:m2", 1.0)
	field.SetBaseSpeedProvider(func() float32 { return 1.20 })
	if !strings.Contains(field.Label.Text, "1.00x (1.20x effective)") {
		t.Errorf("expected effective speed in multiplier summary label, got %q", field.Label.Text)
	}
}

func TestBuildVoiceGroupsForModels(t *testing.T) {
	groups := BuildVoiceGroupsForModels([]string{tts.ModelSupertonic, tts.ModelKittenNano}, "")
	if len(groups) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(groups))
	}
	if groups[0].FamilyID != tts.ModelSupertonic || groups[1].FamilyID != tts.ModelKittenNano {
		t.Errorf("unexpected group families: %v, %v", groups[0].FamilyID, groups[1].FamilyID)
	}

	// If currentVoiceID belongs to a disabled family (e.g. kokoro), it should be prepended
	withLegacy := BuildVoiceGroupsForModels([]string{tts.ModelSupertonic}, "af_sarah")
	if len(withLegacy) != 2 {
		t.Fatalf("expected 2 groups when currentVoiceID is from disabled family, got %d", len(withLegacy))
	}
	if withLegacy[0].Voices[0].ID != "af_sarah" {
		t.Errorf("expected prepended voice 'af_sarah', got %q", withLegacy[0].Voices[0].ID)
	}
}

func TestSettingsGlobalVoiceFieldAndRefresh(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test SettingsGlobalVoiceField")

	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultVoice = "supertonic:f1"
	cfg.GlobalChatRules.DefaultSpeed = 1.15
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	view := NewSettingsView(win, cfg, nil, nil)
	t.Cleanup(view.Close)
	view.SetSession(session)
	content := view.Build()
	if content == nil {
		t.Fatal("expected non-nil content from SettingsView.Build")
	}
	view.EnsureTabBuilt(view.ttsTabItem)
	if view.globalVoiceField == nil {
		t.Fatal("expected non-nil globalVoiceField")
	}
	if view.globalVoiceField.VoiceID() != "supertonic:f1" {
		t.Errorf("expected globalVoiceField.VoiceID = 'supertonic:f1', got %q", view.globalVoiceField.VoiceID())
	}
	if view.globalVoiceField.Speed() != 1.15 {
		t.Errorf("expected globalVoiceField.Speed = 1.15, got %v", view.globalVoiceField.Speed())
	}

	view.RefreshVoices()
}

func TestVoiceSearchAndGenderFilter(t *testing.T) {
	tts.SetCustomVoiceBlends([]config.CustomVoiceBlend{
		{
			ID:      "custom:jasmine",
			Name:    "Jasmine Blend",
			Family:  tts.ModelKokoro,
			VoiceA:  "af_bella",
			VoiceB:  "bm_lewis",
			WeightB: 0.5,
			Gender:  "n",
		},
	})
	defer tts.SetCustomVoiceBlends(nil)

	emmaIdx := buildVoiceSearchIndex("bf_emma", "Emma — UK Female (bf_emma)", "Kokoro-82M", chat.GenderFeminine)
	lewisIdx := buildVoiceSearchIndex("bm_lewis", "Lewis — UK Male (bm_lewis)", "Kokoro-82M", chat.GenderMasculine)
	bellaIdx := buildVoiceSearchIndex("af_bella", "Bella — US Female (af_bella)", "Kokoro-82M", chat.GenderFeminine)
	supF1Idx := buildVoiceSearchIndex("supertonic:f1", "Supertonic F1 — Warm US Female (supertonic:f1)", "Supertonic INT8", chat.GenderFeminine)
	kittenM4Idx := buildVoiceSearchIndex("kitten_mini:m4", "Kitten Mini M4 — Androgynous / High Pitch (kitten_mini:m4)", "Kitten Mini", chat.GenderMasculine)
	kittenF4Idx := buildVoiceSearchIndex("kitten_mini:f4", "Kitten Mini F4 — High Anime Female (kitten_mini:f4)", "Kitten Mini", chat.GenderFeminine)
	kittenF1Idx := buildVoiceSearchIndex("kitten_mini:f1", "Kitten Mini F1 — Bright US Female (kitten_mini:f1)", "Kitten Mini", chat.GenderFeminine)
	supF4Idx := buildVoiceSearchIndex("supertonic:f4", "Supertonic F4 — Expressive US Female (supertonic:f4)", "Supertonic INT8", chat.GenderFeminine)
	jessicaIdx := buildVoiceSearchIndex("af_jessica", "Jessica — US Female (af_jessica)", "Kokoro-82M", chat.GenderFeminine)
	tebukuroIdx := buildVoiceSearchIndex("kokoro_intl:jf_tebukuro", "Tebukuro — Japanese Female (kokoro_intl:jf_tebukuro)", "Kokoro Intl", chat.GenderFeminine)
	jaAlphaIdx := buildVoiceSearchIndex("kokoro_intl:jf_alpha", "Alpha — Japanese Female (kokoro_intl:jf_alpha)", "Kokoro Intl", chat.GenderFeminine)
	kumoIdx := buildVoiceSearchIndex("kokoro_intl:jm_kumo", "Kumo — Japanese Male (kokoro_intl:jm_kumo)", "Kokoro Intl", chat.GenderMasculine)
	hiAlphaIdx := buildVoiceSearchIndex("kokoro_intl:hf_alpha", "Alpha — Hindi Female (kokoro_intl:hf_alpha)", "Kokoro Intl", chat.GenderFeminine)
	doraIdx := buildVoiceSearchIndex("kokoro_intl:ef_dora", "Dora — Spanish Female (kokoro_intl:ef_dora)", "Kokoro Intl", chat.GenderFeminine)
	saraIdx := buildVoiceSearchIndex("kokoro_intl:if_sara", "Sara — Italian Female (kokoro_intl:if_sara)", "Kokoro Intl", chat.GenderFeminine)
	customIdx := buildVoiceSearchIndex("custom:jasmine", "Jasmine Blend — Custom Neutral (50% Bella + 50% Lewis)", "Custom Blends", chat.GenderNeutral)

	// "uk" matches British voices without false-positive on "tebukuro" or US voices
	if !matchesVoiceFilter(emmaIdx, voiceGenderLabelFeminine, "uk", voiceGenderFilterAll) {
		t.Error("expected 'uk' to match bf_emma")
	}
	if !matchesVoiceFilter(lewisIdx, voiceGenderLabelMasculine, "uk", voiceGenderFilterAll) {
		t.Error("expected 'uk' to match bm_lewis")
	}
	if matchesVoiceFilter(tebukuroIdx, voiceGenderLabelFeminine, "uk", voiceGenderFilterAll) {
		t.Error("did not expect 'uk' to match kokoro_intl:jf_tebukuro")
	}
	if matchesVoiceFilter(bellaIdx, voiceGenderLabelFeminine, "uk", voiceGenderFilterAll) {
		t.Error("did not expect 'uk' to match af_bella")
	}

	// "us" matches US voices without false-positive on "Androgynous" or "bf_emma"
	if !matchesVoiceFilter(bellaIdx, voiceGenderLabelFeminine, "us", voiceGenderFilterAll) {
		t.Error("expected 'us' to match af_bella")
	}
	if !matchesVoiceFilter(supF1Idx, voiceGenderLabelFeminine, "us", voiceGenderFilterAll) {
		t.Error("expected 'us' to match supertonic:f1")
	}
	if matchesVoiceFilter(kittenM4Idx, voiceGenderLabelMasculine, "us", voiceGenderFilterAll) {
		t.Error("did not expect 'us' to match kitten_mini:m4 (Androgynous)")
	}
	if matchesVoiceFilter(emmaIdx, voiceGenderLabelFeminine, "us", voiceGenderFilterAll) {
		t.Error("did not expect 'us' to match bf_emma")
	}

	// "ja", "jp", "japanese" match Japanese voices, and "ja" matches name prefix "Jasmine"
	for _, q := range []string{"ja", "jp", "japanese"} {
		if !matchesVoiceFilter(jaAlphaIdx, voiceGenderLabelFeminine, q, voiceGenderFilterAll) {
			t.Errorf("expected %q to match kokoro_intl:jf_alpha", q)
		}
		if !matchesVoiceFilter(kumoIdx, voiceGenderLabelMasculine, q, voiceGenderFilterAll) {
			t.Errorf("expected %q to match kokoro_intl:jm_kumo", q)
		}
	}
	if !matchesVoiceFilter(customIdx, voiceGenderLabelNeutral, "ja", voiceGenderFilterAll) {
		t.Error("expected 'ja' to match custom voice named 'Jasmine Blend'")
	}

	// Short language codes must not false-match substrings like "High", "Jessica", "Expressive", "Kitten"
	if !matchesVoiceFilter(hiAlphaIdx, voiceGenderLabelFeminine, "hi", voiceGenderFilterAll) {
		t.Error("expected 'hi' to match kokoro_intl:hf_alpha")
	}
	if matchesVoiceFilter(kittenF4Idx, voiceGenderLabelFeminine, "hi", voiceGenderFilterAll) {
		t.Error("did not expect 'hi' to match kitten_mini:f4 (High Anime Female)")
	}
	if !matchesVoiceFilter(doraIdx, voiceGenderLabelFeminine, "es", voiceGenderFilterAll) {
		t.Error("expected 'es' to match kokoro_intl:ef_dora")
	}
	if matchesVoiceFilter(jessicaIdx, voiceGenderLabelFeminine, "es", voiceGenderFilterAll) {
		t.Error("did not expect 'es' to match af_jessica")
	}
	if matchesVoiceFilter(supF4Idx, voiceGenderLabelFeminine, "es", voiceGenderFilterAll) {
		t.Error("did not expect 'es' to match supertonic:f4 (Expressive)")
	}
	if !matchesVoiceFilter(saraIdx, voiceGenderLabelFeminine, "it", voiceGenderFilterAll) {
		t.Error("expected 'it' to match kokoro_intl:if_sara")
	}
	if matchesVoiceFilter(kittenF1Idx, voiceGenderLabelFeminine, "it", voiceGenderFilterAll) {
		t.Error("did not expect 'it' to match kitten_mini:f1 (Kitten)")
	}

	// Multi-token AND search
	if !matchesVoiceFilter(lewisIdx, voiceGenderLabelMasculine, "uk lewis", voiceGenderFilterAll) {
		t.Error("expected 'uk lewis' to match bm_lewis")
	}
	if matchesVoiceFilter(emmaIdx, voiceGenderLabelFeminine, "uk lewis", voiceGenderFilterAll) {
		t.Error("did not expect 'uk lewis' to match bf_emma")
	}
	if !matchesVoiceFilter(jaAlphaIdx, voiceGenderLabelFeminine, "ja alpha", voiceGenderFilterAll) {
		t.Error("expected 'ja alpha' to match kokoro_intl:jf_alpha")
	}
	if matchesVoiceFilter(hiAlphaIdx, voiceGenderLabelFeminine, "ja alpha", voiceGenderFilterAll) {
		t.Error("did not expect 'ja alpha' to match kokoro_intl:hf_alpha")
	}

	// Gender filtering
	if !matchesVoiceFilter(emmaIdx, voiceGenderLabelFeminine, "", voiceGenderLabelFeminine) {
		t.Error("expected Feminine filter to keep bf_emma")
	}
	if matchesVoiceFilter(lewisIdx, voiceGenderLabelMasculine, "", voiceGenderLabelFeminine) {
		t.Error("expected Feminine filter to exclude bm_lewis")
	}
	if !matchesVoiceFilter(lewisIdx, voiceGenderLabelMasculine, "", voiceGenderLabelMasculine) {
		t.Error("expected Masculine filter to keep bm_lewis")
	}
	if !matchesVoiceFilter(customIdx, voiceGenderLabelNeutral, "", voiceGenderLabelNeutral) {
		t.Error("expected Neutral filter to keep neutral custom blend")
	}
	if matchesVoiceFilter(emmaIdx, voiceGenderLabelFeminine, "", voiceGenderLabelNeutral) {
		t.Error("expected Neutral filter to exclude feminine voice")
	}
}

func TestFormatPermittedVoicesSummaryWithNeutral(t *testing.T) {
	tts.SetCustomVoiceBlends(nil)
	defer tts.SetCustomVoiceBlends(nil)

	noNeutral := FormatPermittedVoicesSummary([]string{tts.ModelSupertonic}, nil)
	if strings.Contains(noNeutral, "N)") {
		t.Errorf("expected no neutral count when no neutral voices exist, got %q", noNeutral)
	}

	tts.SetCustomVoiceBlends([]config.CustomVoiceBlend{
		{
			ID:      "custom:neutral_test",
			Name:    "Neutral Test",
			Family:  tts.ModelSupertonic,
			VoiceA:  "supertonic:f1",
			VoiceB:  "supertonic:m1",
			WeightB: 0.5,
			Gender:  "n",
		},
	})
	withNeutral := FormatPermittedVoicesSummary([]string{tts.ModelSupertonic}, nil)
	if !strings.Contains(withNeutral, "/ 1N)") {
		t.Errorf("expected '/ 1N)' in summary when neutral custom blend is active, got %q", withNeutral)
	}
}

func TestVoicePickerDialogsRenderSmoke(t *testing.T) {
	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test Voice Modals")

	cfg := config.DefaultConfig()
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	ShowVoiceSpeedDialog(win, session, "Edit Voice & Speed", "supertonic:f1", 1.0, nil, nil)
	ShowPermittedVoicesDialog(win, session, []string{tts.ModelSupertonic, tts.ModelKokoro}, nil, nil, nil)
	ShowAutoBlendsDialog(win, session, []string{tts.ModelSupertonic, tts.ModelKokoro}, nil, 0, nil)
	ShowAutoBlendsDialog(win, session, []string{tts.ModelSupertonic, tts.ModelKokoro}, []string{"af_nicole"}, 20, nil)
}
