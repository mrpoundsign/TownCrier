package ws

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"
	"path"
	"slices"
	"strings"
)

//go:embed overlays/*.html overlays/*.js
var overlayAssetsFS embed.FS

var overlayAssetRev = computeOverlayAssetRev()

func computeOverlayAssetRev() string {
	entries, err := overlayAssetsFS.ReadDir("overlays")
	if err != nil {
		return "dev"
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)

	h := sha256.New()
	for _, name := range names {
		raw, err := overlayAssetsFS.ReadFile(path.Join("overlays", name))
		if err != nil {
			continue
		}
		_, _ = h.Write([]byte(name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(raw)
		_, _ = h.Write([]byte{0})
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:6])
}

// OverlayRevision returns a deterministic short hash of the embedded overlay HTML/JS assets
// so connected OBS Browser Sources automatically reload when TownCrier is updated.
func OverlayRevision() string {
	return overlayAssetRev
}

func (s *Server) serveEmbeddedOverlayHTML(w http.ResponseWriter, filename string) {
	body, err := overlayAssetsFS.ReadFile(path.Join("overlays", filename))
	if err != nil {
		http.Error(w, "overlay template not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Server) handleOverlayAsset(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	raw := strings.TrimPrefix(r.URL.Path, "/overlay/assets/")
	if raw == "" || strings.Contains(raw, "/") || strings.Contains(raw, "\\") || strings.Contains(raw, "..") || strings.ContainsRune(raw, '\x00') {
		http.NotFound(w, r)
		return
	}

	var contentType string
	switch {
	case strings.HasSuffix(raw, ".js"):
		contentType = "application/javascript; charset=utf-8"
	case strings.HasSuffix(raw, ".css"):
		contentType = "text/css; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}

	body, err := overlayAssetsFS.ReadFile(path.Join("overlays", raw))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}
