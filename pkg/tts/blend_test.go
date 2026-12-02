package tts

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func buildSyntheticONNX(t *testing.T, numSpeakers int, speakerMap string, rawPayload []byte, smallPayload []byte) []byte {
	t.Helper()
	var buf []byte
	var tmp [binary.MaxVarintLen64]byte
	appendVarint := func(dst []byte, v uint64) []byte {
		n := binary.PutUvarint(tmp[:], v)
		return append(dst, tmp[:n]...)
	}
	appendBytesField := func(dst []byte, fn uint64, data []byte) []byte {
		dst = appendVarint(dst, (fn<<3)|2)
		dst = appendVarint(dst, uint64(len(data)))
		return append(dst, data...)
	}

	// Field 1: ir_version = 7
	buf = appendVarint(buf, 1<<3)
	buf = appendVarint(buf, 7)

	// Build two TensorProto initializers
	makeTensor := func(name string, payload []byte) []byte {
		var tb []byte
		tb = appendBytesField(tb, 8, []byte(name))
		tb = appendVarint(tb, 2<<3)
		tb = appendVarint(tb, 1) // FLOAT
		tb = appendBytesField(tb, 9, payload)
		return tb
	}

	var graph []byte
	graph = appendBytesField(graph, 2, []byte("test_graph"))
	graph = appendBytesField(graph, 5, makeTensor("weight_large", rawPayload))
	graph = appendBytesField(graph, 5, makeTensor("weight_small", smallPayload))

	buf = appendBytesField(buf, 7, graph)
	buf = appendBytesField(buf, 14, encodeONNXStringEntry("style_dim", "510,1,256"))
	buf = appendBytesField(buf, 14, encodeONNXStringEntry("n_speakers", strconv.Itoa(numSpeakers)))
	if speakerMap != "" {
		buf = appendBytesField(buf, 14, encodeONNXStringEntry("id2speaker", speakerMap))
	}
	return buf
}

func TestWriteThinExternalONNX(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "model.onnx")
	dstPath := filepath.Join(dir, "model.blended.onnx")

	largeRaw := bytes.Repeat([]byte{0xAB, 0xCD, 0xEF, 0x12}, 1024) // 4096 bytes >= 1024
	smallRaw := []byte{1, 2, 3, 4}
	srcData := buildSyntheticONNX(t, 54, "0->af_alloy,2->af_bella,11->am_adam", largeRaw, smallRaw)
	if err := os.WriteFile(srcPath, srcData, 0600); err != nil {
		t.Fatalf("write src ONNX: %v", err)
	}

	if err := WriteThinExternalONNX(srcPath, dstPath, 56); err != nil {
		t.Fatalf("WriteThinExternalONNX: %v", err)
	}

	meta, err := ReadONNXMetadata(dstPath)
	if err != nil {
		t.Fatalf("ReadONNXMetadata: %v", err)
	}
	if meta["n_speakers"] != "56" {
		t.Fatalf("n_speakers = %q, want 56", meta["n_speakers"])
	}
	if meta["style_dim"] != "510,1,256" {
		t.Fatalf("style_dim = %q, want 510,1,256", meta["style_dim"])
	}

	dstData, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("read dst ONNX: %v", err)
	}
	if len(dstData) >= len(srcData) {
		t.Fatalf("expected thin wrapper (%d bytes) to be smaller than source (%d bytes)", len(dstData), len(srcData))
	}

	// Verify external_data offset/length inside dstData points to exact largeRaw bytes in srcData
	r := bytes.NewReader(dstData)
	var foundLargeExt, foundSmallRaw bool
	pos := int64(0)
	for pos < int64(len(dstData)) {
		tag, tb, err := readVarintAt(r, pos)
		if err != nil {
			t.Fatalf("readVarintAt: %v", err)
		}
		pos += int64(tb)
		fn, wt := tag>>3, tag&0x7
		switch wt {
		case 0:
			_, vb, _ := readVarintAt(r, pos)
			pos += int64(vb)
		case 2:
			l, lb, _ := readVarintAt(r, pos)
			pos += int64(lb)
			pStart, pLen := pos, int64(l)
			pos += pLen
			if fn == 7 {
				gEnd := pStart + pLen
				gp := pStart
				for gp < gEnd {
					gtag, gtb, _ := readVarintAt(r, gp)
					gp += int64(gtb)
					gfn, gwt := gtag>>3, gtag&0x7
					if gwt != 2 {
						t.Fatalf("unexpected graph wt %d", gwt)
					}
					gl, glb, _ := readVarintAt(r, gp)
					gp += int64(glb)
					tStart, tLen := gp, int64(gl)
					gp += tLen
					if gfn == 5 {
						tBytes := dstData[tStart : tStart+tLen]
						tr := bytes.NewReader(tBytes)
						tp := int64(0)
						var name string
						var dataLoc uint64
						ext := map[string]string{}
						hasRaw := false
						var rawGot []byte
						for tp < int64(len(tBytes)) {
							ttag, ttb, _ := readVarintAt(tr, tp)
							tp += int64(ttb)
							tfn, twt := ttag>>3, ttag&0x7
							switch twt {
							case 0:
								v, vb, _ := readVarintAt(tr, tp)
								tp += int64(vb)
								if tfn == 14 {
									dataLoc = v
								}
							case 2:
								tl, tlb, _ := readVarintAt(tr, tp)
								tp += int64(tlb)
								val := tBytes[tp : tp+int64(tl)]
								tp += int64(tl)
								switch tfn {
								case 8:
									name = string(val)
								case 9:
									hasRaw = true
									rawGot = val
								case 13:
									k, v, perr := parseONNXStringEntry(val)
									if perr != nil {
										t.Fatalf("parse external_data: %v", perr)
									}
									ext[k] = v
								}
							}
						}
						switch name {
						case "weight_large":
							if hasRaw || dataLoc != 1 {
								t.Fatalf("weight_large expected external data_location=1 without raw_data, got hasRaw=%v dataLoc=%d", hasRaw, dataLoc)
							}
							if ext["location"] != "model.onnx" {
								t.Fatalf("ext location = %q, want model.onnx", ext["location"])
							}
							off, _ := strconv.ParseInt(ext["offset"], 10, 64)
							ln, _ := strconv.ParseInt(ext["length"], 10, 64)
							if !bytes.Equal(srcData[off:off+ln], largeRaw) {
								t.Fatalf("srcData[%d:%d] did not match original largeRaw", off, off+ln)
							}
							foundLargeExt = true
						case "weight_small":
							if !hasRaw || dataLoc != 0 || !bytes.Equal(rawGot, smallRaw) {
								t.Fatalf("weight_small expected inline raw_data preserved")
							}
							foundSmallRaw = true
						}
					}
				}
			}
		}
	}
	if !foundLargeExt || !foundSmallRaw {
		t.Fatalf("expected both large externalized (%v) and small inline (%v) tensors", foundLargeExt, foundSmallRaw)
	}
}

func TestPrepareFamilyBlendsKokoroAndCleanup(t *testing.T) {
	dir := t.TempDir()
	const baseCount = 54
	voicesData := make([]byte, baseCount*kokoroBytesPerSp)
	fillSpeaker := func(sid int, val float32) {
		off := sid * kokoroBytesPerSp
		bits := math.Float32bits(val)
		for i := range kokoroFloatsPerSp {
			binary.LittleEndian.PutUint32(voicesData[off+i*4:], bits)
		}
	}
	fillSpeaker(2, 1.0)  // af_bella
	fillSpeaker(11, 3.0) // am_adam

	if err := os.WriteFile(filepath.Join(dir, "voices.bin"), voicesData, 0600); err != nil {
		t.Fatalf("write voices.bin: %v", err)
	}
	onnxPayload := buildSyntheticONNX(t, baseCount, "2->af_bella,11->am_adam", bytes.Repeat([]byte{1, 2, 3, 4}, 512), []byte{9, 9})
	if err := os.WriteFile(filepath.Join(dir, "model.onnx"), onnxPayload, 0600); err != nil {
		t.Fatalf("write model.onnx: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model.int8.onnx"), onnxPayload, 0600); err != nil {
		t.Fatalf("write model.int8.onnx: %v", err)
	}

	blends := []config.CustomVoiceBlend{
		{
			ID:      "kokoro_blend:warm_host",
			Name:    "Warm Host",
			Family:  ModelKokoro,
			VoiceA:  "af_bella",
			VoiceB:  "am_adam",
			WeightB: 0.25,
		},
	}
	preview := &config.CustomVoiceBlend{
		Family:  ModelKokoro,
		VoiceA:  "af_bella",
		VoiceB:  "am_adam",
		WeightB: 0.5,
	}

	prep, err := PrepareFamilyBlends(ModelKokoro, dir, blends, preview)
	if err != nil {
		t.Fatalf("PrepareFamilyBlends: %v", err)
	}
	if prep == nil {
		t.Fatal("expected non-nil PreparedBlends")
	}
	if prep.BaseSpeakers != 54 || prep.TotalSpeakers != 56 {
		t.Fatalf("unexpected speaker counts: %+v", prep)
	}
	if prep.SpeakerMap["kokoro_blend:warm_host"] != 54 || prep.SpeakerMap["kokoro_blend:__preview__"] != 55 {
		t.Fatalf("unexpected speakerMap: %+v", prep.SpeakerMap)
	}

	outVoices, err := os.ReadFile(prep.BlendedVoicesPath)
	if err != nil {
		t.Fatalf("read voices.blended.bin: %v", err)
	}
	if len(outVoices) != 56*kokoroBytesPerSp {
		t.Fatalf("unexpected voices.blended.bin length %d", len(outVoices))
	}
	gotSaved := math.Float32frombits(binary.LittleEndian.Uint32(outVoices[54*kokoroBytesPerSp:]))
	gotPreview := math.Float32frombits(binary.LittleEndian.Uint32(outVoices[55*kokoroBytesPerSp:]))
	if math.Abs(float64(gotSaved-1.5)) > 1e-5 {
		t.Fatalf("saved blend float = %f, want 1.5", gotSaved)
	}
	if math.Abs(float64(gotPreview-2.0)) > 1e-5 {
		t.Fatalf("preview blend float = %f, want 2.0", gotPreview)
	}

	for _, mp := range []string{prep.BlendedFP32ModelPath, prep.BlendedINT8ModelPath} {
		meta, merr := ReadONNXMetadata(mp)
		if merr != nil {
			t.Fatalf("ReadONNXMetadata(%s): %v", mp, merr)
		}
		if meta["n_speakers"] != "56" {
			t.Fatalf("%s n_speakers = %q, want 56", mp, meta["n_speakers"])
		}
	}

	// Second call with identical state should hit cache without rewriting files
	infoBefore, _ := os.Stat(prep.BlendedVoicesPath)
	time.Sleep(15 * time.Millisecond)
	prep2, err := PrepareFamilyBlends(ModelKokoro, dir, blends, preview)
	if err != nil {
		t.Fatalf("PrepareFamilyBlends cached: %v", err)
	}
	infoAfter, _ := os.Stat(prep2.BlendedVoicesPath)
	if !infoBefore.ModTime().Equal(infoAfter.ModTime()) {
		t.Fatalf("expected manifest cache hit without rewriting voices.blended.bin")
	}

	// Empty blends cleans up derived files and preserves upstream files
	prepNone, err := PrepareFamilyBlends(ModelKokoro, dir, nil, nil)
	if err != nil {
		t.Fatalf("PrepareFamilyBlends cleanup: %v", err)
	}
	if prepNone != nil {
		t.Fatalf("expected nil PreparedBlends when no blends exist, got %+v", prepNone)
	}
	for _, removed := range []string{blendsManifestFileName, kokoroBlendedVoicesName, kokoroBlendedFP32ModelName, kokoroBlendedINT8ModelName} {
		if fileExists(filepath.Join(dir, removed)) {
			t.Errorf("expected %s to be removed on cleanup", removed)
		}
	}
	for _, kept := range []string{"voices.bin", "model.onnx", "model.int8.onnx"} {
		if !fileExists(filepath.Join(dir, kept)) {
			t.Errorf("expected stock file %s to remain intact", kept)
		}
	}
}

func TestPrepareFamilyBlendsSupertonicAndCleanup(t *testing.T) {
	dir := t.TempDir()
	const (
		baseCount = 10
		ttl1      = 2
		ttl2      = 4
		dp1       = 1
		dp2       = 4
	)
	ttlFloats := ttl1 * ttl2
	dpFloats := dp1 * dp2
	raw := make([]byte, 48+baseCount*(ttlFloats+dpFloats)*4)
	dims := [6]int64{baseCount, ttl1, ttl2, baseCount, dp1, dp2}
	for i, d := range dims {
		binary.LittleEndian.PutUint64(raw[i*8:], uint64(d))
	}
	ttlStart := 48
	dpStart := 48 + baseCount*ttlFloats*4
	writeSpk := func(sid int, ttlVal, dpVal float32) {
		for i := range ttlFloats {
			binary.LittleEndian.PutUint32(raw[ttlStart+sid*ttlFloats*4+i*4:], math.Float32bits(ttlVal))
		}
		for i := range dpFloats {
			binary.LittleEndian.PutUint32(raw[dpStart+sid*dpFloats*4+i*4:], math.Float32bits(dpVal))
		}
	}
	writeSpk(0, 2.0, 10.0) // supertonic:f1
	writeSpk(6, 6.0, 20.0) // supertonic:m2

	if err := os.WriteFile(filepath.Join(dir, "voice.bin"), raw, 0600); err != nil {
		t.Fatalf("write voice.bin: %v", err)
	}

	blends := []config.CustomVoiceBlend{
		{
			ID:      "supertonic_blend:calm_host",
			Name:    "Calm Host",
			Family:  ModelSupertonic,
			VoiceA:  "supertonic:f1",
			VoiceB:  "supertonic:m2",
			WeightB: 0.25,
		},
	}
	prep, err := PrepareFamilyBlends(ModelSupertonic, dir, blends, nil)
	if err != nil {
		t.Fatalf("PrepareFamilyBlends supertonic: %v", err)
	}
	if prep == nil || prep.BaseSpeakers != 10 || prep.TotalSpeakers != 11 {
		t.Fatalf("unexpected supertonic PreparedBlends: %+v", prep)
	}
	if prep.SpeakerMap["supertonic_blend:calm_host"] != 10 {
		t.Fatalf("unexpected supertonic speakerMap: %+v", prep.SpeakerMap)
	}

	outBytes, err := os.ReadFile(prep.BlendedVoicesPath)
	if err != nil {
		t.Fatalf("read voice.blended.bin: %v", err)
	}
	outDims, outTTL, outDP, err := parseSupertonicVoiceHeader(outBytes)
	if err != nil {
		t.Fatalf("parseSupertonicVoiceHeader: %v", err)
	}
	if outDims[0] != 11 || outDims[3] != 11 || outTTL != ttlFloats || outDP != dpFloats {
		t.Fatalf("unexpected outDims: %v", outDims)
	}
	outTTLStart := 48
	outDPStart := 48 + 11*ttlFloats*4
	gotTTL := math.Float32frombits(binary.LittleEndian.Uint32(outBytes[outTTLStart+10*ttlFloats*4:]))
	gotDP := math.Float32frombits(binary.LittleEndian.Uint32(outBytes[outDPStart+10*dpFloats*4:]))
	if math.Abs(float64(gotTTL-3.0)) > 1e-5 {
		t.Fatalf("blended ttl = %f, want 3.0", gotTTL)
	}
	if math.Abs(float64(gotDP-12.5)) > 1e-5 {
		t.Fatalf("blended dp = %f, want 12.5", gotDP)
	}

	if _, err := PrepareFamilyBlends(ModelSupertonic, dir, nil, nil); err != nil {
		t.Fatalf("cleanup supertonic: %v", err)
	}
	if fileExists(filepath.Join(dir, supertonicBlendedVoiceName)) || fileExists(filepath.Join(dir, blendsManifestFileName)) {
		t.Fatal("expected supertonic derived files to be removed on cleanup")
	}
	if !fileExists(filepath.Join(dir, "voice.bin")) {
		t.Fatal("expected stock voice.bin to remain intact")
	}
}

func TestCustomBlendRegistryCatalogAndUsageAudit(t *testing.T) {
	t.Cleanup(func() { SetCustomVoiceBlends(nil) })

	blends := []config.CustomVoiceBlend{
		{
			ID:      "kokoro_blend:warm_host",
			Name:    "Warm Host",
			Family:  ModelKokoro,
			VoiceA:  "af_bella",
			VoiceB:  "am_adam",
			WeightB: 0.3,
			Gender:  "f",
		},
		{
			ID:      "supertonic_blend:deep_calm",
			Name:    "Deep Calm",
			Family:  ModelSupertonic,
			VoiceA:  "supertonic:f1",
			VoiceB:  "supertonic:m2",
			WeightB: 0.7,
			Gender:  "m",
		},
	}
	SetCustomVoiceBlends(blends)

	if fam := VoiceFamily("kokoro_blend:warm_host"); fam != ModelKokoro {
		t.Fatalf("VoiceFamily(kokoro_blend) = %q, want kokoro", fam)
	}
	if fam := VoiceFamily("supertonic_blend:deep_calm"); fam != ModelSupertonic {
		t.Fatalf("VoiceFamily(supertonic_blend) = %q, want supertonic", fam)
	}

	lbl := VoiceDisplayName("kokoro_blend:warm_host")
	if lbl != "Warm Host — Blended Kokoro (kokoro_blend:warm_host)" {
		t.Fatalf("unexpected VoiceDisplayName: %q", lbl)
	}
	if gotID := VoiceIDFromLabel(lbl); gotID != "kokoro_blend:warm_host" {
		t.Fatalf("VoiceIDFromLabel(%q) = %q", lbl, gotID)
	}

	// Enabling both kokoro and kokoro_intl should not duplicate kokoro blends
	ids := VoiceIDsForModels([]string{ModelKokoro, ModelKokoroIntl})
	count := 0
	for _, id := range ids {
		if id == "kokoro_blend:warm_host" {
			count++
		}
		if id == "supertonic_blend:deep_calm" {
			t.Fatalf("did not expect supertonic blend in kokoro-only VoiceIDsForModels")
		}
	}
	if count != 1 {
		t.Fatalf("expected kokoro_blend:warm_host once, got %d", count)
	}

	if nextID := MakeCustomBlendID(ModelKokoro, "Warm Host", blends); nextID != "kokoro_blend:warm_host_2" {
		t.Fatalf("MakeCustomBlendID duplicate = %q, want kokoro_blend:warm_host_2", nextID)
	}

	// Audit specific usages across all config surfaces
	cfg := config.DefaultConfig()
	cfg.TTS.EnabledModels = []string{ModelKokoro, ModelSupertonic}
	cfg.TTS.CustomBlends = blends
	cfg.GlobalChatRules.DefaultVoice = "kokoro_blend:warm_host"
	cfg.Viewers["twitch:alice"] = config.ViewerConfig{Platform: "twitch", UserID: "alice", Voice: "kokoro_blend:warm_host"}
	tw := cfg.Platforms["twitch"]
	tw.Overrides.VoiceOverrideMode = config.OverrideModeCustom
	tw.Overrides.DefaultVoice = "kokoro_blend:warm_host"
	sub := tw.Notifications["sub"]
	sub.Voice = "kokoro_blend:warm_host"
	tw.Notifications["sub"] = sub
	cfg.Platforms["twitch"] = tw
	cfg.VoiceDetection.ResponseVoiceID = "kokoro_blend:warm_host"
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:   "act-1",
			Name: "Greet",
			SubActions: []config.BotSubActionDef{
				{
					ID:   "if-1",
					Kind: "if_else",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "sa-tts", Kind: "speak_tts", VoiceID: "kokoro_blend:warm_host", Speed: 1.1},
					},
				},
			},
		},
	}

	usages := FindSpecificVoiceUsages(cfg, "kokoro_blend:warm_host")
	if len(usages) != 6 {
		t.Fatalf("expected 6 specific usages, got %d: %+v", len(usages), usages)
	}

	reps := make([]VoiceReplacement, len(usages))
	for i, u := range usages {
		if u.Kind == UsageKindGlobal {
			reps[i] = VoiceReplacement{VoiceID: "af_bella", Speed: 1.0}
		} else {
			reps[i] = VoiceReplacement{VoiceID: ""}
		}
	}
	ApplyVoiceUsageReplacements(cfg, usages, reps)

	if cfg.GlobalChatRules.DefaultVoice != "af_bella" {
		t.Fatalf("expected global voice replaced with af_bella, got %q", cfg.GlobalChatRules.DefaultVoice)
	}
	if _, exists := cfg.Viewers["twitch:alice"]; exists {
		t.Fatalf("expected empty viewer entry to be removed")
	}
	if cfg.Platforms["twitch"].Overrides.VoiceOverrideMode != config.OverrideModeGlobal {
		t.Fatalf("expected twitch override reset to global")
	}
	if cfg.Platforms["twitch"].Notifications["sub"].Voice != "" {
		t.Fatalf("expected twitch sub alert voice cleared")
	}
	if cfg.VoiceDetection.ResponseVoiceID != "" {
		t.Fatalf("expected voice detection response voice cleared")
	}
	if got := cfg.Bot.Actions[0].SubActions[0].ThenSubActions[0].VoiceID; got != "" {
		t.Fatalf("expected nested bot speak_tts voice cleared, got %q", got)
	}
	if rem := FindSpecificVoiceUsages(cfg, "kokoro_blend:warm_host"); len(rem) != 0 {
		t.Fatalf("expected 0 remaining usages, got %d", len(rem))
	}
	if !slices.Contains(VoiceIDsForModels([]string{ModelSupertonic}), "supertonic_blend:deep_calm") {
		t.Fatal("expected supertonic_blend:deep_calm in supertonic VoiceIDsForModels")
	}
}
