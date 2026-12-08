package worker

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildMockTarGZ(t *testing.T, entries map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o755,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func buildMockZip(t *testing.T, entries map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestInstallCUDARuntimeVerifiedAndFailClosed(t *testing.T) {
	tarBytes, tarSHA := buildMockTarGZ(t, map[string]string{
		"pkg/lib/onnxruntime.dll":                "ort-cuda",
		"pkg/lib/onnxruntime_providers_cuda.dll": "ort-provider-cuda",
		"pkg/lib/sherpa-onnx-c-api.dll":          "sherpa-cuda",
		"pkg/lib/unrelated.exe":                  "should-not-extract",
	})
	zipBytes, zipSHA := buildMockZip(t, map[string]string{
		"nvidia/cuda_runtime/bin/cudart64_12.dll": "cudart",
		"nvidia/cublas/bin/cublas64_12.dll":       "cublas",
		"nvidia/cudnn/bin/cudnn64_9.dll":          "cudnn",
		"nvidia/cudnn/include/cudnn.h":            "ignore-header",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sherpa.tar.gz":
			_, _ = w.Write(tarBytes)
		case "/cuda.whl":
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Checksum mismatch must fail closed without writing DLLs.
	badDir := t.TempDir()
	badSpecs := []CUDAArchiveSpec{
		{Name: "sherpa", URL: srv.URL + "/sherpa.tar.gz", SHA256: strings.Repeat("0", 64), Size: int64(len(tarBytes)), Format: ArchiveTarGZ},
	}
	if err := installCUDARuntimeFromSpecs(t.Context(), badDir, badSpecs, srv.Client(), nil); err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	if IsCUDARuntimeInstalled(badDir) {
		t.Fatal("expected IsCUDARuntimeInstalled=false after checksum mismatch")
	}

	// 2. Valid checksums extract allowlisted DLLs only and satisfy IsCUDARuntimeInstalled.
	goodDir := t.TempDir()
	goodSpecs := []CUDAArchiveSpec{
		{Name: "sherpa", URL: srv.URL + "/sherpa.tar.gz", SHA256: tarSHA, Size: int64(len(tarBytes)), Format: ArchiveTarGZ},
		{Name: "cuda", URL: srv.URL + "/cuda.whl", SHA256: zipSHA, Size: int64(len(zipBytes)), Format: ArchiveZip},
	}
	if err := installCUDARuntimeFromSpecs(t.Context(), goodDir, goodSpecs, srv.Client(), nil); err != nil {
		t.Fatalf("installCUDARuntimeFromSpecs failed: %v", err)
	}
	if !IsCUDARuntimeInstalled(goodDir) {
		t.Fatal("expected IsCUDARuntimeInstalled=true after verified extraction")
	}
	if _, err := os.Stat(filepath.Join(goodDir, "unrelated.exe")); !os.IsNotExist(err) {
		t.Fatal("expected non-allowlisted unrelated.exe not to be extracted")
	}
	if _, err := os.Stat(filepath.Join(goodDir, "cudnn.h")); !os.IsNotExist(err) {
		t.Fatal("expected header cudnn.h not to be extracted")
	}
}
