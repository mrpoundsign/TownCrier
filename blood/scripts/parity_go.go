//go:build ignore

package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/protobuf/proto"

	"github.com/mrpoundsign/TownCrier/internal/ws/controlv1"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

func must(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "parity_go error: %v\n", err)
		os.Exit(1)
	}
}

func writeF32(path string, samples []float32) {
	buf := make([]byte, len(samples)*4)
	for i, s := range samples {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(s))
	}
	must(os.WriteFile(path, buf, 0o644))
}

func main() {
	outDir := "build/blood-parity"
	if len(os.Args) >= 2 {
		outDir = os.Args[1]
	}
	must(os.MkdirAll(outDir, 0o755))

	// 1. Audio chimes + constant-power pan
	chime, sr := audio.DefaultChimeSamples()
	writeF32(filepath.Join(outDir, "chime.f32"), chime)

	tchime, _ := audio.DefaultTranslationChimeSamples()
	writeF32(filepath.Join(outDir, "trans_chime.f32"), tchime)

	tone := make([]float32, 2400)
	for i := range tone {
		tone[i] = float32(0.5 * math.Sin(2.0*math.Pi*440.0*float64(i)/float64(sr)))
	}
	_, _, pan := audio.PanMonoToStereo(tone, 1.0, 0.35)
	writeF32(filepath.Join(outDir, "pan.f32"), pan)

	// 1b. All 8 built-in sound presets + 4 earcons
	presetIDs := []string{
		"soft_beep", "double_beep", "gentle_chime", "triple_chime",
		"soft_bell", "descending_alert", "sonar_ping", "woodblock_tap",
	}
	for _, pid := range presetIDs {
		samples, ok := audio.SynthesizeSoundPreset(pid, sr)
		if !ok {
			must(fmt.Errorf("missing preset %s", pid))
		}
		writeF32(filepath.Join(outDir, "preset_"+pid+".f32"), samples)
	}
	earcons := []audio.EarconKind{
		audio.EarconStreamOnline, audio.EarconStreamOffline,
		audio.EarconMention, audio.EarconWakeWord,
	}
	for _, ek := range earcons {
		writeF32(filepath.Join(outDir, "earcon_"+string(ek)+".f32"), audio.SynthesizeEarcon(ek, sr))
	}

	// 2. control.v1 Protobuf wire bytes
	env := &controlv1.ServerEnvelope{
		RequestId: "req-parity-1",
		Ok:        true,
		Payload: &controlv1.ServerEnvelope_State{
			State: &controlv1.StateSnapshot{
				TtsEnabled:         true,
				OutputMode:         controlv1.TTSOutputMode_TTS_OUTPUT_MODE_ALWAYS_ON,
				IdleSeconds:        12,
				IdleTimeoutSeconds: 300,
				SpeakingActive:     true,
				Paused:             false,
				Panicked:           false,
				QueueDepth:         3,
				Volume:             0.75,
				CurrentVoice:       "af_heart",
				CurrentlySpeaking:  "Hello chat!",
			},
		},
	}
	pbBytes, err := proto.Marshal(env)
	must(err)
	must(os.WriteFile(filepath.Join(outDir, "control_env.pb"), pbBytes, 0o644))

	// 3. Chat sanitizer reference vectors
	sanitizer := chat.NewSanitizer(300)
	chatInputs := []struct {
		text    string
		blocked string
	}{
		{"Heeeeeyyy!! Check out https://example.com awesomeeeee!!", ""},
		{"hello badword world", "badword"},
		{"日本語テスト https://youtu.be/abc 123", ""},
		{"", ""},
		{"   spaces   and\ttabs   ", ""},
		{"go go go go chat!!", ""},
	}
	var chatLines []string
	for _, ci := range chatInputs {
		var blocked []string
		if ci.blocked != "" {
			blocked = strings.Split(ci.blocked, ",")
		}
		clean := sanitizer.SanitizeWithOptions(ci.text, chat.SanitizeOptions{
			SpeakEmotes:       false,
			DeduplicateEmotes: true,
			MaxDuplicateWords: 2,
			BlockedWords:      blocked,
			StripZalgo:        true,
			StripASCIIArt:     true,
		})
		escIn := strings.ReplaceAll(ci.text, "\t", "\\t")
		chatLines = append(chatLines, fmt.Sprintf("%s\t%s\t%s", escIn, ci.blocked, clean))
	}
	must(os.WriteFile(filepath.Join(outDir, "chat_cases.tsv"), []byte(strings.Join(chatLines, "\n")+"\n"), 0o644))

	// 3b. Twitch emote prefix stripping reference vectors
	prefixCases := []struct {
		name    string
		ownerID string
	}{
		{"mrpouEnhance", "12345"},
		{"mrpouBigBrain_HF", "12345"},
		{"mrpouHype2025", "12345"},
		{"cmonBruh", ""},
		{"customEmote", "0"},
	}
	var prefLines []string
	for _, pc := range prefixCases {
		want := chat.StripTwitchEmotePrefix(pc.name, pc.ownerID)
		prefLines = append(prefLines, fmt.Sprintf("%s\t%s\t%s", pc.name, pc.ownerID, want))
	}
	must(os.WriteFile(filepath.Join(outDir, "emote_prefix_cases.tsv"), []byte(strings.Join(prefLines, "\n")+"\n"), 0o644))

	// 4. TTS sentence chunker reference vectors
	chunkInputs := []string{
		"Hello world! How are you today? Great.",
		"Dr. Smith arrived today. Welcome!",
		"First clause, second clause. Third sentence!",
		"Single line without punctuation",
	}
	var chunkLines []string
	for _, in := range chunkInputs {
		got := tts.SplitIntoSentences(in)
		chunkLines = append(chunkLines, fmt.Sprintf("%s\t%s", in, strings.Join(got, "|")))
	}
	must(os.WriteFile(filepath.Join(outDir, "chunk_cases.tsv"), []byte(strings.Join(chunkLines, "\n")+"\n"), 0o644))

	// 5. Config defaults snapshot
	cfg := config.DefaultConfig()
	cfgText := fmt.Sprintf(
		"version=%d\nmax_age_seconds=%d\ncatchup_threshold=%d\ncatchup_speed=%.2f\n",
		cfg.Version,
		cfg.Queue.MaxAgeSeconds,
		cfg.Queue.CatchupThreshold,
		cfg.Queue.CatchupSpeed,
	)
	must(os.WriteFile(filepath.Join(outDir, "config_defaults.txt"), []byte(cfgText), 0o644))

	fmt.Printf("wrote Go parity fixtures to %s (chime=%d, trans=%d, pan=%d, presets=8, earcons=4, pb=%d bytes, chat=%d, prefixes=%d, chunk=%d)\n",
		outDir, len(chime), len(tchime), len(pan), len(pbBytes), len(chatInputs), len(prefixCases), len(chunkInputs))
}
