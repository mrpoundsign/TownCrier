package tts

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	// KokoroBlendPrefix is the canonical voice ID prefix for custom blended Kokoro voices.
	KokoroBlendPrefix = "kokoro_blend:"
	// SupertonicBlendPrefix is the canonical voice ID prefix for custom blended Supertonic voices.
	SupertonicBlendPrefix = "supertonic_blend:"
	// PreviewBlendSlug is the reserved slug used when synthesizing unsaved live blend previews.
	PreviewBlendSlug = "__preview__"

	blendsManifestFileName     = "blends.manifest.json"
	kokoroBlendedVoicesName    = "voices.blended.bin"
	kokoroBlendedFP32ModelName = "model.blended.onnx"
	kokoroBlendedINT8ModelName = "model.int8.blended.onnx"
	supertonicBlendedVoiceName = "voice.blended.bin"

	kokoroStyleRows   = 510
	kokoroStyleDim    = 256
	kokoroFloatsPerSp = kokoroStyleRows * kokoroStyleDim
	kokoroBytesPerSp  = kokoroFloatsPerSp * 4
	minExternalBytes  = 1024
)

var (
	customBlendsMu    sync.RWMutex
	customBlendsList  []config.CustomVoiceBlend
	customBlendsByID  map[string]config.CustomVoiceBlend
	customBlendsByLbl map[string]config.CustomVoiceBlend
)

// CanonicalBlendFamily maps a model family ID (e.g. "kokoro_intl") to its blend-capable parent family ("kokoro" or "supertonic").
// Returns "" for unsupported families.
func CanonicalBlendFamily(family string) string {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case ModelKokoro, ModelKokoroIntl:
		return ModelKokoro
	case ModelSupertonic:
		return ModelSupertonic
	default:
		return ""
	}
}

// BlendPrefixForFamily returns the canonical voice ID prefix for a blend-capable model family.
func BlendPrefixForFamily(family string) string {
	if CanonicalBlendFamily(family) == ModelSupertonic {
		return SupertonicBlendPrefix
	}
	return KokoroBlendPrefix
}

// IsCustomBlendVoiceID reports whether voiceID refers to a custom blended voice.
func IsCustomBlendVoiceID(voiceID string) bool {
	clean := extractCleanVoiceToken(voiceID)
	return strings.HasPrefix(clean, KokoroBlendPrefix) || strings.HasPrefix(clean, SupertonicBlendPrefix)
}

func extractCleanVoiceToken(labelOrID string) string {
	s := strings.TrimSpace(labelOrID)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if openIdx := strings.LastIndexByte(lower, '('); openIdx != -1 && strings.HasSuffix(lower, ")") {
		extracted := strings.TrimSpace(lower[openIdx+1 : len(lower)-1])
		if extracted != "" {
			return extracted
		}
	}
	return lower
}

// MakeCustomBlendID generates a unique canonical voice ID for a custom blend name in the target family.
func MakeCustomBlendID(family, name string, existing []config.CustomVoiceBlend) string {
	fam := CanonicalBlendFamily(family)
	if fam == "" {
		fam = ModelKokoro
	}
	prefix := BlendPrefixForFamily(fam)
	slug := slugifyBlendName(name)
	if slug == "" || slug == PreviewBlendSlug {
		slug = "custom_voice"
	}

	used := make(map[string]struct{}, len(existing))
	for _, b := range existing {
		used[strings.ToLower(strings.TrimSpace(b.ID))] = struct{}{}
	}
	cand := prefix + slug
	if _, ok := used[cand]; !ok {
		return cand
	}
	for n := 2; ; n++ {
		next := fmt.Sprintf("%s%s_%d", prefix, slug, n)
		if _, ok := used[next]; !ok {
			return next
		}
	}
}

func slugifyBlendName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	lastUnderscore := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}

// MakePreviewBlend normalizes a draft CustomVoiceBlend into a transient preview blend entry.
func MakePreviewBlend(b config.CustomVoiceBlend) (config.CustomVoiceBlend, error) {
	fam := CanonicalBlendFamily(b.Family)
	if fam == "" {
		return config.CustomVoiceBlend{}, fmt.Errorf("voice blending is not supported for model family %q", b.Family)
	}
	voiceA := strings.TrimSpace(b.VoiceA)
	voiceB := strings.TrimSpace(b.VoiceB)
	if voiceA == "" || voiceB == "" {
		return config.CustomVoiceBlend{}, errors.New("both Voice A and Voice B must be selected")
	}
	w := clampBlendWeight(b.WeightB)
	name := strings.TrimSpace(b.Name)
	if name == "" {
		name = "Blend Preview"
	}
	return config.CustomVoiceBlend{
		ID:      BlendPrefixForFamily(fam) + PreviewBlendSlug,
		Name:    name,
		Family:  fam,
		VoiceA:  voiceA,
		VoiceB:  voiceB,
		WeightB: w,
		Gender:  strings.ToLower(strings.TrimSpace(b.Gender)),
		Pitch:   config.ClampPitchSemitones(b.Pitch),
	}, nil
}

func clampBlendWeight(w float32) float32 {
	if math.IsNaN(float64(w)) || math.IsInf(float64(w), 0) {
		return 0.5
	}
	if w < 0 {
		return 0
	}
	if w > 1 {
		return 1
	}
	return w
}

// FormatCustomBlendLabel formats the human-readable UI label for a custom blended voice.
func FormatCustomBlendLabel(b config.CustomVoiceBlend) string {
	famTag := "Blended Kokoro"
	if CanonicalBlendFamily(b.Family) == ModelSupertonic {
		famTag = "Blended Supertonic"
	}
	name := strings.TrimSpace(b.Name)
	if name == "" {
		name = b.ID
	}
	return fmt.Sprintf("%s — %s (%s)", name, famTag, strings.ToLower(strings.TrimSpace(b.ID)))
}

// SetCustomVoiceBlends updates the global in-memory custom voice blend registry used by voice catalogs,
// display formatting, routing, and gender classification.
func SetCustomVoiceBlends(blends []config.CustomVoiceBlend) {
	norm := config.NormalizeCustomVoiceBlends(blends)
	byID := make(map[string]config.CustomVoiceBlend, len(norm))
	byLbl := make(map[string]config.CustomVoiceBlend, len(norm))
	for _, b := range norm {
		id := strings.ToLower(strings.TrimSpace(b.ID))
		byID[id] = b
		byLbl[strings.ToLower(FormatCustomBlendLabel(b))] = b
	}

	customBlendsMu.Lock()
	customBlendsList = norm
	customBlendsByID = byID
	customBlendsByLbl = byLbl
	customBlendsMu.Unlock()
}

// CustomVoiceBlends returns a copy of all currently registered custom voice blends.
func CustomVoiceBlends() []config.CustomVoiceBlend {
	customBlendsMu.RLock()
	defer customBlendsMu.RUnlock()
	if len(customBlendsList) == 0 {
		return nil
	}
	out := make([]config.CustomVoiceBlend, len(customBlendsList))
	copy(out, customBlendsList)
	return out
}

// CustomVoiceBlendByID resolves a custom or auto-generated voice blend by its canonical ID or formatted display label.
func CustomVoiceBlendByID(voiceIDOrLabel string) (config.CustomVoiceBlend, bool) {
	s := strings.TrimSpace(voiceIDOrLabel)
	if s == "" {
		return config.CustomVoiceBlend{}, false
	}
	lower := strings.ToLower(s)

	customBlendsMu.RLock()
	if b, ok := customBlendsByID[lower]; ok {
		customBlendsMu.RUnlock()
		return b, true
	}
	if b, ok := customBlendsByLbl[lower]; ok {
		customBlendsMu.RUnlock()
		return b, true
	}
	if extracted := extractCleanVoiceToken(s); extracted != "" {
		if b, ok := customBlendsByID[extracted]; ok {
			customBlendsMu.RUnlock()
			return b, true
		}
	}
	customBlendsMu.RUnlock()

	return AutoVoiceBlendByID(voiceIDOrLabel)
}

// CustomBlendPitch returns the baked-in pitch offset in semitones for a registered custom voice blend,
// or 0 for standard voices and unpitched blends.
func CustomBlendPitch(voiceIDOrLabel string) float32 {
	if b, ok := CustomVoiceBlendByID(voiceIDOrLabel); ok {
		return config.ClampPitchSemitones(b.Pitch)
	}
	return 0
}

// CustomVoiceOptionsForFamily returns VoiceOptions for registered blends belonging to the given family.
func CustomVoiceOptionsForFamily(family string) []VoiceOption {
	fam := CanonicalBlendFamily(family)
	if fam == "" {
		return nil
	}
	customBlendsMu.RLock()
	defer customBlendsMu.RUnlock()
	var out []VoiceOption
	for _, b := range customBlendsList {
		if CanonicalBlendFamily(b.Family) == fam {
			out = append(out, VoiceOption{
				ID:    b.ID,
				Label: FormatCustomBlendLabel(b),
			})
		}
	}
	return out
}

// CustomVoiceOptionsForModels returns deduplicated VoiceOptions for registered blends whose parent family
// is included in enabledModels.
func CustomVoiceOptionsForModels(enabledModels []string) []VoiceOption {
	if len(enabledModels) == 0 {
		enabledModels = []string{ModelKokoro}
	}
	enabledFam := make(map[string]bool, 2)
	for _, m := range enabledModels {
		if fam := CanonicalBlendFamily(m); fam != "" {
			enabledFam[fam] = true
		}
	}
	if len(enabledFam) == 0 {
		return nil
	}

	customBlendsMu.RLock()
	defer customBlendsMu.RUnlock()
	var out []VoiceOption
	for _, b := range customBlendsList {
		if enabledFam[CanonicalBlendFamily(b.Family)] {
			out = append(out, VoiceOption{
				ID:    b.ID,
				Label: FormatCustomBlendLabel(b),
			})
		}
	}
	return out
}

// SourceFileStamp records file size and modification timestamp for blend cache invalidation.
type SourceFileStamp struct {
	Size            int64 `json:"size"`
	ModTimeUnixNano int64 `json:"mod_time_unix_nano"`
}

// CompiledBlendEntry records one compiled custom blend slot inside a derived voice bank.
type CompiledBlendEntry struct {
	ID      string  `json:"id"`
	VoiceA  string  `json:"voice_a"`
	VoiceB  string  `json:"voice_b"`
	WeightB float32 `json:"weight_b"`
	SID     int     `json:"sid"`
}

// BlendManifest persists the compiled custom blend metadata alongside derived ONNX/voice assets.
type BlendManifest struct {
	Family        string                     `json:"family"`
	BaseSpeakers  int                        `json:"base_speakers"`
	TotalSpeakers int                        `json:"total_speakers"`
	SourceFiles   map[string]SourceFileStamp `json:"source_files"`
	Entries       []CompiledBlendEntry       `json:"entries"`
}

// PreparedBlends holds paths and speaker-ID mappings for a family's compiled blended assets.
type PreparedBlends struct {
	Family               string
	BaseSpeakers         int
	TotalSpeakers        int
	BlendedVoicesPath    string
	BlendedFP32ModelPath string
	BlendedINT8ModelPath string
	SpeakerMap           map[string]int
}

func fileStamp(path string) (SourceFileStamp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return SourceFileStamp{}, err
	}
	return SourceFileStamp{
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}, nil
}

// PrepareFamilyBlends materializes derived blended voice assets (and thin external-data ONNX wrappers for Kokoro)
// inside modelDir for all saved blends matching family plus an optional transient preview blend.
// When no blends apply to family, stale derived artifacts are removed and (nil, nil) is returned.
func PrepareFamilyBlends(
	family string,
	modelDir string,
	blends []config.CustomVoiceBlend,
	preview *config.CustomVoiceBlend,
) (*PreparedBlends, error) {
	fam := CanonicalBlendFamily(family)
	if fam == "" || strings.TrimSpace(modelDir) == "" {
		return nil, nil
	}

	normBlends := config.NormalizeCustomVoiceBlends(blends)
	var active []config.CustomVoiceBlend
	for _, b := range normBlends {
		if CanonicalBlendFamily(b.Family) == fam {
			active = append(active, b)
		}
	}
	if preview != nil && CanonicalBlendFamily(preview.Family) == fam {
		pb, err := MakePreviewBlend(*preview)
		if err != nil {
			return nil, err
		}
		active = append(active, pb)
	}

	if len(active) == 0 {
		cleanupDerivedBlends(fam, modelDir)
		return nil, nil
	}

	switch fam {
	case ModelKokoro:
		return prepareKokoroBlends(modelDir, active)
	case ModelSupertonic:
		return prepareSupertonicBlends(modelDir, active)
	default:
		return nil, nil
	}
}

func cleanupDerivedBlends(family, modelDir string) {
	var files []string
	switch family {
	case ModelKokoro:
		files = []string{
			blendsManifestFileName,
			kokoroBlendedVoicesName,
			kokoroBlendedFP32ModelName,
			kokoroBlendedINT8ModelName,
		}
	case ModelSupertonic:
		files = []string{
			blendsManifestFileName,
			supertonicBlendedVoiceName,
		}
	}
	for _, f := range files {
		_ = os.Remove(filepath.Join(modelDir, f))
	}
}

func prepareKokoroBlends(modelDir string, active []config.CustomVoiceBlend) (*PreparedBlends, error) {
	voicesPath := filepath.Join(modelDir, "voices.bin")
	voicesStamp, err := fileStamp(voicesPath)
	if err != nil {
		return nil, fmt.Errorf("stat kokoro voices.bin: %w", err)
	}
	if voicesStamp.Size == 0 || voicesStamp.Size%kokoroBytesPerSp != 0 {
		return nil, fmt.Errorf("unexpected kokoro voices.bin size %d", voicesStamp.Size)
	}
	baseCount := int(voicesStamp.Size / kokoroBytesPerSp)

	fp32Path := filepath.Join(modelDir, "model.onnx")
	int8Path := filepath.Join(modelDir, "model.int8.onnx")
	hasFP32 := fileExists(fp32Path)
	hasINT8 := fileExists(int8Path)
	if !hasFP32 && !hasINT8 {
		return nil, fmt.Errorf("no kokoro ONNX model found in %s", modelDir)
	}

	stamps := map[string]SourceFileStamp{
		"voices.bin": voicesStamp,
	}
	var metaModelPath string
	if hasFP32 {
		st, sErr := fileStamp(fp32Path)
		if sErr != nil {
			return nil, sErr
		}
		stamps["model.onnx"] = st
		metaModelPath = fp32Path
	}
	if hasINT8 {
		st, sErr := fileStamp(int8Path)
		if sErr != nil {
			return nil, sErr
		}
		stamps["model.int8.onnx"] = st
		if metaModelPath == "" {
			metaModelPath = int8Path
		}
	}

	entries := make([]CompiledBlendEntry, len(active))
	speakerMap := make(map[string]int, len(active))
	for i, b := range active {
		sid := baseCount + i
		entries[i] = CompiledBlendEntry{
			ID:      b.ID,
			VoiceA:  b.VoiceA,
			VoiceB:  b.VoiceB,
			WeightB: b.WeightB,
			SID:     sid,
		}
		speakerMap[strings.ToLower(b.ID)] = sid
	}

	blendedVoicesPath := filepath.Join(modelDir, kokoroBlendedVoicesName)
	var blendedFP32Path, blendedINT8Path string
	var requiredFiles = []string{blendedVoicesPath}
	if hasFP32 {
		blendedFP32Path = filepath.Join(modelDir, kokoroBlendedFP32ModelName)
		requiredFiles = append(requiredFiles, blendedFP32Path)
	}
	if hasINT8 {
		blendedINT8Path = filepath.Join(modelDir, kokoroBlendedINT8ModelName)
		requiredFiles = append(requiredFiles, blendedINT8Path)
	}

	totalSpeakers := baseCount + len(entries)
	manifestPath := filepath.Join(modelDir, blendsManifestFileName)
	if manifestMatches(manifestPath, ModelKokoro, baseCount, totalSpeakers, stamps, entries, requiredFiles) {
		return &PreparedBlends{
			Family:               ModelKokoro,
			BaseSpeakers:         baseCount,
			TotalSpeakers:        totalSpeakers,
			BlendedVoicesPath:    blendedVoicesPath,
			BlendedFP32ModelPath: blendedFP32Path,
			BlendedINT8ModelPath: blendedINT8Path,
			SpeakerMap:           speakerMap,
		}, nil
	}

	modelSpeakers, _ := ReadONNXSpeakerMap(metaModelPath)
	if err := writeBlendedKokoroVoicesFile(voicesPath, blendedVoicesPath, baseCount, entries, modelSpeakers); err != nil {
		return nil, err
	}

	if hasFP32 {
		if err := WriteThinExternalONNX(fp32Path, blendedFP32Path, totalSpeakers); err != nil {
			return nil, fmt.Errorf("write thin FP32 wrapper: %w", err)
		}
	} else {
		_ = os.Remove(filepath.Join(modelDir, kokoroBlendedFP32ModelName))
	}
	if hasINT8 {
		if err := WriteThinExternalONNX(int8Path, blendedINT8Path, totalSpeakers); err != nil {
			return nil, fmt.Errorf("write thin INT8 wrapper: %w", err)
		}
	} else {
		_ = os.Remove(filepath.Join(modelDir, kokoroBlendedINT8ModelName))
	}

	manifest := BlendManifest{
		Family:        ModelKokoro,
		BaseSpeakers:  baseCount,
		TotalSpeakers: totalSpeakers,
		SourceFiles:   stamps,
		Entries:       entries,
	}
	if err := writeBlendManifest(manifestPath, manifest); err != nil {
		return nil, err
	}

	return &PreparedBlends{
		Family:               ModelKokoro,
		BaseSpeakers:         baseCount,
		TotalSpeakers:        totalSpeakers,
		BlendedVoicesPath:    blendedVoicesPath,
		BlendedFP32ModelPath: blendedFP32Path,
		BlendedINT8ModelPath: blendedINT8Path,
		SpeakerMap:           speakerMap,
	}, nil
}

func prepareSupertonicBlends(modelDir string, active []config.CustomVoiceBlend) (*PreparedBlends, error) {
	voicePath := filepath.Join(modelDir, "voice.bin")
	voiceStamp, err := fileStamp(voicePath)
	if err != nil {
		return nil, fmt.Errorf("stat supertonic voice.bin: %w", err)
	}

	srcData, err := os.ReadFile(voicePath) // #nosec G304 -- model path is managed by application configuration
	if err != nil {
		return nil, fmt.Errorf("read supertonic voice.bin: %w", err)
	}
	dims, ttlFloatsPerSp, dpFloatsPerSp, err := parseSupertonicVoiceHeader(srcData)
	if err != nil {
		return nil, err
	}
	baseCount := int(dims[0])

	stamps := map[string]SourceFileStamp{
		"voice.bin": voiceStamp,
	}
	entries := make([]CompiledBlendEntry, len(active))
	speakerMap := make(map[string]int, len(active))
	for i, b := range active {
		sid := baseCount + i
		entries[i] = CompiledBlendEntry{
			ID:      b.ID,
			VoiceA:  b.VoiceA,
			VoiceB:  b.VoiceB,
			WeightB: b.WeightB,
			SID:     sid,
		}
		speakerMap[strings.ToLower(b.ID)] = sid
	}

	totalSpeakers := baseCount + len(entries)
	blendedVoicePath := filepath.Join(modelDir, supertonicBlendedVoiceName)
	manifestPath := filepath.Join(modelDir, blendsManifestFileName)

	if manifestMatches(manifestPath, ModelSupertonic, baseCount, totalSpeakers, stamps, entries, []string{blendedVoicePath}) {
		return &PreparedBlends{
			Family:            ModelSupertonic,
			BaseSpeakers:      baseCount,
			TotalSpeakers:     totalSpeakers,
			BlendedVoicesPath: blendedVoicePath,
			SpeakerMap:        speakerMap,
		}, nil
	}

	if err := writeBlendedSupertonicVoicesData(srcData, dims, ttlFloatsPerSp, dpFloatsPerSp, blendedVoicePath, entries); err != nil {
		return nil, err
	}

	manifest := BlendManifest{
		Family:        ModelSupertonic,
		BaseSpeakers:  baseCount,
		TotalSpeakers: totalSpeakers,
		SourceFiles:   stamps,
		Entries:       entries,
	}
	if err := writeBlendManifest(manifestPath, manifest); err != nil {
		return nil, err
	}

	return &PreparedBlends{
		Family:            ModelSupertonic,
		BaseSpeakers:      baseCount,
		TotalSpeakers:     totalSpeakers,
		BlendedVoicesPath: blendedVoicePath,
		SpeakerMap:        speakerMap,
	}, nil
}

func manifestMatches(
	manifestPath string,
	family string,
	baseSpeakers int,
	totalSpeakers int,
	stamps map[string]SourceFileStamp,
	entries []CompiledBlendEntry,
	requiredFiles []string,
) bool {
	for _, f := range requiredFiles {
		if !fileExists(f) {
			return false
		}
	}
	data, err := os.ReadFile(manifestPath) // #nosec G304 -- manifest path is inside managed model directory
	if err != nil {
		return false
	}
	var m BlendManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return false
	}
	if m.Family != family || m.BaseSpeakers != baseSpeakers || m.TotalSpeakers != totalSpeakers {
		return false
	}
	if len(m.SourceFiles) != len(stamps) || len(m.Entries) != len(entries) {
		return false
	}
	for k, wantStamp := range stamps {
		if gotStamp, ok := m.SourceFiles[k]; !ok || gotStamp != wantStamp {
			return false
		}
	}
	for i, want := range entries {
		got := m.Entries[i]
		if got.ID != want.ID || got.VoiceA != want.VoiceA || got.VoiceB != want.VoiceB || got.SID != want.SID {
			return false
		}
		if math.Abs(float64(got.WeightB-want.WeightB)) > 1e-6 {
			return false
		}
	}
	return true
}

func writeBlendManifest(path string, manifest BlendManifest) error {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, data)
}

func writeBlendedKokoroVoicesFile(
	srcPath string,
	dstPath string,
	baseCount int,
	entries []CompiledBlendEntry,
	modelSpeakers map[string]int,
) error {
	srcData, err := os.ReadFile(srcPath) // #nosec G304 -- model path is managed by application configuration
	if err != nil {
		return err
	}
	if len(srcData) != baseCount*kokoroBytesPerSp {
		return fmt.Errorf("unexpected voices.bin size %d (expected %d)", len(srcData), baseCount*kokoroBytesPerSp)
	}

	out := make([]byte, len(srcData)+len(entries)*kokoroBytesPerSp)
	copy(out, srcData)

	for i, entry := range entries {
		sidA := ResolveKokoroSpeakerID(entry.VoiceA, baseCount, modelSpeakers)
		sidB := ResolveKokoroSpeakerID(entry.VoiceB, baseCount, modelSpeakers)
		if sidA < 0 || sidA >= baseCount || sidB < 0 || sidB >= baseCount {
			return fmt.Errorf("kokoro speaker IDs (%d, %d) out of range [0, %d)", sidA, sidB, baseCount)
		}
		offA := sidA * kokoroBytesPerSp
		offB := sidB * kokoroBytesPerSp
		dstOff := len(srcData) + i*kokoroBytesPerSp
		blendFloat32Slices(srcData[offA:], srcData[offB:], out[dstOff:], kokoroFloatsPerSp, entry.WeightB)
	}

	return atomicWriteFile(dstPath, out)
}

func parseSupertonicVoiceHeader(srcData []byte) ([6]int64, int, int, error) {
	const headerBytes = 6 * 8
	var dims [6]int64
	if len(srcData) < headerBytes {
		return dims, 0, 0, errors.New("supertonic voice.bin too small")
	}
	for i := range 6 {
		dims[i] = int64(binary.LittleEndian.Uint64(srcData[i*8:]))
	}
	if dims[0] <= 0 || dims[0] != dims[3] || dims[1] <= 0 || dims[2] <= 0 || dims[4] <= 0 || dims[5] <= 0 {
		return dims, 0, 0, fmt.Errorf("invalid supertonic voice.bin header dims: %v", dims)
	}
	baseCount := int(dims[0])
	ttlFloatsPerSp := int(dims[1] * dims[2])
	dpFloatsPerSp := int(dims[4] * dims[5])
	expected := headerBytes + baseCount*(ttlFloatsPerSp+dpFloatsPerSp)*4
	if len(srcData) != expected {
		return dims, 0, 0, fmt.Errorf("unexpected supertonic voice.bin size %d (expected %d)", len(srcData), expected)
	}
	return dims, ttlFloatsPerSp, dpFloatsPerSp, nil
}

func writeBlendedSupertonicVoicesData(
	srcData []byte,
	dims [6]int64,
	ttlFloatsPerSp int,
	dpFloatsPerSp int,
	dstPath string,
	entries []CompiledBlendEntry,
) error {
	const headerBytes = 6 * 8
	baseCount := int(dims[0])
	totalCount := baseCount + len(entries)

	ttlBytesPerSp := ttlFloatsPerSp * 4
	dpBytesPerSp := dpFloatsPerSp * 4
	totalTTLSrc := baseCount * ttlBytesPerSp
	totalDPSrc := baseCount * dpBytesPerSp

	ttlStart := headerBytes
	dpStart := headerBytes + totalTTLSrc

	newDims := dims
	newDims[0] = int64(totalCount)
	newDims[3] = int64(totalCount)

	out := make([]byte, headerBytes+totalCount*(ttlBytesPerSp+dpBytesPerSp))
	for i := range 6 {
		binary.LittleEndian.PutUint64(out[i*8:], uint64(newDims[i]))
	}

	outTTLStart := headerBytes
	copy(out[outTTLStart:], srcData[ttlStart:ttlStart+totalTTLSrc])

	outDPStart := outTTLStart + totalCount*ttlBytesPerSp
	copy(out[outDPStart:], srcData[dpStart:dpStart+totalDPSrc])

	for i, entry := range entries {
		sidA := ResolveFamilySpeakerID(ModelSupertonic, entry.VoiceA, baseCount)
		sidB := ResolveFamilySpeakerID(ModelSupertonic, entry.VoiceB, baseCount)
		if sidA < 0 || sidA >= baseCount || sidB < 0 || sidB >= baseCount {
			return fmt.Errorf("supertonic speaker IDs (%d, %d) out of range [0, %d)", sidA, sidB, baseCount)
		}
		blendFloat32Slices(
			srcData[ttlStart+sidA*ttlBytesPerSp:],
			srcData[ttlStart+sidB*ttlBytesPerSp:],
			out[outTTLStart+totalTTLSrc+i*ttlBytesPerSp:],
			ttlFloatsPerSp,
			entry.WeightB,
		)
		blendFloat32Slices(
			srcData[dpStart+sidA*dpBytesPerSp:],
			srcData[dpStart+sidB*dpBytesPerSp:],
			out[outDPStart+totalDPSrc+i*dpBytesPerSp:],
			dpFloatsPerSp,
			entry.WeightB,
		)
	}

	return atomicWriteFile(dstPath, out)
}

func blendFloat32Slices(aBytes, bBytes, dstBytes []byte, count int, weightB float32) {
	weightB = clampBlendWeight(weightB)
	weightA := 1.0 - weightB
	for i := range count {
		a := math.Float32frombits(binary.LittleEndian.Uint32(aBytes[i*4:]))
		b := math.Float32frombits(binary.LittleEndian.Uint32(bBytes[i*4:]))
		binary.LittleEndian.PutUint32(dstBytes[i*4:], math.Float32bits(weightA*a+weightB*b))
	}
}

func atomicWriteFile(dstPath string, data []byte) error {
	dir := filepath.Dir(dstPath)
	tmpFile, err := os.CreateTemp(dir, filepath.Base(dstPath)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// WriteThinExternalONNX streams srcPath and writes a lightweight ONNX ModelProto wrapper to dstPath
// with metadata_props["n_speakers"] updated to newNumSpeakers and large graph initializers referenced via
// ONNX EXTERNAL data offsets into filepath.Base(srcPath) instead of duplicating model weights on disk.
func WriteThinExternalONNX(srcPath, dstPath string, newNumSpeakers int) error {
	if newNumSpeakers <= 0 {
		return fmt.Errorf("invalid n_speakers %d", newNumSpeakers)
	}
	inFile, err := os.Open(srcPath) // #nosec G304 -- model path is managed by application configuration
	if err != nil {
		return err
	}
	defer func() { _ = inFile.Close() }()

	stat, err := inFile.Stat()
	if err != nil {
		return err
	}
	totalSize := stat.Size()
	srcBase := filepath.Base(srcPath)

	tmpFile, err := os.CreateTemp(filepath.Dir(dstPath), filepath.Base(dstPath)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriterSize(tmpFile, 256*1024)
	var (
		sawNumSpeakers bool
		varintScratch  [binary.MaxVarintLen64]byte
	)

	writeVarint := func(w io.Writer, v uint64) error {
		n := binary.PutUvarint(varintScratch[:], v)
		_, wErr := w.Write(varintScratch[:n])
		return wErr
	}

	pos := int64(0)
	for pos < totalSize {
		fieldStart := pos
		tag, tagBytes, err := readVarintAt(inFile, pos)
		if err != nil {
			return fmt.Errorf("read ONNX tag at %d: %w", pos, err)
		}
		pos += int64(tagBytes)
		fieldNum := tag >> 3
		wireType := tag & 0x7

		switch wireType {
		case 0:
			_, valBytes, err := readVarintAt(inFile, pos)
			if err != nil {
				return fmt.Errorf("read ONNX varint at %d: %w", pos, err)
			}
			pos += int64(valBytes)
			if err := copyONNXRange(bw, inFile, fieldStart, pos-fieldStart); err != nil {
				return err
			}
		case 1:
			pos += 8
			if err := copyONNXRange(bw, inFile, fieldStart, pos-fieldStart); err != nil {
				return err
			}
		case 5:
			pos += 4
			if err := copyONNXRange(bw, inFile, fieldStart, pos-fieldStart); err != nil {
				return err
			}
		case 2:
			length, lenBytes, err := readVarintAt(inFile, pos)
			if err != nil {
				return fmt.Errorf("read ONNX length at %d: %w", pos, err)
			}
			pos += int64(lenBytes)
			payloadStart := pos
			payloadLen := int64(length)
			pos += payloadLen
			if pos > totalSize {
				return fmt.Errorf("ONNX field %d exceeds EOF", fieldNum)
			}

			switch fieldNum {
			case 7: // GraphProto
				graphBytes, gErr := rebuildONNXGraphExternal(inFile, payloadStart, payloadLen, srcBase)
				if gErr != nil {
					return fmt.Errorf("rebuild ONNX graph: %w", gErr)
				}
				if err := writeVarint(bw, tag); err != nil {
					return err
				}
				if err := writeVarint(bw, uint64(len(graphBytes))); err != nil {
					return err
				}
				if _, err := bw.Write(graphBytes); err != nil {
					return err
				}
			case 14: // metadata_props StringStringEntryProto
				entryBuf := make([]byte, payloadLen)
				if _, err := readFullAt(inFile, payloadStart, entryBuf); err != nil {
					return err
				}
				k, _, err := parseONNXStringEntry(entryBuf)
				if err != nil {
					return err
				}
				if k == "n_speakers" {
					sawNumSpeakers = true
					patched := encodeONNXStringEntry("n_speakers", strconv.Itoa(newNumSpeakers))
					if err := writeVarint(bw, tag); err != nil {
						return err
					}
					if err := writeVarint(bw, uint64(len(patched))); err != nil {
						return err
					}
					if _, err := bw.Write(patched); err != nil {
						return err
					}
				} else if err := copyONNXRange(bw, inFile, fieldStart, pos-fieldStart); err != nil {
					return err
				}
			default:
				if err := copyONNXRange(bw, inFile, fieldStart, pos-fieldStart); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("unsupported ONNX wire type %d at %d", wireType, fieldStart)
		}
	}

	if !sawNumSpeakers {
		return errors.New("source ONNX ModelProto missing metadata_props['n_speakers']")
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

func rebuildONNXGraphExternal(r io.ReadSeeker, start, length int64, srcBase string) ([]byte, error) {
	end := start + length
	var out []byte
	var tmp [binary.MaxVarintLen64]byte

	appendVarint := func(v uint64) {
		n := binary.PutUvarint(tmp[:], v)
		out = append(out, tmp[:n]...)
	}

	pos := start
	for pos < end {
		fieldStart := pos
		tag, tagBytes, err := readVarintAt(r, pos)
		if err != nil {
			return nil, err
		}
		pos += int64(tagBytes)
		fieldNum := tag >> 3
		wireType := tag & 0x7

		switch wireType {
		case 0:
			_, vb, err := readVarintAt(r, pos)
			if err != nil {
				return nil, err
			}
			pos += int64(vb)
			out, err = appendONNXRange(out, r, fieldStart, pos-fieldStart)
			if err != nil {
				return nil, err
			}
		case 1:
			pos += 8
			out, err = appendONNXRange(out, r, fieldStart, pos-fieldStart)
			if err != nil {
				return nil, err
			}
		case 5:
			pos += 4
			out, err = appendONNXRange(out, r, fieldStart, pos-fieldStart)
			if err != nil {
				return nil, err
			}
		case 2:
			flen, lb, err := readVarintAt(r, pos)
			if err != nil {
				return nil, err
			}
			pos += int64(lb)
			payloadStart := pos
			payloadLen := int64(flen)
			pos += payloadLen
			if pos > end {
				return nil, errors.New("ONNX GraphProto field exceeds boundary")
			}

			if fieldNum == 5 { // initializer TensorProto
				newTensor, externalized, tErr := externalizeONNXTensor(r, payloadStart, payloadLen, srcBase)
				if tErr != nil {
					return nil, tErr
				}
				if externalized {
					appendVarint(tag)
					appendVarint(uint64(len(newTensor)))
					out = append(out, newTensor...)
					continue
				}
			}

			out, err = appendONNXRange(out, r, fieldStart, pos-fieldStart)
			if err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("invalid ONNX GraphProto wire type %d", wireType)
		}
	}

	return out, nil
}

func externalizeONNXTensor(r io.ReadSeeker, start, length int64, srcBase string) ([]byte, bool, error) {
	end := start + length
	var (
		hasRaw    bool
		rawOffset int64
		rawLen    int64
	)

	type keptSlice struct {
		offset int64
		size   int64
	}
	var kept []keptSlice

	pos := start
	for pos < end {
		fieldStart := pos
		tag, tagBytes, err := readVarintAt(r, pos)
		if err != nil {
			return nil, false, err
		}
		pos += int64(tagBytes)
		fieldNum := tag >> 3
		wireType := tag & 0x7

		switch wireType {
		case 0:
			_, vb, err := readVarintAt(r, pos)
			if err != nil {
				return nil, false, err
			}
			pos += int64(vb)
		case 1:
			pos += 8
		case 5:
			pos += 4
		case 2:
			flen, lb, err := readVarintAt(r, pos)
			if err != nil {
				return nil, false, err
			}
			pos += int64(lb)
			payloadStart := pos
			payloadLen := int64(flen)
			pos += payloadLen
			if pos > end {
				return nil, false, errors.New("ONNX TensorProto field exceeds boundary")
			}
			if fieldNum == 9 && payloadLen >= minExternalBytes {
				hasRaw = true
				rawOffset = payloadStart
				rawLen = payloadLen
				continue
			}
		default:
			return nil, false, fmt.Errorf("invalid ONNX TensorProto wire type %d", wireType)
		}

		if fieldNum == 13 || fieldNum == 14 {
			continue
		}
		kept = append(kept, keptSlice{offset: fieldStart, size: pos - fieldStart})
	}

	if !hasRaw {
		return nil, false, nil
	}

	var out []byte
	var err error
	for _, ks := range kept {
		out, err = appendONNXRange(out, r, ks.offset, ks.size)
		if err != nil {
			return nil, false, err
		}
	}

	var tmp [binary.MaxVarintLen64]byte
	appendVarint := func(v uint64) {
		n := binary.PutUvarint(tmp[:], v)
		out = append(out, tmp[:n]...)
	}

	// Field 14: data_location = 1 (EXTERNAL)
	appendVarint(14 << 3)
	appendVarint(1)

	// Field 13: external_data StringStringEntryProto entries
	for _, kv := range [][2]string{
		{"location", srcBase},
		{"offset", strconv.FormatInt(rawOffset, 10)},
		{"length", strconv.FormatInt(rawLen, 10)},
	} {
		entry := encodeONNXStringEntry(kv[0], kv[1])
		appendVarint((13 << 3) | 2)
		appendVarint(uint64(len(entry)))
		out = append(out, entry...)
	}

	return out, true, nil
}

func readVarintAt(r io.ReadSeeker, offset int64) (uint64, int, error) {
	if _, err := r.Seek(offset, io.SeekStart); err != nil {
		return 0, 0, err
	}
	var buf [binary.MaxVarintLen64]byte
	n, err := r.Read(buf[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, 0, err
	}
	if n == 0 {
		return 0, 0, io.EOF
	}
	val, vn := binary.Uvarint(buf[:n])
	if vn <= 0 {
		return 0, 0, errors.New("invalid ONNX varint")
	}
	return val, vn, nil
}

func readFullAt(r io.ReadSeeker, offset int64, dst []byte) (int, error) {
	if _, err := r.Seek(offset, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(r, dst)
}

func copyONNXRange(w io.Writer, r io.ReadSeeker, offset, size int64) error {
	if size == 0 {
		return nil
	}
	if _, err := r.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	_, err := io.CopyN(w, r, size)
	return err
}

func appendONNXRange(dst []byte, r io.ReadSeeker, offset, size int64) ([]byte, error) {
	if size == 0 {
		return dst, nil
	}
	oldLen := len(dst)
	dst = append(dst, make([]byte, size)...)
	if _, err := readFullAt(r, offset, dst[oldLen:]); err != nil {
		return nil, err
	}
	return dst, nil
}

func encodeONNXStringEntry(k, v string) []byte {
	var out []byte
	var tmp [binary.MaxVarintLen64]byte
	appendField := func(fn uint64, s string) {
		n := binary.PutUvarint(tmp[:], (fn<<3)|2)
		out = append(out, tmp[:n]...)
		n = binary.PutUvarint(tmp[:], uint64(len(s)))
		out = append(out, tmp[:n]...)
		out = append(out, s...)
	}
	appendField(1, k)
	appendField(2, v)
	return out
}
