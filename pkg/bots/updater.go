package bots

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultKnownBotsURL is the raw GitHub URL for TownCrier's canonical known_bots.json.
const DefaultKnownBotsURL = "https://raw.githubusercontent.com/mrpoundsign/TownCrier/main/pkg/bots/known_bots.json"

const maxKnownBotsBytes = 2 << 20 // 2 MiB safety cap

// CheckAndUpdate fetches the latest known_bots.json from url (defaulting to DefaultKnownBotsURL
// when empty) and, if its version is newer than the active list, updates the matcher in-place
// and persists the downloaded JSON to cachePath (when non-empty).
func (m *Matcher) CheckAndUpdate(ctx context.Context, url, cachePath string, client *http.Client) (bool, int, error) {
	if strings.TrimSpace(url) == "" {
		url = DefaultKnownBotsURL
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, m.Version(), fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("User-Agent", "TownCrier-BotUpdater")

	resp, err := client.Do(req)
	if err != nil {
		return false, m.Version(), fmt.Errorf("fetch known bots: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return false, m.Version(), fmt.Errorf("fetch known bots: unexpected status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKnownBotsBytes))
	if err != nil {
		return false, m.Version(), fmt.Errorf("read known bots response: %w", err)
	}

	ver, global, byPlatform, err := parseKnownBotsJSON(body)
	if err != nil {
		return false, m.Version(), err
	}

	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.Lock()
	curVer := m.version
	cachedVer := m.cachedVersion
	if ver <= curVer {
		m.mu.Unlock()
		if ver == curVer && ver > cachedVer && strings.TrimSpace(cachePath) != "" {
			if err := writeAtomicFile(cachePath, body); err != nil {
				return false, curVer, fmt.Errorf("failed to persist active list to cache: %w", err)
			}
			m.mu.Lock()
			if ver > m.cachedVersion {
				m.cachedVersion = ver
			}
			m.mu.Unlock()
		}
		return false, curVer, nil
	}
	m.version = ver
	m.globalKnown = global
	m.knownByPlatform = byPlatform
	m.mu.Unlock()

	if strings.TrimSpace(cachePath) != "" {
		if err := writeAtomicFile(cachePath, body); err != nil {
			return true, ver, fmt.Errorf("updated in memory but failed to write cache: %w", err)
		}
		m.mu.Lock()
		if ver > m.cachedVersion {
			m.cachedVersion = ver
		}
		m.mu.Unlock()
	}
	return true, ver, nil
}

func writeAtomicFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "known_bots_*.tmp")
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

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
