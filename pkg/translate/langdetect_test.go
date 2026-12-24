package translate

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"strings"
	"testing"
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
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	for _, lid := range latinLangs {
		for n := 1; n <= 5; n++ {
			if tbl := getNgramTable(lid, n); tbl == nil {
				t.Fatalf("failed to load model %s_%d", supportedLangs[lid].iso, n)
			}
		}
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	heapDeltaMB := float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)) / (1024 * 1024)
	objDelta := int64(after.HeapObjects) - int64(before.HeapObjects)
	t.Logf("19 Latin x n=1..5: HeapAlloc delta=%.2f MB, HeapObjects delta=%+d", heapDeltaMB, objDelta)

	const (
		maxHeapDeltaMB = 95.0
		maxObjDelta    = 1000
	)
	if heapDeltaMB > maxHeapDeltaMB {
		t.Errorf("HeapAlloc delta %.2f MB exceeds budget %.2f MB", heapDeltaMB, maxHeapDeltaMB)
	}
	if objDelta > maxObjDelta {
		t.Errorf("HeapObjects delta %d exceeds budget %d", objDelta, maxObjDelta)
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
