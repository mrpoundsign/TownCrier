//go:build ignore

// Command genmodels converts lingua-go's embedded language models for TownCrier's
// 23 n-gram languages into compact gzip-compressed TCM1 binary files.
//
// Temporarily add lingua-go, run the generator from the repository root, then tidy:
//
//	go get github.com/pemistahl/lingua-go@v1.4.0
//	go run pkg/translate/cmd/genmodels/main.go
//	go mod tidy
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/pemistahl/lingua-go/serialization"
	"google.golang.org/protobuf/proto"
)

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211
)

func hashNgram64(s string) uint64 {
	h := fnvOffset64
	for i := range len(s) {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	return h
}

var targetLangs = []string{
	// 19 Latin languages
	"en", "es", "fr", "de", "it", "pt", "nl", "pl", "tr", "vi",
	"id", "sv", "da", "nb", "fi", "cs", "ro", "hu", "tl",
	// 2 Cyrillic languages
	"ru", "uk",
	// 2 Han/Japanese languages (unigrams only)
	"ja", "zh",
}

var ngramNames = map[int]string{
	1: "unigram",
	2: "bigram",
	3: "trigram",
	4: "quadrigram",
	5: "fivegram",
}

func main() {
	outDir := filepath.Join("pkg", "translate", "models")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		fatalf("mkdir %s: %v", outDir, err)
	}

	modCacheBytes, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		fatalf("go env GOMODCACHE: %v", err)
	}
	modCache := strings.TrimSpace(string(modCacheBytes))
	srcRoot := filepath.Join(modCache, "github.com", "pemistahl", "lingua-go@v1.4.0", "language-models")
	if _, err := os.Stat(srcRoot); err != nil {
		fatalf("lingua-go models not found at %s: %v", srcRoot, err)
	}

	var (
		totalFiles      int
		totalBytes      int64
		totalNgramsAll  uint64
		latinNgramsAll  uint64
		maxGroups       uint32
		maxGroupsFile   string
		maxByteLen      int
		totalCollisions int
	)

	for _, iso := range targetLangs {
		for n := 1; n <= 5; n++ {
			zipPath := filepath.Join(srcRoot, iso, ngramNames[n]+"s.pb.bin.zip")
			zipBytes, err := os.ReadFile(zipPath)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				fatalf("read %s: %v", zipPath, err)
			}

			pbBytes, err := readFirstZipEntry(zipBytes)
			if err != nil {
				fatalf("unzip %s: %v", zipPath, err)
			}

			var model serialization.SerializableLanguageModel
			if err := proto.Unmarshal(pbBytes, &model); err != nil {
				fatalf("unmarshal %s: %v", zipPath, err)
			}

			var total uint32
			seen := make(map[uint64]string, model.TotalNgrams)
			fileCollisions := 0
			for _, set := range model.NgramSets {
				for _, ng := range set.Ngrams {
					if len(ng) > 255 {
						fatalf("%s n=%d ngram exceeds 255 bytes: %q", iso, n, ng)
					}
					if len(ng) > maxByteLen {
						maxByteLen = len(ng)
					}
					h := hashNgram64(ng)
					if prev, exists := seen[h]; exists && prev != ng {
						fileCollisions++
						totalCollisions++
						fmt.Fprintf(os.Stderr, "COLLISION in %s_%d: %q vs %q (hash=%x)\n", iso, n, prev, ng, h)
					} else {
						seen[h] = ng
					}
					total++
				}
			}
			if fileCollisions > 0 {
				fatalf("detected %d FNV-1a collisions in %s_%d", fileCollisions, iso, n)
			}

			numGroups := uint32(len(model.NgramSets))
			if numGroups > maxGroups {
				maxGroups = numGroups
				maxGroupsFile = fmt.Sprintf("%s_%d", iso, n)
			}

			outPath := filepath.Join(outDir, fmt.Sprintf("%s_%d.bin.gz", iso, n))
			written, err := writeTCM1Gzip(outPath, total, model.NgramSets)
			if err != nil {
				fatalf("write %s: %v", outPath, err)
			}

			totalFiles++
			totalBytes += written
			totalNgramsAll += uint64(total)
			if iso != "ru" && iso != "uk" && iso != "ja" && iso != "zh" {
				latinNgramsAll += uint64(total)
			}
		}
	}

	fmt.Printf("Generated %d TCM1 model files in %s\n", totalFiles, outDir)
	fmt.Printf("Total compressed size: %.2f MB (%d bytes)\n", float64(totalBytes)/(1024*1024), totalBytes)
	fmt.Printf("Total n-grams (all 23 langs): %d\n", totalNgramsAll)
	fmt.Printf("Total n-grams (19 Latin langs): %d (estimated SoA heap: %.2f MB)\n", latinNgramsAll, float64(latinNgramsAll*10)/(1024*1024))
	fmt.Printf("Max numGroups: %d (%s)\n", maxGroups, maxGroupsFile)
	fmt.Printf("Max ngram byte length: %d\n", maxByteLen)
	fmt.Printf("Total FNV-1a 64-bit collisions: %d\n", totalCollisions)
}

func readFirstZipEntry(zipBytes []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, err
	}
	if len(zr.File) == 0 {
		return nil, fmt.Errorf("empty zip archive")
	}
	rc, err := zr.File[0].Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(rc)
}

func writeTCM1Gzip(outPath string, total uint32, sets []*serialization.SerializableNgramSet) (int64, error) {
	f, err := os.Create(outPath)
	if err != nil {
		return 0, err
	}
	gz, err := gzip.NewWriterLevel(f, gzip.BestCompression)
	if err != nil {
		_ = f.Close()
		return 0, err
	}
	bw := bufio.NewWriterSize(gz, 64*1024)

	var hdr [12]byte
	copy(hdr[0:4], "TCM1")
	binary.LittleEndian.PutUint32(hdr[4:8], total)
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(sets)))
	if _, err := bw.Write(hdr[:]); err != nil {
		_ = gz.Close()
		_ = f.Close()
		return 0, err
	}

	var grpHdr [8]byte
	for _, set := range sets {
		logProb := float32(math.Log(set.Probability))
		binary.LittleEndian.PutUint32(grpHdr[0:4], math.Float32bits(logProb))
		binary.LittleEndian.PutUint32(grpHdr[4:8], uint32(len(set.Ngrams)))
		if _, err := bw.Write(grpHdr[:]); err != nil {
			_ = gz.Close()
			_ = f.Close()
			return 0, err
		}
		for _, ng := range set.Ngrams {
			if err := bw.WriteByte(uint8(len(ng))); err != nil {
				_ = gz.Close()
				_ = f.Close()
				return 0, err
			}
			if _, err := bw.WriteString(ng); err != nil {
				_ = gz.Close()
				_ = f.Close()
				return 0, err
			}
		}
	}

	if err := bw.Flush(); err != nil {
		_ = gz.Close()
		_ = f.Close()
		return 0, err
	}
	if err := gz.Close(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	st, err := os.Stat(outPath)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
