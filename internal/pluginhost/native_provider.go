package pluginhost

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	nativeHandshakeTimeout = 5 * time.Second
	nativeCallTimeout      = 10 * time.Second
	nativeConfigTimeout    = 20 * time.Second
	nativeActionTimeout    = 30 * time.Second
	nativeShutdownTimeout    = 2 * time.Second
	maxNativeDescriptorBytes = int64(1 << 20)
	maxNativeBinaryBytes     = int64(512 << 20)
	maxNativeStageTotalBytes = int64(1024 << 20)
	maxNativeStageEntries    = 4096
	maxNativeStageDepth      = 16
)

// NativeDescriptor describes an external native subprocess plugin via plugin.json.
type NativeDescriptor struct {
	UUID                string            `json:"uuid"`
	Name                string            `json:"name"`
	Version             string            `json:"version"`
	MinTownCrierVersion string            `json:"min_towncrier_version,omitempty"`
	MinVersion          string            `json:"min_version,omitempty"`
	Author              string            `json:"author,omitempty"`
	Description         string            `json:"description,omitempty"`
	Binaries            map[string]string `json:"binaries"` // e.g. "windows/amd64": "myplugin.exe"
	Args                []string          `json:"args,omitempty"`
}

// EffectiveMinTownCrierVersion returns the declared minimum TownCrier app version, preferring min_towncrier_version over min_version.
func (d NativeDescriptor) EffectiveMinTownCrierVersion() string {
	if v := strings.TrimSpace(d.MinTownCrierVersion); v != "" {
		return v
	}
	return strings.TrimSpace(d.MinVersion)
}

func readRegularFileBounded(path string, maxBytes int64) ([]byte, error) {
	f, fi, err := openRegularNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi.Size() > maxBytes {
		return nil, fmt.Errorf("file size %d exceeds maximum allowed %d bytes", fi.Size(), maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds maximum allowed %d bytes", maxBytes)
	}
	return data, nil
}

func validateInternalSymlink(rootDir, linkPath string) (string, error) {
	target, err := os.Readlink(linkPath)
	if err != nil {
		return "", fmt.Errorf("read symlink %q: %w", linkPath, err)
	}
	if filepath.IsAbs(target) {
		return "", fmt.Errorf("native plugin symlink %q must be relative (target %q)", linkPath, target)
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(linkPath), target))
	if !netguard.IsSubpath(rootDir, resolved) {
		return "", fmt.Errorf("native plugin symlink %q escapes plugin directory (target %q)", linkPath, target)
	}
	return target, nil
}

func formatDirDigestRecord(kind byte, slashRel, val string) string {
	return fmt.Sprintf("%c:%d:%s:%d:%s", kind, len(slashRel), slashRel, len(val), val)
}

func finalizeDirDigest(records []string) string {
	slices.Sort(records)
	h := sha256.New()
	for _, rec := range records {
		_, _ = fmt.Fprintf(h, "%d:%s\n", len(rec), rec)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func verifyStagedSymlinks(stageDir string, symlinkRels []string) error {
	if len(symlinkRels) == 0 {
		return nil
	}
	root, err := os.OpenRoot(stageDir)
	if err != nil {
		return fmt.Errorf("open staging root for symlink verification: %w", err)
	}
	defer func() { _ = root.Close() }()
	for _, rel := range symlinkRels {
		if _, err := root.Stat(filepath.FromSlash(rel)); err != nil {
			return fmt.Errorf("staged symlink %q fails root-confined resolution: %w", rel, err)
		}
	}
	return nil
}

type nativeDescriptorInfo struct {
	desc          NativeDescriptor
	dirAbs        string
	binAbs        string
	binRel        string
	descSHA256    string
	binSHA256     string
	binSize       int64
	dirSHA256     string
	packageSHA256 string
}

type nativeWalkOpts struct {
	pluginDir          string
	stageDir           string
	binRel             string
	expectedDescSHA256 string
	maxEntries         int
	maxDepth           int
	maxTotalBytes      int64
	maxBinBytes        int64
}

type nativeWalkResult struct {
	binSHA256     string
	binSize       int64
	binVerified   bool
	descVerified  bool
	dirSHA256     string
	packageSHA256 string
	symlinkRels   []string
	entryCount    int
	totalBytes    int64
}

type pkgFileDigest struct {
	slashRel string
	sum      string
}

// compareWalkDirOrder sorts slash-separated relative paths in the exact
// depth-first per-directory lexical order produced by filepath.WalkDir.
func compareWalkDirOrder(a, b string) int {
	pa := strings.Split(a, "/")
	pb := strings.Split(b, "/")
	for i := range min(len(pa), len(pb)) {
		if c := cmp.Compare(pa[i], pb[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(pa), len(pb))
}

func finalizePackageDigest(files []pkgFileDigest) string {
	slices.SortFunc(files, func(a, b pkgFileDigest) int {
		return compareWalkDirOrder(a.slashRel, b.slashRel)
	})
	h := sha256.New()
	for _, f := range files {
		_, _ = fmt.Fprintf(h, "%s\x00%s\n", f.slashRel, f.sum)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func copyAndHashRegularFile(srcPath, dstPath string, isMainBin bool, maxBytes int64, forStage bool) (int64, string, error) {
	if maxBytes < 0 {
		return 0, "", errors.New("native plugin package exceeds size limit")
	}
	src, fi, err := openRegularForStage(srcPath, forStage)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = src.Close() }()
	if fi.Size() > maxBytes {
		return 0, "", fmt.Errorf("file size %d exceeds maximum allowed %d bytes", fi.Size(), maxBytes)
	}
	limit := int64(math.MaxInt64)
	if maxBytes < math.MaxInt64 {
		limit = maxBytes + 1
	}
	h := sha256.New()
	var dst *os.File
	var writer io.Writer = h
	if dstPath != "" {
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
			return 0, "", err
		}
		mode := stagedFileMode(fi.Mode(), isMainBin)
		dst, err = os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return 0, "", err
		}
		writer = io.MultiWriter(dst, h)
	}
	n, copyErr := io.Copy(writer, io.LimitReader(src, limit))
	var closeErr error
	if dst != nil {
		closeErr = dst.Close()
	}
	if err := errors.Join(copyErr, closeErr); err != nil {
		if dstPath != "" {
			_ = os.Remove(dstPath)
		}
		return n, "", err
	}
	if n > maxBytes {
		if dstPath != "" {
			_ = os.Remove(dstPath)
		}
		return n, "", fmt.Errorf("file exceeds maximum allowed %d bytes", maxBytes)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func walkNativePackage(opts nativeWalkOpts) (nativeWalkResult, error) {
	absDir, err := filepath.Abs(opts.pluginDir)
	if err != nil {
		return nativeWalkResult{}, err
	}
	maxEntries := opts.maxEntries
	if maxEntries <= 0 {
		maxEntries = maxNativeStageEntries
	}
	maxDepth := opts.maxDepth
	if maxDepth <= 0 {
		maxDepth = maxNativeStageDepth
	}
	maxTotalBytes := opts.maxTotalBytes
	if maxTotalBytes <= 0 {
		maxTotalBytes = maxNativeStageTotalBytes
	}
	maxBinBytes := opts.maxBinBytes
	if maxBinBytes <= 0 {
		maxBinBytes = maxNativeBinaryBytes
	}

	var cleanBinRel, slashBinRel string
	if strings.TrimSpace(opts.binRel) != "" {
		cleanBinRel = filepath.Clean(opts.binRel)
		slashBinRel = filepath.ToSlash(cleanBinRel)
		if strings.EqualFold(slashBinRel, "plugin.json") {
			return nativeWalkResult{}, fmt.Errorf("native plugin binary path %q must not reference plugin.json", opts.binRel)
		}
	}

	forStage := opts.stageDir != ""
	var res nativeWalkResult
	var records []string
	var pkgFiles []pkgFileDigest
	remaining := maxTotalBytes

	var walk func(curDir string, depth int) error
	walk = func(curDir string, depth int) error {
		if depth > maxDepth {
			return fmt.Errorf("native plugin directory exceeds maximum nesting depth (%d)", maxDepth)
		}
		f, err := openDirNoFollow(curDir)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		for {
			entries, readErr := f.ReadDir(64)
			for _, de := range entries {
				res.entryCount++
				if res.entryCount > maxEntries {
					return fmt.Errorf("native plugin package exceeds entry count limit (%d)", maxEntries)
				}
				full := filepath.Join(curDir, de.Name())
				rel, rErr := filepath.Rel(absDir, full)
				if rErr != nil {
					return rErr
				}
				slashRel := filepath.ToSlash(rel)
				typ := de.Type()
				switch {
				case typ&os.ModeSymlink != 0:
					target, lErr := handleStageSymlink(opts.stageDir, absDir, full, slashRel)
					if lErr != nil {
						return lErr
					}
					res.symlinkRels = append(res.symlinkRels, slashRel)
					records = append(records, formatDirDigestRecord('L', slashRel, filepath.ToSlash(target)))
				case de.IsDir():
					if forStage {
						if err := os.MkdirAll(filepath.Join(opts.stageDir, rel), 0o700); err != nil {
							return err
						}
					}
					records = append(records, formatDirDigestRecord('D', slashRel, ""))
					if err := walk(full, depth+1); err != nil {
						return err
					}
				case typ.IsRegular():
					isMainBin := cleanBinRel != "" && filepath.Clean(rel) == cleanBinRel
					limit := remaining
					if isMainBin && maxBinBytes < limit {
						limit = maxBinBytes
					}
					if limit < 0 {
						return errors.New("native plugin package exceeds total size limit")
					}
					dstPath := ""
					if forStage {
						dstPath = filepath.Join(opts.stageDir, rel)
					}
					copied, sum, sErr := copyAndHashRegularFile(full, dstPath, isMainBin, limit, forStage)
					if sErr != nil {
						return fmt.Errorf("verify native package file %q: %w", slashRel, sErr)
					}
					remaining -= copied
					res.totalBytes += copied
					if remaining < 0 || res.totalBytes > maxTotalBytes {
						return errors.New("native plugin package exceeds total size limit")
					}
					if isMainBin {
						res.binSHA256 = sum
						res.binSize = copied
						res.binVerified = true
					}
					if opts.expectedDescSHA256 != "" && slashRel == "plugin.json" {
						if !strings.EqualFold(sum, opts.expectedDescSHA256) {
							return fmt.Errorf("native plugin descriptor changed during verification (expected sha256 %s, got %s)", opts.expectedDescSHA256, sum)
						}
						res.descVerified = true
					}
					records = append(records, formatDirDigestRecord('F', slashRel, sum))
					pkgFiles = append(pkgFiles, pkgFileDigest{slashRel: slashRel, sum: sum})
				default:
					return fmt.Errorf("unsupported non-regular file %q in native plugin directory", slashRel)
				}
			}
			if readErr == io.EOF {
				return nil
			}
			if readErr != nil {
				return readErr
			}
		}
	}

	if err := walk(absDir, 0); err != nil {
		return nativeWalkResult{}, err
	}
	if opts.expectedDescSHA256 != "" && !res.descVerified {
		return nativeWalkResult{}, errors.New("native plugin descriptor plugin.json not found during verification")
	}
	if cleanBinRel != "" && !res.binVerified {
		return nativeWalkResult{}, fmt.Errorf("native plugin binary %q not found during verification", opts.binRel)
	}
	if !forStage && len(res.symlinkRels) > 0 {
		if err := verifyStagedSymlinks(absDir, res.symlinkRels); err != nil {
			return nativeWalkResult{}, err
		}
	}
	res.dirSHA256 = finalizeDirDigest(records)
	if len(res.symlinkRels) == 0 {
		res.packageSHA256 = finalizePackageDigest(pkgFiles)
	}
	return res, nil
}

func nativeDirDigest(dir string) (string, error) {
	res, err := walkNativePackage(nativeWalkOpts{pluginDir: dir})
	if err != nil {
		return "", err
	}
	return res.dirSHA256, nil
}

func removeStageDirWithRetry(stageDir string, logs *logBuffer) {
	delays := [...]time.Duration{0, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond, 160 * time.Millisecond}
	var lastErr error
	for _, d := range delays {
		if d > 0 {
			time.Sleep(d)
		}
		if err := os.RemoveAll(stageDir); err == nil {
			return
		} else {
			lastErr = err
		}
	}
	if logs != nil && lastErr != nil {
		logs.Append(fmt.Sprintf("warning: failed to remove native staging dir %q: %v", stageDir, lastErr))
	}
}

func readNativeDescriptor(jsonPath string) (nativeDescriptorInfo, error) {
	raw, err := readRegularFileBounded(jsonPath, maxNativeDescriptorBytes)
	if err != nil {
		return nativeDescriptorInfo{}, err
	}
	descSum := sha256.Sum256(raw)
	info := nativeDescriptorInfo{
		descSHA256: hex.EncodeToString(descSum[:]),
	}
	if err := json.Unmarshal(raw, &info.desc); err != nil {
		return info, fmt.Errorf("parse plugin.json: %w", err)
	}
	info.desc.UUID = strings.TrimSpace(info.desc.UUID)
	info.desc.Name = strings.TrimSpace(info.desc.Name)
	if info.desc.UUID == "" || info.desc.Name == "" {
		return info, errors.New("plugin.json requires non-empty uuid and name")
	}

	platformKey := runtime.GOOS + "/" + runtime.GOARCH
	relBin := strings.TrimSpace(info.desc.Binaries[platformKey])
	if relBin == "" {
		return info, fmt.Errorf("plugin.json does not specify a binary for %s", platformKey)
	}

	dirAbs, err := filepath.Abs(filepath.Dir(jsonPath))
	if err != nil {
		return info, err
	}
	info.dirAbs = dirAbs
	if filepath.IsAbs(relBin) {
		return info, fmt.Errorf("plugin.json binary path %q must be relative to plugin directory", relBin)
	}
	binAbs := filepath.Clean(filepath.Join(dirAbs, filepath.FromSlash(relBin)))
	if !netguard.IsSubpath(dirAbs, binAbs) {
		return info, fmt.Errorf("plugin.json binary path %q escapes plugin directory", relBin)
	}
	binRel, err := filepath.Rel(dirAbs, binAbs)
	if err != nil {
		return info, err
	}
	info.binAbs = binAbs
	info.binRel = binRel
	return info, nil
}

func hashNativePackage(info *nativeDescriptorInfo) error {
	res, err := walkNativePackage(nativeWalkOpts{
		pluginDir:          info.dirAbs,
		binRel:             info.binRel,
		expectedDescSHA256: info.descSHA256,
	})
	if err != nil {
		return fmt.Errorf("hash native package %s: %w", info.dirAbs, err)
	}
	info.binSHA256 = res.binSHA256
	info.binSize = res.binSize
	info.dirSHA256 = res.dirSHA256
	info.packageSHA256 = res.packageSHA256
	return nil
}

func parseNativeDescriptor(jsonPath string) (nativeDescriptorInfo, error) {
	info, err := readNativeDescriptor(jsonPath)
	if err != nil {
		return info, err
	}
	if err := hashNativePackage(&info); err != nil {
		return info, err
	}
	return info, nil
}

func fileSHA256(path string) (string, error) {
	sum, _, err := fileSHA256AndSize(path, -1)
	return sum, err
}

// fileSHA256AndSize hashes a regular file without following symlinks.
// A negative maxBytes disables the byte limit; maxBytes == 0 permits only empty files.
func fileSHA256AndSize(path string, maxBytes int64) (string, int64, error) {
	f, fi, err := openRegularNoFollow(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	var src io.Reader = f
	if maxBytes >= 0 {
		if fi.Size() > maxBytes {
			return "", 0, fmt.Errorf("file size %d exceeds maximum allowed %d bytes", fi.Size(), maxBytes)
		}
		limit := int64(math.MaxInt64)
		if maxBytes < math.MaxInt64 {
			limit = maxBytes + 1
		}
		src = io.LimitReader(f, limit)
	}
	h := sha256.New()
	n, err := io.Copy(h, src)
	if err != nil {
		return "", n, err
	}
	if maxBytes >= 0 && n > maxBytes {
		return "", n, fmt.Errorf("file exceeds maximum allowed %d bytes", maxBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

type nativeTimerHandle struct {
	cancel context.CancelFunc
}

type verifiedNativeExec struct {
	execPath   string
	afterStart func()
	cleanup    func()
}

type nativeBackend struct {
	mgr   *Manager
	entry *pluginEntry

	cmd           *exec.Cmd
	conn          net.Conn
	doneCh        chan struct{}
	cleanupExec   func()
	manifestReady atomic.Bool

	writeMu sync.Mutex
	nextID  atomic.Uint64

	pendMu  sync.Mutex
	pending map[uint64]chan *pluginv1.PluginEnvelope
	closed  bool

	timersMu sync.Mutex
	timers   map[string]nativeTimerHandle

	configActionMu      sync.Mutex
	overridesMu         sync.RWMutex
	activeConfigReqID   uint64
	activeFileOverrides map[string]string

	lifeCtx    context.Context
	lifeCancel context.CancelFunc
}

func resolveNativeWorkDir(mgr *Manager, entry *pluginEntry, desc NativeDescriptor, binPath string) string {
	fallback := filepath.Dir(binPath)
	if mgr == nil || len(mgr.opts.PluginWorkDirs) == 0 {
		return fallback
	}
	uuid := strings.TrimSpace(desc.UUID)
	if uuid == "" && entry != nil {
		uuid = strings.TrimSpace(entry.uuid)
	}
	if uuid == "" {
		return fallback
	}
	for k, dir := range mgr.opts.PluginWorkDirs {
		if strings.EqualFold(strings.TrimSpace(k), uuid) {
			trimmed := strings.TrimSpace(dir)
			if trimmed == "" {
				return fallback
			}
			if err := os.MkdirAll(trimmed, 0o755); err != nil {
				return fallback
			}
			return trimmed
		}
	}
	return fallback
}

func (b *nativeBackend) allowHostCalls() {
	b.manifestReady.Store(true)
}

func startNativeBackendWithPrepared(mgr *Manager, entry *pluginEntry, info nativeDescriptorInfo, prep *verifiedNativeExec) (*nativeBackend, *pluginv1.Manifest, *pluginv1.APIError, error) {
	desc := info.desc
	prepOwned := false
	defer func() {
		if prep.afterStart != nil {
			prep.afterStart()
		}
		if !prepOwned && prep.cleanup != nil {
			prep.cleanup()
		}
	}()

	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, nil, nil, fmt.Errorf("generate ipc token: %w", err)
	}
	token := hex.EncodeToString(tokenBytes)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("listen loopback ipc: %w", err)
	}
	defer func() { _ = ln.Close() }()

	args := make([]string, 0, len(desc.Args)+1)
	args = append(args, "--towncrier-plugin")
	args = append(args, desc.Args...)

	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(lifeCtx, prep.execPath, args...)
	cmd.Dir = resolveNativeWorkDir(mgr, entry, desc, prep.execPath)
	cmd.Env = append(os.Environ(),
		pluginsdk.EnvIPCAddr+"="+ln.Addr().String(),
		pluginsdk.EnvIPCToken+"="+token,
	)
	hideConsoleWindow(cmd)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		lifeCancel()
		return nil, nil, nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		lifeCancel()
		return nil, nil, nil, fmt.Errorf("stderr pipe: %w", err)
	}

	startErr := cmd.Start()
	if prep.afterStart != nil {
		prep.afterStart()
	}
	if startErr != nil {
		lifeCancel()
		return nil, nil, nil, fmt.Errorf("start native plugin: %w", startErr)
	}

	b := &nativeBackend{
		mgr:         mgr,
		entry:       entry,
		cmd:         cmd,
		doneCh:      make(chan struct{}),
		cleanupExec: prep.cleanup,
		pending:     make(map[uint64]chan *pluginv1.PluginEnvelope),
		timers:      make(map[string]nativeTimerHandle),
		lifeCtx:     lifeCtx,
		lifeCancel:  lifeCancel,
	}
	prepOwned = true

	go pipeOutputToLogs(stdoutPipe, entry.logs, "stdout")
	go pipeOutputToLogs(stderrPipe, entry.logs, "stderr")

	acceptCh := make(chan net.Conn, 1)
	acceptErrCh := make(chan error, 1)
	go func() {
		if tcpLn, ok := ln.(*net.TCPListener); ok {
			_ = tcpLn.SetDeadline(time.Now().Add(nativeHandshakeTimeout))
		}
		c, aErr := ln.Accept()
		if aErr != nil {
			acceptErrCh <- aErr
			return
		}
		acceptCh <- c
	}()

	var conn net.Conn
	select {
	case conn = <-acceptCh:
	case aErr := <-acceptErrCh:
		_ = b.Close()
		return nil, nil, nil, fmt.Errorf("native plugin did not connect within %s: %w", nativeHandshakeTimeout, aErr)
	}
	b.conn = conn

	_ = conn.SetDeadline(time.Now().Add(nativeHandshakeTimeout))
	maj, minHost, gotToken, err := pluginsdk.ReadPreamble(conn)
	if err != nil {
		_ = b.Close()
		return nil, nil, nil, fmt.Errorf("read native plugin handshake: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(gotToken), []byte(token)) != 1 {
		_ = pluginsdk.WriteFrame(conn, NewHandshakeResponse(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "Invalid native plugin IPC bearer token",
		}))
		_ = b.Close()
		return nil, nil, nil, errors.New("native plugin IPC token mismatch")
	}

	verErr := CheckVersion(uint32(maj), uint32(minHost))
	if writeErr := pluginsdk.WriteFrame(conn, NewHandshakeResponse(verErr)); writeErr != nil {
		_ = b.Close()
		return nil, nil, verErr, fmt.Errorf("write handshake response: %w", writeErr)
	}
	if verErr != nil {
		_ = b.Close()
		return nil, nil, verErr, errors.New(verErr.GetMessage())
	}
	_ = conn.SetDeadline(time.Time{})

	go b.readLoop()
	go b.waitProcess()

	resp, err := b.Dispatch(lifeCtx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_GetManifest{GetManifest: &pluginv1.GetManifestRequest{}},
	})
	if err != nil {
		_ = b.Close()
		return nil, nil, nil, fmt.Errorf("get manifest: %w", err)
	}
	mResp := resp.GetManifest()
	if mResp == nil {
		_ = b.Close()
		return nil, nil, nil, errors.New("native plugin returned unexpected response to GetManifest")
	}
	if mResp.GetError() != nil {
		apiErr := mResp.GetError()
		_ = b.Close()
		return nil, nil, apiErr, errors.New(apiErr.GetMessage())
	}
	manifest := mResp.GetManifest()
	gotUUID := strings.TrimSpace(manifest.GetUuid())
	if manifest == nil || gotUUID == "" {
		apiErr := &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "Native plugin returned empty manifest UUID",
		}
		_ = b.Close()
		return nil, nil, apiErr, errors.New(apiErr.GetMessage())
	}
	if gotUUID != desc.UUID {
		apiErr := &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: fmt.Sprintf("Native plugin manifest UUID %q does not match trusted descriptor UUID %q", gotUUID, desc.UUID),
		}
		_ = b.Close()
		return nil, nil, apiErr, errors.New(apiErr.GetMessage())
	}
	if apiErr := CheckCapabilities(manifest.GetRequiredCapabilities()); apiErr != nil {
		_ = b.Close()
		return nil, manifest, apiErr, errors.New(apiErr.GetMessage())
	}
	if apiErr := ValidateManifest(manifest); apiErr != nil {
		_ = b.Close()
		return nil, manifest, apiErr, errors.New(apiErr.GetMessage())
	}

	return b, manifest, nil, nil
}

func pipeOutputToLogs(r io.Reader, logs *logBuffer, stream string) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 64*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			logs.Append("[" + stream + "] " + line)
		}
	}
}

func (b *nativeBackend) readLoop() {
	defer b.handleDisconnect()
	defer recoverPluginPanic(b.entry, b.mgr, "native.readLoop", nil)
	for {
		var pEnv pluginv1.PluginEnvelope
		if err := pluginsdk.ReadFrame(b.conn, &pEnv); err != nil {
			return
		}

		switch pEnv.Payload.(type) {
		case *pluginv1.PluginEnvelope_Ack,
			*pluginv1.PluginEnvelope_Manifest,
			*pluginv1.PluginEnvelope_UiSnapshot,
			*pluginv1.PluginEnvelope_UiPatch,
			*pluginv1.PluginEnvelope_RunActionResponse,
			*pluginv1.PluginEnvelope_BeforeTtsResponse,
			*pluginv1.PluginEnvelope_GetOverlayAssetResponse:
			b.pendMu.Lock()
			ch, ok := b.pending[pEnv.GetRequestId()]
			if ok {
				delete(b.pending, pEnv.GetRequestId())
			}
			b.pendMu.Unlock()
			b.overridesMu.Lock()
			if b.activeConfigReqID != 0 && pEnv.GetRequestId() == b.activeConfigReqID {
				b.activeFileOverrides = nil
				b.activeConfigReqID = 0
			}
			b.overridesMu.Unlock()
			if ok && ch != nil {
				ch <- &pEnv
			}
		default:
			envCopy := &pEnv
			if !b.manifestReady.Load() {
				_ = b.writeEnvelope(&pluginv1.HostEnvelope{
					RequestId: envCopy.GetRequestId(),
					Payload: &pluginv1.HostEnvelope_HostCallResponse{
						HostCallResponse: hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "host calls are not permitted before plugin manifest verification completes"),
					},
				})
				continue
			}
			callCtx := b.lifeCtx
			if _, isExport := envCopy.Payload.(*pluginv1.PluginEnvelope_SaveExportFile); isExport {
				b.overridesMu.RLock()
				if len(b.activeFileOverrides) > 0 {
					callCtx = context.WithValue(callCtx, configActionFileOverridesContextKey{}, maps.Clone(b.activeFileOverrides))
				}
				b.overridesMu.RUnlock()
			}
			go func() {
				defer recoverPluginPanic(b.entry, b.mgr, "native.hostCall", nil)
				resp := b.mgr.handleHostCall(callCtx, b.entry, envCopy)
				_ = b.writeEnvelope(&pluginv1.HostEnvelope{
					RequestId: envCopy.GetRequestId(),
					Payload:   &pluginv1.HostEnvelope_HostCallResponse{HostCallResponse: resp},
				})
			}()
		}
	}
}

func (b *nativeBackend) waitProcess() {
	defer close(b.doneCh)
	defer recoverPluginPanic(b.entry, b.mgr, "native.waitProcess", nil)
	err := b.cmd.Wait()
	b.pendMu.Lock()
	intentional := b.closed
	b.pendMu.Unlock()
	if !intentional {
		msg := "Native plugin process exited unexpectedly"
		if err != nil {
			msg = fmt.Sprintf("Native plugin process exited unexpectedly: %v", err)
		}
		b.entry.logs.Append(msg)
		b.entry.setError(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
			Message: msg,
		})
		b.mgr.notifyStatusChange()
	}
}

func (b *nativeBackend) handleDisconnect() {
	b.pendMu.Lock()
	for id, ch := range b.pending {
		close(ch)
		delete(b.pending, id)
	}
	b.pendMu.Unlock()
}

func (b *nativeBackend) writeEnvelope(env *pluginv1.HostEnvelope) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if b.conn == nil {
		return errors.New("native plugin connection is nil")
	}
	return pluginsdk.WriteFrame(b.conn, env)
}

func (b *nativeBackend) Dispatch(ctx context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
	if env == nil {
		return nil, errors.New("nil HostEnvelope")
	}
	reqID := b.nextID.Add(1)
	if _, isCfg := env.Payload.(*pluginv1.HostEnvelope_OnConfigAction); isCfg {
		b.configActionMu.Lock()
		defer b.configActionMu.Unlock()
		if ov, ok := ctx.Value(configActionFileOverridesContextKey{}).(map[string]string); ok && len(ov) > 0 {
			b.overridesMu.Lock()
			b.activeConfigReqID = reqID
			b.activeFileOverrides = maps.Clone(ov)
			b.overridesMu.Unlock()
			defer func() {
				b.overridesMu.Lock()
				if b.activeConfigReqID == reqID {
					b.activeFileOverrides = nil
					b.activeConfigReqID = 0
				}
				b.overridesMu.Unlock()
			}()
		}
	}
	env.RequestId = reqID

	timeout := nativeCallTimeout
	switch env.Payload.(type) {
	case *pluginv1.HostEnvelope_OnConfigAction:
		timeout = nativeConfigTimeout
	case *pluginv1.HostEnvelope_RunAction:
		timeout = nativeActionTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ch := make(chan *pluginv1.PluginEnvelope, 1)
	b.pendMu.Lock()
	if b.closed {
		b.pendMu.Unlock()
		return nil, errors.New("native plugin backend is closed")
	}
	b.pending[reqID] = ch
	b.pendMu.Unlock()

	if err := b.writeEnvelope(env); err != nil {
		b.pendMu.Lock()
		delete(b.pending, reqID)
		b.pendMu.Unlock()
		return nil, err
	}

	select {
	case resp, ok := <-ch:
		if !ok || resp == nil {
			return nil, errors.New("native plugin disconnected while awaiting response")
		}
		return resp, nil
	case <-callCtx.Done():
		b.pendMu.Lock()
		delete(b.pending, reqID)
		b.pendMu.Unlock()
		return nil, callCtx.Err()
	}
}

func (b *nativeBackend) SetTimer(timerID, ctxStr string, intervalMs uint32) *pluginv1.APIError {
	cleanID := strings.TrimSpace(timerID)
	if cleanID == "" {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "timer_id cannot be empty",
		}
	}

	b.timersMu.Lock()
	defer b.timersMu.Unlock()

	if old, exists := b.timers[cleanID]; exists {
		old.cancel()
		delete(b.timers, cleanID)
	}
	if intervalMs == 0 {
		return nil
	}
	if len(b.timers) >= maxTimersPerPlugin {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_RATE_LIMITED,
			Message: fmt.Sprintf("plugin timer limit (%d) exceeded", maxTimersPerPlugin),
		}
	}

	interval := max(time.Duration(intervalMs)*time.Millisecond, minTimerInterval)
	tCtx, cancel := context.WithCancel(b.lifeCtx)
	b.timers[cleanID] = nativeTimerHandle{cancel: cancel}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-tCtx.Done():
				return
			case <-ticker.C:
				_, err := b.Dispatch(tCtx, &pluginv1.HostEnvelope{
					Payload: &pluginv1.HostEnvelope_OnTimer{
						OnTimer: &pluginv1.OnTimerRequest{
							TimerId: cleanID,
							Context: ctxStr,
						},
					},
				})
				if err != nil && tCtx.Err() == nil {
					b.entry.logs.Append("timer error: " + err.Error())
				}
			}
		}
	}()
	return nil
}

func (b *nativeBackend) Close() error {
	b.timersMu.Lock()
	for id, h := range b.timers {
		h.cancel()
		delete(b.timers, id)
	}
	b.timersMu.Unlock()

	b.pendMu.Lock()
	alreadyClosed := b.closed
	b.closed = true
	b.pendMu.Unlock()
	if alreadyClosed {
		return nil
	}

	if b.conn != nil {
		// Arm the write deadline before taking writeMu so an already-stalled writeEnvelope unblocks promptly.
		_ = b.conn.SetWriteDeadline(time.Now().Add(250 * time.Millisecond))
		b.writeMu.Lock()
		_ = b.conn.SetWriteDeadline(time.Now().Add(250 * time.Millisecond))
		_ = pluginsdk.WriteFrame(b.conn, &pluginv1.HostEnvelope{
			RequestId: b.nextID.Add(1),
			Payload:   &pluginv1.HostEnvelope_Shutdown{Shutdown: &pluginv1.ShutdownRequest{}},
		})
		_ = b.conn.SetWriteDeadline(time.Time{})
		b.writeMu.Unlock()
	}

	select {
	case <-b.doneCh:
	case <-time.After(nativeShutdownTimeout):
		if b.cmd != nil && b.cmd.Process != nil {
			_ = b.cmd.Process.Kill()
		}
		if b.lifeCancel != nil {
			b.lifeCancel()
		}
		select {
		case <-b.doneCh:
		case <-time.After(500 * time.Millisecond):
		}
	}

	if b.conn != nil {
		_ = b.conn.Close()
	}
	if b.lifeCancel != nil {
		b.lifeCancel()
	}
	if b.cleanupExec != nil {
		b.cleanupExec()
	}
	return nil
}
