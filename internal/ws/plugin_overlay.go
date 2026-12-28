package ws

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/internal/netguard"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

// PluginOverlayProvider is implemented by Controller (e.g., app.Session) to serve plugin overlay assets.
type PluginOverlayProvider interface {
	GetPluginOverlayAsset(ctx context.Context, pluginUUID, assetPath string) (contentType string, body []byte, found bool, err error)
}

// PluginOverlaySelectOption defines one dropdown choice inside a plugin widget's style schema.
type PluginOverlaySelectOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// PluginOverlayWidgetField describes one editable visual setting in a plugin overlay widget's Designer form.
type PluginOverlayWidgetField struct {
	Key            string                      `json:"key"`
	Label          string                      `json:"label"`
	Type           string                      `json:"type"` // "text", "multiline", "number", "bool", "select", "color", "section", "info", "link", "button", "file"
	Section        string                      `json:"section,omitempty"`
	Default        any                         `json:"default,omitempty"`
	Placeholder    string                      `json:"placeholder,omitempty"`
	Help           string                      `json:"help,omitempty"`
	Options        []PluginOverlaySelectOption `json:"options,omitempty"`
	Min            *float64                    `json:"min,omitempty"`
	Max            *float64                    `json:"max,omitempty"`
	Step           *float64                    `json:"step,omitempty"`
	Unit           string                      `json:"unit,omitempty"`
	Copyable       bool                        `json:"copyable,omitempty"`
	LinkLabel      string                      `json:"link_label,omitempty"`
	Disabled       bool                        `json:"disabled,omitempty"`
	FileExtensions []string                    `json:"file_extensions,omitempty"`
}

// PluginOverlayWidget describes a plugin-declared OBS overlay widget exposed to Unified Canvas and Style Designer.
type PluginOverlayWidget struct {
	Key               string                     `json:"key"` // "plugin:<uuid>:<widget_id>"
	PluginUUID        string                     `json:"plugin_uuid"`
	PluginName        string                     `json:"plugin_name"`
	WidgetID          string                     `json:"widget_id"`
	Name              string                     `json:"name"`
	Description       string                     `json:"description,omitempty"`
	IconName          string                     `json:"icon_name,omitempty"`
	EntryAsset        string                     `json:"entry_asset"`
	DefaultX          float64                    `json:"default_x"`
	DefaultY          float64                    `json:"default_y"`
	DefaultW          float64                    `json:"default_w"`
	DefaultH          float64                    `json:"default_h"`
	MinW              float64                    `json:"min_w"`
	MinH              float64                    `json:"min_h"`
	DefaultVisible    bool                       `json:"default_visible"`
	SupportsHostTheme bool                       `json:"supports_host_theme"`
	AllowCustomCSS    bool                       `json:"allow_custom_css"`
	StyleSchema       []PluginOverlayWidgetField `json:"style_schema,omitempty"`
	Style             config.PluginOverlayStyle  `json:"style"`
	PluginToken       string                     `json:"plugin_token,omitempty"`
}

// PluginOverlayStyleEvent delivers widget style settings and resolved TownCrier host CSS variables to overlays.
type PluginOverlayStyleEvent struct {
	PluginUUID string                    `json:"plugin_uuid"`
	WidgetID   string                    `json:"widget_id"`
	Style      config.PluginOverlayStyle `json:"style"`
	HostTheme  map[string]string         `json:"host_theme,omitempty"`
}

// PluginOverlayWidgetProvider is an optional interface implemented by Controller (e.g., app.Session)
// to enumerate plugin overlay widgets and persist per-widget OBS Designer styles.
type PluginOverlayWidgetProvider interface {
	ListPluginOverlayWidgets() []PluginOverlayWidget
	GetPluginOverlayStyle(pluginUUID, widgetID string) config.PluginOverlayStyle
	SavePluginOverlayStyle(pluginUUID, widgetID string, style config.PluginOverlayStyle) error
}

// PluginOverlayActionProvider is an optional interface implemented by Controller (e.g., app.Session)
// to invoke declarative action buttons declared inside a plugin overlay widget's StyleSchema.
type PluginOverlayActionProvider interface {
	InvokePluginOverlayAction(ctx context.Context, pluginUUID, widgetID, actionKey string, values map[string]any) error
}

// PluginOverlayMediaProvider is an optional interface implemented by Controller (e.g., app.Session)
// to store, serve, and delete host-managed media files picked for plugin overlay widget StyleSchema fields.
type PluginOverlayMediaProvider interface {
	SavePluginOverlayMedia(pluginUUID, widgetID, fieldKey, filename string, data []byte) (string, error)
	GetPluginOverlayMedia(pluginUUID, widgetID, fieldKey string) (contentType string, data []byte, found bool, err error)
	DeletePluginOverlayMedia(pluginUUID, widgetID, fieldKey string) error
}

const (
	maxPluginOverlayMediaUploadBytes = 6 << 20 // 6 MiB HTTP request body limit (accommodates 4 MiB media + multipart/base64 overhead)
	pluginOverlaySVGCSP              = "sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'"
)

func isSafeCSPHost(raw string) bool {
	if raw == "" || len(raw) > 255 {
		return false
	}
	host := raw
	if h, p, err := net.SplitHostPort(raw); err == nil {
		portNum, pErr := strconv.Atoi(p)
		if pErr != nil || portNum < 1 || portNum > 65535 {
			return false
		}
		host = h
	}
	if host == "" {
		return false
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return true
	}
	if strings.HasPrefix(host, "[") || strings.HasSuffix(host, "]") || strings.Contains(host, ":") {
		return false
	}
	for i := range len(host) {
		ch := host[i]
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '.' || ch == '-'
		if !ok {
			return false
		}
	}
	return true
}

func (s *Server) isAllowedCSPHost(raw string, isTLS bool) bool {
	if !isSafeCSPHost(raw) {
		return false
	}
	host := raw
	port := 80
	if isTLS {
		port = 443
	}
	if h, p, err := net.SplitHostPort(raw); err == nil {
		host = h
		port, _ = strconv.Atoi(p)
	}
	normHost := strings.Trim(host, "[]")
	s.mu.RLock()
	bindHost := s.host
	bindPort := s.port
	loopbackBound := s.loopbackBound
	s.mu.RUnlock()

	if bindPort > 0 && port != bindPort {
		return false
	}
	if netguard.IsLoopbackHost(normHost) {
		return loopbackBound || IsLoopbackHost(bindHost) || IsWildcardHost(bindHost)
	}
	if strings.EqualFold(normHost, bindHost) {
		return true
	}
	if IsWildcardHost(bindHost) {
		if ip := net.ParseIP(normHost); ip != nil {
			if ip.IsPrivate() || ip.IsLinkLocalUnicast() {
				return true
			}
			if ip4 := ip.To4(); ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
				return true
			}
		}
	}
	return false
}

// buildPluginOverlayHTMLCSP builds the CSP header for sandboxed plugin HTML overlays.
// Because `sandbox allow-scripts` (without `allow-same-origin`) gives the iframe an opaque
// origin, `'self'` alone would block subresource/SSE fetches back to TownCrier; when r.Host
// matches the server's bound host/port (or loopback/private LAN when wildcard-bound), include
// that single validated request origin alongside `'self'`.
func (s *Server) buildPluginOverlayHTMLCSP(r *http.Request) string {
	src := "'self'"
	if r != nil {
		isTLS := r.TLS != nil
		scheme := "http"
		if isTLS {
			scheme = "https"
		}
		rawHost := strings.TrimSpace(r.Host)
		if s.isAllowedCSPHost(rawHost, isTLS) {
			src = "'self' " + scheme + "://" + rawHost
		}
	}
	return fmt.Sprintf(
		"sandbox allow-scripts; default-src %s data: blob:; script-src %s 'unsafe-inline'; style-src %s 'unsafe-inline'; img-src %s data: blob:; media-src %s data: blob:; font-src %s data: blob:; connect-src %s; object-src 'none'; frame-src 'none'; child-src 'none'; base-uri 'none'; form-action 'none'",
		src, src, src, src, src, src, src,
	)
}

// PluginOverlayStyleStorageKey returns the canonical config map key for a plugin widget's saved style.
func PluginOverlayStyleStorageKey(pluginUUID, widgetID string) string {
	return strings.TrimSpace(pluginUUID) + ":" + strings.TrimSpace(widgetID)
}

// PluginWidgetLayoutKey returns the canonical UnifiedLayoutJSON key for a plugin widget slot.
func PluginWidgetLayoutKey(pluginUUID, widgetID string) string {
	return "plugin:" + strings.TrimSpace(pluginUUID) + ":" + strings.TrimSpace(widgetID)
}

var allowedPluginOverlayMIMEs = map[string]bool{
	"text/html":              true,
	"text/css":               true,
	"application/javascript": true,
	"text/javascript":        true,
	"image/png":              true,
	"image/jpeg":             true,
	"image/webp":             true,
	"image/gif":              true,
	"image/svg+xml":          true,
	"application/json":       true,
}

func isAllowedOverlayMIME(ct string) bool {
	base := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	return allowedPluginOverlayMIMEs[base]
}

func sanitizeOverlayAssetPath(raw string) (string, bool) {
	if strings.ContainsRune(raw, '\x00') || strings.Contains(raw, "\\") {
		return "", false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "index.html", true
	}
	for seg := range strings.SplitSeq(trimmed, "/") {
		if seg == ".." {
			return "", false
		}
	}
	cleaned := strings.TrimPrefix(path.Clean("/"+trimmed), "/")
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return "", false
	}
	return cleaned, true
}

func (s *Server) handlePluginRoutes(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/plugins/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		http.NotFound(w, r)
		return
	}
	pluginUUID := strings.TrimSpace(rest[:slash])
	sub := rest[slash+1:]
	if pluginUUID == "" || strings.Contains(pluginUUID, "..") {
		http.Error(w, "invalid plugin uuid", http.StatusBadRequest)
		return
	}

	var pathToken string
	if tokRest, ok := strings.CutPrefix(sub, "t/"); ok {
		tokSlash := strings.IndexByte(tokRest, '/')
		if tokSlash <= 0 {
			http.NotFound(w, r)
			return
		}
		pathToken = strings.TrimSpace(tokRest[:tokSlash])
		sub = tokRest[tokSlash+1:]
		if pathToken == "" || (sub != "overlay" && !strings.HasPrefix(sub, "overlay/")) {
			http.NotFound(w, r)
			return
		}
	}

	isReadRoute := false
	switch {
	case sub == "action", sub == "media":
		isReadRoute = false
	case strings.HasPrefix(sub, "media/"):
		isReadRoute = r.Method == http.MethodGet || (r.Method == http.MethodOptions && isReadOnlyPreflight(r))
	default:
		isReadRoute = r.Method == http.MethodGet || r.Method == http.MethodOptions
	}

	wrap := s.withDesignerAuth
	if isReadRoute {
		wrap = func(h http.Handler) http.Handler {
			return s.withPluginOverlayReadAuth(pluginUUID, pathToken, h)
		}
	}

	wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case sub == "action":
			s.handlePluginOverlayAction(w, r, pluginUUID)
		case sub == "media":
			s.handlePluginOverlayMediaUpload(w, r, pluginUUID)
		case strings.HasPrefix(sub, "media/"):
			s.handlePluginOverlayMediaItem(w, r, pluginUUID, strings.TrimPrefix(sub, "media/"))
		case r.Method != http.MethodGet:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		case sub == "events":
			s.handlePluginOverlayEvents(w, r, pluginUUID)
		case sub == "state":
			s.handlePluginOverlayState(w, r, pluginUUID)
		case sub == "widget-style":
			s.handlePluginOverlayWidgetStyle(w, r, pluginUUID)
		case sub == "overlay":
			s.servePluginOverlayAsset(w, r, pluginUUID, "index.html", pathToken)
		case strings.HasPrefix(sub, "overlay/"):
			s.servePluginOverlayAsset(w, r, pluginUUID, strings.TrimPrefix(sub, "overlay/"), pathToken)
		default:
			http.NotFound(w, r)
		}
	})).ServeHTTP(w, r)
}

func (s *Server) handlePluginOverlayAction(w http.ResponseWriter, r *http.Request, pluginUUID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.canMutateOverlay() {
		http.Error(w, "plugin overlay actions require Web Overlay Designer or Control API to be enabled", http.StatusForbidden)
		return
	}
	if !hasMediaType(r, "application/json") {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	prov, ok := s.ctrl.(PluginOverlayActionProvider)
	if !ok || prov == nil {
		http.Error(w, "plugin overlay action provider unavailable", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		WidgetID  string         `json:"widget_id"`
		ActionKey string         `json:"action_key"`
		Values    map[string]any `json:"values"`
	}
	if status, err := decodeLimitedJSON(w, r, 1<<20, &req); err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	widgetID := strings.TrimSpace(req.WidgetID)
	actionKey := strings.TrimSpace(req.ActionKey)
	if widgetID == "" || actionKey == "" {
		http.Error(w, "widget_id and action_key are required", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	snap := s.requestAuthSnapshot(r)
	if isAuthEpochInvalidated(snap.epochCh) {
		http.Error(w, "unauthorized: auth token changed", http.StatusUnauthorized)
		return
	}
	if !s.canMutateOverlay() {
		http.Error(w, "plugin overlay actions require Web Overlay Designer or Control API to be enabled", http.StatusForbidden)
		return
	}
	if err := prov.InvokePluginOverlayAction(ctx, pluginUUID, widgetID, actionKey, req.Values); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (s *Server) handlePluginOverlayMediaUpload(w http.ResponseWriter, r *http.Request, pluginUUID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.canMutateOverlay() {
		http.Error(w, "plugin overlay media uploads require Web Overlay Designer or Control API to be enabled", http.StatusForbidden)
		return
	}
	isMultipart := hasMediaType(r, "multipart/form-data")
	isJSON := hasMediaType(r, "application/json")
	if !isMultipart && !isJSON {
		http.Error(w, "Content-Type must be multipart/form-data or application/json", http.StatusUnsupportedMediaType)
		return
	}
	prov, ok := s.ctrl.(PluginOverlayMediaProvider)
	if !ok || prov == nil {
		http.Error(w, "plugin overlay media provider unavailable", http.StatusServiceUnavailable)
		return
	}
	var widgetID, fieldKey, filename string
	var data []byte
	if isMultipart {
		if r.ContentLength > maxPluginOverlayMediaUploadBytes {
			http.Error(w, "upload exceeds maximum size", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxPluginOverlayMediaUploadBytes)
		if err := r.ParseMultipartForm(maxPluginOverlayMediaUploadBytes); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(w, "upload exceeds maximum size", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid multipart upload: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(w, "upload exceeds maximum size", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "failed reading upload", http.StatusBadRequest)
			return
		}
		widgetID = strings.TrimSpace(r.FormValue("widget_id"))
		fieldKey = strings.TrimSpace(r.FormValue("field_key"))
		file, hdr, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "file field is required", http.StatusBadRequest)
			return
		}
		defer func() { _ = file.Close() }()
		filename = hdr.Filename
		data, err = io.ReadAll(io.LimitReader(file, maxPluginOverlayMediaUploadBytes))
		if err != nil {
			http.Error(w, "failed reading upload", http.StatusBadRequest)
			return
		}
	} else {
		var req struct {
			WidgetID   string `json:"widget_id"`
			FieldKey   string `json:"field_key"`
			Filename   string `json:"filename"`
			DataBase64 string `json:"data_base64"`
		}
		if status, err := decodeLimitedJSON(w, r, maxPluginOverlayMediaUploadBytes, &req); err != nil {
			http.Error(w, err.Error(), status)
			return
		}
		widgetID = strings.TrimSpace(req.WidgetID)
		fieldKey = strings.TrimSpace(req.FieldKey)
		filename = strings.TrimSpace(req.Filename)
		rawB64 := strings.TrimSpace(req.DataBase64)
		if idx := strings.Index(rawB64, ","); idx >= 0 && strings.HasPrefix(strings.ToLower(rawB64[:idx]), "data:") {
			rawB64 = rawB64[idx+1:]
		}
		decoded, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			http.Error(w, "invalid data_base64 payload", http.StatusBadRequest)
			return
		}
		data = decoded
	}

	if widgetID == "" || fieldKey == "" || len(data) == 0 {
		http.Error(w, "widget_id, field_key, and file data are required", http.StatusBadRequest)
		return
	}
	snap := s.requestAuthSnapshot(r)
	if isAuthEpochInvalidated(snap.epochCh) {
		http.Error(w, "unauthorized: auth token changed", http.StatusUnauthorized)
		return
	}
	if !s.canMutateOverlay() {
		http.Error(w, "plugin overlay media uploads require Web Overlay Designer or Control API to be enabled", http.StatusForbidden)
		return
	}
	mediaURL, err := prov.SavePluginOverlayMedia(pluginUUID, widgetID, fieldKey, filename, data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"url": mediaURL})
}

func (s *Server) handlePluginOverlayMediaItem(w http.ResponseWriter, r *http.Request, pluginUUID, rest string) {
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		http.NotFound(w, r)
		return
	}
	widgetID := strings.TrimSpace(parts[0])
	fieldKey := strings.TrimSpace(parts[1])
	prov, ok := s.ctrl.(PluginOverlayMediaProvider)
	if !ok || prov == nil {
		http.Error(w, "plugin overlay media provider unavailable", http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		ct, data, found, err := prov.GetPluginOverlayMedia(pluginUUID, widgetID, fieldKey)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(strings.ToLower(ct), "image/svg+xml") {
			w.Header().Set("Content-Security-Policy", pluginOverlaySVGCSP)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodDelete:
		if !s.canMutateOverlay() {
			http.Error(w, "plugin overlay media deletion requires Web Overlay Designer or Control API to be enabled", http.StatusForbidden)
			return
		}
		if err := prov.DeletePluginOverlayMedia(pluginUUID, widgetID, fieldKey); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) servePluginOverlayAsset(w http.ResponseWriter, r *http.Request, pluginUUID, rawAsset, pathToken string) {
	cleanAsset, ok := sanitizeOverlayAssetPath(rawAsset)
	if !ok {
		http.Error(w, "invalid overlay asset path", http.StatusBadRequest)
		return
	}
	isHTMLAsset := cleanAsset == "index.html" || strings.HasSuffix(strings.ToLower(cleanAsset), ".html")
	if s.OverlayMode() == "unified" && isHTMLAsset && r.URL.Query().Get("embedded") != "1" {
		http.Error(w, "Individual plugin overlays are disabled in Unified mode", http.StatusNotFound)
		return
	}

	prov, hasProv := s.ctrl.(PluginOverlayProvider)
	if !hasProv || prov == nil {
		http.Error(w, "plugin overlay provider unavailable", http.StatusServiceUnavailable)
		return
	}

	ct, body, found, err := prov.GetPluginOverlayAsset(r.Context(), pluginUUID, cleanAsset)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if strings.TrimSpace(ct) == "" && strings.HasSuffix(strings.ToLower(cleanAsset), ".html") {
		ct = "text/html; charset=utf-8"
	}
	if !isAllowedOverlayMIME(ct) {
		http.Error(w, "disallowed overlay asset content-type: "+ct, http.StatusForbidden)
		return
	}

	baseMIME := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	// Redirect direct HTML navigations (including legacy ?token=<master> URLs, unauthenticated
	// standalone URLs, and already-tokenized URLs carrying extra token=/plugin_token= query params)
	// to the clean plugin-scoped /t/<tok>/overlay/<asset> path so sandboxed opaque-origin iframes
	// always run with only their scoped capability and never see a master token.
	hasAuthQuery := r.URL.Query().Has("token") || r.URL.Query().Has("plugin_token")
	if baseMIME == "text/html" && r.Method == http.MethodGet && (pathToken == "" || hasAuthQuery) {
		snap := s.requestAuthSnapshot(r)
		if isAuthEpochInvalidated(snap.epochCh) {
			http.Error(w, "unauthorized: auth token changed", http.StatusUnauthorized)
			return
		}
		effTok := deriveEffectivePluginToken(snap.masterToken, snap.cookieKey, pluginUUID)
		if effTok != "" {
			cleanQuery := url.Values{}
			for k, vs := range r.URL.Query() {
				if k == "token" || k == "plugin_token" {
					continue
				}
				cleanQuery[k] = vs
			}
			target := BuildPluginOverlayPath(pluginUUID, cleanAsset, effTok)
			if q := cleanQuery.Encode(); q != "" {
				target += "?" + q
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
	}

	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch baseMIME {
	case "text/html":
		w.Header().Set("Content-Security-Policy", s.buildPluginOverlayHTMLCSP(r))
	case "image/svg+xml":
		w.Header().Set("Content-Security-Policy", pluginOverlaySVGCSP)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Server) resolvePluginWidgetStyle(pluginUUID, widgetID string) PluginOverlayStyleEvent {
	widgetID = strings.TrimSpace(widgetID)
	var style config.PluginOverlayStyle
	if pwProv, ok := s.ctrl.(PluginOverlayWidgetProvider); ok && pwProv != nil {
		if widgetID == "" {
			for _, w := range pwProv.ListPluginOverlayWidgets() {
				if w.PluginUUID == pluginUUID {
					widgetID = w.WidgetID
					break
				}
			}
		}
		if widgetID != "" {
			style = pwProv.GetPluginOverlayStyle(pluginUUID, widgetID)
		}
	}
	return PluginOverlayStyleEvent{
		PluginUUID: pluginUUID,
		WidgetID:   widgetID,
		Style:      style,
		HostTheme:  s.resolvedHostTheme(),
	}
}

func (s *Server) handlePluginOverlayState(w http.ResponseWriter, _ *http.Request, pluginUUID string) {
	cached := s.snapshotPluginEvents(pluginUUID)
	events := make(map[string]json.RawMessage, len(cached))
	for _, ev := range cached {
		payload := ev.Payload
		if len(payload) == 0 {
			payload = json.RawMessage("{}")
		}
		events[ev.EventName] = payload
	}
	styles := make(map[string]config.PluginOverlayStyle)
	if pwProv, ok := s.ctrl.(PluginOverlayWidgetProvider); ok && pwProv != nil {
		for _, widget := range pwProv.ListPluginOverlayWidgets() {
			if widget.PluginUUID != pluginUUID {
				continue
			}
			styles[widget.WidgetID] = widget.Style
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"events":     events,
		"styles":     styles,
		"host_theme": s.resolvedHostTheme(),
	})
}

func (s *Server) handlePluginOverlayWidgetStyle(w http.ResponseWriter, r *http.Request, pluginUUID string) {
	widgetID := strings.TrimSpace(r.URL.Query().Get("widget"))
	stEv := s.resolvePluginWidgetStyle(pluginUUID, widgetID)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(stEv)
}

func (s *Server) handlePluginOverlayEvents(w http.ResponseWriter, r *http.Request, pluginUUID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	widgetFilter := strings.TrimSpace(r.URL.Query().Get("widget"))

	evCh := make(chan OverlayStreamEvent, 64)
	subID, sub := s.addPluginOverlaySubscriber(evCh, pluginUUID)
	defer s.removeOverlayStreamChan(subID)

	stopCh := s.stopChan()
	authEpochCh := s.requestAuthEpochChan(r)
	select {
	case <-stopCh:
		return
	case <-authEpochCh:
		return
	default:
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprintf(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	// Replay the latest cached payload per event name immediately so OBS browser refreshes stay populated.
	for _, cachedEv := range s.snapshotPluginEvents(pluginUUID) {
		raw, err := json.Marshal(cachedEv)
		if err != nil {
			continue
		}
		if cachedEv.EventName != "" {
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", cachedEv.EventName, raw); err != nil {
				return
			}
		} else {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
				return
			}
		}
	}
	if widgetFilter != "" {
		initStyle := s.resolvePluginWidgetStyle(pluginUUID, widgetFilter)
		if rawStyle, err := json.Marshal(initStyle); err == nil {
			if _, err := fmt.Fprintf(w, "event: style\ndata: %s\n\n", rawStyle); err != nil {
				return
			}
		}
	}
	flusher.Flush()

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stopCh:
			return
		case <-authEpochCh:
			return
		case <-keepAlive.C:
			if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-sub.reloadNotify:
			if pending := sub.takePendingReloads(); len(pending) > 0 {
				if gen, ok := pending[pluginUUID]; ok {
					ev := PluginReloadEvent{PluginUUID: pluginUUID, Generation: gen}
					if raw, err := json.Marshal(ev); err == nil {
						if _, err := fmt.Fprintf(w, "event: plugin_reloaded\ndata: %s\n\n", raw); err != nil {
							return
						}
						flusher.Flush()
					}
				}
			}
		case ev := <-evCh:
			if ev.Kind == "reload" {
				if _, err := fmt.Fprintf(w, "event: reload\ndata: {}\n\n"); err != nil {
					return
				}
				flusher.Flush()
				continue
			}
			if ev.Kind == "plugin_reloaded" && ev.PluginReload != nil && ev.PluginReload.PluginUUID == pluginUUID {
				if raw, err := json.Marshal(ev.PluginReload); err == nil {
					if _, err := fmt.Fprintf(w, "event: plugin_reloaded\ndata: %s\n\n", raw); err != nil {
						return
					}
					flusher.Flush()
				}
				continue
			}
			if ev.Kind == "plugin_style" && ev.PluginStyle != nil && ev.PluginStyle.PluginUUID == pluginUUID {
				if widgetFilter != "" && ev.PluginStyle.WidgetID != "" && ev.PluginStyle.WidgetID != widgetFilter {
					continue
				}
				payload := PluginOverlayStyleEvent{
					PluginUUID: ev.PluginStyle.PluginUUID,
					WidgetID:   ev.PluginStyle.WidgetID,
					Style:      ev.PluginStyle.Style,
					HostTheme:  maps.Clone(ev.PluginStyle.HostTheme),
				}
				if raw, err := json.Marshal(payload); err == nil {
					if _, err := fmt.Fprintf(w, "event: style\ndata: %s\n\n", raw); err != nil {
						return
					}
					flusher.Flush()
				}
				continue
			}
			if ev.Kind != "plugin" || ev.Plugin == nil || ev.Plugin.PluginUUID != pluginUUID {
				continue
			}
			raw, err := json.Marshal(ev.Plugin)
			if err != nil {
				continue
			}
			eventName := strings.TrimSpace(ev.Plugin.EventName)
			if eventName != "" {
				if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, raw); err != nil {
					return
				}
			} else {
				if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
					return
				}
			}
			flusher.Flush()
		}
	}
}
