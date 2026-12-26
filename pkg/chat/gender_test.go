package chat

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/testguard"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func init() { testguard.Enable() }

func TestClassifyVoiceGender(t *testing.T) {
	cases := []struct {
		voiceID string
		want    VoiceGender
	}{
		{"supertonic:f1", GenderFeminine},
		{"supertonic:f5", GenderFeminine},
		{"supertonic:m1", GenderMasculine},
		{"supertonic:m5", GenderMasculine},
		{"af", GenderFeminine},
		{"af_bella", GenderFeminine},
		{"bf_emma", GenderFeminine},
		{"am_adam", GenderMasculine},
		{"bm_george", GenderMasculine},
		{"kokoro_intl:ef_dora", GenderFeminine},
		{"kokoro_intl:zm_yunxi", GenderMasculine},
		{"kitten_mini:f2", GenderFeminine},
		{"kitten_mini:m3", GenderMasculine},
		{"kitten_nano:f4", GenderFeminine},
		{"kitten_nano:m1", GenderMasculine},
		{"piper:spk_0", GenderFeminine},
		{"piper:spk_1", GenderMasculine},
		{"piper:spk_10", GenderFeminine},
		{"piper:spk_20", GenderMasculine},
		{"Bella — US Female (af_bella)", GenderFeminine},
		{"Adam — US Male (am_adam)", GenderMasculine},
	}

	for _, tc := range cases {
		if got := ClassifyVoiceGender(tc.voiceID); got != tc.want {
			t.Errorf("ClassifyVoiceGender(%q) = %q, want %q", tc.voiceID, got, tc.want)
		}
	}
}

func TestTokenizeAndInferUsernameGender(t *testing.T) {
	cases := []struct {
		display string
		user    string
		want    VoiceGender
	}{
		{"MrPoundSign", "mrpoundsign", GenderMasculine},
		{"QueenSarahTV", "queensarahtv", GenderFeminine},
		{"xX_DarkLord99_Xx", "xx_darklord99_xx", GenderMasculine},
		{"LadyEmilia", "lady_emilia", GenderFeminine},
		{"sarahgaming", "sarahgaming", GenderFeminine},
		{"michaelplays", "michaelplays", GenderMasculine},
		{"RealJessica", "realjessica", GenderFeminine},
		{"TheBeardedBoi", "thebeardedboi", GenderMasculine},
		{"CatGirlMia", "catgirlmia", GenderFeminine},
		{"MoCoMade", "mocomade", GenderUnknown},
		{"PixelShader42", "pixelshader42", GenderUnknown},
	}

	for _, tc := range cases {
		if got := InferUsernameGender(tc.display, tc.user); got != tc.want {
			t.Errorf("InferUsernameGender(%q, %q) = %q, want %q", tc.display, tc.user, got, tc.want)
		}
	}
}

func TestPronounCacheMemoryDiskAndHTTP(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/alice_streams":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"1","login":"alice_streams","pronoun_id":"sheher"}]`))
		case "/bob_ttv":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"pronoun_id":"hehim","alt_pronoun_id":"theythem"}`))
		case "/nb_coder":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"3","login":"nb_coder","pronoun_id":"theythem"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "pronouns.json")
	pc := NewPronounCache()
	pc.SetHTTPClient(srv.Client(), srv.URL)
	pc.SetDiskCachePath(cachePath)

	// First lookup triggers async fetch and returns GenderUnknown immediately
	if g, ok := pc.LookupGender("twitch", "alice_streams"); ok || g != GenderUnknown {
		t.Fatalf("expected initial cache miss, got (%q, %v)", g, ok)
	}

	// Wait briefly for background lookup to complete
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if g, ok := pc.LookupGender("twitch", "alice_streams"); ok && g == GenderFeminine {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if g, ok := pc.LookupGender("twitch", "alice_streams"); !ok || g != GenderFeminine {
		t.Fatalf("expected cached GenderFeminine for alice_streams, got (%q, %v)", g, ok)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected exactly 1 HTTP request for alice_streams, got %d", hits.Load())
	}

	// Subsequent lookups hit memory cache without extra HTTP calls
	_, _ = pc.LookupGender("twitch", "alice_streams")
	if hits.Load() != 1 {
		t.Fatalf("expected memory cache hit without new HTTP request, got %d", hits.Load())
	}

	// Verify disk persistence by loading a fresh PronounCache from cachePath
	pc2 := NewPronounCache()
	pc2.SetDiskCachePath(cachePath)
	if g, ok := pc2.LookupGender("twitch", "alice_streams"); !ok || g != GenderFeminine {
		t.Fatalf("expected persisted GenderFeminine from disk cache, got (%q, %v)", g, ok)
	}
}

func TestSelectSmartChatterVoice(t *testing.T) {
	voices := []string{
		"supertonic:f1", "supertonic:f2", "supertonic:f3", "supertonic:f4", "supertonic:f5",
		"supertonic:m1", "supertonic:m2", "supertonic:m3", "supertonic:m4", "supertonic:m5",
	}

	pc := NewPronounCache()
	pc.Set("pronoun_fem_user", "sheher")
	pc.Set("pronoun_masc_user", "hehim")

	vFem := SelectSmartChatterVoice("twitch", "pronoun_fem_user", "MysteryUser1", voices, "supertonic:f1", true, UnknownGenderBalanced, pc)
	if ClassifyVoiceGender(vFem) != GenderFeminine {
		t.Errorf("expected feminine voice for pronoun_fem_user, got %q", vFem)
	}

	vMasc := SelectSmartChatterVoice("twitch", "pronoun_masc_user", "MysteryUser2", voices, "supertonic:f1", true, UnknownGenderBalanced, pc)
	if ClassifyVoiceGender(vMasc) != GenderMasculine {
		t.Errorf("expected masculine voice for pronoun_masc_user, got %q", vMasc)
	}

	vNameMasc := SelectSmartChatterVoice("twitch", "mrpoundsign", "MrPoundSign", voices, "supertonic:f1", true, UnknownGenderBalanced, pc)
	if ClassifyVoiceGender(vNameMasc) != GenderMasculine {
		t.Errorf("expected masculine voice for MrPoundSign, got %q", vNameMasc)
	}

	vNameFem := SelectSmartChatterVoice("twitch", "queensarah", "QueenSarah", voices, "supertonic:f1", true, UnknownGenderBalanced, pc)
	if ClassifyVoiceGender(vNameFem) != GenderFeminine {
		t.Errorf("expected feminine voice for QueenSarah, got %q", vNameFem)
	}

	// Unknown gender with default_voice policy
	vDef := SelectSmartChatterVoice("twitch", "mocomade", "MoCoMade", voices, "supertonic:m4", true, UnknownGenderDefaultVoice, pc)
	if vDef != "supertonic:m4" {
		t.Errorf("expected default voice supertonic:m4 for UnknownGenderDefaultVoice, got %q", vDef)
	}
}

func TestRouterSmartGenderDoesNotMutateViewers(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.HashChatterVoices = true
	cfg.GlobalChatRules.SmartGenderVoices = true
	cfg.GlobalChatRules.UnknownGenderPolicy = UnknownGenderBalanced

	r := NewRouter()
	r.PronounCache().Set("sarah_ttv", "sheher")

	ev := &Event{
		Platform:    "twitch",
		Kind:        EventKindMessage,
		UserID:      "1001",
		UserName:    "sarah_ttv",
		DisplayName: "Sarah_TTV",
		Text:        "hello stream",
	}

	res := r.Resolve(ev, cfg)
	if ClassifyVoiceGender(res.VoiceID) != GenderFeminine {
		t.Fatalf("expected feminine voice for sarah_ttv, got %q", res.VoiceID)
	}
	if len(cfg.Viewers) != 0 {
		t.Fatalf("expected cfg.Viewers to remain empty (never polluted by auto-hashing), got %d entries", len(cfg.Viewers))
	}
}

func TestFilterPermittedVoices(t *testing.T) {
	pool := []string{"supertonic:f1", "supertonic:f2", "supertonic:m1", "af_bella"}

	got := FilterPermittedVoices(pool, []string{"supertonic:f1", "kokoro:af_bella"})
	if len(got) != 2 || got[0] != "supertonic:f2" || got[1] != "supertonic:m1" {
		t.Fatalf("FilterPermittedVoices unexpected result: %v", got)
	}

	empty := FilterPermittedVoices(pool, pool)
	if len(empty) != 0 {
		t.Fatalf("expected empty pool when all voices disabled, got %v", empty)
	}
}

func TestRouterPermittedVoicesAndPlatformOverrides(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.EnabledModels = []string{"supertonic"}
	cfg.GlobalChatRules.DefaultVoice = "supertonic:m5"
	cfg.GlobalChatRules.HashChatterVoices = true
	cfg.GlobalChatRules.SmartGenderVoices = true
	// Disable all voices except supertonic:f3 and supertonic:m2
	cfg.GlobalChatRules.DisabledChatterVoices = []string{
		"supertonic:f1", "supertonic:f2", "supertonic:f4", "supertonic:f5",
		"supertonic:m1", "supertonic:m3", "supertonic:m4", "supertonic:m5",
	}

	r := NewRouter()

	evFem := &Event{
		Platform:    "twitch",
		Kind:        EventKindMessage,
		UserID:      "2001",
		UserName:    "queensarah",
		DisplayName: "QueenSarah",
		Text:        "hi",
	}
	resFem := r.Resolve(evFem, cfg)
	if resFem.VoiceID != "supertonic:f3" {
		t.Fatalf("expected only permitted feminine voice supertonic:f3, got %q", resFem.VoiceID)
	}

	evMasc := &Event{
		Platform:    "twitch",
		Kind:        EventKindMessage,
		UserID:      "2002",
		UserName:    "mrpoundsign",
		DisplayName: "MrPoundSign",
		Text:        "hello",
	}
	resMasc := r.Resolve(evMasc, cfg)
	if resMasc.VoiceID != "supertonic:m2" {
		t.Fatalf("expected only permitted masculine voice supertonic:m2, got %q", resMasc.VoiceID)
	}

	// Override Twitch to disable auto-assign chatter voices on Twitch only
	p := cfg.Platforms["twitch"]
	p.Overrides.HashChatterVoicesMode = config.OverrideModeOff
	cfg.Platforms["twitch"] = p

	resDisabled := r.Resolve(evFem, cfg)
	if resDisabled.VoiceID != "supertonic:m5" {
		t.Fatalf("expected platform override disabling hash voices to use default voice supertonic:m5, got %q", resDisabled.VoiceID)
	}

	// YouTube still inherits global HashChatterVoices = true
	evYT := &Event{
		Platform:    "youtube",
		Kind:        EventKindMessage,
		UserID:      "2001",
		UserName:    "queensarah",
		DisplayName: "QueenSarah",
		Text:        "hi from youtube",
	}
	resYT := r.Resolve(evYT, cfg)
	if resYT.VoiceID != "supertonic:f3" {
		t.Fatalf("expected youtube to inherit global hash voices and pick supertonic:f3, got %q", resYT.VoiceID)
	}
}

func TestClassifyVoiceGenderCustomBlends(t *testing.T) {
	t.Cleanup(func() { tts.SetCustomVoiceBlends(nil) })

	tts.SetCustomVoiceBlends([]config.CustomVoiceBlend{
		{
			ID:      "kokoro_blend:explicit_neutral",
			Name:    "Explicit Neutral",
			Family:  tts.ModelKokoro,
			VoiceA:  "af_bella",
			VoiceB:  "am_adam",
			WeightB: 0.5,
			Gender:  "n",
		},
		{
			ID:      "kokoro_blend:auto_fem",
			Name:    "Auto Fem",
			Family:  tts.ModelKokoro,
			VoiceA:  "af_bella",
			VoiceB:  "am_adam",
			WeightB: 0.3,
		},
		{
			ID:      "supertonic_blend:auto_masc",
			Name:    "Auto Masc",
			Family:  tts.ModelSupertonic,
			VoiceA:  "supertonic:f1",
			VoiceB:  "supertonic:m2",
			WeightB: 0.75,
		},
	})

	if got := ClassifyVoiceGender("kokoro_blend:explicit_neutral"); got != GenderNeutral {
		t.Errorf("explicit neutral blend = %q, want %q", got, GenderNeutral)
	}
	if got := ClassifyVoiceGender("kokoro_blend:auto_fem"); got != GenderFeminine {
		t.Errorf("auto fem blend = %q, want %q", got, GenderFeminine)
	}
	if got := ClassifyVoiceGender("supertonic_blend:auto_masc"); got != GenderMasculine {
		t.Errorf("auto masc blend = %q, want %q", got, GenderMasculine)
	}
}

func TestNeutralVoiceRoutingAndPreferNeutralPolicy(t *testing.T) {
	t.Cleanup(func() {
		tts.SetAutoVoiceBlends(nil)
		tts.SetCustomVoiceBlends(nil)
	})

	tts.SetAutoVoiceBlends([]config.CustomVoiceBlend{
		{
			ID:      "supertonic_blend:auto_n_01",
			Name:    "Auto Blend — M1 × F1",
			Family:  tts.ModelSupertonic,
			VoiceA:  "supertonic:m1",
			VoiceB:  "supertonic:f1",
			WeightB: 0.50,
			Gender:  "n",
		},
		{
			ID:      "supertonic_blend:auto_n_02",
			Name:    "Auto Blend — M2 × F2",
			Family:  tts.ModelSupertonic,
			VoiceA:  "supertonic:m2",
			VoiceB:  "supertonic:f2",
			WeightB: 0.50,
			Gender:  "n",
		},
	})

	pool := append(
		tts.VoiceIDsForModels([]string{tts.ModelSupertonic}),
		tts.AutoVoiceIDsForModels([]string{tts.ModelSupertonic})...,
	)

	pc := NewPronounCache()
	pc.Set("they_user", "theythem")

	// they/them prefers neutral pool when neutral voices exist.
	vThey := SelectSmartChatterVoice("twitch", "they_user", "TheyUser", pool, "supertonic:f1", true, UnknownGenderBalanced, pc)
	if ClassifyVoiceGender(vThey) != GenderNeutral {
		t.Fatalf("expected neutral voice for they/them chatter, got %q", vThey)
	}

	// UnknownGenderPreferNeutral routes unknown-gender chatters exclusively to neutral voices when available.
	vPref := SelectSmartChatterVoice("twitch", "mystery_user_1", "MysteryUser1", pool, "supertonic:f1", true, UnknownGenderPreferNeutral, pc)
	if ClassifyVoiceGender(vPref) != GenderNeutral {
		t.Fatalf("expected UnknownGenderPreferNeutral to pick neutral voice, got %q", vPref)
	}

	// Fallback when no neutral voices are in the pool.
	stockOnly := tts.VoiceIDsForModels([]string{tts.ModelSupertonic})
	vFallback := SelectSmartChatterVoice("twitch", "mystery_user_1", "MysteryUser1", stockOnly, "supertonic:f1", true, UnknownGenderPreferNeutral, pc)
	if vFallback == "" || ClassifyVoiceGender(vFallback) == GenderNeutral {
		t.Fatalf("expected UnknownGenderPreferNeutral fallback to stock M/F voice, got %q", vFallback)
	}

	// UnknownGenderBalanced spreads across F, M, and N when neutral voices exist.
	seen := map[VoiceGender]int{}
	for i := range 30 {
		u := "neutral_bal_" + string(rune('a'+i))
		g := ClassifyVoiceGender(SelectSmartChatterVoice("twitch", u, u, pool, "supertonic:f1", true, UnknownGenderBalanced, nil))
		seen[g]++
	}
	if seen[GenderFeminine] == 0 || seen[GenderMasculine] == 0 || seen[GenderNeutral] == 0 {
		t.Fatalf("expected balanced 3-way routing across F/M/N, got %v", seen)
	}
}
