package chat

import (
	"fmt"
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func TestDeduplicateChatterVoicePoolAFAndAFHeart(t *testing.T) {
	both := DeduplicateChatterVoicePool([]string{"af", "af_heart", "af_bella", "kokoro:af_bella"})
	if len(both) != 2 || both[0] != "af_heart" || both[1] != "af_bella" {
		t.Fatalf("expected af and kokoro:af_bella duplicate dropped when af_heart present, got %v", both)
	}

	withoutHeart := DeduplicateChatterVoicePool([]string{"af", "af_bella"})
	if len(withoutHeart) != 2 || withoutHeart[0] != "af" || withoutHeart[1] != "af_bella" {
		t.Fatalf("expected af kept when af_heart absent, got %v", withoutHeart)
	}
}

func TestChatterVoiceTrackerCollisionAvoidance(t *testing.T) {
	pool := FilterPermittedVoices(
		tts.VoiceIDsForModels([]string{tts.ModelKokoro, tts.ModelKokoroIntl, tts.ModelSupertonic}),
		[]string{"af_nicole"},
	)

	tracker := NewChatterVoiceTracker()
	expectedHome := SelectSmartChatterVoice("twitch", "huntershinobu", "huntershinobu", pool, "af_heart", true, UnknownGenderBalanced, nil)

	// Find a second chatter that deterministically collides with expectedHome in the same pool.
	var collider string
	for i := range 500 {
		cand := fmt.Sprintf("chatter_collide_%d", i)
		if SelectSmartChatterVoice("twitch", cand, cand, pool, "af_heart", true, UnknownGenderBalanced, nil) == expectedHome {
			collider = cand
			break
		}
	}
	if collider == "" {
		t.Fatalf("failed to find colliding handle for %q", expectedHome)
	}

	v1 := tracker.Select(ChatterVoiceSelectOptions{
		Platform:        "twitch",
		UserName:        "huntershinobu",
		DisplayName:     "huntershinobu",
		AvailableVoices: pool,
		DefaultVoice:    "af_heart",
		SmartGender:     true,
		UnknownPolicy:   UnknownGenderBalanced,
		Commit:          true,
	})
	v2 := tracker.Select(ChatterVoiceSelectOptions{
		Platform:        "twitch",
		UserName:        collider,
		DisplayName:     collider,
		AvailableVoices: pool,
		DefaultVoice:    "af_heart",
		SmartGender:     true,
		UnknownPolicy:   UnknownGenderBalanced,
		Commit:          true,
	})

	if v1 != expectedHome {
		t.Fatalf("expected huntershinobu home slot %q, got %q", expectedHome, v1)
	}
	if v2 == v1 {
		t.Fatalf("expected colliding chatter %q to avoid %q", collider, v1)
	}
	if ClassifyVoiceGender(v2) != GenderFeminine {
		t.Fatalf("expected probed voice %q to remain feminine", v2)
	}

	// Repeat calls return each chatter's pinned voice stably.
	v1Again := tracker.Select(ChatterVoiceSelectOptions{
		Platform:        "twitch",
		UserName:        "huntershinobu",
		DisplayName:     "huntershinobu",
		AvailableVoices: pool,
		DefaultVoice:    "af_heart",
		SmartGender:     true,
		UnknownPolicy:   UnknownGenderBalanced,
		Commit:          true,
	})
	v2Again := tracker.Select(ChatterVoiceSelectOptions{
		Platform:        "twitch",
		UserName:        collider,
		DisplayName:     collider,
		AvailableVoices: pool,
		DefaultVoice:    "af_heart",
		SmartGender:     true,
		UnknownPolicy:   UnknownGenderBalanced,
		Commit:          true,
	})
	if v1Again != v1 || v2Again != v2 {
		t.Fatalf("expected pinned voices (%q, %q), got (%q, %q)", v1, v2, v1Again, v2Again)
	}
}

func TestChatterVoiceTrackerAvoidReservedAndSaturation(t *testing.T) {
	smallFemPool := []string{"supertonic:f1", "supertonic:f2", "supertonic:f3", "supertonic:f4", "supertonic:f5"}
	tracker := NewChatterVoiceTracker()

	// Find a feminine chatter whose raw hash hits supertonic:f1.
	var targetUser string
	for i := range 200 {
		cand := fmt.Sprintf("lady_user_%d", i)
		if SelectSmartChatterVoice("twitch", cand, cand, smallFemPool, "supertonic:f1", true, UnknownGenderBalanced, nil) == "supertonic:f1" {
			targetUser = cand
			break
		}
	}
	if targetUser == "" {
		t.Fatalf("could not find test chatter hashing to supertonic:f1")
	}

	// With supertonic:f1 reserved, tracker avoids it while other voices are unclaimed.
	got := tracker.Select(ChatterVoiceSelectOptions{
		Platform:        "twitch",
		UserName:        targetUser,
		DisplayName:     targetUser,
		AvailableVoices: smallFemPool,
		DefaultVoice:    "supertonic:f1",
		SmartGender:     true,
		UnknownPolicy:   UnknownGenderBalanced,
		ReservedVoices:  []string{"supertonic:f1"},
		Commit:          true,
	})
	if got == "supertonic:f1" {
		t.Fatalf("expected reserved voice supertonic:f1 to be avoided while free voices exist")
	}

	// Fill up to 8 total feminine chatters across 5 voices and verify balanced spread (max 2 per voice).
	counts := map[string]int{got: 1}
	for i := range 7 {
		u := fmt.Sprintf("lady_crowd_%d", i)
		v := tracker.Select(ChatterVoiceSelectOptions{
			Platform:        "twitch",
			UserName:        u,
			DisplayName:     u,
			AvailableVoices: smallFemPool,
			DefaultVoice:    "supertonic:f1",
			SmartGender:     true,
			UnknownPolicy:   UnknownGenderBalanced,
			ReservedVoices:  []string{"supertonic:f1"},
			Commit:          true,
		})
		counts[v]++
	}
	for v, c := range counts {
		if c > 2 {
			t.Fatalf("expected balanced saturation across 5 voices for 8 chatters, got %v (voice %s=%d)", counts, v, c)
		}
	}
	if len(counts) != 5 {
		t.Fatalf("expected all 5 voices to be used before sharing, got %v", counts)
	}
}

func TestRouterCommitDeferralResetAndAutoBlends(t *testing.T) {
	t.Cleanup(func() {
		tts.SetAutoVoiceBlends(nil)
		tts.SetCustomVoiceBlends(nil)
	})

	cfg := config.DefaultConfig()
	cfg.TTS.EnabledModels = []string{tts.ModelSupertonic}
	cfg.GlobalChatRules.HashChatterVoices = true
	cfg.GlobalChatRules.SmartGenderVoices = true
	cfg.GlobalChatRules.AutoBlendCount = 10
	cfg.GlobalChatRules.AvoidReservedChatterVoices = true
	cfg.GlobalChatRules.DefaultVoice = "supertonic:f1"
	cfg.Viewers["twitch:regular"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "regular",
		Voice:    "supertonic:m1",
	}

	autoBlends := tts.EffectiveAutoBlends(cfg.TTS.EffectiveEnabledModels(), nil, true, cfg.GlobalChatRules.AutoBlendCount)
	tts.SetAutoVoiceBlends(autoBlends)

	r := NewRouter()

	evA := &Event{Platform: "twitch", Kind: EventKindMessage, UserName: "huntershinobu", DisplayName: "huntershinobu", Text: "hello"}
	evB := &Event{Platform: "twitch", Kind: EventKindMessage, UserName: "theaestheticlyaesthetic", DisplayName: "TheAestheticlyAesthetic", Text: "hey"}

	// Preview (commitState=false) does not reserve a slot until RecordChatterVoice is called.
	resPreview := r.ResolveWithOptions(evA, cfg, false)
	if resPreview.VoiceID == "" {
		t.Fatalf("expected non-empty voice for evA")
	}
	r.RecordChatterVoice(evA, resPreview.VoiceID)

	resB := r.ResolveWithOptions(evB, cfg, false)
	r.RecordChatterVoice(evB, resB.VoiceID)

	if resPreview.VoiceID == "supertonic:f1" || resB.VoiceID == "supertonic:f1" {
		t.Fatalf("expected reserved default voice supertonic:f1 to be avoided when auto-blends expand pool")
	}
	if resPreview.VoiceID == resB.VoiceID {
		t.Fatalf("expected active chatters to receive distinct voices, both got %q", resPreview.VoiceID)
	}

	// ResetSpeaker must NOT clear chatter voice tracker assignments.
	r.ResetSpeaker()
	resBAfterMute := r.ResolveWithOptions(evB, cfg, false)
	if resBAfterMute.VoiceID != resB.VoiceID {
		t.Fatalf("expected ResetSpeaker() to preserve chatter voice %q, got %q", resB.VoiceID, resBAfterMute.VoiceID)
	}

	// ResetChatterVoices clears assignments.
	r.ResetChatterVoices()
	if resAClear := r.ResolveWithOptions(evA, cfg, false); resAClear.VoiceID != resPreview.VoiceID {
		t.Fatalf("expected fresh session hash for evA to match %q, got %q", resPreview.VoiceID, resAClear.VoiceID)
	}
}
