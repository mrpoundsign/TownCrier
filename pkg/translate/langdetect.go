package translate

import (
	"bufio"
	"compress/gzip"
	"embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

//go:embed models/*.bin.gz
var embeddedLangModels embed.FS

// LangConfidence holds a detected ISO-639-1 language code and its normalized confidence [0, 1].
type LangConfidence struct {
	ISO        string
	Confidence float64
}

type langID uint8

const (
	langUnknown langID = iota
	// 19 Latin languages
	langEN
	langES
	langFR
	langDE
	langIT
	langPT
	langNL
	langPL
	langTR
	langVI
	langIDN
	langSV
	langDA
	langNB
	langFI
	langCS
	langRO
	langHU
	langTL
	// 2 Cyrillic languages
	langRU
	langUK
	// 2 Han/Japanese languages (unigrams only)
	langJA
	langZH
	// 6 rule-only non-Latin languages
	langKO
	langHI
	langAR
	langTH
	langEL
	langHE
	langCount
)

type langMeta struct {
	id         langID
	iso        string
	hasModels  bool
	uniqueRunes string
}

var supportedLangs = [langCount]langMeta{
	langEN:  {id: langEN, iso: "en", hasModels: true},
	langES:  {id: langES, iso: "es", hasModels: true, uniqueRunes: "¿¡"},
	langFR:  {id: langFR, iso: "fr", hasModels: true},
	langDE:  {id: langDE, iso: "de", hasModels: true, uniqueRunes: "ß"},
	langIT:  {id: langIT, iso: "it", hasModels: true},
	langPT:  {id: langPT, iso: "pt", hasModels: true},
	langNL:  {id: langNL, iso: "nl", hasModels: true},
	langPL:  {id: langPL, iso: "pl", hasModels: true, uniqueRunes: "łńśź"},
	langTR:  {id: langTR, iso: "tr", hasModels: true},
	langVI:  {id: langVI, iso: "vi", hasModels: true, uniqueRunes: "ằầẳẩẵẫắấạặậềẻểẽễếệỉĩịơồờỏổởỗỡốớộợưừủửũữứụựỳỷỹỵ"},
	langIDN: {id: langIDN, iso: "id", hasModels: true},
	langSV:  {id: langSV, iso: "sv", hasModels: true},
	langDA:  {id: langDA, iso: "da", hasModels: true},
	langNB:  {id: langNB, iso: "nb", hasModels: true},
	langFI:  {id: langFI, iso: "fi", hasModels: true},
	langCS:  {id: langCS, iso: "cs", hasModels: true, uniqueRunes: "ěřů"},
	langRO:  {id: langRO, iso: "ro", hasModels: true, uniqueRunes: "ț"},
	langHU:  {id: langHU, iso: "hu", hasModels: true, uniqueRunes: "őű"},
	langTL:  {id: langTL, iso: "tl", hasModels: true},
	langRU:  {id: langRU, iso: "ru", hasModels: true},
	langUK:  {id: langUK, iso: "uk", hasModels: true, uniqueRunes: "ґєї"},
	langJA:  {id: langJA, iso: "ja", hasModels: true},
	langZH:  {id: langZH, iso: "zh", hasModels: true},
	langKO:  {id: langKO, iso: "ko", hasModels: false},
	langHI:  {id: langHI, iso: "hi", hasModels: false},
	langAR:  {id: langAR, iso: "ar", hasModels: false},
	langTH:  {id: langTH, iso: "th", hasModels: false},
	langEL:  {id: langEL, iso: "el", hasModels: false},
	langHE:  {id: langHE, iso: "he", hasModels: false},
}

var latinLangs = []langID{
	langEN, langES, langFR, langDE, langIT, langPT, langNL, langPL, langTR, langVI,
	langIDN, langSV, langDA, langNB, langFI, langCS, langRO, langHU, langTL,
}

var cyrillicLangs = []langID{langRU, langUK}
var hanLangs = []langID{langZH, langJA}

var uniqueCharLangs = []langID{
	langCS, langDE, langHU, langPL, langRO, langES, langUK, langVI,
}

type charLangRule struct {
	runes string
	langs []langID
}

// charsToLangRules mirrors lingua-go's charsToLanguagesMapping filtered to TownCrier's 29 languages.
// Runes are lowercased because words are lowercased prior to rule filtering.
// For Turkish "İıĞğ", plain ASCII 'i' is omitted because strings.ToLower("İ") produces "i\u0307".
var charsToLangRules = []charLangRule{
	{"ã", []langID{langPT, langVI}},
	{"ąę", []langID{langPL}},
	{"ż", []langID{langPL, langRO}},
	{"î", []langID{langFR, langRO}},
	{"ñ", []langID{langES}},
	{"ňť", []langID{langCS}},
	{"ă", []langID{langRO, langVI}},
	{"ığ", []langID{langTR}},
	{"ẹọ", []langID{langVI}},
	{"ðþ", []langID{langTR}},
	{"û", []langID{langFR, langHU}},
	{"ş", []langID{langRO, langTR}},
	{"ď", []langID{langCS, langRO}},
	{"ć", []langID{langPL}},
	{"đ", []langID{langVI}},
	{"і", []langID{langUK}},
	{"ì", []langID{langIT, langVI}},
	{"ø", []langID{langNB, langDA}},
	{"ë", []langID{langNL, langFR}},
	{"èù", []langID{langFR, langIT, langVI}},
	{"ê", []langID{langFR, langPT, langVI}},
	{"õ", []langID{langHU, langPT, langVI}},
	{"ô", []langID{langFR, langPT, langVI}},
	{"ёыэ", []langID{langRU}},
	{"щъ", []langID{langRU}},
	{"ò", []langID{langIT, langVI}},
	{"æ", []langID{langNB, langDA}},
	{"å", []langID{langNB, langDA, langSV}},
	{"ý", []langID{langCS, langTR, langVI}},
	{"ä", []langID{langFI, langDE, langSV}},
	{"à", []langID{langFR, langIT, langPT, langVI}},
	{"â", []langID{langFR, langPT, langRO, langTR, langVI}},
	{"ü", []langID{langDE, langHU, langES, langTR}},
	{"čšž", []langID{langCS}},
	{"ç", []langID{langFR, langPT, langTR}},
	{"ö", []langID{langFI, langDE, langHU, langSV, langTR}},
	{"ó", []langID{langHU, langPL, langPT, langES, langVI}},
	{"áíú", []langID{langCS, langHU, langPT, langES, langVI}},
	{"é", []langID{langCS, langFR, langHU, langIT, langPT, langES, langVI}},
}

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211
)

func hashNgramBytes64(b []byte) uint64 {
	h := fnvOffset64
	for _, c := range b {
		h ^= uint64(c)
		h *= fnvPrime64
	}
	return h
}

func hashNgramString64(s string) uint64 {
	h := fnvOffset64
	for i := range len(s) {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	return h
}

// compactNgramTable stores a language's n-gram log-probabilities in pointer-free
// Structure-of-Arrays (SoA) parallel slices: 10 bytes per entry, zero GC pointers.
type compactNgramTable struct {
	hashes  []uint64  // sorted ascending
	vals    []uint16  // parallel to hashes: palette index when palette != nil, else quantized logProb
	palette []float32 // exact float32 log-probs when numGroups <= 65535
	minLog  float32   // used only when palette == nil
	stepLog float32   // used only when palette == nil
}

func (t *compactNgramTable) lookupHash(h uint64) (float64, bool) {
	if t == nil || len(t.hashes) == 0 {
		return 0, false
	}
	lo, hi := 0, len(t.hashes)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if t.hashes[mid] < h {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo >= len(t.hashes) || t.hashes[lo] != h {
		return 0, false
	}
	v := t.vals[lo]
	if t.palette != nil {
		return float64(t.palette[v]), true
	}
	return float64(t.minLog + float32(v)*t.stepLog), true
}

func (t *compactNgramTable) lookupString(key string) (float64, bool) {
	return t.lookupHash(hashNgramString64(key))
}

type modelSlot struct {
	once  sync.Once
	table *compactNgramTable
}

var modelSlots [langCount][6]modelSlot

func getNgramTable(lang langID, n int) *compactNgramTable {
	if lang <= langUnknown || lang >= langCount || n < 1 || n > 5 {
		return nil
	}
	if !supportedLangs[lang].hasModels {
		return nil
	}
	slot := &modelSlots[lang][n]
	slot.once.Do(func() {
		tbl, err := loadCompactModel(supportedLangs[lang].iso, n)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				log.Printf("translate: failed to load compact language model %s_%d: %v", supportedLangs[lang].iso, n, err)
			}
			return
		}
		slot.table = tbl
	})
	return slot.table
}

type rawGroupMeta struct {
	logProb float32
	start   uint32
	count   uint32
}

func loadCompactModel(iso string, n int) (*compactNgramTable, error) {
	path := fmt.Sprintf("models/%s_%d.bin.gz", iso, n)
	f, err := embeddedLangModels.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer func() { _ = gz.Close() }()

	br := bufio.NewReaderSize(gz, 64*1024)
	return decodeCompactModelReader(br, path)
}

func decodeCompactModelReader(r io.Reader, name string) (*compactNgramTable, error) {
	br, ok := r.(*bufio.Reader)
	if !ok {
		br = bufio.NewReader(r)
	}

	var hdr [12]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return nil, err
	}
	if string(hdr[0:4]) != "TCM1" {
		return nil, fmt.Errorf("invalid TCM1 magic in %s", name)
	}
	totalNgrams := binary.LittleEndian.Uint32(hdr[4:8])
	numGroups := binary.LittleEndian.Uint32(hdr[8:12])
	if totalNgrams == 0 {
		return nil, nil
	}

	hashes := make([]uint64, totalNgrams)
	vals := make([]uint16, totalNgrams)

	usePalette := numGroups <= 65535
	var palette []float32
	var groups []rawGroupMeta
	if usePalette {
		palette = make([]float32, numGroups)
	} else {
		groups = make([]rawGroupMeta, numGroups)
	}

	var grpHdr [8]byte
	var ngBuf [256]byte
	var cursor uint32
	minLog := float32(math.Inf(1))
	maxLog := float32(math.Inf(-1))

	for g := range numGroups {
		if _, err := io.ReadFull(br, grpHdr[:]); err != nil {
			return nil, err
		}
		lp := math.Float32frombits(binary.LittleEndian.Uint32(grpHdr[0:4]))
		cnt := binary.LittleEndian.Uint32(grpHdr[4:8])
		if uint64(cursor)+uint64(cnt) > uint64(totalNgrams) {
			return nil, fmt.Errorf("invalid TCM1 group count in %s: %d+%d > %d", name, cursor, cnt, totalNgrams)
		}
		if usePalette {
			palette[g] = lp
		} else {
			groups[g] = rawGroupMeta{logProb: lp, start: cursor, count: cnt}
			if lp < minLog {
				minLog = lp
			}
			if lp > maxLog {
				maxLog = lp
			}
		}
		gv := uint16(g)
		for range cnt {
			lb, err := br.ReadByte()
			if err != nil {
				return nil, err
			}
			l := int(lb)
			if _, err := io.ReadFull(br, ngBuf[:l]); err != nil {
				return nil, err
			}
			hashes[cursor] = hashNgramBytes64(ngBuf[:l])
			if usePalette {
				vals[cursor] = gv
			}
			cursor++
		}
	}
	if cursor != totalNgrams {
		return nil, fmt.Errorf("invalid TCM1 entry count in %s: got %d, want %d", name, cursor, totalNgrams)
	}

	tbl := &compactNgramTable{
		hashes: hashes,
		vals:   vals,
	}
	if usePalette {
		tbl.palette = palette
	} else {
		span := maxLog - minLog
		step := float32(0)
		if span > 0 {
			step = span / 65535.0
		}
		tbl.minLog = minLog
		tbl.stepLog = step
		for _, gm := range groups {
			var q uint16
			if span > 0 {
				qv := math.Round(float64((gm.logProb - minLog) / step))
				if qv < 0 {
					qv = 0
				} else if qv > 65535 {
					qv = 65535
				}
				q = uint16(qv)
			}
			end := gm.start + gm.count
			for i := gm.start; i < end; i++ {
				vals[i] = q
			}
		}
	}

	sortParallelHashesVals(tbl.hashes, tbl.vals)
	return tbl, nil
}

// sortParallelHashesVals sorts parallel slices (hashes, vals) ascending by hashes
// in place with zero heap allocations (introsort-style quicksort + insertion sort + heapsort fallback).
func sortParallelHashesVals(hashes []uint64, vals []uint16) {
	if len(hashes) <= 1 {
		return
	}
	maxDepth := 0
	for n := len(hashes); n > 0; n >>= 1 {
		maxDepth++
	}
	introSortKV(hashes, vals, 0, len(hashes), maxDepth*2)
}

func introSortKV(h []uint64, v []uint16, lo, hi, depth int) {
	for hi-lo > 16 {
		if depth == 0 {
			heapSortKV(h, v, lo, hi)
			return
		}
		depth--
		mid := lo + (hi-lo)/2
		// Median-of-three pivot
		if h[mid] < h[lo] {
			h[lo], h[mid] = h[mid], h[lo]
			v[lo], v[mid] = v[mid], v[lo]
		}
		if h[hi-1] < h[lo] {
			h[lo], h[hi-1] = h[hi-1], h[lo]
			v[lo], v[hi-1] = v[hi-1], v[lo]
		}
		if h[mid] < h[hi-1] {
			h[mid], h[hi-1] = h[hi-1], h[mid]
			v[mid], v[hi-1] = v[hi-1], v[mid]
		}
		pivot := h[hi-1]
		i := lo
		for j := lo; j < hi-1; j++ {
			if h[j] < pivot {
				h[i], h[j] = h[j], h[i]
				v[i], v[j] = v[j], v[i]
				i++
			}
		}
		h[i], h[hi-1] = h[hi-1], h[i]
		v[i], v[hi-1] = v[hi-1], v[i]
		// Recurse on smaller partition to bound stack depth to O(log n)
		if i-lo < hi-(i+1) {
			introSortKV(h, v, lo, i, depth)
			lo = i + 1
		} else {
			introSortKV(h, v, i+1, hi, depth)
			hi = i
		}
	}
	for i := lo + 1; i < hi; i++ {
		hk := h[i]
		vk := v[i]
		j := i - 1
		for j >= lo && h[j] > hk {
			h[j+1] = h[j]
			v[j+1] = v[j]
			j--
		}
		h[j+1] = hk
		v[j+1] = vk
	}
}

func heapSortKV(h []uint64, v []uint16, lo, hi int) {
	n := hi - lo
	for i := (n - 1) / 2; i >= 0; i-- {
		siftDownKV(h, v, lo, i, n)
	}
	for i := n - 1; i > 0; i-- {
		h[lo], h[lo+i] = h[lo+i], h[lo]
		v[lo], v[lo+i] = v[lo+i], v[lo]
		siftDownKV(h, v, lo, 0, i)
	}
}

func siftDownKV(h []uint64, v []uint16, base, root, n int) {
	for {
		child := 2*root + 1
		if child >= n {
			return
		}
		if child+1 < n && h[base+child] < h[base+child+1] {
			child++
		}
		if h[base+root] >= h[base+child] {
			return
		}
		h[base+root], h[base+child] = h[base+child], h[base+root]
		v[base+root], v[base+child] = v[base+child], v[base+root]
		root = child
	}
}

type scriptKind uint8

const (
	scriptNone scriptKind = iota
	scriptArabic
	scriptCyrillic
	scriptDevanagari
	scriptGreek
	scriptHan
	scriptHangul
	scriptHebrew
	scriptHiragana
	scriptKatakana
	scriptLatin
	scriptThai
	scriptCount
)

func classifyRuneScript(r rune) scriptKind {
	switch {
	case unicode.Is(unicode.Latin, r):
		return scriptLatin
	case unicode.Is(unicode.Cyrillic, r):
		return scriptCyrillic
	case unicode.Is(unicode.Han, r):
		return scriptHan
	case unicode.Is(unicode.Hiragana, r):
		return scriptHiragana
	case unicode.Is(unicode.Katakana, r):
		return scriptKatakana
	case unicode.Is(unicode.Hangul, r):
		return scriptHangul
	case unicode.Is(unicode.Arabic, r):
		return scriptArabic
	case unicode.Is(unicode.Devanagari, r):
		return scriptDevanagari
	case unicode.Is(unicode.Thai, r):
		return scriptThai
	case unicode.Is(unicode.Greek, r):
		return scriptGreek
	case unicode.Is(unicode.Hebrew, r):
		return scriptHebrew
	default:
		return scriptNone
	}
}

// splitDetectorWords mirrors lingua-go's regex `\p{Han}|\p{Hangul}|\p{Hiragana}|\p{Katakana}|\p{L}+`
// on strings.ToLower(text).
func splitDetectorWords(text string) []string {
	lower := strings.ToLower(text)
	var words []string
	start := -1
	for i, r := range lower {
		isCJK := unicode.Is(unicode.Han, r) ||
			unicode.Is(unicode.Hangul, r) ||
			unicode.Is(unicode.Hiragana, r) ||
			unicode.Is(unicode.Katakana, r)
		if isCJK {
			if start >= 0 {
				words = append(words, lower[start:i])
				start = -1
			}
			size := utf8.RuneLen(r)
			words = append(words, lower[i:i+size])
			continue
		}
		if unicode.IsLetter(r) {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			words = append(words, lower[start:i])
			start = -1
		}
	}
	if start >= 0 {
		words = append(words, lower[start:])
	}
	return words
}

func detectLangWithRules(words []string, candidates []langID, allowed [langCount]bool) langID {
	var totalCounts [langCount]uint32
	halfWordCount := float64(len(words)) * 0.5

	for _, word := range words {
		var wordCounts [langCount]uint32
		for _, r := range word {
			switch classifyRuneScript(r) {
			case scriptArabic:
				wordCounts[langAR]++
			case scriptDevanagari:
				wordCounts[langHI]++
			case scriptGreek:
				wordCounts[langEL]++
			case scriptHangul:
				wordCounts[langKO]++
			case scriptHebrew:
				wordCounts[langHE]++
			case scriptThai:
				wordCounts[langTH]++
			case scriptHan:
				wordCounts[langZH]++
			case scriptHiragana, scriptKatakana:
				wordCounts[langJA]++
			case scriptLatin, scriptCyrillic:
				for _, lid := range uniqueCharLangs {
					if allowed[lid] && strings.ContainsRune(supportedLangs[lid].uniqueRunes, r) {
						wordCounts[lid]++
					}
				}
			}
		}

		nonZero := 0
		var single langID
		bestLang := langUnknown
		bestCnt := uint32(0)
		secondCnt := uint32(0)
		for _, lid := range candidates {
			c := wordCounts[lid]
			if c == 0 {
				continue
			}
			nonZero++
			single = lid
			if c > bestCnt {
				secondCnt = bestCnt
				bestCnt = c
				bestLang = lid
			} else if c > secondCnt {
				secondCnt = c
			}
		}

		switch {
		case nonZero == 0:
			totalCounts[langUnknown]++
		case nonZero == 1:
			totalCounts[single]++
		case wordCounts[langZH] > 0 && wordCounts[langJA] > 0 && allowed[langZH] && allowed[langJA]:
			totalCounts[langJA]++
		case bestCnt > secondCnt:
			totalCounts[bestLang]++
		default:
			totalCounts[langUnknown]++
		}
	}

	if float64(totalCounts[langUnknown]) < halfWordCount {
		totalCounts[langUnknown] = 0
	}

	nonZero := 0
	var single langID
	bestLang := langUnknown
	bestCnt := uint32(0)
	secondCnt := uint32(0)
	for lid := range langCount {
		c := totalCounts[lid]
		if c == 0 {
			continue
		}
		nonZero++
		single = lid
		if c > bestCnt {
			secondCnt = bestCnt
			bestCnt = c
			bestLang = lid
		} else if c > secondCnt {
			secondCnt = c
		}
	}

	switch {
	case nonZero == 0:
		return langUnknown
	case nonZero == 1:
		return single
	case nonZero == 2 && totalCounts[langZH] > 0 && totalCounts[langJA] > 0:
		return langJA
	case bestCnt == secondCnt:
		return langUnknown
	default:
		return bestLang
	}
}

func wordMatchesSingleScript(word string) scriptKind {
	detected := scriptNone
	for _, r := range word {
		s := classifyRuneScript(r)
		if s == scriptNone {
			return scriptNone
		}
		if detected == scriptNone {
			detected = s
		} else if detected != s {
			return scriptNone
		}
	}
	return detected
}

func intersectWithAllowed(src []langID, allowed [langCount]bool) []langID {
	out := make([]langID, 0, len(src))
	for _, lid := range src {
		if allowed[lid] {
			out = append(out, lid)
		}
	}
	return out
}

func filterLangsByRules(words []string, candidates []langID, allowed [langCount]bool) []langID {
	var scriptCounts [scriptCount]uint32
	halfWordCount := float64(len(words)) * 0.5

	for _, w := range words {
		if s := wordMatchesSingleScript(w); s != scriptNone {
			scriptCounts[s]++
		}
	}

	numScripts := 0
	allEqual := true
	firstCnt := uint32(0)
	bestScript := scriptNone
	bestCnt := uint32(0)
	for s := scriptArabic; s < scriptCount; s++ {
		c := scriptCounts[s]
		if c == 0 {
			continue
		}
		if numScripts == 0 {
			firstCnt = c
		} else if c != firstCnt {
			allEqual = false
		}
		numScripts++
		if c > bestCnt {
			bestCnt = c
			bestScript = s
		}
	}

	if numScripts == 0 || (numScripts > 1 && allEqual) {
		return slices.Clone(candidates)
	}

	var filtered []langID
	switch bestScript {
	case scriptLatin:
		filtered = intersectWithAllowed(latinLangs, allowed)
	case scriptCyrillic:
		filtered = intersectWithAllowed(cyrillicLangs, allowed)
	case scriptHan:
		filtered = intersectWithAllowed(hanLangs, allowed)
	case scriptHiragana, scriptKatakana:
		if allowed[langJA] {
			filtered = []langID{langJA}
		}
	case scriptHangul:
		if allowed[langKO] {
			filtered = []langID{langKO}
		}
	case scriptArabic:
		if allowed[langAR] {
			filtered = []langID{langAR}
		}
	case scriptDevanagari:
		if allowed[langHI] {
			filtered = []langID{langHI}
		}
	case scriptThai:
		if allowed[langTH] {
			filtered = []langID{langTH}
		}
	case scriptGreek:
		if allowed[langEL] {
			filtered = []langID{langEL}
		}
	case scriptHebrew:
		if allowed[langHE] {
			filtered = []langID{langHE}
		}
	}

	if len(filtered) == 0 {
		return slices.Clone(candidates)
	}
	if len(filtered) == 1 {
		return filtered
	}

	var langCounts [langCount]uint32
	var inFiltered [langCount]bool
	for _, lid := range filtered {
		inFiltered[lid] = true
	}

	for _, rule := range charsToLangRules {
		var relevant []langID
		for _, lid := range rule.langs {
			if inFiltered[lid] {
				relevant = append(relevant, lid)
			}
		}
		if len(relevant) == 0 {
			continue
		}
		for _, w := range words {
			for _, cr := range rule.runes {
				if strings.ContainsRune(w, cr) {
					for _, lid := range relevant {
						langCounts[lid]++
					}
				}
			}
		}
	}

	var subset []langID
	for _, lid := range filtered {
		if float64(langCounts[lid]) >= halfWordCount {
			subset = append(subset, lid)
		}
	}
	if len(subset) > 0 {
		return subset
	}
	return filtered
}

func allSupportedLangIDs() []langID {
	out := make([]langID, 0, int(langCount)-1)
	for lid := langEN; lid < langCount; lid++ {
		out = append(out, lid)
	}
	return out
}

func resolveCandidateLangIDs(candidateISOs []string) []langID {
	if len(candidateISOs) == 0 {
		return allSupportedLangIDs()
	}
	var seen [langCount]bool
	out := make([]langID, 0, len(candidateISOs))
	for _, raw := range candidateISOs {
		norm := NormalizeLangCode(raw)
		if norm == "" {
			continue
		}
		for lid := langEN; lid < langCount; lid++ {
			if supportedLangs[lid].iso == norm && !seen[lid] {
				seen[lid] = true
				out = append(out, lid)
				break
			}
		}
	}
	if len(out) == 0 {
		return allSupportedLangIDs()
	}
	return out
}

func makeAllZeroConfidences(candidates []langID) []LangConfidence {
	out := make([]LangConfidence, 0, len(candidates))
	for _, lid := range candidates {
		out = append(out, LangConfidence{ISO: supportedLangs[lid].iso, Confidence: 0})
	}
	return out
}

func makeSingleWinnerConfidences(candidates []langID, winner langID) []LangConfidence {
	out := make([]LangConfidence, 0, len(candidates))
	out = append(out, LangConfidence{ISO: supportedLangs[winner].iso, Confidence: 1})
	for _, lid := range candidates {
		if lid == winner {
			continue
		}
		out = append(out, LangConfidence{ISO: supportedLangs[lid].iso, Confidence: 0})
	}
	return out
}

// DetectLanguageConfidences computes normalized confidence scores across TownCrier's 29 supported
// languages using the compact pointer-free Lingua-compatible n-gram detector, sorted descending.
func DetectLanguageConfidences(text string) []LangConfidence {
	return detectLanguageConfidencesForIDs(text, allSupportedLangIDs())
}

// DetectLanguageConfidencesFor computes normalized confidence scores restricted to candidateISOs
// (falling back to all 29 supported languages when empty or unmatched), reusing the shared models.
func DetectLanguageConfidencesFor(text string, candidateISOs []string) []LangConfidence {
	return detectLanguageConfidencesForIDs(text, resolveCandidateLangIDs(candidateISOs))
}

func detectLanguageConfidencesForIDs(text string, candidates []langID) []LangConfidence {
	var allowed [langCount]bool
	for _, lid := range candidates {
		allowed[lid] = true
	}

	words := splitDetectorWords(text)
	if len(words) == 0 {
		return makeAllZeroConfidences(candidates)
	}

	if byRule := detectLangWithRules(words, candidates, allowed); byRule != langUnknown {
		return makeSingleWinnerConfidences(candidates, byRule)
	}

	filtered := filterLangsByRules(words, candidates, allowed)
	if len(filtered) == 1 {
		return makeSingleWinnerConfidences(candidates, filtered[0])
	}

	charCount := 0
	for _, w := range words {
		charCount += utf8.RuneCountInString(w)
	}

	var ngramOrders []int
	if charCount >= 120 {
		ngramOrders = []int{3}
	} else {
		ngramOrders = []int{1, 2, 3, 4, 5}
	}

	var (
		totalLogProb  [langCount]float64
		hasOrderMatch [langCount]bool
		unigramCounts [langCount]uint32
		hasUnigrams   bool
	)

	// Extract unique n-grams per order and accumulate backoff log-probabilities.
	for _, n := range ngramOrders {
		if n == 1 {
			hasUnigrams = true
		}
		unique := collectUniqueNgrams(words, n)
		if len(unique) == 0 {
			continue
		}

		var orderSum [langCount]float64
		var anyLangMatched bool
		var keyHashes [5]uint64

		for _, ng := range unique {
			keyCount := fillLowerOrderHashes(ng, &keyHashes)
			for _, lid := range filtered {
				if !supportedLangs[lid].hasModels {
					continue
				}
				for k := range keyCount {
					subOrder := keyCount - k
					tbl := getNgramTable(lid, subOrder)
					if tbl == nil {
						continue
					}
					if lp, ok := tbl.lookupHash(keyHashes[k]); ok {
						orderSum[lid] += lp
						break
					}
				}
			}
		}

		for _, lid := range filtered {
			if orderSum[lid] < 0 {
				totalLogProb[lid] += orderSum[lid]
				hasOrderMatch[lid] = true
				anyLangMatched = true
			}
		}

		if n == 1 {
			for _, lid := range filtered {
				if !supportedLangs[lid].hasModels {
					continue
				}
				if anyLangMatched && orderSum[lid] >= 0 {
					continue
				}
				tbl := getNgramTable(lid, 1)
				if tbl == nil {
					continue
				}
				var cnt uint32
				for _, ng := range unique {
					if _, ok := tbl.lookupString(ng); ok {
						cnt++
					}
				}
				unigramCounts[lid] = cnt
			}
		}
	}

	var (
		valid   bool
		maxSum  = math.Inf(-1)
		sums    [langCount]float64
		present [langCount]bool
	)

	for _, lid := range filtered {
		if !hasOrderMatch[lid] {
			continue
		}
		s := totalLogProb[lid]
		if hasUnigrams && unigramCounts[lid] > 0 {
			s /= float64(unigramCounts[lid])
		}
		if s != 0 {
			sums[lid] = s
			present[lid] = true
			valid = true
			if s > maxSum {
				maxSum = s
			}
		}
	}

	if !valid {
		return makeAllZeroConfidences(candidates)
	}

	var weights [langCount]float64
	denom := 0.0
	for _, lid := range filtered {
		if !present[lid] {
			continue
		}
		w := math.Exp(sums[lid] - maxSum)
		weights[lid] = w
		denom += w
	}

	out := make([]LangConfidence, 0, len(candidates))
	for _, lid := range candidates {
		conf := 0.0
		if present[lid] && denom > 0 {
			conf = weights[lid] / denom
		}
		out = append(out, LangConfidence{ISO: supportedLangs[lid].iso, Confidence: conf})
	}
	slices.SortFunc(out, func(a, b LangConfidence) int {
		if a.Confidence > b.Confidence {
			return -1
		}
		if a.Confidence < b.Confidence {
			return 1
		}
		return strings.Compare(a.ISO, b.ISO)
	})
	return out
}

// DetectLanguageTop returns the highest-confidence ISO-639-1 language code and confidence score.
func DetectLanguageTop(text string) (iso string, conf float64) {
	values := DetectLanguageConfidences(text)
	if len(values) == 0 {
		return "", 0
	}
	return values[0].ISO, values[0].Confidence
}

func collectUniqueNgrams(words []string, n int) []string {
	seen := make(map[string]struct{}, len(words)*2)
	var out []string
	var runes []rune
	for _, w := range words {
		runes = runes[:0]
		for _, r := range w {
			runes = append(runes, r)
		}
		if len(runes) < n {
			continue
		}
		for i := 0; i <= len(runes)-n; i++ {
			ng := string(runes[i : i+n])
			if _, exists := seen[ng]; !exists {
				seen[ng] = struct{}{}
				out = append(out, ng)
			}
		}
	}
	return out
}

// fillLowerOrderHashes fills buf[0..k-1] with FNV-1a 64-bit hashes of prefixes of ng
// from longest (len in runes) down to 1 rune with zero heap allocations.
func fillLowerOrderHashes(ng string, buf *[5]uint64) int {
	var prefHashes [5]uint64
	h := fnvOffset64
	count := 0
	for i := 0; i < len(ng) && count < 5; {
		_, size := utf8.DecodeRuneInString(ng[i:])
		for j := i; j < i+size; j++ {
			h ^= uint64(ng[j])
			h *= fnvPrime64
		}
		prefHashes[count] = h
		i += size
		count++
	}
	for k := range count {
		buf[k] = prefHashes[count-1-k]
	}
	return count
}
