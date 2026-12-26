package ws

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"strings"
	"time"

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

const maxPluginOverlayMediaUploadBytes = 6 << 20 // 6 MiB HTTP request body limit (accommodates 4 MiB media + multipart/base64 overhead)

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

	if sub == "action" {
		s.handlePluginOverlayAction(w, r, pluginUUID)
		return
	}
	if sub == "media" {
		s.handlePluginOverlayMediaUpload(w, r, pluginUUID)
		return
	}
	if after, ok := strings.CutPrefix(sub, "media/"); ok {
		s.handlePluginOverlayMediaItem(w, r, pluginUUID, after)
		return
	}

	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	switch {
	case sub == "events":
		s.handlePluginOverlayEvents(w, r, pluginUUID)
	case sub == "state":
		s.handlePluginOverlayState(w, r, pluginUUID)
	case sub == "widget-style":
		s.handlePluginOverlayWidgetStyle(w, r, pluginUUID)
	case sub == "overlay":
		s.servePluginOverlayAsset(w, r, pluginUUID, "index.html")
	case strings.HasPrefix(sub, "overlay/"):
		asset := strings.TrimPrefix(sub, "overlay/")
		s.servePluginOverlayAsset(w, r, pluginUUID, asset)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handlePluginOverlayAction(w http.ResponseWriter, r *http.Request, pluginUUID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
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
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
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
	prov, ok := s.ctrl.(PluginOverlayMediaProvider)
	if !ok || prov == nil {
		http.Error(w, "plugin overlay media provider unavailable", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPluginOverlayMediaUploadBytes)

	var widgetID, fieldKey, filename string
	var data []byte
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxPluginOverlayMediaUploadBytes); err != nil {
			http.Error(w, "invalid multipart upload: "+err.Error(), http.StatusBadRequest)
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
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON payload", http.StatusBadRequest)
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
			w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodDelete:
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

func (s *Server) servePluginOverlayAsset(w http.ResponseWriter, r *http.Request, pluginUUID, rawAsset string) {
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

	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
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
