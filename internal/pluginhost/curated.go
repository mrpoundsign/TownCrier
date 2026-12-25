package pluginhost

import (
	"archive/zip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

// CuratedPlatformWASM identifies cross-platform curated WebAssembly plugin releases.
const CuratedPlatformWASM = "wasm"

//go:embed catalog/public.key
var catalogKey string

type CuratedRelease struct {
	UUID        string `json:"uuid"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Platform    string `json:"platform"`
	URL         string `json:"url"`
	SHA256      string `json:"sha256"`
	Description string `json:"description,omitempty"`
	Author      string `json:"author,omitempty"`
	IconURL     string `json:"icon_url,omitempty"`
	Homepage    string `json:"homepage,omitempty"`
}

// IsWASM reports whether the curated release ships as a standalone cross-platform .wasm module.
func (e CuratedRelease) IsWASM() bool {
	return strings.EqualFold(strings.TrimSpace(e.Platform), CuratedPlatformWASM)
}

func validOptionalHTTPSURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") && u.Host != "" && u.User == nil
}

func verifyCatalog(raw []byte) ([]CuratedRelease, error) {
	var env struct{ Payload, Signature []byte }
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	key, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(catalogKey))
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, env.Payload, env.Signature) {
		return nil, errors.New("invalid catalog signature")
	}
	var entries []CuratedRelease
	if err := json.Unmarshal(env.Payload, &entries); err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !filepath.IsLocal(e.UUID) || filepath.Base(e.UUID) != e.UUID || strings.ContainsAny(e.UUID, "/\\:") || e.Name == "" || e.Version == "" || !strings.HasPrefix(e.URL, "https://") {
			return nil, errors.New("invalid catalog entry")
		}
		if !validOptionalHTTPSURL(e.IconURL) || !validOptionalHTTPSURL(e.Homepage) {
			return nil, errors.New("invalid catalog entry")
		}
		digest, err := hex.DecodeString(e.SHA256)
		if err != nil || len(digest) != sha256.Size {
			return nil, errors.New("invalid catalog digest")
		}
	}
	return entries, nil
}

var curatedHTTPClient = netguard.NewDownloadHTTPClient()

func fetchCurated(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return curatedHTTPClient.Do(req)
}

func CuratedCatalog(ctx context.Context) ([]CuratedRelease, error) {
	start := time.Now()
	elapsed := func() time.Duration { return time.Since(start).Round(time.Millisecond) }

	resp, err := fetchCurated(ctx, "https://github.com/mrpoundsign/TownCrier-Plugins/releases/latest/download/catalog.json")
	if err != nil {
		log.Printf("[CuratedCatalog] fetch failed after %v: %v", elapsed(), err)
		return nil, fmt.Errorf("fetch curated plugin catalog: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	host := ""
	if resp.Request != nil && resp.Request.URL != nil {
		host = resp.Request.URL.Host
	}
	if resp.StatusCode != http.StatusOK {
		log.Printf("[CuratedCatalog] unexpected HTTP status %s after %v (host=%s)", resp.Status, elapsed(), host)
		return nil, fmt.Errorf("fetch curated plugin catalog: unexpected HTTP status %s", resp.Status)
	}

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if readErr != nil {
		log.Printf("[CuratedCatalog] read body failed after %v: %v", elapsed(), readErr)
		return nil, readErr
	}
	if len(data) > 1<<20 {
		log.Printf("[CuratedCatalog] catalog too large (%d bytes) after %v", len(data), elapsed())
		return nil, errors.New("catalog too large")
	}
	entries, verifyErr := verifyCatalog(data)
	if verifyErr != nil {
		log.Printf("[CuratedCatalog] verify live catalog failed after %v: %v", elapsed(), verifyErr)
		return nil, verifyErr
	}
	return entries, nil
}

func packageDigest(dir string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unexpected file type at %s", path)
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		sum, err := fileSHA256(path)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(h, "%s\x00%s\n", filepath.ToSlash(rel), sum)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

func unpackCurated(archive, dir string) error {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer func() { _ = z.Close() }()
	var remaining int64 = 512 << 20
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		local, err := filepath.Localize(name)
		if err != nil || !filepath.IsLocal(local) || strings.ContainsAny(name, "\\:") {
			return errors.New("invalid archive path")
		}
		p := filepath.Join(dir, local)
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(p, 0755); err != nil {
				return err
			}
			continue
		}
		if !f.Mode().IsRegular() || f.UncompressedSize64 > uint64(remaining) {
			return errors.New("invalid archive entry")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			return err
		}
		if err := copyZipFile(f, p); err != nil {
			return err
		}
		remaining -= int64(f.UncompressedSize64)
	}
	return nil
}
func copyZipFile(f *zip.File, path string) error {
	src, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
}

func downloadVerifiedCurated(ctx context.Context, rawURL, dstPath, wantSHA256 string, maxBytes int64) error {
	resp, err := fetchCurated(ctx, rawURL)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: %s", resp.Status)
	}
	out, err := os.Create(dstPath)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, maxBytes+1))
	if err := errors.Join(copyErr, out.Close()); err != nil {
		return err
	}
	if n > maxBytes || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), wantSHA256) {
		return errors.New("archive SHA-256 verification failed")
	}
	return nil
}

func (m *Manager) probeWASMManifest(path string) (*pluginv1.Manifest, error) {
	wasmBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	probe := &pluginEntry{
		mgr:     m,
		name:    filepath.Base(path),
		runtime: pluginv1.RuntimeKind_RUNTIME_KIND_WASM,
		path:    path,
		logs:    &logBuffer{},
	}
	be, manifest, apiErr, err := newWasmBackend(m, probe, path, wasmBytes)
	if be != nil {
		_ = be.Close()
	}
	if apiErr != nil {
		return manifest, errors.New(apiErr.GetMessage())
	}
	if err != nil {
		return manifest, err
	}
	return manifest, nil
}

func checkCuratedManifestMatch(manifest *pluginv1.Manifest, wantUUID, wantVersion string) error {
	if manifest == nil || manifest.GetUuid() != wantUUID || manifest.GetVersion() != wantVersion {
		return errors.New("release manifest differs from catalog")
	}
	return nil
}

func (m *Manager) verifyWASMStage(stagePath, wantUUID, wantVersion string) error {
	manifest, err := m.probeWASMManifest(stagePath)
	if err != nil {
		return err
	}
	return checkCuratedManifestMatch(manifest, wantUUID, wantVersion)
}

func (m *Manager) wasmUUIDByPath(path string) string {
	clean := filepath.Clean(path)
	m.mu.RLock()
	for _, ent := range m.entries {
		if ent.runtime == pluginv1.RuntimeKind_RUNTIME_KIND_WASM && filepath.Clean(ent.path) == clean && ent.uuid != "" {
			uuid := ent.uuid
			m.mu.RUnlock()
			return uuid
		}
	}
	m.mu.RUnlock()

	manifest, _ := m.probeWASMManifest(clean)
	if manifest == nil {
		return ""
	}
	return strings.TrimSpace(manifest.GetUuid())
}

func (m *Manager) InstallCurated(ctx context.Context, e CuratedRelease, approvedManualDir string) (installErr error) {
	if !e.IsWASM() && e.Platform != runtime.GOOS+"/"+runtime.GOARCH {
		return errors.New("unsupported platform")
	}
	entries, err := CuratedCatalog(ctx)
	if err != nil {
		return err
	}
	found := slices.Contains(entries, e)
	if !found {
		return errors.New("selected release has changed; reopen the catalog")
	}
	if m.opts.BaseDir == "" || (!e.IsWASM() && m.opts.Callbacks.UpdateConfig == nil) {
		return errors.New("plugin storage unavailable")
	}
	if err := os.MkdirAll(m.opts.BaseDir, 0755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(m.opts.BaseDir, ".curated-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	if e.IsWASM() {
		stagePath := filepath.Join(tmp, "plugin.wasm")
		if err := downloadVerifiedCurated(ctx, e.URL, stagePath, e.SHA256, 64<<20); err != nil {
			return err
		}
		if err := m.verifyWASMStage(stagePath, e.UUID, e.Version); err != nil {
			return err
		}
		dest := filepath.Join(m.opts.BaseDir, "wasm", e.UUID+".wasm")
		return m.activateCuratedWASM(e.UUID, stagePath, dest, approvedManualDir)
	}

	archive := filepath.Join(tmp, "release.zip")
	if err := downloadVerifiedCurated(ctx, e.URL, archive, e.SHA256, 256<<20); err != nil {
		return err
	}
	stage := filepath.Join(tmp, "package")
	if err := unpackCurated(archive, stage); err != nil {
		return err
	}
	desc, bin, binHash, err := parseNativeDescriptor(filepath.Join(stage, "plugin.json"))
	if err != nil {
		return err
	}
	if desc.UUID != e.UUID || desc.Version != e.Version {
		return errors.New("release manifest differs from catalog")
	}
	sum, err := packageDigest(stage)
	if err != nil {
		return err
	}
	dest := filepath.Join(m.opts.BaseDir, "native", e.UUID)
	rel, err := filepath.Rel(stage, bin)
	if err != nil {
		return err
	}
	pin := config.TrustedNativePlugin{PackageSHA256: sum, SHA256: binHash, BinaryPath: filepath.Join(dest, rel), ApprovedAt: time.Now().UTC().Format(time.RFC3339)}
	return m.activateCurated(e.UUID, stage, dest, pin, approvedManualDir)
}

// ManualCuratedInstall identifies the manual installation the user would be replacing.
func (m *Manager) ManualCuratedInstall(uuid string) (string, error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	return m.manualCuratedInstall(uuid)
}

func (m *Manager) manualCuratedInstall(uuid string) (string, error) {
	cfg := m.currentConfig()
	if cfg == nil || m.closed {
		return "", errors.New("plugin manager unavailable")
	}
	native := filepath.Join(m.BaseDir(), "native")
	dest := filepath.Join(native, uuid)
	wasmDir := filepath.Join(m.BaseDir(), "wasm")
	destWasm := filepath.Join(wasmDir, uuid+".wasm")
	var manual string
	wasmPaths, paths := discoverPlugins(m.BaseDir(), cfg.Plugins.ExtraPaths)
	for _, p := range paths {
		dir := filepath.Dir(p)
		if dir == dest && cfg.Plugins.TrustedNative[uuid].PackageSHA256 != "" {
			continue
		}
		// Identification only needs the UUID, even if an old executable has gone missing.
		raw, err := os.ReadFile(p)
		var d NativeDescriptor
		if err != nil || json.Unmarshal(raw, &d) != nil || strings.TrimSpace(d.UUID) != uuid {
			continue
		}
		if filepath.Dir(dir) != native {
			return "", fmt.Errorf("plugin is registered from %s; remove that external registration before installing", dir)
		}
		if manual != "" && manual != dir {
			return "", fmt.Errorf("multiple manual installations found at %s and %s", manual, dir)
		}
		manual = dir
	}
	for _, wp := range wasmPaths {
		cleanWP := filepath.Clean(wp)
		if cleanWP == filepath.Clean(destWasm) {
			continue
		}
		if m.wasmUUIDByPath(cleanWP) != uuid {
			continue
		}
		if !netguard.IsSubpath(wasmDir, cleanWP) {
			return "", fmt.Errorf("plugin is registered from %s; remove that external registration before installing", cleanWP)
		}
		if manual != "" && manual != cleanWP {
			return "", fmt.Errorf("multiple manual installations found at %s and %s", manual, cleanWP)
		}
		manual = cleanWP
	}
	_, err := os.Lstat(dest)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err == nil && manual != dest && (manual != "" || cfg.Plugins.TrustedNative[uuid].PackageSHA256 == "") {
		return "", fmt.Errorf("catalog destination already occupied: %s", dest)
	}
	return manual, nil
}

func (m *Manager) swapCuratedInstall(uuid, stage, dest, approvedManual string, isWASM bool, onMoved func() error) (installErr error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.mu.RLock()
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return errors.New("plugin manager is closed")
	}
	manual, err := m.manualCuratedInstall(uuid)
	if err != nil {
		return err
	}
	if manual != approvedManual {
		return errors.New("the existing installation changed; select Install again to review it")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	source := dest
	backupRoot := m.BaseDir()
	if manual != "" {
		source = manual
		backupRoot = filepath.Join(m.BaseDir(), "manual-backups")
		if err := os.MkdirAll(backupRoot, 0755); err != nil {
			return err
		}
	}
	sourceIsWASM := isWASM
	if manual != "" {
		if info, statErr := os.Stat(source); statErr == nil {
			sourceIsWASM = !info.IsDir()
		}
	}
	_, err = os.Lstat(source)
	var backup string
	if err == nil {
		backupDir, err := os.MkdirTemp(backupRoot, "."+uuid+"-")
		if err != nil {
			return err
		}
		backup = filepath.Join(backupDir, filepath.Base(source))
		defer func() {
			if installErr == nil && manual == "" {
				_ = os.RemoveAll(backupDir)
			} else {
				_ = os.Remove(backupDir)
			} // Remove only empty directories when retaining a backup.
		}()
	} else if !os.IsNotExist(err) {
		return err
	}

	cleanSource := filepath.Clean(source)
	cleanDest := filepath.Clean(dest)
	cleanSourceJSON := filepath.Clean(filepath.Join(source, "plugin.json"))
	cleanDestJSON := filepath.Clean(filepath.Join(dest, "plugin.json"))
	var toStop []*pluginEntry
	m.mu.Lock()
	for k, ent := range m.entries {
		if ent == nil {
			continue
		}
		ent.mu.RLock()
		entUUID := ent.uuid
		entPath := filepath.Clean(ent.path)
		ent.mu.RUnlock()
		if k == uuid || entUUID == uuid || entPath == cleanSource || entPath == cleanDest || entPath == cleanSourceJSON || entPath == cleanDestJSON {
			toStop = append(toStop, ent)
			delete(m.entries, k)
		}
	}
	m.mu.Unlock()
	for _, ent := range toStop {
		stopEntry(ent)
	}

	swapped := false
	defer func() {
		livePath := source
		liveIsWASM := sourceIsWASM
		if swapped && installErr == nil {
			livePath = dest
			liveIsWASM = isWASM
		}
		cfg := m.currentConfig()
		if cfg != nil && !cfg.Plugins.Enabled {
			m.notifyStatusChange()
			return
		}
		if _, statErr := os.Stat(livePath); os.IsNotExist(statErr) {
			m.notifyStatusChange()
			return
		}
		loadPath := livePath
		if !liveIsWASM {
			loadPath = filepath.Join(livePath, "plugin.json")
		}
		var newEnt *pluginEntry
		if liveIsWASM {
			newEnt = m.loadWasmEntry(loadPath, cfg)
		} else {
			newEnt = m.loadNativeEntry(loadPath, cfg)
		}
		newKey := newEnt.uuid
		if newKey == "" {
			newKey = "err:" + loadPath
		}
		m.mu.Lock()
		if existing, exists := m.entries[newKey]; exists {
			existing.mu.RLock()
			existingPath := existing.path
			existing.mu.RUnlock()
			m.mu.Unlock()
			stopEntry(newEnt)
			msg := fmt.Sprintf("plugin UUID collision: %q is already loaded from %s", newKey, existingPath)
			installErr = errors.Join(installErr, errors.New(msg))
			m.notifyStatusChange()
			return
		}
		markPluginAdmitted(newEnt)
		m.entries[newKey] = newEnt
		m.mu.Unlock()
		m.notifyPluginStarted(newEnt)
		m.notifyStatusChange()
	}()
	if backup != "" {
		if err := os.Rename(source, backup); err != nil {
			return err
		}
	}
	restore := func(cause error) error {
		if backup != "" {
			if err := os.Rename(backup, source); err != nil {
				return errors.Join(cause, fmt.Errorf("previous installation retained at %s: %w", backup, err))
			}
		}
		return cause
	}
	if err := os.Rename(stage, dest); err != nil {
		return restore(err)
	}
	if onMoved != nil {
		if err := onMoved(); err != nil {
			moveErr := os.Rename(dest, stage)
			return restore(errors.Join(err, moveErr))
		}
	}
	swapped = true
	return nil
}

func (m *Manager) activateCuratedWASM(uuid, stagePath, dest, approvedManual string) error {
	return m.swapCuratedInstall(uuid, stagePath, dest, approvedManual, true, nil)
}

func (m *Manager) activateCurated(uuid, stage, dest string, pin config.TrustedNativePlugin, approvedManualDir string) error {
	return m.swapCuratedInstall(uuid, stage, dest, approvedManualDir, false, func() error {
		var previous config.TrustedNativePlugin
		var hadPrevious bool
		err := m.opts.Callbacks.UpdateConfig(func(c *config.Config) {
			if c.Plugins.TrustedNative == nil {
				c.Plugins.TrustedNative = map[string]config.TrustedNativePlugin{}
			}
			previous, hadPrevious = c.Plugins.TrustedNative[uuid]
			c.Plugins.TrustedNative[uuid] = pin
		})
		if err != nil {
			// The session can apply the change in memory before persistence fails.
			if current := m.currentConfig(); current != nil && current.Plugins.TrustedNative[uuid] == pin {
				rollbackErr := m.opts.Callbacks.UpdateConfig(func(c *config.Config) {
					if hadPrevious {
						c.Plugins.TrustedNative[uuid] = previous
					} else {
						delete(c.Plugins.TrustedNative, uuid)
					}
				})
				return errors.Join(err, rollbackErr)
			}
		}
		return err
	})
}
