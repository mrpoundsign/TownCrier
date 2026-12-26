package worker

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

// CUDAArchiveFormat identifies the container encoding of a runtime dependency archive.
type CUDAArchiveFormat string

const (
	ArchiveTarBZ2 CUDAArchiveFormat = "tar.bz2"
	ArchiveTarGZ  CUDAArchiveFormat = "tar.gz"
	ArchiveZip    CUDAArchiveFormat = "zip"
)

// CUDAArchiveSpec describes a downloadable, SHA-256-verified archive supplying Windows CUDA/cuDNN DLLs.
type CUDAArchiveSpec struct {
	Name   string
	URL    string
	SHA256 string
	Size   int64
	Format CUDAArchiveFormat
}

// DefaultCUDAArchiveSpecs lists the official sherpa-onnx CUDA 12 + NVIDIA CUDA/cuDNN 9 Windows x64 archives
// with pinned upstream SHA-256 checksums.
func DefaultCUDAArchiveSpecs() []CUDAArchiveSpec {
	return []CUDAArchiveSpec{
		{
			Name:   "sherpa-onnx v1.13.8 CUDA 12 + ONNX Runtime GPU",
			URL:    "https://github.com/k2-fsa/sherpa-onnx/releases/download/v1.13.8/sherpa-onnx-v1.13.8-cuda-12.x-cudnn-9.x-onnxruntime1.28.2-win-x64-cuda.tar.bz2",
			SHA256: "066c5b54dbafaa1388001a9c9837ac1374dbba6d6678f193ca06aa0d8e94d8c3",
			Size:   595017373,
			Format: ArchiveTarBZ2,
		},
		{
			Name:   "NVIDIA CUDA Runtime (cudart64_12)",
			URL:    "https://files.pythonhosted.org/packages/59/df/e7c3a360be4f7b93cee39271b792669baeb3846c58a4df6dfcf187a7ffab/nvidia_cuda_runtime_cu12-12.9.79-py3-none-win_amd64.whl",
			SHA256: "8e018af8fa02363876860388bd10ccb89eb9ab8fb0aa749aaf58430a9f7c4891",
			Size:   3591604,
			Format: ArchiveZip,
		},
		{
			Name:   "NVIDIA cuBLAS (cublas64_12 / cublasLt64_12)",
			URL:    "https://files.pythonhosted.org/packages/20/e2/fc9a0e985249d873150276d5afb02e39a66817fedbf1a385724393e505ed/nvidia_cublas_cu12-12.9.2.10-py3-none-win_amd64.whl",
			SHA256: "623f43027d40d44ceadf0043f002bd25cf353e8f13ce90b9a87057019f560661",
			Size:   553162896,
			Format: ArchiveZip,
		},
		{
			Name:   "NVIDIA cuFFT (cufft64_11)",
			URL:    "https://files.pythonhosted.org/packages/20/ee/29955203338515b940bd4f60ffdbc073428f25ef9bfbce44c9a066aedc5c/nvidia_cufft_cu12-11.4.1.4-py3-none-win_amd64.whl",
			SHA256: "8e5bfaac795e93f80611f807d42844e8e27e340e0cde270dcb6c65386d795b80",
			Size:   200067309,
			Format: ArchiveZip,
		},
		{
			Name:   "NVIDIA cuDNN 9 (cudnn64_9)",
			URL:    "https://files.pythonhosted.org/packages/3e/fe/ed733d2337cdde5af83f6520778c90d5fe6bd5e5cbca16e368e8392ae5f8/nvidia_cudnn_cu12-9.29.0.40-py3-none-win_amd64.whl",
			SHA256: "69e3b98a4307d9981cdb9503e252a9c7d1d760ded838b5728db98b714ba97088",
			Size:   698319054,
			Format: ArchiveZip,
		},
		{
			Name:   "NVIDIA NVRTC (nvrtc64_120)",
			URL:    "https://files.pythonhosted.org/packages/52/de/823919be3b9d0ccbf1f784035423c5f18f4267fb0123558d58b813c6ec86/nvidia_cuda_nvrtc_cu12-12.9.86-py3-none-win_amd64.whl",
			SHA256: "72972ebdcf504d69462d3bcd67e7b81edd25d0fb85a2c46d3ea3517666636349",
			Size:   76408187,
			Format: ArchiveZip,
		},
	}
}

var cudaAllowedDLLPrefixes = []string{
	"sherpa-onnx-",
	"onnxruntime",
	"cudart",
	"cublas",
	"cufft",
	"cudnn",
	"nvrtc",
	"zlibwapi",
}

var requiredCUDADLLs = []string{
	"onnxruntime_providers_cuda.dll",
	"cudart64_12.dll",
	"cublas64_12.dll",
	"cudnn64_9.dll",
}

// HasNvidiaGPU reports whether an NVIDIA GPU is detected via nvidia-smi.
// Always returns false during Go unit tests for hardware/registry isolation.
func HasNvidiaGPU() bool {
	if testguard.Active() {
		return false
	}
	return NewNvidiaSMIProbe()() != nil
}

// IsCUDARuntimeInstalled checks whether the core ONNX Runtime + CUDA 12 + cuDNN 9 DLLs exist in dir.
func IsCUDARuntimeInstalled(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	for _, dll := range requiredCUDADLLs {
		info, err := os.Stat(filepath.Join(dir, dll))
		if err != nil || info.IsDir() || info.Size() == 0 {
			return false
		}
	}
	return true
}

func isAllowedCUDADLL(entryPath string) (string, bool) {
	norm := strings.ReplaceAll(strings.TrimSpace(entryPath), "\\", "/")
	base := path.Base(norm)
	if base == "" || base == "." || base == "/" {
		return "", false
	}
	lower := strings.ToLower(base)
	if !strings.HasSuffix(lower, ".dll") {
		return "", false
	}
	for _, pfx := range cudaAllowedDLLPrefixes {
		if strings.HasPrefix(lower, pfx) {
			return base, true
		}
	}
	return "", false
}

// InstallCUDARuntime downloads and verifies DefaultCUDAArchiveSpecs and installs the extracted DLLs into targetDir.
func InstallCUDARuntime(ctx context.Context, targetDir string, progress func(cur, total int64, status string)) error {
	return installCUDARuntimeFromSpecs(ctx, targetDir, DefaultCUDAArchiveSpecs(), &http.Client{Timeout: 0}, progress)
}

func installCUDARuntimeFromSpecs(
	ctx context.Context,
	targetDir string,
	specs []CUDAArchiveSpec,
	httpCli *http.Client,
	progress func(cur, total int64, status string),
) error {
	cleanDir := filepath.Clean(targetDir)
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return fmt.Errorf("create target dir: %w", err)
	}
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 0}
	}

	var totalBytes int64
	for _, s := range specs {
		if s.Size > 0 {
			totalBytes += s.Size
		}
	}

	var completedBytes int64
	for i, spec := range specs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.TrimSpace(spec.SHA256) == "" {
			return fmt.Errorf("cuda archive %q missing expected SHA-256 digest", spec.Name)
		}

		label := fmt.Sprintf("Downloading %s (%d/%d)...", spec.Name, i+1, len(specs))
		tmpArchive, nBytes, err := downloadVerifiedArchive(ctx, httpCli, cleanDir, spec, func(cur int64) {
			if progress == nil {
				return
			}
			tot := max(totalBytes, completedBytes+cur, 1)
			progress(completedBytes+cur, tot, label)
		})
		if err != nil {
			return err
		}

		if progress != nil {
			progress(completedBytes+nBytes, max(totalBytes, completedBytes+nBytes, 1), fmt.Sprintf("Extracting %s...", spec.Name))
		}

		extErr := extractCUDADLLs(tmpArchive, cleanDir, spec.Format)
		_ = os.Remove(tmpArchive)
		if extErr != nil {
			return fmt.Errorf("extract %s: %w", spec.Name, extErr)
		}
		completedBytes += nBytes
	}

	if !IsCUDARuntimeInstalled(cleanDir) {
		return errors.New("cuda runtime extraction completed, but required DLLs are missing")
	}
	if progress != nil {
		progress(1, 1, "Installed NVIDIA CUDA 12 + cuDNN 9 runtime DLLs.")
	}
	return nil
}

func downloadVerifiedArchive(
	ctx context.Context,
	cli *http.Client,
	stageDir string,
	spec CUDAArchiveSpec,
	onBytes func(int64),
) (string, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.URL, nil)
	if err != nil {
		return "", 0, err
	}
	resp, err := cli.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("download %s: %w", spec.Name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("download %s: HTTP %d", spec.Name, resp.StatusCode)
	}

	tmp, err := os.CreateTemp(stageDir, "cuda-dl-*.tmp")
	if err != nil {
		return "", 0, err
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	buf := make([]byte, 128*1024)
	var written int64
	lastReport := time.Time{}

	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := tmp.Write(buf[:n]); wErr != nil {
				_ = tmp.Close()
				return "", 0, wErr
			}
			_, _ = hasher.Write(buf[:n])
			written += int64(n)
			if onBytes != nil && (lastReport.IsZero() || time.Since(lastReport) >= 100*time.Millisecond) {
				onBytes(written)
				lastReport = time.Now()
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			_ = tmp.Close()
			return "", 0, rErr
		}
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}
	if onBytes != nil {
		onBytes(written)
	}

	gotHex := hex.EncodeToString(hasher.Sum(nil))
	wantHex := strings.ToLower(strings.TrimSpace(spec.SHA256))
	if !strings.EqualFold(gotHex, wantHex) {
		return "", 0, fmt.Errorf("checksum mismatch for %s: got %s, want %s", spec.Name, gotHex, wantHex)
	}

	keep = true
	return tmpPath, written, nil
}

func extractCUDADLLs(archivePath, targetDir string, format CUDAArchiveFormat) error {
	switch format {
	case ArchiveZip:
		return extractZipCUDADLLs(archivePath, targetDir)
	case ArchiveTarBZ2, ArchiveTarGZ:
		return extractTarCUDADLLs(archivePath, targetDir, format)
	default:
		return fmt.Errorf("unsupported archive format %q", format)
	}
}

func extractZipCUDADLLs(archivePath, targetDir string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base, ok := isAllowedCUDADLL(f.Name)
		if !ok {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		wErr := writeAtomicDLL(filepath.Join(targetDir, base), rc)
		_ = rc.Close()
		if wErr != nil {
			return wErr
		}
	}
	return nil
}

func extractTarCUDADLLs(archivePath, targetDir string, format CUDAArchiveFormat) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	var stream io.Reader
	if format == ArchiveTarGZ {
		gz, gErr := gzip.NewReader(f)
		if gErr != nil {
			return gErr
		}
		defer func() { _ = gz.Close() }()
		stream = gz
	} else {
		stream = bzip2.NewReader(f)
	}

	tr := tar.NewReader(stream)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base, ok := isAllowedCUDADLL(hdr.Name)
		if !ok {
			continue
		}
		if err := writeAtomicDLL(filepath.Join(targetDir, base), tr); err != nil {
			return err
		}
	}
}

func writeAtomicDLL(destPath string, src io.Reader) error {
	dir := filepath.Dir(destPath)
	tmp, err := os.CreateTemp(dir, ".dll-stage-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
