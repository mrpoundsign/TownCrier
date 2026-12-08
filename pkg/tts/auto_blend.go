package tts

import (
	"fmt"
	"strings"
	"sync"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// AutoBlendSlugPrefix identifies internally generated pre-compiled auto-blended voices
// kept separate from user-authored Voice Blender presets.
const AutoBlendSlugPrefix = "auto_"

var (
	autoBlendsMu    sync.RWMutex
	autoBlendsList  []config.CustomVoiceBlend
	autoBlendsByID  map[string]config.CustomVoiceBlend
	autoBlendsByLbl map[string]config.CustomVoiceBlend
)

// IsAutoBlendVoiceID reports whether voiceID refers to a generated auto-blend voice.
func IsAutoBlendVoiceID(voiceID string) bool {
	clean := extractCleanVoiceToken(voiceID)
	return strings.HasPrefix(clean, KokoroBlendPrefix+AutoBlendSlugPrefix) ||
		strings.HasPrefix(clean, SupertonicBlendPrefix+AutoBlendSlugPrefix)
}

// HasBlendCapableModel reports whether enabledModels includes at least one blend-capable model family
// (Kokoro, Kokoro International, or Supertonic).
func HasBlendCapableModel(enabledModels []string) bool {
	if len(enabledModels) == 0 {
		enabledModels = []string{ModelKokoro}
	}
	for _, m := range enabledModels {
		if CanonicalBlendFamily(m) != "" {
			return true
		}
	}
	return false
}

// SetAutoVoiceBlends updates the global in-memory auto-blend registry used by engine compilation,
// display formatting, and chatter voice hashing (without exposing entries in manual voice pickers).
func SetAutoVoiceBlends(blends []config.CustomVoiceBlend) {
	norm := config.NormalizeCustomVoiceBlends(blends)
	byID := make(map[string]config.CustomVoiceBlend, len(norm))
	byLbl := make(map[string]config.CustomVoiceBlend, len(norm))
	for _, b := range norm {
		id := strings.ToLower(strings.TrimSpace(b.ID))
		byID[id] = b
		byLbl[strings.ToLower(FormatCustomBlendLabel(b))] = b
	}

	autoBlendsMu.Lock()
	autoBlendsList = norm
	autoBlendsByID = byID
	autoBlendsByLbl = byLbl
	autoBlendsMu.Unlock()
}

// AutoVoiceBlends returns a copy of all currently registered auto-blend voices.
func AutoVoiceBlends() []config.CustomVoiceBlend {
	autoBlendsMu.RLock()
	defer autoBlendsMu.RUnlock()
	if len(autoBlendsList) == 0 {
		return nil
	}
	out := make([]config.CustomVoiceBlend, len(autoBlendsList))
	copy(out, autoBlendsList)
	return out
}

// AutoVoiceBlendByID resolves an auto-blend voice by its canonical ID or formatted display label.
func AutoVoiceBlendByID(voiceIDOrLabel string) (config.CustomVoiceBlend, bool) {
	s := strings.TrimSpace(voiceIDOrLabel)
	if s == "" {
		return config.CustomVoiceBlend{}, false
	}
	lower := strings.ToLower(s)

	autoBlendsMu.RLock()
	defer autoBlendsMu.RUnlock()
	if b, ok := autoBlendsByID[lower]; ok {
		return b, true
	}
	if b, ok := autoBlendsByLbl[lower]; ok {
		return b, true
	}
	if extracted := extractCleanVoiceToken(s); extracted != "" {
		if b, ok := autoBlendsByID[extracted]; ok {
			return b, true
		}
	}
	return config.CustomVoiceBlend{}, false
}

// AutoVoiceIDsForModels returns canonical voice IDs for active auto-blends whose parent family
// is included in enabledModels.
func AutoVoiceIDsForModels(enabledModels []string) []string {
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

	autoBlendsMu.RLock()
	defer autoBlendsMu.RUnlock()
	if len(autoBlendsList) == 0 {
		return nil
	}
	out := make([]string, 0, len(autoBlendsList))
	for _, b := range autoBlendsList {
		if enabledFam[CanonicalBlendFamily(b.Family)] {
			out = append(out, b.ID)
		}
	}
	return out
}

// AllEngineBlends returns the combined deduplicated list of manual custom blends and auto-blends
// compiled into TTS engines.
func AllEngineBlends() []config.CustomVoiceBlend {
	custom := CustomVoiceBlends()
	auto := AutoVoiceBlends()
	if len(custom) == 0 && len(auto) == 0 {
		return nil
	}
	out := make([]config.CustomVoiceBlend, 0, len(custom)+len(auto))
	seen := make(map[string]struct{}, len(custom)+len(auto))
	for _, b := range custom {
		k := strings.ToLower(strings.TrimSpace(b.ID))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, b)
	}
	for _, b := range auto {
		k := strings.ToLower(strings.TrimSpace(b.ID))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, b)
	}
	return out
}

// EffectiveAutoBlends computes the active auto-blend definitions for the given settings,
// returning nil whenever unique chatter voice hashing is disabled or count <= 0.
func EffectiveAutoBlends(enabledModels, disabledVoices []string, hashEnabled bool, count int) []config.CustomVoiceBlend {
	if !hashEnabled || count <= 0 {
		return nil
	}
	return GenerateAutoBlends(enabledModels, disabledVoices, count)
}

func canonicalDisabledKey(voiceID string) string {
	id := strings.ToLower(strings.TrimSpace(voiceID))
	id = strings.TrimPrefix(id, "kokoro:")
	return id
}

func baseVoiceGender(voiceID string) string {
	id := strings.ToLower(strings.TrimSpace(voiceID))
	if after, ok := strings.CutPrefix(id, "supertonic:"); ok {
		if strings.HasPrefix(after, "f") {
			return "f"
		}
		if strings.HasPrefix(after, "m") {
			return "m"
		}
		return ""
	}
	id = strings.TrimPrefix(id, "kokoro_intl:")
	id = strings.TrimPrefix(id, "kokoro:")
	if id == "af" {
		return "f"
	}
	if len(id) >= 3 && id[2] == '_' {
		switch id[1] {
		case 'f':
			return "f"
		case 'm':
			return "m"
		}
	}
	return ""
}

func shortVoiceDisplayName(voiceID string) string {
	id := strings.ToLower(strings.TrimSpace(voiceID))
	for _, spec := range AllModelFamilies {
		for _, opt := range spec.Voices {
			if strings.EqualFold(opt.ID, id) {
				if head, _, ok := strings.Cut(opt.Label, " — "); ok {
					return strings.TrimSpace(head)
				}
			}
		}
	}
	return voiceID
}

func isNearCloneKokoroPair(a, b string) bool {
	ca := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(a), "kokoro_intl:"), "kokoro:")
	cb := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(b), "kokoro_intl:"), "kokoro:")
	if ca > cb {
		ca, cb = cb, ca
	}
	switch ca + "+" + cb {
	case "ef_dora+pf_dora", "em_alex+pm_alex", "af_bella+af_heart":
		return true
	default:
		return false
	}
}

type blendCandidatePair struct {
	voiceA    string
	voiceB    string
	weightB   float32
	nearClone bool
}

func enumerateSameGenderBlendPairs(voices []string) []blendCandidatePair {
	n := len(voices)
	if n < 2 {
		return nil
	}
	weights := []float32{0.50, 0.35, 0.65}
	primary := make([]blendCandidatePair, 0, n*(n-1)/2*len(weights))
	secondary := make([]blendCandidatePair, 0, 8)
	seen := make(map[string]struct{}, n*(n-1)/2)

	for _, w := range weights {
		for gap := 1; gap < n; gap++ {
			for start := range n {
				j := (start + gap) % n
				if start == j {
					continue
				}
				a, b := voices[start], voices[j]
				if a > b {
					a, b = b, a
				}
				key := fmt.Sprintf("%s+%s@%.2f", a, b, w)
				if _, ok := seen[key]; ok {
					continue
				}
				seen[key] = struct{}{}
				pair := blendCandidatePair{
					voiceA:    a,
					voiceB:    b,
					weightB:   w,
					nearClone: isNearCloneKokoroPair(a, b),
				}
				if pair.nearClone {
					secondary = append(secondary, pair)
				} else {
					primary = append(primary, pair)
				}
			}
		}
	}
	return append(primary, secondary...)
}

func enumerateNeutralBlendPairs(masc, fem []string) []blendCandidatePair {
	if len(masc) == 0 || len(fem) == 0 {
		return nil
	}
	maxN := max(len(masc), len(fem))
	out := make([]blendCandidatePair, 0, len(masc)*len(fem))
	seen := make(map[string]struct{}, len(masc)*len(fem))

	for gap := range maxN {
		for i := range len(masc) {
			j := (i + gap) % len(fem)
			a, b := masc[i], fem[j]
			key := a + "+" + b
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, blendCandidatePair{
				voiceA:  a,
				voiceB:  b,
				weightB: 0.50,
			})
		}
	}
	return out
}

type familyBasePool struct {
	family    string
	fem       []string
	masc      []string
	femPairs  []blendCandidatePair
	mascPairs []blendCandidatePair
	neutPairs []blendCandidatePair
}

func (p familyBasePool) baseCount() int {
	return len(p.fem) + len(p.masc)
}

func (p familyBasePool) maxBlends() int {
	return len(p.femPairs) + len(p.mascPairs) + len(p.neutPairs)
}

func interleaveVoices(a, b []string) []string {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make([]string, 0, len(a)+len(b))
	maxLen := max(len(a), len(b))
	for i := range maxLen {
		if i < len(a) {
			out = append(out, a[i])
		}
		if i < len(b) {
			out = append(out, b[i])
		}
	}
	return out
}

func collectAutoBlendPools(enabledModels, disabledVoices []string) []familyBasePool {
	if len(enabledModels) == 0 {
		enabledModels = []string{ModelKokoro}
	}
	enabledSet := make(map[string]bool, len(enabledModels))
	for _, m := range enabledModels {
		if clean := strings.ToLower(strings.TrimSpace(m)); clean != "" {
			enabledSet[clean] = true
		}
	}
	disabledSet := make(map[string]bool, len(disabledVoices))
	for _, d := range disabledVoices {
		if k := canonicalDisabledKey(d); k != "" {
			disabledSet[k] = true
		}
	}

	var pools []familyBasePool

	// Kokoro (including Kokoro International when enabled)
	if enabledSet[ModelKokoro] || enabledSet[ModelKokoroIntl] {
		var enFem, enMasc, intlFem, intlMasc []string
		hasHeart := enabledSet[ModelKokoro] && !disabledSet["af_heart"]
		if enabledSet[ModelKokoro] {
			for _, opt := range KokoroVoiceCatalog {
				if disabledSet[canonicalDisabledKey(opt.ID)] {
					continue
				}
				// Skip "af" when "af_heart" is available (both resolve to speaker ID 3 in Kokoro v1.0).
				if opt.ID == "af" && hasHeart {
					continue
				}
				switch baseVoiceGender(opt.ID) {
				case "f":
					enFem = append(enFem, opt.ID)
				case "m":
					enMasc = append(enMasc, opt.ID)
				}
			}
		}
		if enabledSet[ModelKokoroIntl] {
			for _, opt := range KokoroIntlVoiceCatalog {
				if disabledSet[canonicalDisabledKey(opt.ID)] {
					continue
				}
				switch baseVoiceGender(opt.ID) {
				case "f":
					intlFem = append(intlFem, opt.ID)
				case "m":
					intlMasc = append(intlMasc, opt.ID)
				}
			}
		}
		fem := interleaveVoices(enFem, intlFem)
		masc := interleaveVoices(enMasc, intlMasc)
		p := familyBasePool{
			family:    ModelKokoro,
			fem:       fem,
			masc:      masc,
			femPairs:  enumerateSameGenderBlendPairs(fem),
			mascPairs: enumerateSameGenderBlendPairs(masc),
			neutPairs: enumerateNeutralBlendPairs(masc, fem),
		}
		if p.maxBlends() > 0 {
			pools = append(pools, p)
		}
	}

	// Supertonic
	if enabledSet[ModelSupertonic] {
		var fem, masc []string
		for _, opt := range SupertonicVoiceCatalog {
			if disabledSet[canonicalDisabledKey(opt.ID)] {
				continue
			}
			switch baseVoiceGender(opt.ID) {
			case "f":
				fem = append(fem, opt.ID)
			case "m":
				masc = append(masc, opt.ID)
			}
		}
		p := familyBasePool{
			family:    ModelSupertonic,
			fem:       fem,
			masc:      masc,
			femPairs:  enumerateSameGenderBlendPairs(fem),
			mascPairs: enumerateSameGenderBlendPairs(masc),
			neutPairs: enumerateNeutralBlendPairs(masc, fem),
		}
		if p.maxBlends() > 0 {
			pools = append(pools, p)
		}
	}

	return pools
}

func allocateGenderQuotasAcrossFamilies(want int, caps, weights []int) []int {
	quotas := make([]int, len(caps))
	if want <= 0 || len(caps) == 0 {
		return quotas
	}
	if len(caps) == 1 {
		quotas[0] = min(want, caps[0])
		return quotas
	}

	totalWeight := 0
	for i, w := range weights {
		if caps[i] > 0 {
			totalWeight += max(1, w)
		}
	}
	assigned := 0
	for i, c := range caps {
		if c <= 0 {
			continue
		}
		w := max(1, weights[i])
		q := min(want*w/max(1, totalWeight), c)
		quotas[i] = q
		assigned += q
	}
	for assigned > want {
		trimmed := false
		for i := len(caps) - 1; i >= 0 && assigned > want; i-- {
			if quotas[i] > 0 {
				quotas[i]--
				assigned--
				trimmed = true
			}
		}
		if !trimmed {
			break
		}
	}
	for assigned < want {
		added := false
		for i, c := range caps {
			if assigned >= want {
				break
			}
			if quotas[i] < c {
				quotas[i]++
				assigned++
				added = true
			}
		}
		if !added {
			break
		}
	}
	return quotas
}

// GenerateAutoBlends deterministically generates up to count pre-compiled blended voices
// split across Feminine (F×F), Masculine (M×M), and Neutral (50/50 M×F), breaking remainder
// ties Male first then Neutral, across enabled blend-capable model families while respecting DisabledChatterVoices.
func GenerateAutoBlends(enabledModels, disabledVoices []string, count int) []config.CustomVoiceBlend {
	target := config.NormalizeAutoBlendCount(count)
	if target <= 0 {
		return nil
	}

	pools := collectAutoBlendPools(enabledModels, disabledVoices)
	if len(pools) == 0 {
		return nil
	}

	var capFem, capMasc, capNeut int
	femCaps := make([]int, len(pools))
	mascCaps := make([]int, len(pools))
	neutCaps := make([]int, len(pools))
	femWeights := make([]int, len(pools))
	mascWeights := make([]int, len(pools))
	neutWeights := make([]int, len(pools))

	for i, p := range pools {
		femCaps[i] = len(p.femPairs)
		mascCaps[i] = len(p.mascPairs)
		neutCaps[i] = len(p.neutPairs)
		femWeights[i] = len(p.fem)
		mascWeights[i] = len(p.masc)
		neutWeights[i] = p.baseCount()
		capFem += femCaps[i]
		capMasc += mascCaps[i]
		capNeut += neutCaps[i]
	}

	totalMax := capFem + capMasc + capNeut
	if target > totalMax {
		target = totalMax
	}
	if target <= 0 {
		return nil
	}

	// 3-way split across Feminine, Masculine, Neutral; Male then Neutral breaks ties.
	base := target / 3
	rem := target % 3
	wantFem := base
	wantMasc := base
	wantNeut := base
	if rem >= 1 {
		wantMasc++
	}
	if rem >= 2 {
		wantNeut++
	}

	// Clamp to available capacity per gender and redistribute any shortfall (Male -> Neutral -> Female).
	overflow := 0
	if wantFem > capFem {
		overflow += wantFem - capFem
		wantFem = capFem
	}
	if wantMasc > capMasc {
		overflow += wantMasc - capMasc
		wantMasc = capMasc
	}
	if wantNeut > capNeut {
		overflow += wantNeut - capNeut
		wantNeut = capNeut
	}
	for overflow > 0 {
		progressed := false
		if wantMasc < capMasc && overflow > 0 {
			add := min(overflow, capMasc-wantMasc)
			wantMasc += add
			overflow -= add
			progressed = true
		}
		if wantNeut < capNeut && overflow > 0 {
			add := min(overflow, capNeut-wantNeut)
			wantNeut += add
			overflow -= add
			progressed = true
		}
		if wantFem < capFem && overflow > 0 {
			add := min(overflow, capFem-wantFem)
			wantFem += add
			overflow -= add
			progressed = true
		}
		if !progressed {
			break
		}
	}

	femQuotas := allocateGenderQuotasAcrossFamilies(wantFem, femCaps, femWeights)
	mascQuotas := allocateGenderQuotasAcrossFamilies(wantMasc, mascCaps, mascWeights)
	neutQuotas := allocateGenderQuotasAcrossFamilies(wantNeut, neutCaps, neutWeights)

	var out []config.CustomVoiceBlend
	for idx, p := range pools {
		prefix := BlendPrefixForFamily(p.family)
		for i := range femQuotas[idx] {
			pair := p.femPairs[i]
			out = append(out, config.CustomVoiceBlend{
				ID:      fmt.Sprintf("%s%sf_%02d", prefix, AutoBlendSlugPrefix, i+1),
				Name:    fmt.Sprintf("Auto Blend — %s × %s", shortVoiceDisplayName(pair.voiceA), shortVoiceDisplayName(pair.voiceB)),
				Family:  p.family,
				VoiceA:  pair.voiceA,
				VoiceB:  pair.voiceB,
				WeightB: pair.weightB,
				Gender:  "f",
			})
		}
		for i := range mascQuotas[idx] {
			pair := p.mascPairs[i]
			out = append(out, config.CustomVoiceBlend{
				ID:      fmt.Sprintf("%s%sm_%02d", prefix, AutoBlendSlugPrefix, i+1),
				Name:    fmt.Sprintf("Auto Blend — %s × %s", shortVoiceDisplayName(pair.voiceA), shortVoiceDisplayName(pair.voiceB)),
				Family:  p.family,
				VoiceA:  pair.voiceA,
				VoiceB:  pair.voiceB,
				WeightB: pair.weightB,
				Gender:  "m",
			})
		}
		for i := range neutQuotas[idx] {
			pair := p.neutPairs[i]
			out = append(out, config.CustomVoiceBlend{
				ID:      fmt.Sprintf("%s%sn_%02d", prefix, AutoBlendSlugPrefix, i+1),
				Name:    fmt.Sprintf("Auto Blend — %s × %s", shortVoiceDisplayName(pair.voiceA), shortVoiceDisplayName(pair.voiceB)),
				Family:  p.family,
				VoiceA:  pair.voiceA,
				VoiceB:  pair.voiceB,
				WeightB: pair.weightB,
				Gender:  "n",
			})
		}
	}

	return config.NormalizeCustomVoiceBlends(out)
}

// EstimateAutoBlendFootprint estimates the actual generated auto-blend count and incremental
// RAM/disk footprint (in MB) for the active enabledModels and disabledVoices.
func EstimateAutoBlendFootprint(enabledModels, disabledVoices []string, count int) (actualCount int, ramMB float64, diskMB float64) {
	blends := GenerateAutoBlends(enabledModels, disabledVoices, count)
	if len(blends) == 0 {
		return 0, 0, 0
	}
	var kokoroCount, supertonicCount int
	for _, b := range blends {
		switch CanonicalBlendFamily(b.Family) {
		case ModelKokoro:
			kokoroCount++
		case ModelSupertonic:
			supertonicCount++
		}
	}
	actualCount = len(blends)
	ramMB = float64(kokoroCount)*0.50 + float64(supertonicCount)*0.05
	if kokoroCount > 0 {
		diskMB += 26.9 + float64(kokoroCount)*0.50
	}
	if supertonicCount > 0 {
		diskMB += 0.50 + float64(supertonicCount)*0.05
	}
	return actualCount, ramMB, diskMB
}
