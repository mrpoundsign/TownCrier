package tts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestResolveSpeakerIDForModel(t *testing.T) {
	if id := ResolveSpeakerIDForModel("af", 11); id != 0 {
		t.Errorf("expected 0 for af, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("af_bella", 11); id != 1 {
		t.Errorf("expected 1 for af_bella, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("af_nicole", 11); id != 2 {
		t.Errorf("expected 2 for af_nicole, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("  AF_SARAH  ", 11); id != 3 {
		t.Errorf("expected 3 for uppercase spaced AF_SARAH, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("af_sky", 11); id != 4 {
		t.Errorf("expected 4 for af_sky, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("am_adam", 11); id != 5 {
		t.Errorf("expected 5 for am_adam, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("am_michael", 11); id != 6 {
		t.Errorf("expected 6 for am_michael, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("bf_emma", 11); id != 7 {
		t.Errorf("expected 7 for bf_emma, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("bf_isabella", 11); id != 8 {
		t.Errorf("expected 8 for bf_isabella, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("bm_george", 11); id != 9 {
		t.Errorf("expected 9 for bm_george, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("bm_lewis", 11); id != 10 {
		t.Errorf("expected 10 for bm_lewis, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("Bella — US Female (af_bella)", 11); id != 1 {
		t.Errorf("expected 1 for display label Bella, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("af_bella", 53); id != 2 {
		t.Errorf("expected 2 for af_bella in 53-speaker v1.0 model, got %d", id)
	}
	if id := ResolveSpeakerIDForModel("Adam — US Male (am_adam)", 53); id != 11 {
		t.Errorf("expected 11 for am_adam in 53-speaker v1.0 model, got %d", id)
	}
	if got := VoiceIDFromLabel("Emma — UK Female (bf_emma)"); got != "bf_emma" {
		t.Errorf("expected bf_emma from label, got %q", got)
	}
	if got := VoiceDisplayName("am_michael"); got != "Michael — US Male (am_michael)" {
		t.Errorf("unexpected display name: %q", got)
	}
	if id := ResolveSpeakerIDForModel("non_existent_voice", 11); id != 0 {
		t.Errorf("expected fallback 0 for unknown voice, got %d", id)
	}
}

func TestIsModelInstalled(t *testing.T) {
	tmpDir := t.TempDir()
	if IsModelInstalled(tmpDir) {
		t.Error("empty dir should not be reported as installed")
	}

	// Create only int8 + shared assets -> still missing model.onnx
	_ = os.WriteFile(filepath.Join(tmpDir, "model.int8.onnx"), []byte("x"), 0600)
	_ = os.WriteFile(filepath.Join(tmpDir, "voices.bin"), []byte("x"), 0600)
	_ = os.WriteFile(filepath.Join(tmpDir, "tokens.txt"), []byte("x"), 0600)
	_ = os.Mkdir(filepath.Join(tmpDir, "espeak-ng-data"), 0755)

	if IsModelInstalled(tmpDir) {
		t.Error("dir without model.onnx should not be reported as installed")
	}

	_ = os.WriteFile(filepath.Join(tmpDir, "model.onnx"), []byte("x"), 0600)
	if !IsModelInstalled(tmpDir) {
		t.Error("dir with all assets (both model.onnx and model.int8.onnx) should be reported as installed")
	}
}

func TestDownloadKokoroModelParallel(t *testing.T) {
	const fp32B64 = "QlpoOTFBWSZTWYefy4YAAVl/gsKgACBAA/+wIQBAAP/v38BAADAIMAE4FBpQ0AGgAAAAAGMhkNBoNGgDQANDBFEmk0aBR+SBM0aGjTao2mp1+R53/M/dNZgQWjmDLeSCRoQFtxxupukGAksHZFIndUcwOAwIEjCyOQyOk28TIfoxHZbzj9eUQmkPHAHYCG/0eHD9iFQe3XQaC03f4Yv8qwREFRi0YR9hp4ZtY1sGh4xSgSwM2DnEsXaWUsPYGo2jJEToDUNaA0NEjI3D2SPgnIgeSccg+E34dMTpdaPHgZEmY4ZwaC4PxeDDb1j5BAwJVqIFyCbMRPBREH2Be4CYRD3wNQenMxG8c4N198RB1Hv6Rcmcd2PXb1HAa1nTq7BA/4u5IpwoSEPP5cMA"
	const int8B64 = "QlpoOTFBWSZTWZDFmCAAAWN/gsKgACBAA//kIAgAAP7v38BAADAIMAE4a0GkgAGgAAABoAaIygRiYJoaMRk0MTARSKYQ1HqZpqMjTTR6jDUNPUy5D1/bOc5d5cQUjUGPAkCRoQFpv2VznIGAkXjbBE76qRhS4YECQwshxGQ2FvyeY4j0Ngzp6ylr4RCWBbrBtBCOJx941CFAMDAP4OzfOHOMigYVwHdhYNdQwRhASlIJpEwEDY0ARBGoFAJ9wEgJGIDVFAdBKaoYHMUbQJjNNA3yHMnQgeifWIck36u2B2rpHS8ICQOG8XAwDoaBOnvC449V+MZQEy9IC6BHUInAtImB4dB/vg3HiOuBoB5lw6RrBq06IiDIdvaMwFaZx2XZW5DcNFEq+68QP8XckU4UJCQxZggA"

	fp32Archive, err := base64.StdEncoding.DecodeString(fp32B64)
	if err != nil {
		t.Fatalf("decode fp32B64: %v", err)
	}
	int8Archive, err := base64.StdEncoding.DecodeString(int8B64)
	if err != nil {
		t.Fatalf("decode int8B64: %v", err)
	}

	fp32Sum := sha256.Sum256(fp32Archive)
	int8Sum := sha256.Sum256(int8Archive)

	origFP32URL, origFP32SHA, origFP32Size := KokoroFP32ArchiveURL, KokoroFP32ArchiveSHA256, KokoroFP32ArchiveSize
	origINT8URL, origINT8SHA, origINT8Size := KokoroINT8ArchiveURL, KokoroINT8ArchiveSHA256, KokoroINT8ArchiveSize
	defer func() {
		KokoroFP32ArchiveURL, KokoroFP32ArchiveSHA256, KokoroFP32ArchiveSize = origFP32URL, origFP32SHA, origFP32Size
		KokoroINT8ArchiveURL, KokoroINT8ArchiveSHA256, KokoroINT8ArchiveSize = origINT8URL, origINT8SHA, origINT8Size
	}()

	var fp32Hits, int8Hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fp32.tar.bz2":
			fp32Hits.Add(1)
			_, _ = w.Write(fp32Archive)
		case "/int8.tar.bz2":
			int8Hits.Add(1)
			_, _ = w.Write(int8Archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	KokoroFP32ArchiveURL = server.URL + "/fp32.tar.bz2"
	KokoroFP32ArchiveSHA256 = hex.EncodeToString(fp32Sum[:])
	KokoroFP32ArchiveSize = int64(len(fp32Archive))

	KokoroINT8ArchiveURL = server.URL + "/int8.tar.bz2"
	KokoroINT8ArchiveSHA256 = hex.EncodeToString(int8Sum[:])
	KokoroINT8ArchiveSize = int64(len(int8Archive))

	destDir := t.TempDir()
	var lastCur, lastTot int64
	err = DownloadKokoroModelForMode(destDir, true, func(cur, tot int64) {
		lastCur = cur
		lastTot = tot
	})
	if err != nil {
		t.Fatalf("DownloadKokoroModelForMode failed: %v", err)
	}

	if !IsModelInstalled(destDir) {
		t.Fatal("expected model to be installed after parallel download")
	}
	if fp32Hits.Load() != 1 || int8Hits.Load() != 1 {
		t.Errorf("expected 1 hit each for fp32 and int8, got fp32=%d int8=%d", fp32Hits.Load(), int8Hits.Load())
	}
	if lastCur != lastTot || lastTot == 0 {
		t.Errorf("expected final progress %d == %d > 0", lastCur, lastTot)
	}

	// Verify file contents
	if got, _ := os.ReadFile(filepath.Join(destDir, "model.onnx")); string(got) != "fp32-weights" {
		t.Errorf("unexpected model.onnx content: %q", string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(destDir, "model.int8.onnx")); string(got) != "int8-weights" {
		t.Errorf("unexpected model.int8.onnx content: %q", string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(destDir, "espeak-ng-data", "en_dict")); string(got) != "dict-data" {
		t.Errorf("unexpected espeak-ng-data/en_dict content: %q", string(got))
	}

	// Verify checksum failure cleans up staged files and returns ErrChecksumMismatch
	badDir := t.TempDir()
	KokoroINT8ArchiveSHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	err = DownloadKokoroModelForMode(badDir, true, nil)
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(badDir, "model.int8.onnx")); !os.IsNotExist(statErr) {
		t.Error("expected model.int8.onnx not to exist after checksum mismatch")
	}

	// Verify context cancellation aborts download cleanly
	cancelCtx, cancelFn := context.WithCancel(context.Background())
	cancelFn() // cancel immediately
	cancelDir := t.TempDir()
	err = DownloadKokoroModelForModeWithContext(cancelCtx, cancelDir, false, nil)
	if err == nil {
		t.Fatal("expected error on cancelled context, got nil")
	}
	if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("expected context cancellation error, got %v", err)
	}
}

func TestSherpaEngineSynthesis(t *testing.T) {
	modelDir := DefaultModelDir()
	if !IsModelInstalled(modelDir) {
		for _, candidate := range []string{"models/kokoro-en", "../../models/kokoro-en"} {
			if IsModelInstalled(candidate) {
				modelDir = candidate
				break
			}
		}
	}
	if !IsModelInstalled(modelDir) {
		t.Skip("local Kokoro model not installed, skipping live synthesis test")
	}

	engine, err := NewFamilySherpaEngineWithComputeMode(ModelKokoro, modelDir, 2, ComputeModeCPULowRAM)
	if err != nil {
		t.Fatalf("NewFamilySherpaEngineWithComputeMode failed: %v", err)
	}
	defer func() { _ = engine.Close() }()

	if len(engine.Voices()) == 0 {
		t.Error("expected non-empty voices list")
	}

	samples, sr, err := engine.Synthesize("Testing audio output.", "af_bella", 1.0)
	if err != nil {
		t.Fatalf("Synthesize failed: %v", err)
	}
	if len(samples) == 0 {
		t.Error("expected non-empty samples")
	}
	if sr != 24000 {
		t.Errorf("expected 24000 Hz, got %d", sr)
	}
}

func TestSplitIntoSentences(t *testing.T) {
	if got := SplitIntoSentences("   "); len(got) != 0 {
		t.Errorf("expected nil/empty for blank text, got %v", got)
	}

	short := "Hello streamer welcome to the stream"
	if got := SplitIntoSentences(short); len(got) != 1 || got[0] != short {
		t.Errorf("expected single sentence %q, got %v", short, got)
	}

	previewText := "Hello! I am reading your livestream chat with natural neural speech."
	got := SplitIntoSentences(previewText)
	if len(got) != 2 || got[0] != "Hello!" || got[1] != "I am reading your livestream chat with natural neural speech." {
		t.Errorf("expected [\"Hello!\", \"I am reading your livestream chat with natural neural speech.\"], got %q", got)
	}

	abbr := "Dr. Smith and Mr. Jones are here! Welcome to St. Louis."
	abbrGot := SplitIntoSentences(abbr)
	if len(abbrGot) != 2 || abbrGot[0] != "Dr. Smith and Mr. Jones are here!" || abbrGot[1] != "Welcome to St. Louis." {
		t.Errorf("unexpected sentence split with abbreviations: %q", abbrGot)
	}

	ellipsisSent := "Wait... what? \"Hello...\" he said."
	ellipsisGot := SplitIntoSentences(ellipsisSent)
	if len(ellipsisGot) != 2 || ellipsisGot[0] != "Wait... what?" || ellipsisGot[1] != "\"Hello...\" he said." {
		t.Errorf("expected ellipses not to trigger hard sentence splits, got %q", ellipsisGot)
	}
}

func TestPauseSegmentationAndNormalization(t *testing.T) {
	splitCases := []struct {
		input string
		want  []string
	}{
		{"all...blah", []string{"all", "blah"}},
		{"all…blah", []string{"all", "blah"}},
		{"Wait—what", []string{"Wait", "what"}},
		{"Wait -- what", []string{"Wait", "what"}},
		{"Wait – what", []string{"Wait", "what"}},
		{"10–20", []string{"10–20"}},
		{"well-known", []string{"well-known"}},
		{"3.14", []string{"3.14"}},
		{"\"Hello...\" he said.", []string{"\"Hello", "he said."}},
		{"...", nil},
		{"—", nil},
	}
	for _, tc := range splitCases {
		got := SplitPauseSegments(tc.input)
		if !slices.Equal(got, tc.want) {
			t.Errorf("SplitPauseSegments(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	superCases := []struct {
		input string
		want  string
	}{
		{"all...blah", "all... blah"},
		{"Wait—what", "Wait... what"},
		{"Wait -- what", "Wait... what"},
		{"Wait – what", "Wait... what"},
		{"Wait, — what", "Wait... what"},
		{"\"Hello...\" he said.", "\"Hello...\" he said."},
		{"...wait", "wait"},
		{"Hello...", "Hello..."},
		{"Wait—", "Wait..."},
		{"...", ""},
		{"—", ""},
		{"10–20", "10–20"},
	}
	for _, tc := range superCases {
		got := NormalizeSupertonicPausePunctuation(tc.input)
		if got != tc.want {
			t.Errorf("NormalizeSupertonicPausePunctuation(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	dotCases := []struct {
		input string
		want  string
	}{
		{"Wait . what", "Wait. what"},
		{". what", "what"},
		{".net", ".net"},
		{"3.14", "3.14"},
		{".", ""},
	}
	for _, tc := range dotCases {
		got := CleanEspeakStrayDots(tc.input)
		if got != tc.want {
			t.Errorf("CleanEspeakStrayDots(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestPauseSeamTrimmingAndJoin(t *testing.T) {
	if got := PauseGapDurationMs(0, 1.0); got != DefaultPausePunctuationMs {
		t.Errorf("PauseGapDurationMs(0, 1.0) = %d, want %d", got, DefaultPausePunctuationMs)
	}
	if got := PauseGapDurationMs(DefaultPausePunctuationMs, 1.3); got != 169 {
		t.Errorf("PauseGapDurationMs(220, 1.3) = %d, want 169", got)
	}
	if got := PauseGapDurationMs(DefaultPausePunctuationMs, 0.5); got != maxPausePunctuationMs {
		t.Errorf("PauseGapDurationMs(220, 0.5) = %d, want %d", got, maxPausePunctuationMs)
	}
	if got := PauseGapDurationMs(DefaultPausePunctuationMs, 3.0); got != minPausePunctuationMs {
		t.Errorf("PauseGapDurationMs(220, 3.0) = %d, want %d", got, minPausePunctuationMs)
	}

	const sr = 1000 // 1 sample per ms for deterministic math
	seg1 := make([]float32, 300)
	for i := range 100 {
		seg1[i] = 0.5 // 100ms speech + 200ms trailing silence
	}
	seg2 := make([]float32, 300)
	for i := 200; i < 300; i++ {
		seg2[i] = 0.5 // 200ms leading silence + 100ms speech
	}

	trimmed1, keptTrail := TrimTrailingSilence(seg1, sr, pauseEdgeKeepMs)
	if keptTrail != pauseEdgeKeepMs || len(trimmed1) != 100+pauseEdgeKeepMs {
		t.Fatalf("TrimTrailingSilence: got len=%d keptTrail=%d, want len=%d keptTrail=%d",
			len(trimmed1), keptTrail, 100+pauseEdgeKeepMs, pauseEdgeKeepMs)
	}
	if trimmed1[len(trimmed1)-1] != 0 {
		t.Errorf("expected faded trailing edge to end at 0.0, got %v", trimmed1[len(trimmed1)-1])
	}

	trimmed2, keptLead := TrimLeadingSilence(seg2, sr, pauseEdgeKeepMs)
	if keptLead != pauseEdgeKeepMs || len(trimmed2) != 100+pauseEdgeKeepMs {
		t.Fatalf("TrimLeadingSilence: got len=%d keptLead=%d, want len=%d keptLead=%d",
			len(trimmed2), keptLead, 100+pauseEdgeKeepMs, pauseEdgeKeepMs)
	}
	if trimmed2[0] != 0 {
		t.Errorf("expected faded leading edge to start at 0.0, got %v", trimmed2[0])
	}

	joined := JoinPauseSegments([][]float32{seg1, seg2}, sr, DefaultPausePunctuationMs, 1.0)
	// Expected total length: 100ms speech1 + 220ms total gap + 100ms speech2 = 420 samples
	if len(joined) != 420 {
		t.Fatalf("JoinPauseSegments len = %d, want 420", len(joined))
	}
	// Verify the middle 220ms gap is silent and endpoints remain intact
	if math.Abs(float64(joined[0]-0.5)) > 1e-6 || math.Abs(float64(joined[len(joined)-1]-0.5)) > 1e-6 {
		t.Errorf("unexpected endpoint amplitude in joined audio: start=%v end=%v", joined[0], joined[len(joined)-1])
	}
	for i := 100; i < 320; i++ {
		if joined[i] != 0 {
			t.Fatalf("expected silence across gap at index %d, got %v", i, joined[i])
		}
	}

	if single := JoinPauseSegments([][]float32{seg1}, sr, DefaultPausePunctuationMs, 1.0); len(single) != len(seg1) {
		t.Errorf("expected single segment passthrough len %d, got %d", len(seg1), len(single))
	}
	if empty := JoinPauseSegments(nil, sr, DefaultPausePunctuationMs, 1.0); empty != nil {
		t.Errorf("expected nil for empty segments, got len %d", len(empty))
	}
}

func TestSherpaEnginePausePunctuation(t *testing.T) {
	modelDir := DefaultModelDir()
	if !IsModelInstalled(modelDir) {
		for _, candidate := range []string{"models/kokoro-en", "../../models/kokoro-en"} {
			if IsModelInstalled(candidate) {
				modelDir = candidate
				break
			}
		}
	}
	if !IsModelInstalled(modelDir) {
		t.Skip("local Kokoro model not installed, skipping live pause punctuation test")
	}

	kokoro, err := NewFamilySherpaEngineWithComputeMode(ModelKokoro, modelDir, 2, ComputeModeCPULowRAM)
	if err != nil {
		t.Fatalf("NewFamilySherpaEngineWithComputeMode(kokoro) failed: %v", err)
	}
	defer func() { _ = kokoro.Close() }()

	commaSamples, commaSR, err := kokoro.Synthesize("I thought about it, then walked away.", "af_bella", 1.0)
	if err != nil || len(commaSamples) == 0 {
		t.Fatalf("Kokoro comma synthesis failed: err=%v len=%d", err, len(commaSamples))
	}
	dashSamples, dashSR, err := kokoro.Synthesize("I thought about it — then walked away.", "af_bella", 1.0)
	if err != nil || len(dashSamples) == 0 {
		t.Fatalf("Kokoro em-dash synthesis failed: err=%v len=%d", err, len(dashSamples))
	}
	ellipsisSamples, ellipsisSR, err := kokoro.Synthesize("I thought about it... then walked away.", "af_bella", 1.0)
	if err != nil || len(ellipsisSamples) == 0 {
		t.Fatalf("Kokoro ellipsis synthesis failed: err=%v len=%d", err, len(ellipsisSamples))
	}

	commaDur := float64(len(commaSamples)) / float64(commaSR)
	dashDur := float64(len(dashSamples)) / float64(dashSR)
	ellipsisDur := float64(len(ellipsisSamples)) / float64(ellipsisSR)
	if dashDur <= commaDur {
		t.Errorf("expected Kokoro em-dash duration (%.3fs) > comma duration (%.3fs)", dashDur, commaDur)
	}
	if ellipsisDur <= commaDur {
		t.Errorf("expected Kokoro ellipsis duration (%.3fs) > comma duration (%.3fs)", ellipsisDur, commaDur)
	}

	for _, phrase := range []string{"all...blah", "all... blah", "..."} {
		samples, _, synErr := kokoro.Synthesize(phrase, "af_bella", 1.0)
		if synErr != nil || len(samples) == 0 {
			t.Errorf("Kokoro synthesis failed for %q: err=%v len=%d", phrase, synErr, len(samples))
		}
	}

	if IsModelFamilyInstalled(modelDir, ModelSupertonic, false) {
		superDir := ModelFamilyDir(modelDir, ModelSupertonic)
		superEng, sErr := NewFamilySherpaEngineWithComputeMode(ModelSupertonic, superDir, 2, ComputeModeCPULowRAM)
		if sErr != nil {
			t.Fatalf("NewFamilySherpaEngineWithComputeMode(supertonic) failed: %v", sErr)
		}
		defer func() { _ = superEng.Close() }()

		for _, phrase := range []string{
			"I thought about it, then walked away.",
			"I thought about it — then walked away.",
			"I thought about it... then walked away.",
			"all...blah",
			"all... blah",
			"...",
		} {
			samples, _, synErr := superEng.Synthesize(phrase, "supertonic:f1", 1.0)
			if synErr != nil || len(samples) == 0 {
				t.Errorf("Supertonic synthesis failed for %q: err=%v len=%d", phrase, synErr, len(samples))
			}
		}
	}
}

func TestDownloadKokoroModelUnified(t *testing.T) {
	const fp32B64 = "QlpoOTFBWSZTWYefy4YAAVl/gsKgACBAA/+wIQBAAP/v38BAADAIMAE4FBpQ0AGgAAAAAGMhkNBoNGgDQANDBFEmk0aBR+SBM0aGjTao2mp1+R53/M/dNZgQWjmDLeSCRoQFtxxupukGAksHZFIndUcwOAwIEjCyOQyOk28TIfoxHZbzj9eUQmkPHAHYCG/0eHD9iFQe3XQaC03f4Yv8qwREFRi0YR9hp4ZtY1sGh4xSgSwM2DnEsXaWUsPYGo2jJEToDUNaA0NEjI3D2SPgnIgeSccg+E34dMTpdaPHgZEmY4ZwaC4PxeDDb1j5BAwJVqIFyCbMRPBREH2Be4CYRD3wNQenMxG8c4N198RB1Hv6Rcmcd2PXb1HAa1nTq7BA/4u5IpwoSEPP5cMA"
	const int8B64 = "QlpoOTFBWSZTWZDFmCAAAWN/gsKgACBAA//kIAgAAP7v38BAADAIMAE4a0GkgAGgAAABoAaIygRiYJoaMRk0MTARSKYQ1HqZpqMjTTR6jDUNPUy5D1/bOc5d5cQUjUGPAkCRoQFpv2VznIGAkXjbBE76qRhS4YECQwshxGQ2FvyeY4j0Ngzp6ylr4RCWBbrBtBCOJx941CFAMDAP4OzfOHOMigYVwHdhYNdQwRhASlIJpEwEDY0ARBGoFAJ9wEgJGIDVFAdBKaoYHMUbQJjNNA3yHMnQgeifWIck36u2B2rpHS8ICQOG8XAwDoaBOnvC449V+MZQEy9IC6BHUInAtImB4dB/vg3HiOuBoB5lw6RrBq06IiDIdvaMwFaZx2XZW5DcNFEq+68QP8XckU4UJCQxZggA"

	fp32Archive, err := base64.StdEncoding.DecodeString(fp32B64)
	if err != nil {
		t.Fatalf("decode fp32B64: %v", err)
	}
	int8Archive, err := base64.StdEncoding.DecodeString(int8B64)
	if err != nil {
		t.Fatalf("decode int8B64: %v", err)
	}
	fp32Sum := sha256.Sum256(fp32Archive)
	int8Sum := sha256.Sum256(int8Archive)

	origFP32URL, origFP32SHA, origFP32Size := KokoroFP32ArchiveURL, KokoroFP32ArchiveSHA256, KokoroFP32ArchiveSize
	origINT8URL, origINT8SHA, origINT8Size := KokoroINT8ArchiveURL, KokoroINT8ArchiveSHA256, KokoroINT8ArchiveSize
	defer func() {
		KokoroFP32ArchiveURL, KokoroFP32ArchiveSHA256, KokoroFP32ArchiveSize = origFP32URL, origFP32SHA, origFP32Size
		KokoroINT8ArchiveURL, KokoroINT8ArchiveSHA256, KokoroINT8ArchiveSize = origINT8URL, origINT8SHA, origINT8Size
	}()

	var fp32Hits, int8Hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fp32.tar.bz2":
			fp32Hits.Add(1)
			_, _ = w.Write(fp32Archive)
		case "/int8.tar.bz2":
			int8Hits.Add(1)
			_, _ = w.Write(int8Archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	KokoroFP32ArchiveURL = server.URL + "/fp32.tar.bz2"
	KokoroFP32ArchiveSHA256 = hex.EncodeToString(fp32Sum[:])
	KokoroFP32ArchiveSize = int64(len(fp32Archive))

	KokoroINT8ArchiveURL = server.URL + "/int8.tar.bz2"
	KokoroINT8ArchiveSHA256 = hex.EncodeToString(int8Sum[:])
	KokoroINT8ArchiveSize = int64(len(int8Archive))

	destDir := t.TempDir()
	if err := DownloadKokoroModelForMode(destDir, false, nil); err != nil {
		t.Fatalf("DownloadKokoroModelForMode(useGPU=false) failed: %v", err)
	}
	if !IsModelInstalled(destDir) {
		t.Fatal("expected both CPU and GPU model assets to be installed in unified pack")
	}
	if fp32Hits.Load() != 1 || int8Hits.Load() != 1 {
		t.Errorf("expected fp32Hits=1, int8Hits=1; got fp32=%d, int8=%d", fp32Hits.Load(), int8Hits.Load())
	}
}

func TestMultiModelPresetsAndHardwareImpact(t *testing.T) {
	if fam := VoiceFamily("af_bella"); fam != ModelKokoro {
		t.Errorf("expected kokoro for af_bella, got %q", fam)
	}
	if fam := VoiceFamily("supertonic:m2"); fam != ModelSupertonic {
		t.Errorf("expected supertonic for supertonic:m2, got %q", fam)
	}
	if fam := VoiceFamily("Supertonic M2 — Deep US Male (supertonic:m2)"); fam != ModelSupertonic {
		t.Errorf("expected supertonic from display label, got %q", fam)
	}
	if fam := VoiceFamily("kitten_mini:f3"); fam != ModelKittenMini {
		t.Errorf("expected kitten_mini, got %q", fam)
	}
	if fam := VoiceFamily("kitten_nano:m1"); fam != ModelKittenNano {
		t.Errorf("expected kitten_nano, got %q", fam)
	}
	if fam := VoiceFamily("piper:spk_10"); fam != ModelPiper {
		t.Errorf("expected piper, got %q", fam)
	}

	if sid := ResolveFamilySpeakerID(ModelSupertonic, "supertonic:m2", 10); sid != 6 {
		t.Errorf("expected sid 6 for supertonic:m2, got %d", sid)
	}
	if sid := ResolveFamilySpeakerID(ModelKittenMini, "kitten_mini:m4", 8); sid != 6 {
		t.Errorf("expected sid 6 for kitten_mini:m4, got %d", sid)
	}
	if sid := ResolveFamilySpeakerID(ModelPiper, "piper:spk_42", 904); sid != 42 {
		t.Errorf("expected sid 42 for piper:spk_42, got %d", sid)
	}

	labels := VoiceDisplayLabelsForModels([]string{ModelSupertonic, ModelKittenNano})
	expectedCount := len(SupertonicVoiceCatalog) + len(KittenNanoVoiceCatalog)
	if len(labels) != expectedCount {
		t.Errorf("expected %d labels for supertonic+kitten_nano, got %d", expectedCount, len(labels))
	}

	pFast := PresetByID(PresetFastLean)
	if pFast.ID != PresetFastLean || len(pFast.EnabledModels) != 1 || pFast.EnabledModels[0] != ModelSupertonic {
		t.Errorf("unexpected fast_lean preset: %+v", pFast)
	}

	cpuImpact := EstimateHardwareImpact([]string{ModelKokoro}, false, 4)
	gpuImpact := EstimateHardwareImpact([]string{ModelKokoro}, true, 4)
	superImpact := EstimateHardwareImpact([]string{ModelSupertonic}, false, 4)

	if cpuImpact.ActiveRAMMB != 710 {
		t.Errorf("expected CPU Kokoro ActiveRAMMB == 710 MB, got %d", cpuImpact.ActiveRAMMB)
	}
	if gpuImpact.ActiveRAMMB != 1300 {
		t.Errorf("expected GPU Kokoro ActiveRAMMB == 1300 MB, got %d", gpuImpact.ActiveRAMMB)
	}
	if superImpact.ActiveRAMMB != 600 {
		t.Errorf("expected Supertonic ActiveRAMMB == 600 MB, got %d", superImpact.ActiveRAMMB)
	}
	if cpuImpact.ActiveRAMMB >= gpuImpact.ActiveRAMMB {
		t.Errorf("expected CPU Kokoro RAM (%d MB) < GPU Kokoro RAM (%d MB)", cpuImpact.ActiveRAMMB, gpuImpact.ActiveRAMMB)
	}
	if superImpact.LatencyMeter >= cpuImpact.LatencyMeter {
		t.Errorf("expected Supertonic CPU latency (%f) < Kokoro CPU latency (%f)", superImpact.LatencyMeter, cpuImpact.LatencyMeter)
	}
	if gpuImpact.GPUMeter <= 0 {
		t.Errorf("expected positive GPUMeter when UseGPU=true with Kokoro, got %f", gpuImpact.GPUMeter)
	}
	if cpuImpact.TradeoffNotice == "" {
		t.Error("expected non-empty TradeoffNotice")
	}

	multiImpact := EstimateHardwareImpact([]string{ModelSupertonic, ModelKittenNano}, false, 4)
	if len(multiImpact.RAMSegments) != 3 { // base + supertonic + kitten_nano
		t.Errorf("expected 3 RAM segments for 2 enabled models, got %d", len(multiImpact.RAMSegments))
	}
	if multiImpact.RAMSegments[0].Label != "Base App: 450 MB" {
		t.Errorf("expected base segment label 'Base App: 450 MB', got %q", multiImpact.RAMSegments[0].Label)
	}
	if multiImpact.ActiveRAMMB != 450+150+95 {
		t.Errorf("expected multiImpact.ActiveRAMMB == %d, got %d", 450+150+95, multiImpact.ActiveRAMMB)
	}
	if len(multiImpact.CPUSegments) != 2 {
		t.Errorf("expected 2 CPU segments for 2 enabled models, got %d", len(multiImpact.CPUSegments))
	}
	if multiImpact.CPUSegments[1].Fraction <= multiImpact.CPUSegments[0].Fraction*2.5 {
		t.Errorf("expected Kitten Nano CPU segment (%f) to be ~3x Supertonic CPU segment (%f)",
			multiImpact.CPUSegments[1].Fraction, multiImpact.CPUSegments[0].Fraction)
	}
}

func TestFindVoiceUsagesAndReplacements(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.GlobalChatRules.DefaultVoice = "supertonic:f1"
	cfg.GlobalChatRules.DefaultSpeed = 1.15
	cfg.Viewers["twitch:alice"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "alice",
		Voice:    "kitten_nano:f4",
		Speed:    1.25,
	}
	cfg.Viewers["twitch:bob"] = config.ViewerConfig{
		Platform: "twitch",
		UserID:   "bob",
		Nickname: "Bobby",
		Voice:    "kitten_nano:m1",
		Speed:    1.0,
	}
	twitchCfg := cfg.Platforms["twitch"]
	twitchCfg.Overrides.VoiceOverrideMode = config.OverrideModeCustom
	twitchCfg.Overrides.DefaultVoice = "supertonic:m2"
	twitchCfg.Overrides.DefaultSpeed = 1.10
	if twitchCfg.Notifications == nil {
		twitchCfg.Notifications = make(map[string]config.NotificationEventConfig)
	}
	twitchCfg.Notifications["sub"] = config.NotificationEventConfig{
		Enabled:  true,
		Template: "{user} subscribed!",
		Voice:    "kitten_nano:f2",
	}
	cfg.Platforms["twitch"] = twitchCfg

	usages := FindVoiceUsages(cfg, []string{ModelSupertonic, ModelKittenNano})
	if len(usages) != 5 {
		t.Fatalf("expected 5 voice usages, got %d: %+v", len(usages), usages)
	}

	warning := FormatVoiceUsagesWarning(usages)
	if !strings.Contains(warning, "Global Default Voice") || !strings.Contains(warning, "alice") || !strings.Contains(warning, "Twitch Platform Default Voice Override") {
		t.Errorf("expected warning to list Global Default Voice, alice, and Twitch override, got: %s", warning)
	}

	disabled := DisabledModelFamilies([]string{ModelSupertonic, ModelKittenNano}, []string{ModelSupertonic})
	if len(disabled) != 1 || disabled[0] != ModelKittenNano {
		t.Errorf("expected disabled=[kitten_nano], got %v", disabled)
	}

	// DefaultReplacementVoice prefers global default if it belongs to remainingModels
	if got := DefaultReplacementVoice(cfg, []string{ModelSupertonic}); got != "supertonic:f1" {
		t.Errorf("expected DefaultReplacementVoice to keep supertonic:f1 when supertonic remains enabled, got %q", got)
	}
	// Otherwise picks the first voice of remainingModels
	if got := DefaultReplacementVoice(cfg, []string{ModelKokoro}); got != "af" {
		t.Errorf("expected DefaultReplacementVoice for kokoro to be af, got %q", got)
	}

	// Test ApplyVoiceUsageReplacements:
	// - Reassign Global Default Voice to af_bella @ 1.2x
	// - Clear alice viewer override (no nickname -> removed from cfg.Viewers)
	// - Clear bob viewer override (has nickname -> kept in cfg.Viewers with empty Voice)
	// - Clear Twitch Platform Override (resets to global)
	// - Reassign Twitch sub alert to am_michael
	replacements := []VoiceReplacement{
		{VoiceID: "af_bella", Speed: 1.20},
		{VoiceID: "", Speed: 1.25},
		{VoiceID: "", Speed: 1.0},
		{VoiceID: "", Speed: 1.10},
		{VoiceID: "am_michael", Speed: 1.0},
	}
	ApplyVoiceUsageReplacements(cfg, usages, replacements)

	if cfg.GlobalChatRules.DefaultVoice != "af_bella" || cfg.GlobalChatRules.DefaultSpeed != 1.20 {
		t.Errorf("expected global voice af_bella @ 1.20, got %q @ %v", cfg.GlobalChatRules.DefaultVoice, cfg.GlobalChatRules.DefaultSpeed)
	}
	if _, exists := cfg.Viewers["twitch:alice"]; exists {
		t.Error("expected twitch:alice viewer override with no nickname/flags to be deleted when cleared")
	}
	if bob, exists := cfg.Viewers["twitch:bob"]; !exists || bob.Voice != "" || bob.Nickname != "Bobby" {
		t.Errorf("expected twitch:bob to remain with Nickname='Bobby' and Voice='', got exists=%v %+v", exists, bob)
	}
	updatedTwitch := cfg.Platforms["twitch"]
	if updatedTwitch.Overrides.VoiceOverrideMode != config.OverrideModeGlobal || updatedTwitch.Overrides.DefaultVoice != "" {
		t.Errorf("expected Twitch platform voice override to reset to global, got mode=%q voice=%q",
			updatedTwitch.Overrides.VoiceOverrideMode, updatedTwitch.Overrides.DefaultVoice)
	}
	if updatedTwitch.Notifications["sub"].Voice != "am_michael" {
		t.Errorf("expected Twitch sub alert voice 'am_michael', got %q", updatedTwitch.Notifications["sub"].Voice)
	}
}

func TestKokoroV10VoicesAndIntlPack(t *testing.T) {
	if len(KokoroVoiceCatalog) != 29 {
		t.Errorf("expected 29 voices in KokoroVoiceCatalog (28 named + 1 blend), got %d", len(KokoroVoiceCatalog))
	}
	if len(KokoroIntlVoiceCatalog) != 26 {
		t.Errorf("expected 26 voices in KokoroIntlVoiceCatalog, got %d", len(KokoroIntlVoiceCatalog))
	}
	if len(KnownKokoroV10Voices) != 55 {
		t.Errorf("expected 55 entries in KnownKokoroV10Voices (54 speakers + 1 blend), got %d", len(KnownKokoroV10Voices))
	}

	testCases := []struct {
		voiceID string
		wantSID int
		wantFam string
	}{
		{"af_heart", 3, ModelKokoro},
		{"af_alloy", 0, ModelKokoro},
		{"af_aoede", 1, ModelKokoro},
		{"af_bella", 2, ModelKokoro},
		{"af_nova", 7, ModelKokoro},
		{"am_fenrir", 14, ModelKokoro},
		{"am_puck", 18, ModelKokoro},
		{"bm_lewis", 27, ModelKokoro},
		{"kokoro_intl:ef_dora", 28, ModelKokoroIntl},
		{"kokoro_intl:em_alex", 29, ModelKokoroIntl},
		{"kokoro_intl:ff_siwis", 30, ModelKokoroIntl},
		{"kokoro_intl:hf_alpha", 31, ModelKokoroIntl},
		{"kokoro_intl:if_sara", 35, ModelKokoroIntl},
		{"kokoro_intl:jf_alpha", 37, ModelKokoroIntl},
		{"kokoro_intl:pf_dora", 42, ModelKokoroIntl},
		{"kokoro_intl:zf_xiaobei", 45, ModelKokoroIntl},
		{"kokoro_intl:zm_yunxia", 51, ModelKokoroIntl},
		{"kokoro_intl:zm_yunyang", 52, ModelKokoroIntl},
		{"kokoro_intl:em_santa", 53, ModelKokoroIntl},
	}

	for _, tc := range testCases {
		if fam := VoiceFamily(tc.voiceID); fam != tc.wantFam {
			t.Errorf("VoiceFamily(%q) = %q, want %q", tc.voiceID, fam, tc.wantFam)
		}
		if sid := ResolveFamilySpeakerID(tc.wantFam, tc.voiceID, 54); sid != tc.wantSID {
			t.Errorf("ResolveFamilySpeakerID(%q, %q, 54) = %d, want %d", tc.wantFam, tc.voiceID, sid, tc.wantSID)
		}
	}

	// Verify every English + International catalog entry matches KnownKokoroV10Voices and uniquely covers 0..53.
	seenSID := make(map[int]string, 54)
	for _, v := range append(slices.Clone(KokoroVoiceCatalog), KokoroIntlVoiceCatalog...) {
		bare := strings.TrimPrefix(strings.TrimPrefix(v.ID, "kokoro:"), "kokoro_intl:")
		mapSID, ok := KnownKokoroV10Voices[bare]
		if !ok {
			t.Errorf("voice %q missing from KnownKokoroV10Voices", bare)
			continue
		}
		if mapSID != v.SIDv10 {
			t.Errorf("voice %q: catalog SIDv10=%d != KnownKokoroV10Voices=%d", v.ID, v.SIDv10, mapSID)
		}
		fam := VoiceFamily(v.ID)
		if gotSID := ResolveFamilySpeakerID(fam, v.ID, 54); gotSID != v.SIDv10 {
			t.Errorf("ResolveFamilySpeakerID(%q, %q, 54) = %d, want %d", fam, v.ID, gotSID, v.SIDv10)
		}
		if bare != "af" {
			if prev, dup := seenSID[v.SIDv10]; dup {
				t.Errorf("duplicate SIDv10 %d for %q and %q", v.SIDv10, prev, v.ID)
			}
			seenSID[v.SIDv10] = v.ID
		}
	}
	for sid := range 54 {
		if _, ok := seenSID[sid]; !ok {
			t.Errorf("missing catalog voice for SIDv10 %d", sid)
		}
	}

	// Older 53-speaker v1.0 models lack SID 53 (em_santa); fall back to em_alex (29) rather than 0 (af_alloy).
	if sid := ResolveFamilySpeakerID(ModelKokoroIntl, "kokoro_intl:em_santa", 53); sid != 29 {
		t.Errorf("expected em_santa fallback to em_alex (29) on 53-speaker model, got %d", sid)
	}

	if fam := VoiceFamily("ef_dora"); fam != ModelKokoroIntl {
		t.Errorf("expected kokoro_intl for raw ef_dora, got %q", fam)
	}
	if fam := VoiceFamily("kokoro_intl:zm_yunxia"); fam != ModelKokoroIntl {
		t.Errorf("expected kokoro_intl for kokoro_intl:zm_yunxia, got %q", fam)
	}
	if sid := ResolveFamilySpeakerID(ModelKokoroIntl, "ef_dora", 54); sid != 28 {
		t.Errorf("expected sid 28 for raw ef_dora, got %d", sid)
	}

	if !IsKokoroIntlVoice("kokoro_intl:ef_dora") {
		t.Error("expected true for kokoro_intl:ef_dora")
	}
	if !IsKokoroIntlVoice("ef_dora") {
		t.Error("expected true for raw ef_dora")
	}
	if !IsKokoroIntlVoice("zm_yunxia") {
		t.Error("expected true for raw zm_yunxia")
	}
	if IsKokoroIntlVoice("af_nova") {
		t.Error("expected false for af_nova")
	}
	if IsKokoroIntlVoice("supertonic:f1") {
		t.Error("expected false for supertonic:f1")
	}
}

func TestKokoroIntlHardwareImpactSharing(t *testing.T) {
	singleImpact := EstimateHardwareImpact([]string{ModelKokoro}, false, 4)
	bothImpact := EstimateHardwareImpact([]string{ModelKokoro, ModelKokoroIntl}, false, 4)

	if bothImpact.ActiveRAMMB != singleImpact.ActiveRAMMB {
		t.Errorf("expected both ActiveRAMMB (%d) == single ActiveRAMMB (%d)", bothImpact.ActiveRAMMB, singleImpact.ActiveRAMMB)
	}
	if bothImpact.IdleRAMMB != singleImpact.IdleRAMMB {
		t.Errorf("expected both IdleRAMMB (%d) == single IdleRAMMB (%d)", bothImpact.IdleRAMMB, singleImpact.IdleRAMMB)
	}
	if !strings.Contains(bothImpact.RAMBarText, "Kokoro Intl +0 MB (shared)") {
		t.Errorf("expected RAMBarText to mention shared +0 MB, got: %s", bothImpact.RAMBarText)
	}
}

func TestLegacyKokoroV019Detection(t *testing.T) {
	dir := t.TempDir()

	if isLegacyKokoroV019Dir(dir) {
		t.Error("expected false for empty dir")
	}

	_ = os.WriteFile(filepath.Join(dir, "voices.bin"), []byte("test"), 0600)
	if isLegacyKokoroV019Dir(dir) {
		t.Error("expected false for small test mock voices.bin")
	}

	staleData := make([]byte, 5750784)
	_ = os.WriteFile(filepath.Join(dir, "voices.bin"), staleData, 0600)
	if !isLegacyKokoroV019Dir(dir) {
		t.Error("expected true for 5.75MB voices.bin without lexicon")
	}
	if hasKokoroSharedAssets(dir) {
		t.Error("expected false hasKokoroSharedAssets for legacy v0.19 dir")
	}

	_ = os.WriteFile(filepath.Join(dir, "lexicon-us-en.txt"), []byte("hello"), 0600)
	if isLegacyKokoroV019Dir(dir) {
		t.Error("expected false once lexicon-us-en.txt exists")
	}
}

func TestDefaultModelDir(t *testing.T) {
	dir := DefaultModelDir()
	if dir == "" {
		t.Fatal("expected non-empty DefaultModelDir")
	}
	if !filepath.IsAbs(dir) {
		t.Errorf("expected absolute path for DefaultModelDir, got %s", dir)
	}
	if !strings.Contains(dir, "com.github.mrpoundsign.towncrier") {
		t.Errorf("expected path to contain application ID com.github.mrpoundsign.towncrier, got %s", dir)
	}
}

func TestMigrateModelsDir(t *testing.T) {
	baseTmp := t.TempDir()
	legacyModels := filepath.Join(baseTmp, "roaming", "models")
	legacyKokoro := filepath.Join(legacyModels, "kokoro-en")
	_ = os.MkdirAll(legacyKokoro, 0755)

	_ = os.WriteFile(filepath.Join(legacyKokoro, "model.int8.onnx"), []byte("int8"), 0600)
	_ = os.WriteFile(filepath.Join(legacyKokoro, "model.onnx"), []byte("fp32"), 0600)
	_ = os.WriteFile(filepath.Join(legacyKokoro, "voices.bin"), []byte("voices"), 0600)
	_ = os.WriteFile(filepath.Join(legacyKokoro, "tokens.txt"), []byte("tokens"), 0600)
	_ = os.MkdirAll(filepath.Join(legacyKokoro, "espeak-ng-data"), 0755)

	targetModels := filepath.Join(baseTmp, "local", "models")
	targetKokoro := filepath.Join(targetModels, "kokoro-en")

	if !migrateModelsDir(legacyModels, targetModels) {
		t.Fatal("migrateModelsDir returned false")
	}

	if !IsModelInstalled(targetKokoro) {
		t.Errorf("expected model to be installed at target %s", targetKokoro)
	}

	if _, err := os.Stat(legacyModels); !os.IsNotExist(err) {
		t.Errorf("expected legacy models dir to be removed after migration")
	}
}

func TestCheckModelUpdatesAndForceUpdate(t *testing.T) {
	baseTmp := t.TempDir()
	kokoroDir := filepath.Join(baseTmp, "kokoro-en")
	superDir := filepath.Join(baseTmp, "supertonic-en")
	_ = os.MkdirAll(kokoroDir, 0755)
	_ = os.MkdirAll(superDir, 0755)

	// Populate Supertonic files on disk
	for _, f := range []string{
		"duration_predictor.int8.onnx",
		"text_encoder.int8.onnx",
		"vector_estimator.int8.onnx",
		"vocoder.int8.onnx",
		"tts.json",
		"unicode_indexer.bin",
		"voice.bin",
	} {
		_ = os.WriteFile(filepath.Join(superDir, f), []byte("old-weights"), 0600)
	}
	recordModelManifestHash(superDir, "sherpa-onnx-supertonic-tts-int8-2026-03-06.tar.bz2", "aaaa1111")

	// Offline check: manifest matches expected archive name -> no update
	localSt := InspectLocalModelStatus(kokoroDir, ModelSupertonic, false)
	if !localSt.Installed || localSt.UpdateAvailable {
		t.Fatalf("expected Supertonic installed with no local update, got %+v", localSt)
	}

	// Mock GitHub Releases API returning a new upstream SHA-256 digest ("bbbb2222")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"assets":[{"name":"sherpa-onnx-supertonic-tts-int8-2026-03-06.tar.bz2","digest":"sha256:bbbb2222","size":84692981}]}`))
	}))
	defer srv.Close()

	origAPI := TTSModelsReleaseAPIURL
	TTSModelsReleaseAPIURL = srv.URL
	defer func() { TTSModelsReleaseAPIURL = origAPI }()

	statuses, err := CheckModelUpdates(context.Background(), kokoroDir, false)
	if err != nil {
		t.Fatalf("CheckModelUpdates failed: %v", err)
	}
	st := statuses[ModelSupertonic]
	if !st.Installed || !st.UpdateAvailable {
		t.Fatalf("expected Supertonic UpdateAvailable=true when remote digest differs, got %+v", st)
	}
	if st.LocalDigest != "aaaa1111" || st.RemoteDigest != "bbbb2222" {
		t.Errorf("unexpected digests: local=%q remote=%q", st.LocalDigest, st.RemoteDigest)
	}
	outdated := OutdatedModelFamilies(statuses)
	if len(outdated) != 1 || outdated[0] != ModelSupertonic {
		t.Fatalf("expected OutdatedModelFamilies=[supertonic], got %v", outdated)
	}
}

func buildTestONNXModelBytes(graphPayload []byte, meta map[string]string) []byte {
	var buf bytes.Buffer
	writeVarint := func(b *bytes.Buffer, v uint64) {
		var tmp [binary.MaxVarintLen64]byte
		n := binary.PutUvarint(tmp[:], v)
		b.Write(tmp[:n])
	}
	writeBytesField := func(b *bytes.Buffer, fieldNum uint64, payload []byte) {
		writeVarint(b, (fieldNum<<3)|2)
		writeVarint(b, uint64(len(payload)))
		b.Write(payload)
	}

	// Field 1: ir_version (varint = 7)
	writeVarint(&buf, 1<<3)
	writeVarint(&buf, 7)

	// Field 7: graph payload (skipped by readONNXMetadata)
	writeBytesField(&buf, 7, graphPayload)

	// Field 14: metadata_props (StringStringEntryProto: 1=key, 2=value)
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		var entry bytes.Buffer
		writeBytesField(&entry, 1, []byte(k))
		writeBytesField(&entry, 2, []byte(meta[k]))
		writeBytesField(&buf, 14, entry.Bytes())
	}

	return buf.Bytes()
}

func TestReadONNXMetadataAndSpeakerMap(t *testing.T) {
	dummyGraph := bytes.Repeat([]byte{0x42}, 1024*64)
	rawONNX := buildTestONNXModelBytes(dummyGraph, map[string]string{
		"model_type":    "kokoro",
		"n_speakers":    "54",
		"speaker2id":    "af_alloy->0,af_heart->3,ff_siwis->30,em_santa->53",
		"id2speaker":    "0->af_alloy,3->af_heart,30->ff_siwis,53->em_santa",
		"speaker_names": "af_alloy,af_heart",
	})

	meta, err := readONNXMetadata(bytes.NewReader(rawONNX))
	if err != nil {
		t.Fatalf("readONNXMetadata failed: %v", err)
	}
	if meta["model_type"] != "kokoro" || meta["n_speakers"] != "54" {
		t.Fatalf("unexpected ONNX metadata: %v", meta)
	}

	// speaker2id priority
	spkMap := ParseONNXSpeakerMap(meta)
	want := map[string]int{"af_alloy": 0, "af_heart": 3, "ff_siwis": 30, "em_santa": 53}
	if !maps.Equal(spkMap, want) {
		t.Fatalf("ParseONNXSpeakerMap(speaker2id) = %v, want %v", spkMap, want)
	}

	// id2speaker fallback
	id2Meta := map[string]string{"id2speaker": "0->af_alloy, 30 -> ff_siwis, 53->em_santa"}
	if got := ParseONNXSpeakerMap(id2Meta); !maps.Equal(got, map[string]int{"af_alloy": 0, "ff_siwis": 30, "em_santa": 53}) {
		t.Fatalf("ParseONNXSpeakerMap(id2speaker) = %v", got)
	}

	// speaker_names fallback
	namesMeta := map[string]string{"speaker_names": "af_alloy, af_aoede, af_bella"}
	if got := ParseONNXSpeakerMap(namesMeta); !maps.Equal(got, map[string]int{"af_alloy": 0, "af_aoede": 1, "af_bella": 2}) {
		t.Fatalf("ParseONNXSpeakerMap(speaker_names) = %v", got)
	}

	// Empty/malformed metadata returns nil
	if got := ParseONNXSpeakerMap(map[string]string{"speaker2id": "invalid"}); got != nil {
		t.Fatalf("expected nil for malformed speaker2id, got %v", got)
	}

	// Truncated ONNX stream errors cleanly
	if _, err := readONNXMetadata(bytes.NewReader([]byte{0x3a, 0x7f, 0x01, 0x02})); err == nil {
		t.Fatal("expected error for truncated ONNX protobuf stream")
	}

	// Runtime ONNX map overrides static KnownKokoroV10Voices (protects against future reordering)
	reordered := map[string]int{
		"af_heart": 9,
		"em_alex":  12,
		"ff_siwis": 42,
	}
	if got := ResolveKokoroSpeakerID("kokoro_intl:ff_siwis", 54, reordered); got != 42 {
		t.Errorf("expected runtime speaker map override ff_siwis=42, got %d", got)
	}
	if got := ResolveKokoroSpeakerID("af", 54, reordered); got != 9 {
		t.Errorf("expected legacy 'af' alias to resolve via af_heart=9, got %d", got)
	}
	if got := ResolveKokoroSpeakerID("kokoro_intl:em_santa", 53, reordered); got != 12 {
		t.Errorf("expected em_santa missing from model map to fall back to em_alex=12, got %d", got)
	}
	if got := ResolveKokoroSpeakerID("kokoro_intl:ff_siwis", 54, nil); got != 30 {
		t.Errorf("expected nil model map to fall back to static ff_siwis=30, got %d", got)
	}
}

func TestLocalKokoroONNXMetadataMatchesStaticMap(t *testing.T) {
	candidates := []string{DefaultModelDir(), "models/kokoro-en", "../../models/kokoro-en"}
	if matches, err := filepath.Glob("/mnt/c/Users/*/AppData/Local/com.github.mrpoundsign.towncrier/models/kokoro-en"); err == nil {
		candidates = append(candidates, matches...)
	}

	var modelDir string
	for _, dir := range candidates {
		if IsCPUModelInstalled(dir) || IsGPUModelInstalled(dir) {
			modelDir = dir
			break
		}
	}
	if modelDir == "" {
		t.Skip("local Kokoro model not installed, skipping ONNX metadata verification")
	}

	checked := 0
	for _, filename := range []string{"model.onnx", "model.int8.onnx"} {
		modelPath := filepath.Join(modelDir, filename)
		if !fileExists(modelPath) {
			continue
		}
		checked++
		spkMap, err := ReadONNXSpeakerMap(modelPath)
		if err != nil {
			t.Fatalf("ReadONNXSpeakerMap(%s) failed: %v", modelPath, err)
		}
		if len(spkMap) < 53 {
			t.Fatalf("%s: expected at least 53 speakers in ONNX metadata, got %d", filename, len(spkMap))
		}
		for name, onnxSID := range spkMap {
			staticSID, ok := KnownKokoroV10Voices[name]
			if !ok {
				t.Errorf("%s: ONNX speaker %q (sid=%d) missing from KnownKokoroV10Voices", filename, name, onnxSID)
				continue
			}
			if staticSID != onnxSID {
				t.Errorf("%s: speaker %q mismatch: static SID=%d, ONNX SID=%d", filename, name, staticSID, onnxSID)
			}
		}
	}
	if checked == 0 {
		t.Skip("no ONNX model files found in Kokoro model directory")
	}
}

func TestMultiEngineResolveKokoroIntlCrossRouting(t *testing.T) {
	kokoroEng := &SherpaEngine{family: ModelKokoro, numSpk: 54}
	m := &MultiEngine{
		engines: map[string]*SherpaEngine{
			ModelKokoro: kokoroEng,
		},
		order:         []string{ModelKokoro},
		primaryFamily: ModelKokoro,
	}

	if got := m.FamilyNumSpeakers(ModelKokoro); got != 54 {
		t.Fatalf("FamilyNumSpeakers(kokoro) = %d, want 54", got)
	}
	if got := m.FamilyNumSpeakers(ModelKokoroIntl); got != 54 {
		t.Fatalf("FamilyNumSpeakers(kokoro_intl) = %d, want 54", got)
	}

	for _, voiceID := range []string{
		"kokoro_intl:pm_alex",
		"pm_alex",
		"Alex — Portuguese Male (kokoro_intl:pm_alex)",
	} {
		eng, resolved, err := m.resolveEngineAndVoice(voiceID)
		if err != nil {
			t.Fatalf("resolveEngineAndVoice(%q) error: %v", voiceID, err)
		}
		if eng != kokoroEng {
			t.Fatalf("resolveEngineAndVoice(%q) returned wrong engine", voiceID)
		}
		if resolved != voiceID {
			t.Fatalf("resolveEngineAndVoice(%q) = %q, want unchanged", voiceID, resolved)
		}
	}

	// Unrelated unloaded family still falls back to primary engine.
	eng, resolved, err := m.resolveEngineAndVoice("supertonic:m1")
	if err != nil {
		t.Fatalf("resolveEngineAndVoice(supertonic:m1) error: %v", err)
	}
	if eng != kokoroEng || resolved == "supertonic:m1" {
		t.Fatalf("expected unloaded supertonic voice to fall back to primary kokoro engine, got resolved=%q", resolved)
	}

	// Reverse cross-routing: only kokoro_intl loaded serves kokoro English voices.
	intlEng := &SherpaEngine{family: ModelKokoroIntl, numSpk: 54}
	mRev := &MultiEngine{
		engines: map[string]*SherpaEngine{
			ModelKokoroIntl: intlEng,
		},
		order:         []string{ModelKokoroIntl},
		primaryFamily: ModelKokoroIntl,
	}
	eng, resolved, err = mRev.resolveEngineAndVoice("am_adam")
	if err != nil {
		t.Fatalf("reverse resolveEngineAndVoice(am_adam) error: %v", err)
	}
	if eng != intlEng || resolved != "am_adam" {
		t.Fatalf("expected kokoro_intl engine with unchanged am_adam, got resolved=%q", resolved)
	}
	if got := mRev.FamilyNumSpeakers(ModelKokoro); got != 54 {
		t.Fatalf("reverse FamilyNumSpeakers(kokoro) = %d, want 54", got)
	}
}

