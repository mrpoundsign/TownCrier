package tts

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestGenerateAutoBlendsDeterminismAndBalance(t *testing.T) {
	t.Cleanup(func() {
		SetAutoVoiceBlends(nil)
		SetCustomVoiceBlends(nil)
	})

	if got := GenerateAutoBlends([]string{ModelKokoro}, nil, 0); got != nil {
		t.Fatalf("expected nil for count=0, got %d blends", len(got))
	}

	b1 := GenerateAutoBlends([]string{ModelKokoro, ModelKokoroIntl, ModelSupertonic}, []string{"af_nicole"}, 40)
	b2 := GenerateAutoBlends([]string{ModelKokoro, ModelKokoroIntl, ModelSupertonic}, []string{"af_nicole"}, 40)
	if len(b1) != 40 {
		t.Fatalf("expected 40 blends, got %d", len(b1))
	}
	if len(b1) != len(b2) {
		t.Fatalf("non-deterministic count: %d vs %d", len(b1), len(b2))
	}

	var femCount, mascCount, neutCount, kokoroCount, superCount int
	var hasIntlBase bool
	seenIDs := make(map[string]bool, len(b1))
	for i := range b1 {
		if b1[i] != b2[i] {
			t.Fatalf("non-deterministic blend at %d: %+v vs %+v", i, b1[i], b2[i])
		}
		if seenIDs[b1[i].ID] {
			t.Fatalf("duplicate auto-blend ID %q", b1[i].ID)
		}
		seenIDs[b1[i].ID] = true
		if !IsAutoBlendVoiceID(b1[i].ID) {
			t.Fatalf("expected IsAutoBlendVoiceID(%q) = true", b1[i].ID)
		}
		if b1[i].VoiceA == "af_nicole" || b1[i].VoiceB == "af_nicole" {
			t.Fatalf("disabled voice af_nicole leaked into blend %+v", b1[i])
		}
		if b1[i].VoiceA == "af" || b1[i].VoiceB == "af" {
			t.Fatalf("duplicate alias af should be skipped when af_heart is enabled: %+v", b1[i])
		}
		if strings.HasPrefix(b1[i].VoiceA, "kokoro_intl:") || strings.HasPrefix(b1[i].VoiceB, "kokoro_intl:") {
			hasIntlBase = true
		}
		switch b1[i].Gender {
		case "f":
			femCount++
		case "m":
			mascCount++
		case "n":
			neutCount++
			if math.Abs(float64(b1[i].WeightB-0.50)) > 1e-6 {
				t.Fatalf("expected 50/50 weight for neutral blend %+v", b1[i])
			}
			if baseVoiceGender(b1[i].VoiceA) != "m" || baseVoiceGender(b1[i].VoiceB) != "f" {
				t.Fatalf("expected neutral blend %+v to pair male and female base voices", b1[i])
			}
		default:
			t.Fatalf("unexpected gender %q in %+v", b1[i].Gender, b1[i])
		}
		switch CanonicalBlendFamily(b1[i].Family) {
		case ModelKokoro:
			kokoroCount++
		case ModelSupertonic:
			superCount++
		}
	}

	if femCount != 13 || mascCount != 14 || neutCount != 13 {
		t.Fatalf("expected 13F/14M/13N split for count=40 (Male then Neutral tie-break), got %dF/%dM/%dN", femCount, mascCount, neutCount)
	}
	if kokoroCount == 0 || superCount == 0 {
		t.Fatalf("expected proportional split across kokoro (%d) and supertonic (%d)", kokoroCount, superCount)
	}
	if !hasIntlBase {
		t.Fatalf("expected kokoro_intl voices to participate in blends when kokoro_intl is enabled")
	}

	// Verify 3-way tie-breaking across slider steps (Male first, then Neutral).
	tieCases := []struct {
		count          int
		wantF, wantM, wantN int
	}{
		{10, 3, 4, 3},
		{20, 6, 7, 7},
		{30, 10, 10, 10},
		{100, 33, 34, 33},
	}
	for _, tc := range tieCases {
		got := GenerateAutoBlends([]string{ModelKokoro, ModelSupertonic}, nil, tc.count)
		var f, m, n int
		for _, b := range got {
			switch b.Gender {
			case "f":
				f++
			case "m":
				m++
			case "n":
				n++
			}
		}
		if f != tc.wantF || m != tc.wantM || n != tc.wantN {
			t.Fatalf("count=%d: got %dF/%dM/%dN, want %dF/%dM/%dN", tc.count, f, m, n, tc.wantF, tc.wantM, tc.wantN)
		}
	}
}

func TestAutoBlendsHiddenFromManualPickersButResolvable(t *testing.T) {
	t.Cleanup(func() {
		SetAutoVoiceBlends(nil)
		SetCustomVoiceBlends(nil)
	})

	manual := []config.CustomVoiceBlend{{
		ID:      "supertonic_blend:host_custom",
		Name:    "Host Custom",
		Family:  ModelSupertonic,
		VoiceA:  "supertonic:f1",
		VoiceB:  "supertonic:f2",
		WeightB: 0.5,
		Gender:  "f",
	}}
	SetCustomVoiceBlends(manual)

	auto := EffectiveAutoBlends([]string{ModelSupertonic}, nil, true, 10)
	if len(auto) != 10 {
		t.Fatalf("expected 10 supertonic auto-blends, got %d", len(auto))
	}
	SetAutoVoiceBlends(auto)

	// Manual pickers / VoiceIDsForModels must NOT include auto-blends.
	manualIDs := VoiceIDsForModels([]string{ModelSupertonic})
	if !slices.Contains(manualIDs, "supertonic_blend:host_custom") {
		t.Fatalf("expected manual custom blend in VoiceIDsForModels, got %v", manualIDs)
	}
	for _, id := range manualIDs {
		if IsAutoBlendVoiceID(id) {
			t.Fatalf("auto-blend %q should not appear in manual VoiceIDsForModels", id)
		}
	}
	for _, opt := range AllVoiceOptions() {
		if IsAutoBlendVoiceID(opt.ID) {
			t.Fatalf("auto-blend %q should not appear in AllVoiceOptions", opt.ID)
		}
	}
	for _, lbl := range VoiceDisplayLabelsForModels([]string{ModelSupertonic}) {
		if strings.Contains(lbl, "supertonic_blend:auto_") {
			t.Fatalf("auto-blend label %q should not appear in manual VoiceDisplayLabelsForModels", lbl)
		}
	}

	// AutoVoiceIDsForModels and AllEngineBlends MUST include them.
	autoIDs := AutoVoiceIDsForModels([]string{ModelSupertonic})
	if len(autoIDs) != 10 {
		t.Fatalf("expected 10 AutoVoiceIDsForModels, got %d", len(autoIDs))
	}
	allEngine := AllEngineBlends()
	if len(allEngine) != 11 {
		t.Fatalf("expected 11 AllEngineBlends (1 manual + 10 auto), got %d", len(allEngine))
	}

	// CustomVoiceBlendByID and VoiceDisplayName must resolve auto-blends seamlessly.
	resolved, ok := CustomVoiceBlendByID(auto[0].ID)
	if !ok || resolved.ID != auto[0].ID {
		t.Fatalf("expected CustomVoiceBlendByID(%q) to resolve, got ok=%v %+v", auto[0].ID, ok, resolved)
	}
	if disp := VoiceDisplayName(auto[0].ID); !strings.Contains(disp, auto[0].ID) {
		t.Fatalf("expected VoiceDisplayName to format %q, got %q", auto[0].ID, disp)
	}

	// EffectiveAutoBlends returns nil when HashChatterVoices is false.
	if off := EffectiveAutoBlends([]string{ModelSupertonic}, nil, false, 10); off != nil {
		t.Fatalf("expected EffectiveAutoBlends to return nil when hashEnabled=false")
	}
}

func TestEstimateAutoBlendFootprintAndModelCapability(t *testing.T) {
	if !HasBlendCapableModel([]string{ModelSupertonic}) {
		t.Fatalf("expected Supertonic to be blend-capable")
	}
	if !HasBlendCapableModel([]string{ModelKokoroIntl}) {
		t.Fatalf("expected KokoroIntl to be blend-capable")
	}
	if HasBlendCapableModel([]string{ModelPiper, ModelKittenNano}) {
		t.Fatalf("expected Piper/KittenNano alone not to be blend-capable")
	}

	cnt, ram, disk := EstimateAutoBlendFootprint([]string{ModelSupertonic}, nil, 20)
	if cnt != 20 {
		t.Fatalf("expected 20 supertonic auto-blends, got %d", cnt)
	}
	if math.Abs(ram-1.0) > 0.05 {
		t.Fatalf("expected ~1.0 MB RAM for 20 supertonic blends, got %.2f", ram)
	}
	if math.Abs(disk-1.5) > 0.05 {
		t.Fatalf("expected ~1.5 MB disk for 20 supertonic blends, got %.2f", disk)
	}

	cnt0, ram0, disk0 := EstimateAutoBlendFootprint([]string{ModelPiper}, nil, 40)
	if cnt0 != 0 || ram0 != 0 || disk0 != 0 {
		t.Fatalf("expected 0 footprint for non-blendable models, got (%d, %.2f, %.2f)", cnt0, ram0, disk0)
	}
}
