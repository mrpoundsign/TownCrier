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
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

//go:embed catalog/public.key
var catalogKey string

//go:embed catalog/catalog.json
var fallbackCatalog []byte

type CuratedRelease struct {
	UUID     string
	Name     string
	Version  string
	Platform string
	URL      string
	SHA256   string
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
		digest, err := hex.DecodeString(e.SHA256)
		if err != nil || len(digest) != sha256.Size {
			return nil, errors.New("invalid catalog digest")
		}
	}
	return entries, nil
}

func fetchCurated(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req)
}

func CuratedCatalog(ctx context.Context) (entries []CuratedRelease, fallback bool, err error) {
	resp, err := fetchCurated(ctx, "https://github.com/mrpoundsign/TownCrier-Plugins/releases/latest/download/catalog.json")
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusOK {
			data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
			if err != nil {
				return nil, false, err
			}
			if len(data) > 1<<20 {
				return nil, false, errors.New("catalog too large")
			}
			entries, err = verifyCatalog(data)
			return entries, false, err
		}
	}
	entries, err = verifyCatalog(fallbackCatalog)
	return entries, true, err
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

func (m *Manager) InstallCurated(ctx context.Context, e CuratedRelease, approvedManualDir string) (installErr error) {
	if e.Platform != runtime.GOOS+"/"+runtime.GOARCH {
		return errors.New("unsupported platform")
	}
	entries, _, err := CuratedCatalog(ctx)
	if err != nil {
		return err
	}
	found := slices.Contains(entries, e)
	if !found {
		return errors.New("selected release has changed; reopen the catalog")
	}
	if m.opts.BaseDir == "" || m.opts.Callbacks.UpdateConfig == nil {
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
	archive := filepath.Join(tmp, "release.zip")
	resp, err := fetchCurated(ctx, e.URL)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download: %s", resp.Status)
	}
	out, err := os.Create(archive)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, 256<<20+1))
	if err := errors.Join(copyErr, out.Close()); err != nil {
		return err
	}
	if n > 256<<20 || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), e.SHA256) {
		return errors.New("archive SHA-256 verification failed")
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
	var manual string
	_, paths := discoverPlugins(m.BaseDir(), cfg.Plugins.ExtraPaths)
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
	_, err := os.Lstat(dest)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err == nil && manual != dest && (manual != "" || cfg.Plugins.TrustedNative[uuid].PackageSHA256 == "") {
		return "", fmt.Errorf("catalog destination already occupied: %s", dest)
	}
	return manual, nil
}

func (m *Manager) activateCurated(uuid, stage, dest string, pin config.TrustedNativePlugin, approvedManualDir string) (installErr error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	manual, err := m.manualCuratedInstall(uuid)
	if err != nil {
		return err
	}
	if manual != approvedManualDir {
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

	m.stopAllEntries()
	defer func() { installErr = errors.Join(installErr, m.reloadLocked()) }()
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
	var previous config.TrustedNativePlugin
	var hadPrevious bool
	err = m.opts.Callbacks.UpdateConfig(func(c *config.Config) {
		if c.Plugins.TrustedNative == nil {
			c.Plugins.TrustedNative = map[string]config.TrustedNativePlugin{}
		}
		previous, hadPrevious = c.Plugins.TrustedNative[uuid]
		c.Plugins.TrustedNative[uuid] = pin
	})
	if err != nil {
		moveErr := os.Rename(dest, stage)
		cause := restore(errors.Join(err, moveErr))
		// The session can apply the change in memory before persistence fails.
		if current := m.currentConfig(); current != nil && current.Plugins.TrustedNative[uuid] == pin {
			rollbackErr := m.opts.Callbacks.UpdateConfig(func(c *config.Config) {
				if hadPrevious {
					c.Plugins.TrustedNative[uuid] = previous
				} else {
					delete(c.Plugins.TrustedNative, uuid)
				}
			})
			cause = errors.Join(cause, rollbackErr)
		}
		return cause
	}
	return nil
}
