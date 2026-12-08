package ui

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/mrpoundsign/TownCrier/internal/app"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func TestVoiceBlenderCreateEditDeleteAndPicker(t *testing.T) {
	t.Cleanup(func() { tts.SetCustomVoiceBlends(nil) })

	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test VoiceBlender")

	cfg := config.DefaultConfig()
	cfg.TTS.EnabledModels = []string{tts.ModelKokoro, tts.ModelSupertonic}
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	var statusMsg string
	blendsChangedCalls := 0
	vb := NewVoiceBlenderView(
		win,
		session,
		func(msg string) { statusMsg = msg },
		func() { blendsChangedCalls++ },
		nil,
	)

	if vb.unsupportedBox.Visible() {
		t.Fatal("expected unsupported notice hidden when Kokoro and Supertonic are enabled")
	}
	if len(vb.familySelect.Options) != 2 {
		t.Fatalf("expected 2 blend-capable family options, got %v", vb.familySelect.Options)
	}

	// Switch to Supertonic, set slider ratio and save a custom blend
	vb.familySelect.SetSelected(vb.familyIDToLabel[tts.ModelSupertonic])
	if vb.activeFamily != tts.ModelSupertonic {
		t.Fatalf("activeFamily = %q, want %q", vb.activeFamily, tts.ModelSupertonic)
	}
	vb.voiceASelect.SetSelected(vb.voiceIDToLabel["supertonic:f1"])
	vb.voiceBSelect.SetSelected(vb.voiceIDToLabel["supertonic:m2"])
	// Slider tracks Voice A's share on the left (0.65 => 65% Voice A, 35% Voice B -> WeightB = 0.35)
	vb.ratioSlider.SetValue(0.65)
	if !strings.HasPrefix(vb.ratioLabel.Text, "65%") || !strings.Contains(vb.ratioLabel.Text, "35%") {
		t.Fatalf("unexpected ratioLabel text: %q", vb.ratioLabel.Text)
	}

	vb.nameEntry.SetText("Calm Host")
	vb.genderSelect.SetSelected(blendGenderFeminine)
	test.Tap(vb.saveBtn)

	curCfg := session.Config()
	if len(curCfg.TTS.CustomBlends) != 1 {
		t.Fatalf("expected 1 saved custom blend (status=%q), got %d", statusMsg, len(curCfg.TTS.CustomBlends))
	}
	saved := curCfg.TTS.CustomBlends[0]
	if saved.ID != "supertonic_blend:calm_host" || saved.Family != tts.ModelSupertonic || saved.Gender != "f" || math.Abs(float64(saved.WeightB-0.35)) > 1e-4 {
		t.Fatalf("unexpected saved blend: %+v", saved)
	}
	if blendsChangedCalls != 1 {
		t.Fatalf("expected onBlendsChanged called once, got %d", blendsChangedCalls)
	}

	// Custom blend appears at the top of BuildVoiceGroupsForModels under Custom Blends
	groups := BuildVoiceGroupsForModels([]string{tts.ModelSupertonic}, "")
	if len(groups) == 0 || groups[0].FamilyID != "custom_blend" {
		t.Fatalf("expected custom_blend group first in picker, got %+v", groups)
	}
	if groups[0].Voices[0].ID != "supertonic_blend:calm_host" {
		t.Fatalf("expected supertonic_blend:calm_host in Custom Blends group, got %+v", groups[0].Voices)
	}

	// Edit existing blend in place (slider restores Voice A share = 0.65)
	vb.startEditingBlend(saved)
	if vb.editingID != saved.ID {
		t.Fatalf("editingID = %q, want %q", vb.editingID, saved.ID)
	}
	if math.Abs(vb.ratioSlider.Value-0.65) > 1e-4 {
		t.Fatalf("expected ratioSlider restored to 0.65, got %v", vb.ratioSlider.Value)
	}
	// Swap A <-> B preserves the exact acoustic mix by flipping slider to 0.35
	test.Tap(vb.swapBtn)
	if vb.voiceLabelToID[vb.voiceASelect.Selected] != "supertonic:m2" || vb.voiceLabelToID[vb.voiceBSelect.Selected] != "supertonic:f1" {
		t.Fatalf("expected Voice A and B swapped, got A=%q B=%q", vb.voiceASelect.Selected, vb.voiceBSelect.Selected)
	}
	if math.Abs(vb.ratioSlider.Value-0.35) > 1e-4 || !strings.HasPrefix(vb.ratioLabel.Text, "35%") {
		t.Fatalf("expected swapped slider=0.35 and label starting with 35%%, got slider=%v label=%q", vb.ratioSlider.Value, vb.ratioLabel.Text)
	}
	test.Tap(vb.swapBtn) // swap back before updating
	vb.nameEntry.SetText("Calm Host Updated")
	vb.ratioSlider.SetValue(0.40)
	test.Tap(vb.saveBtn)

	curCfg = session.Config()
	if len(curCfg.TTS.CustomBlends) != 1 {
		t.Fatalf("expected edit to update in place (1 blend), got %d", len(curCfg.TTS.CustomBlends))
	}
	if curCfg.TTS.CustomBlends[0].Name != "Calm Host Updated" || curCfg.TTS.CustomBlends[0].ID != "supertonic_blend:calm_host" || math.Abs(float64(curCfg.TTS.CustomBlends[0].WeightB-0.60)) > 1e-4 {
		t.Fatalf("unexpected updated blend: %+v", curCfg.TTS.CustomBlends[0])
	}

	// Assign blend to global default and a viewer, then delete and verify safe fallback/cleanup
	if err := session.UpdateConfig(func(c *config.Config) {
		c.GlobalChatRules.DefaultVoice = "supertonic_blend:calm_host"
		c.Viewers["twitch:alice"] = config.ViewerConfig{
			Platform: "twitch",
			UserID:   "alice",
			Voice:    "supertonic_blend:calm_host",
		}
	}); err != nil {
		t.Fatalf("UpdateConfig assign: %v", err)
	}

	vb.deleteBlendByID("supertonic_blend:calm_host")

	after := session.Config()
	if len(after.TTS.CustomBlends) != 0 {
		t.Fatalf("expected 0 blends after delete, got %d", len(after.TTS.CustomBlends))
	}
	if after.GlobalChatRules.DefaultVoice == "supertonic_blend:calm_host" || after.GlobalChatRules.DefaultVoice == "" {
		t.Fatalf("expected global default voice reassigned to valid fallback, got %q", after.GlobalChatRules.DefaultVoice)
	}
	if _, exists := after.Viewers["twitch:alice"]; exists {
		t.Fatal("expected viewer voice override using deleted blend to be cleaned up")
	}
}

func TestVoiceBlenderUnsupportedFamilyAndSettingsSearch(t *testing.T) {
	t.Cleanup(func() { tts.SetCustomVoiceBlends(nil) })

	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test VoiceBlender Unsupported")

	cfg := config.DefaultConfig()
	cfg.TTS.EnabledModels = []string{tts.ModelPiper}
	cfg.GlobalChatRules.DefaultVoice = "piper:spk_0"
	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	vb := NewVoiceBlenderView(win, session, nil, nil, nil)
	if !vb.unsupportedBox.Visible() || vb.formBox.Visible() {
		t.Fatal("expected unsupported notice visible and form hidden when only Piper is enabled")
	}

	if err := session.UpdateConfig(func(c *config.Config) {
		c.TTS.EnabledModels = []string{tts.ModelKokoro}
	}); err != nil {
		t.Fatalf("UpdateConfig kokoro: %v", err)
	}
	vb.RefreshFromConfig()
	if vb.unsupportedBox.Visible() || !vb.formBox.Visible() {
		t.Fatal("expected form visible after enabling Kokoro")
	}

	// Verify Settings Search indexes the Voice Blender section under Text-to-Speech
	sv := NewSettingsView(win, session.Config(), nil, nil)
	sv.SetSession(session)
	sv.SetModelDir(t.TempDir())
	sv.SetDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "dev1", Name: "Mock Speakers", IsDefault: true}}, nil
	})
	sv.SetCaptureDeviceEnumerator(func() ([]audio.DeviceInfo, error) {
		return []audio.DeviceInfo{{ID: "mic1", Name: "Mock Mic", IsDefault: true}}, nil
	})
	sv.Build()

	matches := rankSettingsSearchEntries(sv.buildSettingsSearchIndex(), "blender", 10)
	foundBlender := false
	for _, m := range matches {
		if strings.Contains(strings.ToLower(m.Setting), "voice blender") || strings.Contains(strings.ToLower(m.Subsection), "voice blender") {
			foundBlender = true
			break
		}
	}
	if !foundBlender {
		t.Fatalf("expected settings search for 'blender' to find Voice Blender, got %+v", matches)
	}
}

func TestVoiceBlenderEnforcesMax100Blends(t *testing.T) {
	t.Cleanup(func() { tts.SetCustomVoiceBlends(nil) })

	appObj := test.NewApp()
	defer appObj.Quit()
	win := appObj.NewWindow("Test VoiceBlender Cap")

	cfg := config.DefaultConfig()
	cfg.TTS.EnabledModels = []string{tts.ModelKokoro}
	for i := range config.MaxCustomVoiceBlends {
		cfg.TTS.CustomBlends = append(cfg.TTS.CustomBlends, config.CustomVoiceBlend{
			ID:      fmt.Sprintf("kokoro_blend:b_%03d", i),
			Name:    fmt.Sprintf("Blend %03d", i),
			Family:  tts.ModelKokoro,
			VoiceA:  "af_bella",
			VoiceB:  "am_adam",
			WeightB: 0.4,
		})
	}
	tts.SetCustomVoiceBlends(cfg.TTS.CustomBlends)

	session := app.NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = session.Close() }()

	var statusMsg string
	vb := NewVoiceBlenderView(win, session, func(msg string) { statusMsg = msg }, nil, nil)

	// Attempting to add a 101st blend must be blocked with a clear warning.
	vb.nameEntry.SetText("Blend 101")
	vb.onSaveTapped()
	if !strings.Contains(statusMsg, "Maximum of 100") {
		t.Fatalf("expected maximum 100 warning, got %q", statusMsg)
	}
	if got := len(session.Config().TTS.CustomBlends); got != config.MaxCustomVoiceBlends {
		t.Fatalf("expected blend count to stay %d, got %d", config.MaxCustomVoiceBlends, got)
	}

	// Editing an existing blend at the 100 cap must still succeed.
	vb.startEditingBlend(session.Config().TTS.CustomBlends[0])
	vb.nameEntry.SetText("Blend 000 Edited")
	vb.onSaveTapped()
	if after := session.Config().TTS.CustomBlends; len(after) != config.MaxCustomVoiceBlends || after[0].Name != "Blend 000 Edited" {
		t.Fatalf("expected in-place edit at cap 100 to succeed, got len=%d name=%q status=%q", len(after), after[0].Name, statusMsg)
	}
}
