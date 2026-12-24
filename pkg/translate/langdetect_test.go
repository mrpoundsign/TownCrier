package translate

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
	"unsafe"
)

func TestCompactLanguageDetectorSamples(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"That boss fight was super close!", "en"},
		{"Hola amigos, este directo está increíble hoy!", "es"},
		{"Salut tout le monde, super stream ce soir!", "fr"},
		{"Hallo zusammen, toller Stream heute Abend!", "de"},
		{"Das war wirklich knapp bei dem Bosskampf mit großer Mühe", "de"},
		{"Ciao ragazzi, bellissima live oggi!", "it"},
		{"Olá pessoal, essa live está muito boa hoje!", "pt"},
		{"Hallo iedereen, leuke stream vanavond!", "nl"},
		{"Cześć wszystkim, świetny stream dzisiaj!", "pl"},
		{"Herkese merhaba, harika bir yayın oluyor!", "tr"},
		{"Xin chào mọi người, buổi stream hôm nay vui quá!", "vi"},
		{"Halo semuanya, seru banget live hari ini!", "id"},
		{"Hej allihopa, riktigt bra stream ikväll!", "sv"},
		{"Hej alle sammen, rigtig god stream i aften!", "da"},
		{"Hei alle sammen, veldig bra strøm i kveld!", "nb"},
		{"Hei kaikki, mahtava striimi tänään!", "fi"},
		{"Ahoj všichni, skvělý stream dneska večer!", "cs"},
		{"Salut tuturor, super stream azi seară!", "ro"},
		{"Sziasztok mindenkinek, nagyon jó stream ma este!", "hu"},
		{"Magandang gabi po sa inyong lahat!", "tl"},
		{"Привет всем в чате, отличный стрим!", "ru"},
		{"Привіт усім у чаті, чудовий стрім сьогодні!", "uk"},
		{"あのボス戦めっちゃギリギリだった！", "ja"},
		{"今天的直播真的很有意思，谢谢主播", "zh"},
		{"안녕하세요 오늘 방송 정말 재밌어요!", "ko"},
		{"नमस्ते दोस्तों आज की स्ट्रीम बहुत अच्छी है", "hi"},
		{"مرحبا جميعا البث رائع اليوم", "ar"},
		{"สวัสดีทุกคน วันนี้สตรีมสนุกมากเลย", "th"},
		{"Γεια σε όλους, πολύ ωραίο stream σήμερα!", "el"},
		{"שלום לכולם, שידור מעולה היום!", "he"},
		// Long (>=120 chars) trigram-only path
		{strings.Repeat("Thank you everyone for watching the stream tonight, this boss fight has been amazing and really fun to play with chat. ", 2), "en"},
	}

	for _, tc := range cases {
		iso, conf := DetectLanguageTop(tc.text)
		if iso != tc.want {
			t.Errorf("DetectLanguageTop(%q) = (%q, %.3f), want %q", tc.text, iso, conf, tc.want)
		}
		if conf <= 0 {
			t.Errorf("DetectLanguageTop(%q) confidence = %.3f, want > 0", tc.text, conf)
		}
	}

	// Empty and punctuation-only inputs yield zero confidence.
	for _, empty := range []string{"", "   ", "!!! ??? 12345"} {
		vals := DetectLanguageConfidences(empty)
		if len(vals) == 0 {
			t.Fatalf("DetectLanguageConfidences(%q) returned empty slice", empty)
		}
		if vals[0].Confidence != 0 {
			t.Errorf("DetectLanguageConfidences(%q) top confidence = %v, want 0", empty, vals[0].Confidence)
		}
	}
}

func TestCompactNgramTableQuantizedHungarianFivegram(t *testing.T) {
	tbl := getNgramTable(langHU, 5)
	if tbl == nil {
		t.Fatal("expected Hungarian 5-gram table to load")
	}
	if tbl.palette != nil {
		t.Fatalf("expected quantized mode for hu_5 (>65535 groups), got palette len=%d", len(tbl.palette))
	}
	if len(tbl.hashes) == 0 || len(tbl.hashes) != len(tbl.vals) {
		t.Fatalf("invalid parallel slices in hu_5: hashes=%d vals=%d", len(tbl.hashes), len(tbl.vals))
	}
}

func TestCompactLanguageDetectorMemoryBudget(t *testing.T) {
	var (
		tablesLoaded int
		totalNgrams  uint64
		retainedB    uint64
		allocObjects uint64
	)

	// Compute retained memory directly from the loaded SoA table structures so the
	// assertion is independent of shared modelSlots warm state or test execution order.
	for _, lid := range latinLangs {
		for n := 1; n <= 5; n++ {
			tbl := getNgramTable(lid, n)
			if tbl == nil {
				t.Fatalf("failed to load model %s_%d", supportedLangs[lid].iso, n)
			}
			tablesLoaded++
			totalNgrams += uint64(len(tbl.hashes))
			retainedB += uint64(unsafe.Sizeof(*tbl)) + uint64(len(tbl.hashes))*8 + uint64(len(tbl.vals))*2 + uint64(len(tbl.palette))*4
			allocObjects += 3 // struct + hashes slice backing array + vals slice backing array
			if tbl.palette != nil {
				allocObjects++
			}
		}
	}

	retainedMB := float64(retainedB) / (1024 * 1024)
	t.Logf("19 Latin x n=1..5: tables=%d ngrams=%d retained=%.2f MB allocObjects=%d", tablesLoaded, totalNgrams, retainedMB, allocObjects)

	const (
		maxRetainedMB   = 95.0
		maxAllocObjects = 400
	)
	if tablesLoaded != len(latinLangs)*5 {
		t.Errorf("loaded %d tables, want %d", tablesLoaded, len(latinLangs)*5)
	}
	if totalNgrams < 7_000_000 {
		t.Errorf("unexpectedly low n-gram count %d", totalNgrams)
	}
	if retainedMB > maxRetainedMB {
		t.Errorf("retained SoA memory %.2f MB exceeds budget %.2f MB", retainedMB, maxRetainedMB)
	}
	if allocObjects > maxAllocObjects {
		t.Errorf("retained backing objects %d exceeds budget %d", allocObjects, maxAllocObjects)
	}
}

func TestDecodeCompactModelReaderValidation(t *testing.T) {
	// 1. Invalid magic
	if _, err := decodeCompactModelReader(bytes.NewReader([]byte("NOPE12345678")), "bad_magic"); err == nil {
		t.Fatal("expected error for invalid TCM1 magic")
	}

	// 2. Group count overflows declared totalNgrams
	var overflow bytes.Buffer
	overflow.WriteString("TCM1")
	_ = binary.Write(&overflow, binary.LittleEndian, uint32(1)) // totalNgrams = 1
	_ = binary.Write(&overflow, binary.LittleEndian, uint32(1)) // numGroups = 1
	_ = binary.Write(&overflow, binary.LittleEndian, float32(-1.0))
	_ = binary.Write(&overflow, binary.LittleEndian, uint32(5)) // cnt = 5 > totalNgrams
	if _, err := decodeCompactModelReader(&overflow, "overflow"); err == nil {
		t.Fatal("expected error for overflowing group count")
	}

	// 3. Final cursor != totalNgrams
	var short bytes.Buffer
	short.WriteString("TCM1")
	_ = binary.Write(&short, binary.LittleEndian, uint32(2)) // totalNgrams = 2
	_ = binary.Write(&short, binary.LittleEndian, uint32(1)) // numGroups = 1
	_ = binary.Write(&short, binary.LittleEndian, float32(-1.0))
	_ = binary.Write(&short, binary.LittleEndian, uint32(1)) // cnt = 1
	short.WriteByte(1)
	short.WriteByte('a')
	if _, err := decodeCompactModelReader(&short, "short"); err == nil {
		t.Fatal("expected error for entry count mismatch")
	}
}
