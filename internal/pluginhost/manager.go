package pluginhost

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
	"google.golang.org/protobuf/proto"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	eventQueueSize        = 64
	maxAsyncHTTPPerPlugin = 8
)

type pluginBackend interface {
	Dispatch(ctx context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error)
	SetTimer(timerID, ctxStr string, intervalMs uint32) *pluginv1.APIError
	// Close must be safe to call concurrently with an active Dispatch and should unblock any stalled Dispatch.
	Close() error
}

type pluginEntry struct {
	mu           sync.RWMutex
	mgr          *Manager
	instanceID   uint64
	uuid         string
	name         string
	version      string
	author       string
	description  string
	runtime      pluginv1.RuntimeKind
	path         string
	binaryPath    string
	binarySHA256  string
	dirSHA256     string
	packageSHA256 string
	manifest      *pluginv1.Manifest
	actionVisuals map[string]*pluginv1.ActionVisualState
	state         RunState
	admitted      bool
	errMsg       string
	apiErr       *pluginv1.APIError
	logs         *logBuffer
	backend      pluginBackend
	ws           *wsHub

	httpMu                sync.Mutex
	httpCtx               context.Context
	httpCancel            context.CancelFunc
	httpClosed            bool
	httpActive            int
	httpDrainedCh         chan struct{}
	httpDispatching       int
	httpDispatchDrainedCh chan struct{}

	eventMu       sync.Mutex
	eventCh       chan *pluginv1.OnEventRequest
	stopEv        chan struct{}
	workerDone    chan struct{}
	eventsHandled atomic.Uint64
}

func (e *pluginEntry) acquireAsyncHTTP() (context.Context, func(), *pluginv1.APIError) {
	if e == nil {
		return nil, nil, &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
			Message: "plugin entry unavailable",
		}
	}
	e.httpMu.Lock()
	if e.httpClosed {
		e.httpMu.Unlock()
		return nil, nil, &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
			Message: "plugin is stopping",
		}
	}
	if e.httpActive >= maxAsyncHTTPPerPlugin {
		e.httpMu.Unlock()
		return nil, nil, &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_RATE_LIMITED,
			Message: fmt.Sprintf("plugin async HTTP limit (%d concurrent requests) exceeded", maxAsyncHTTPPerPlugin),
		}
	}
	if e.httpCtx == nil {
		e.httpCtx, e.httpCancel = context.WithCancel(context.Background())
	}
	ctx := e.httpCtx
	e.httpActive++
	e.httpMu.Unlock()

	release := sync.OnceFunc(func() {
		e.httpMu.Lock()
		e.httpActive--
		if e.httpClosed && e.httpActive == 0 && e.httpDrainedCh != nil {
			close(e.httpDrainedCh)
			e.httpDrainedCh = nil
		}
		e.httpMu.Unlock()
	})
	return ctx, release, nil
}

func (e *pluginEntry) acquireAsyncHTTPDispatch() (func(), bool) {
	if e == nil {
		return nil, false
	}
	e.httpMu.Lock()
	if e.httpClosed || (e.httpCtx != nil && e.httpCtx.Err() != nil) {
		e.httpMu.Unlock()
		return nil, false
	}
	e.httpDispatching++
	e.httpMu.Unlock()

	release := sync.OnceFunc(func() {
		e.httpMu.Lock()
		e.httpDispatching--
		if e.httpClosed && e.httpDispatching == 0 && e.httpDispatchDrainedCh != nil {
			close(e.httpDispatchDrainedCh)
			e.httpDispatchDrainedCh = nil
		}
		e.httpMu.Unlock()
	})
	return release, true
}

func (e *pluginEntry) cancelAsyncHTTP() (<-chan struct{}, <-chan struct{}) {
	if e == nil {
		return nil, nil
	}
	e.httpMu.Lock()
	e.httpClosed = true
	cancel := e.httpCancel
	var httpDrained, dispatchDrained chan struct{}
	if e.httpActive > 0 {
		if e.httpDrainedCh == nil {
			e.httpDrainedCh = make(chan struct{})
		}
		httpDrained = e.httpDrainedCh
	}
	if e.httpDispatching > 0 {
		if e.httpDispatchDrainedCh == nil {
			e.httpDispatchDrainedCh = make(chan struct{})
		}
		dispatchDrained = e.httpDispatchDrainedCh
	}
	e.httpMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return httpDrained, dispatchDrained
}

func waitDrained(ch <-chan struct{}, timeout time.Duration) bool {
	if ch == nil {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

func (e *pluginEntry) stopWS() {
	if e != nil && e.ws != nil {
		e.ws.Stop()
	}
}

func (e *pluginEntry) setError(apiErr *pluginv1.APIError) {
	e.mu.Lock()
	e.state = StatusError
	e.apiErr = apiErr
	if apiErr != nil {
		e.errMsg = apiErr.GetMessage()
	}
	e.mu.Unlock()
}

func recoverPluginPanic(ent *pluginEntry, mgr *Manager, op string, onRecover func(msg string)) {
	if r := recover(); r != nil {
		msg := fmt.Sprintf("recovered panic in %s: %v", op, r)
		log.Printf("[PluginHost] %s\n%s", msg, debug.Stack())
		if ent != nil && ent.logs != nil {
			ent.logs.Append(msg)
		}
		if onRecover != nil {
			onRecover(msg)
		}
		if ent != nil {
			ent.setError(&pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_INTERNAL,
				Message: msg,
			})
			if mgr != nil {
				go mgr.notifyStatusChange()
			}
		}
	}
}

func (e *pluginEntry) startEventWorker() {
	e.eventMu.Lock()
	defer e.eventMu.Unlock()
	if e.eventCh != nil {
		return
	}
	ch := make(chan *pluginv1.OnEventRequest, eventQueueSize)
	stop := make(chan struct{})
	done := make(chan struct{})
	e.eventCh = ch
	e.stopEv = stop
	e.workerDone = done

	go func() {
		defer close(done)
		defer recoverPluginPanic(e, e.mgr, "eventWorker", nil)
		for {
			select {
			case <-stop:
				return
			case ev, ok := <-ch:
				if !ok || ev == nil {
					return
				}
				e.mu.RLock()
				be := e.backend
				st := e.state
				e.mu.RUnlock()
				if be == nil || st != StatusRunning {
					continue
				}
				_, err := be.Dispatch(context.Background(), &pluginv1.HostEnvelope{
					Payload: &pluginv1.HostEnvelope_OnEvent{OnEvent: ev},
				})
				if err != nil {
					e.logs.Append("event dispatch error: " + err.Error())
				}
				e.eventsHandled.Add(1)
			}
		}
	}()
}

func (e *pluginEntry) stopEventWorker() <-chan struct{} {
	e.eventMu.Lock()
	stop := e.stopEv
	done := e.workerDone
	e.stopEv = nil
	e.eventCh = nil
	e.workerDone = nil
	e.eventMu.Unlock()
	if stop != nil {
		close(stop)
	}
	return done
}

func (e *pluginEntry) enqueueEvent(ev *pluginv1.OnEventRequest) {
	e.eventMu.Lock()
	ch := e.eventCh
	e.eventMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- ev:
	default:
		// Non-blocking drop preserves audio/TTS latency during extreme chat bursts.
	}
}

// Manager coordinates discovery, lifecycle, permission checks, and dispatch for WASM and Native plugins.
type Manager struct {
	reloadMu sync.Mutex
	mu       sync.RWMutex

	opts       Options
	httpClient *http.Client
	wsDialer   func(ctx context.Context, network, addr string) (net.Conn, error)
	kvStore    *KVStore
	closed     bool

	wasmCacheMu     sync.Mutex
	wasmCache       wazero.CompilationCache
	wasmCacheClosed bool
	wasmCacheWG     sync.WaitGroup

	wasmMemHintsMu     sync.Mutex
	wasmMemHints       map[string]uint32
	wasmMemHintsLoaded bool

	entries     map[string]*pluginEntry // keyed by UUID (or path on pre-manifest load errors)
	instanceSeq atomic.Uint64

	subMu     sync.Mutex
	subSeq    atomic.Uint64
	listeners map[uint64]func()

	uiSubMu     sync.Mutex
	uiSubSeq    atomic.Uint64
	uiListeners map[uint64]func(PluginUIUpdate)

	avatarURLResolver func(platform, channel, username, liveURL string) string
}

// NewManager creates a plugin Manager. No runtimes or databases are opened until Start/Reload and plugin discovery.
func NewManager(opts Options) *Manager {
	kvPath := strings.TrimSpace(opts.KVDBPath)
	if kvPath == "" && strings.TrimSpace(opts.BaseDir) != "" {
		kvPath = filepath.Join(opts.BaseDir, "plugins_kv.db")
	}
	if kvPath == "" {
		kvPath = ":memory:"
	}
	return &Manager{
		opts:       opts,
		httpClient: newSafePluginHTTPClient(),
		kvStore:    NewKVStore(kvPath),
		entries:    make(map[string]*pluginEntry),
	}
}

func (m *Manager) newPluginWSHub() *wsHub {
	hub := newWSHub()
	if m != nil && m.wsDialer != nil {
		hub.dialer = m.wsDialer
	}
	return hub
}

// BaseDir returns the configured plugins base directory.
func (m *Manager) BaseDir() string {
	return m.opts.BaseDir
}

// WasmCacheDir returns the configured persistent WASM compilation cache directory (empty if in-memory only).
func (m *Manager) WasmCacheDir() string {
	return m.opts.WasmCacheDir
}

// Start discovers and starts all enabled, trusted plugins.
func (m *Manager) Start() error {
	return m.Reload()
}

// Reload stops all running plugins and re-discovers plugins from disk and ExtraPaths.
func (m *Manager) Reload() error {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	return m.reloadLocked()
}

func (m *Manager) reloadLocked() error {
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return errors.New("plugin manager is closed")
	}
	m.mu.RUnlock()

	m.stopAllEntries()

	cfg := m.currentConfig()
	if cfg != nil && !cfg.Plugins.Enabled {
		m.notifyStatusChange()
		return nil
	}

	var extra []string
	if cfg != nil {
		extra = cfg.Plugins.ExtraPaths
	}
	wasmPaths, nativePaths := discoverPlugins(m.opts.BaseDir, extra)
	if len(wasmPaths) == 0 && len(nativePaths) == 0 {
		m.notifyStatusChange()
		return nil
	}

	newEntries := make(map[string]*pluginEntry, len(wasmPaths)+len(nativePaths))
	for _, wp := range wasmPaths {
		ent := m.loadWasmEntry(wp, cfg)
		key := ent.uuid
		if key == "" {
			key = "err:" + wp
		}
		if _, dup := newEntries[key]; dup {
			stopEntry(ent)
			continue
		}
		markPluginAdmitted(ent)
		newEntries[key] = ent
	}

	for _, np := range nativePaths {
		ent := m.loadNativeEntry(np, cfg)
		key := ent.uuid
		if key == "" {
			key = "err:" + np
		}
		if _, dup := newEntries[key]; dup {
			stopEntry(ent)
			continue
		}
		markPluginAdmitted(ent)
		newEntries[key] = ent
	}

	m.mu.Lock()
	m.entries = newEntries
	m.mu.Unlock()

	for _, ent := range newEntries {
		m.notifyPluginStarted(ent)
	}
	m.notifyStatusChange()
	return nil
}

// Close shuts down all plugin runtimes, releases the shared WASM compilation cache, and closes the KV SQLite database.
func (m *Manager) Close() error {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.mu.Unlock()

	m.markWasmCacheClosed()
	m.stopAllEntries()
	if m.httpClient != nil {
		m.httpClient.CloseIdleConnections()
	}
	cacheErr := m.closeWasmCompilationCache()
	kvErr := m.kvStore.Close()
	return errors.Join(cacheErr, kvErr)
}

func stopEntry(ent *pluginEntry) {
	if ent == nil {
		return
	}
	ent.mu.Lock()
	ent.state = StatusStopped
	wasAdmitted := ent.admitted
	ent.admitted = false
	be := ent.backend
	ent.backend = nil
	ent.mu.Unlock()

	done := ent.stopEventWorker()
	closeBackendDrained(ent, be)
	if done != nil {
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-done:
			timer.Stop()
		case <-timer.C:
		}
	}
	if ent.ws != nil {
		ent.ws.Wait()
	}
	if wasAdmitted && ent.mgr != nil && ent.mgr.opts.Callbacks.OnPluginStopped != nil {
		ent.mu.RLock()
		uuid := strings.TrimSpace(ent.uuid)
		ent.mu.RUnlock()
		if uuid != "" {
			ent.mgr.opts.Callbacks.OnPluginStopped(uuid)
		}
	}
}

func (m *Manager) notifyPluginStarted(ent *pluginEntry) {
	if ent == nil || m.opts.Callbacks.OnPluginStarted == nil {
		return
	}
	ent.mu.RLock()
	st := ent.state
	uuid := strings.TrimSpace(ent.uuid)
	instID := ent.instanceID
	ent.mu.RUnlock()
	if st == StatusRunning && uuid != "" {
		m.opts.Callbacks.OnPluginStarted(uuid, instID)
	}
}

func (m *Manager) replaySavedOverlayStyles(ent *pluginEntry, cfg *config.Config) {
	if ent == nil || cfg == nil || len(cfg.WebSocket.PluginOverlayStyles) == 0 {
		return
	}
	ent.mu.RLock()
	st := ent.state
	be := ent.backend
	man := ent.manifest
	uuid := strings.TrimSpace(ent.uuid)
	ent.mu.RUnlock()
	if st != StatusRunning || be == nil || man == nil || uuid == "" {
		return
	}
	for _, wd := range man.GetOverlayWidgets() {
		if wd == nil {
			continue
		}
		widgetID := strings.TrimSpace(wd.GetId())
		if widgetID == "" {
			continue
		}
		styleKey := uuid + ":" + widgetID
		saved, ok := cfg.WebSocket.PluginOverlayStyles[styleKey]
		if !ok || (len(saved.Values) == 0 && saved.CustomCSS == "" && !saved.UseHostTheme) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := be.Dispatch(ctx, &pluginv1.HostEnvelope{
			Payload: &pluginv1.HostEnvelope_OnOverlayStyleChanged{
				OnOverlayStyleChanged: &pluginv1.OnOverlayStyleChangedRequest{
					WidgetId:     widgetID,
					Values:       mapToSettingsProto(saved.Values, wd.GetStyleSchema()),
					CustomCss:    saved.CustomCSS,
					UseHostTheme: saved.UseHostTheme,
				},
			},
		})
		cancel()
		if err != nil {
			ent.logs.Append(fmt.Sprintf("overlay style replay (%s) failed: %v", widgetID, err))
		}
	}
}

func markPluginAdmitted(ent *pluginEntry) {
	if ent == nil {
		return
	}
	ent.mu.Lock()
	ent.admitted = true
	st := ent.state
	be := ent.backend
	ent.mu.Unlock()
	if st != StatusRunning || be == nil {
		return
	}
	if wb, ok := be.(*wasmBackend); ok {
		wb.markInitialized()
	}
}

func manifestHasGrantedCapability(man *pluginv1.Manifest, capName string) bool {
	if man == nil {
		return false
	}
	return slices.Contains(ResolveGrantedCapabilities(man.GetRequiredCapabilities(), man.GetOptionalCapabilities()), capName)
}

func (m *Manager) stopAllEntries() {
	m.mu.Lock()
	old := m.entries
	m.entries = make(map[string]*pluginEntry)
	m.mu.Unlock()

	for _, ent := range old {
		stopEntry(ent)
	}
}

func (m *Manager) reloadPlugin(pluginUUID string) error {
	uuid := strings.TrimSpace(pluginUUID)
	if uuid == "" {
		return m.Reload()
	}

	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()

	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return errors.New("plugin manager is closed")
	}
	old := m.entries[uuid]
	m.mu.RUnlock()

	if old == nil {
		return m.reloadLocked()
	}

	old.mu.RLock()
	rt := old.runtime
	path := old.path
	oldName := old.name
	old.mu.RUnlock()
	if path == "" {
		return m.reloadLocked()
	}

	cfg := m.currentConfig()
	if cfg != nil && !cfg.Plugins.Enabled {
		m.mu.Lock()
		if m.entries[uuid] == old {
			delete(m.entries, uuid)
		}
		m.mu.Unlock()
		stopEntry(old)
		m.notifyStatusChange()
		return nil
	}

	stopEntry(old)

	if _, err := os.Stat(path); os.IsNotExist(err) {
		m.mu.Lock()
		if m.entries[uuid] == old {
			delete(m.entries, uuid)
		}
		m.mu.Unlock()
		m.notifyStatusChange()
		return nil
	}

	var newEnt *pluginEntry
	switch rt {
	case pluginv1.RuntimeKind_RUNTIME_KIND_WASM:
		newEnt = m.loadWasmEntry(path, cfg)
	case pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE:
		newEnt = m.loadNativeEntry(path, cfg)
	default:
		return m.reloadLocked()
	}

	newKey := newEnt.uuid
	if newKey == "" {
		newKey = "err:" + path
	}

	m.mu.Lock()
	if newKey != uuid {
		if existing, exists := m.entries[newKey]; exists && existing != old {
			existing.mu.RLock()
			existingPath := existing.path
			existing.mu.RUnlock()
			m.mu.Unlock()

			stopEntry(newEnt)
			msg := fmt.Sprintf("plugin UUID collision: %q is already loaded from %s", newKey, existingPath)
			errEnt := &pluginEntry{
				mgr:        m,
				instanceID: m.instanceSeq.Add(1),
				uuid:       uuid,
				name:       oldName,
				runtime:    rt,
				path:       path,
				logs:       &logBuffer{},
				ws:         m.newPluginWSHub(),
			}
			errEnt.setError(&pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
				Message: msg,
			})
			m.mu.Lock()
			if m.entries[uuid] == nil || m.entries[uuid] == old {
				m.entries[uuid] = errEnt
			}
			m.mu.Unlock()
			m.notifyStatusChange()
			return errors.New(msg)
		}
		if m.entries[uuid] == old {
			delete(m.entries, uuid)
		}
	}
	markPluginAdmitted(newEnt)
	m.entries[newKey] = newEnt
	m.mu.Unlock()

	m.notifyPluginStarted(newEnt)
	m.notifyStatusChange()
	return nil
}

func closeBackendDrained(ent *pluginEntry, be pluginBackend) {
	closeBackendDrainedWithTimeout(ent, be, time.Second)
}

func closeBackendDrainedWithTimeout(ent *pluginEntry, be pluginBackend, timeout time.Duration) {
	httpDrained, dispatchDrained := ent.cancelAsyncHTTP()
	ent.stopWS()
	drained := waitDrained(dispatchDrained, timeout)
	if !drained && ent != nil && ent.logs != nil {
		ent.logs.Append("warning: timed out waiting for in-flight async HTTP work before closing backend")
	}
	if be != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[PluginHost] recovered panic closing backend: %v\n%s", r, debug.Stack())
				}
			}()
			_ = be.Close()
		}()
	}
	waitDrained(httpDrained, timeout)
	if ent != nil && ent.ws != nil {
		ent.ws.Wait()
	}
}

func cleanupPartialPluginStartup(ent *pluginEntry, fallbackBackend *pluginBackend) {
	if ent == nil {
		return
	}
	ent.mu.Lock()
	be := ent.backend
	ent.backend = nil
	ent.mu.Unlock()
	if fallbackBackend != nil {
		if be == nil {
			be = *fallbackBackend
		}
		*fallbackBackend = nil
	}
	closeBackendDrained(ent, be)
}

func (m *Manager) loadWasmEntry(path string, cfg *config.Config) (ent *pluginEntry) {
	ent = &pluginEntry{
		mgr:        m,
		instanceID: m.instanceSeq.Add(1),
		name:       filepath.Base(path),
		runtime:    pluginv1.RuntimeKind_RUNTIME_KIND_WASM,
		path:       path,
		state:      StatusError,
		logs:       &logBuffer{},
		ws:         m.newPluginWSHub(),
	}
	var startedBackend pluginBackend
	defer func() {
		if startedBackend != nil {
			cleanupPartialPluginStartup(ent, &startedBackend)
		}
	}()
	defer recoverPluginPanic(ent, m, "loadWasmEntry", func(_ string) {
		cleanupPartialPluginStartup(ent, &startedBackend)
	})

	wasmBytes, err := os.ReadFile(path)
	if err != nil {
		ent.errMsg = fmt.Sprintf("read wasm file: %v", err)
		return ent
	}
	sum := sha256.Sum256(wasmBytes)
	ent.binarySHA256 = hex.EncodeToString(sum[:])

	be, manifest, apiErr, err := newWasmBackend(m, ent, path, wasmBytes)
	if be != nil {
		startedBackend = be
	}
	ent.mu.Lock()
	if manifest != nil {
		ent.uuid = strings.TrimSpace(manifest.GetUuid())
		ent.name = strings.TrimSpace(manifest.GetName())
		ent.version = strings.TrimSpace(manifest.GetVersion())
		ent.author = strings.TrimSpace(manifest.GetAuthor())
		ent.description = strings.TrimSpace(manifest.GetDescription())
		ent.manifest = manifest
	}
	ent.mu.Unlock()
	if apiErr != nil || err != nil {
		if apiErr == nil {
			apiErr = &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_INTERNAL,
				Message: err.Error(),
			}
		}
		ent.setError(apiErr)
		return ent
	}
	if apiErr := CheckMinTownCrierVersion(manifest.GetMinTowncrierVersion(), m.opts.Callbacks.AppVersion); apiErr != nil {
		ent.setError(apiErr)
		return ent
	}

	if isPluginDisabled(cfg, ent.uuid) {
		ent.mu.Lock()
		ent.state = StatusDisabled
		ent.mu.Unlock()
		return ent
	}

	ent.mu.Lock()
	ent.backend = be
	ent.state = StatusStopped
	ent.mu.Unlock()
	ent.ws.Start(ent)
	if err := m.initBackend(ent, be); err != nil {
		ent.setError(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INTERNAL,
			Message: "Plugin Init failed: " + err.Error(),
		})
		return ent
	}

	ent.mu.Lock()
	ent.state = StatusRunning
	ent.mu.Unlock()
	startedBackend = nil
	ent.startEventWorker()
	m.replaySavedOverlayStyles(ent, cfg)
	return ent
}

func (m *Manager) loadNativeEntry(jsonPath string, cfg *config.Config) (ent *pluginEntry) {
	ent = &pluginEntry{
		mgr:        m,
		instanceID: m.instanceSeq.Add(1),
		name:       filepath.Base(filepath.Dir(jsonPath)),
		runtime:    pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE,
		path:       jsonPath,
		state:      StatusError,
		logs:       &logBuffer{},
		ws:         m.newPluginWSHub(),
	}
	var startedBackend pluginBackend
	defer func() {
		if startedBackend != nil {
			cleanupPartialPluginStartup(ent, &startedBackend)
		}
	}()
	defer recoverPluginPanic(ent, m, "loadNativeEntry", func(_ string) {
		cleanupPartialPluginStartup(ent, &startedBackend)
	})

	info, err := readNativeDescriptor(jsonPath)
	if info.desc.UUID != "" {
		ent.uuid = info.desc.UUID
	}
	if info.desc.Name != "" {
		ent.name = info.desc.Name
	}
	ent.version = info.desc.Version
	ent.author = info.desc.Author
	ent.description = info.desc.Description
	ent.binaryPath = info.binAbs
	if err != nil {
		ent.setError(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: err.Error(),
		})
		return ent
	}
	if apiErr := CheckMinTownCrierVersion(info.desc.EffectiveMinTownCrierVersion(), m.opts.Callbacks.AppVersion); apiErr != nil {
		ent.setError(apiErr)
		return ent
	}

	if isPluginDisabled(cfg, ent.uuid) {
		ent.state = StatusDisabled
		return ent
	}

	hasCandidatePin := false
	if cfg != nil {
		id := filepath.Base(info.dirAbs)
		if filepath.Dir(info.dirAbs) == filepath.Join(m.BaseDir(), "native") && cfg.Plugins.TrustedNative[id].PackageSHA256 != "" && ent.uuid != id {
			ent.setError(&pluginv1.APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, Message: "Curated plugin identity changed. Reinstall the verified release."})
			return ent
		}
		pin := cfg.Plugins.TrustedNative[ent.uuid]
		if pin.PackageSHA256 != "" {
			expected := filepath.Join(m.BaseDir(), "native", ent.uuid)
			if info.dirAbs != expected || info.binAbs != pin.BinaryPath {
				ent.setError(&pluginv1.APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, Message: "Curated package verification failed. Open Browse Plugins and reinstall the verified release."})
				return ent
			}
			hasCandidatePin = true
		} else {
			hasCandidatePin = strings.TrimSpace(pin.SHA256) != "" && strings.TrimSpace(pin.DirSHA256) != ""
		}
	}
	if !hasCandidatePin {
		if err := hashNativePackage(&info); err != nil {
			ent.setError(&pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
				Message: err.Error(),
			})
			return ent
		}
		ent.binarySHA256 = info.binSHA256
		ent.dirSHA256 = info.dirSHA256
		ent.packageSHA256 = info.packageSHA256
		ent.state = StatusAwaitingTrust
		return ent
	}

	// Single-pass copy + hash + verify directly into the private per-run staging dir.
	var stageRoot string
	if strings.TrimSpace(m.opts.BaseDir) != "" {
		stageRoot = filepath.Join(m.opts.BaseDir, ".native-stage")
	}
	prep, res, prepErr := prepareVerifiedNativeExec(stageRoot, info, ent.logs)
	if prepErr != nil {
		ent.setError(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: prepErr.Error(),
		})
		return ent
	}
	cleanupPrep := func() {
		if prep.afterStart != nil {
			prep.afterStart()
		}
		if prep.cleanup != nil {
			prep.cleanup()
		}
	}
	ent.binarySHA256 = res.binSHA256
	ent.dirSHA256 = res.dirSHA256
	ent.packageSHA256 = res.packageSHA256
	info.binSHA256 = res.binSHA256
	info.binSize = res.binSize
	info.dirSHA256 = res.dirSHA256
	info.packageSHA256 = res.packageSHA256

	if cfg != nil {
		pin := cfg.Plugins.TrustedNative[ent.uuid]
		if pin.PackageSHA256 != "" {
			expected := filepath.Join(m.BaseDir(), "native", ent.uuid)
			dirPinOK := strings.TrimSpace(pin.DirSHA256) == "" || strings.EqualFold(strings.TrimSpace(pin.DirSHA256), res.dirSHA256)
			if info.dirAbs != expected || info.binAbs != pin.BinaryPath ||
				res.packageSHA256 == "" || res.packageSHA256 != pin.PackageSHA256 ||
				!strings.EqualFold(res.binSHA256, strings.TrimSpace(pin.SHA256)) || !dirPinOK {
				cleanupPrep()
				ent.setError(&pluginv1.APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, Message: "Curated package verification failed. Open Browse Plugins and reinstall the verified release."})
				return ent
			}
		} else if !strings.EqualFold(res.binSHA256, strings.TrimSpace(pin.SHA256)) ||
			strings.TrimSpace(pin.DirSHA256) == "" ||
			!strings.EqualFold(res.dirSHA256, strings.TrimSpace(pin.DirSHA256)) {
			// Manual pins require both executable SHA-256 and directory SHA-256.
			// Legacy SHA-256-only manual pins intentionally require one-time re-approval.
			cleanupPrep()
			ent.state = StatusAwaitingTrust
			return ent
		}
	} else {
		cleanupPrep()
		ent.state = StatusAwaitingTrust
		return ent
	}

	be, manifest, apiErr, err := startNativeBackendWithPrepared(m, ent, info, prep)
	if be != nil {
		startedBackend = be
	}
	if apiErr != nil || err != nil {
		if apiErr == nil {
			apiErr = &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_INTERNAL,
				Message: err.Error(),
			}
		}
		ent.setError(apiErr)
		return ent
	}
	if apiErr := CheckMinTownCrierVersion(manifest.GetMinTowncrierVersion(), m.opts.Callbacks.AppVersion); apiErr != nil {
		ent.setError(apiErr)
		return ent
	}

	ent.mu.Lock()
	if manifest != nil {
		ent.manifest = manifest
		if manifest.GetName() != "" {
			ent.name = manifest.GetName()
		}
		if manifest.GetVersion() != "" {
			ent.version = manifest.GetVersion()
		}
	}
	ent.backend = be
	ent.state = StatusStopped
	ent.mu.Unlock()
	be.allowHostCalls()
	ent.ws.Start(ent)
	if err := m.initBackend(ent, be); err != nil {
		ent.setError(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INTERNAL,
			Message: "Plugin Init failed: " + err.Error(),
		})
		return ent
	}

	ent.mu.Lock()
	ent.state = StatusRunning
	ent.mu.Unlock()
	startedBackend = nil
	ent.startEventWorker()
	m.replaySavedOverlayStyles(ent, cfg)
	return ent
}

func (m *Manager) initBackend(ent *pluginEntry, be pluginBackend) error {
	appVer := m.opts.Callbacks.AppVersion
	if appVer == "" {
		appVer = "dev"
	}
	gs := m.GetGlobalSettings(ent.uuid)
	var granted []string
	if ent.manifest != nil {
		granted = ResolveGrantedCapabilities(ent.manifest.GetRequiredCapabilities(), ent.manifest.GetOptionalCapabilities())
	}
	tzName, tzOff := time.Now().Zone()
	resp, err := be.Dispatch(context.Background(), &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_Init{
			Init: &pluginv1.InitRequest{
				HostApiVersion: &pluginv1.ProtocolVersion{
					Major:        HostAPIMajor,
					Minor:        HostAPIMinor,
					Patch:        HostAPIPatch,
					MinHostMinor: HostAPIMinor,
				},
				HostAppVersion:        appVer,
				SupportedCapabilities: slices.Clone(SupportedCapabilities),
				GrantedCapabilities:   granted,
				GlobalSettings:        gs,
				HostUtcOffsetSeconds:  int32(tzOff),
				HostTzName:            tzName,
			},
		},
	})
	if err != nil {
		return err
	}
	if ack := resp.GetAck(); ack != nil && !ack.GetOk() {
		if ack.GetError() != nil {
			return errors.New(ack.GetError().GetMessage())
		}
		return errors.New("plugin rejected Init")
	}
	return nil
}

// Plugins returns a sorted snapshot of all discovered plugins and their current state.
func (m *Manager) Plugins() []PluginStatus {
	m.mu.RLock()
	out := make([]PluginStatus, 0, len(m.entries))
	for _, ent := range m.entries {
		ent.mu.RLock()
		var caps []string
		var optCaps []string
		var grantedCaps []string
		var perms *pluginv1.Permissions
		var allowed []string
		var schema []*pluginv1.SettingField
		var actions []*pluginv1.ActionDescriptor
		var triggers []*pluginv1.TriggerDescriptor
		var views []*pluginv1.ViewDescriptor
		var overlayWidgets []*pluginv1.OverlayWidgetDescriptor
		apiVer := ""
		if ent.manifest != nil {
			caps = slices.Clone(ent.manifest.GetRequiredCapabilities())
			optCaps = slices.Clone(ent.manifest.GetOptionalCapabilities())
			grantedCaps = ResolveGrantedCapabilities(caps, optCaps)
			perms = ent.manifest.GetPermissions()
			if perms != nil {
				allowed = slices.Clone(perms.GetAllowedHosts())
			}
			schema = ent.manifest.GetGlobalSettingsSchema()
			actions = slices.Clone(ent.manifest.GetActions())
			triggers = slices.Clone(ent.manifest.GetTriggers())
			views = slices.Clone(ent.manifest.GetViews())
			overlayWidgets = slices.Clone(ent.manifest.GetOverlayWidgets())
			apiVer = FormatVersion(ent.manifest.GetApiVersion())
		}
		var visuals map[string]*pluginv1.ActionVisualState
		if len(ent.actionVisuals) > 0 {
			visuals = make(map[string]*pluginv1.ActionVisualState, len(ent.actionVisuals))
			for k, av := range ent.actionVisuals {
				if av != nil {
					if cloned, ok := proto.Clone(av).(*pluginv1.ActionVisualState); ok {
						visuals[k] = cloned
					}
				}
			}
		}
		out = append(out, PluginStatus{
			InstanceID:        ent.instanceID,
			UUID:              ent.uuid,
			Name:              ent.name,
			Version:           ent.version,
			Author:            ent.author,
			Description:       ent.description,
			Runtime:           ent.runtime,
			Path:              ent.path,
			BinaryPath:        ent.binaryPath,
			BinarySHA256:         ent.binarySHA256,
			APIVersion:           apiVer,
			RequiredCapabilities: caps,
			OptionalCapabilities: optCaps,
			GrantedCapabilities:  grantedCaps,
			Permissions:          perms,
			AllowedHosts:      allowed,
			HasGlobalSettings: len(schema) > 0,
			GlobalSchema:      schema,
			ActionCount:       len(actions),
			Actions:           actions,
			ActionVisuals:     visuals,
			Triggers:          triggers,
			Views:             views,
			OverlayWidgets:    overlayWidgets,
			State:             ent.state,
			Error:             ent.errMsg,
			APIError:          ent.apiErr,
		})
		ent.mu.RUnlock()
	}
	m.mu.RUnlock()

	slices.SortFunc(out, func(a, b PluginStatus) int {
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})
	return out
}

// FindRunningPluginByCapability returns the UUID of the first running plugin declaring capability,
// sorted deterministically by UUID.
func (m *Manager) FindRunningPluginByCapability(capability string) (string, bool) {
	if m == nil {
		return "", false
	}
	want := strings.TrimSpace(capability)
	if want == "" {
		return "", false
	}
	var matches []string
	for _, st := range m.Plugins() {
		hasCap := slices.Contains(st.RequiredCapabilities, want) || slices.Contains(st.GrantedCapabilities, want)
		if st.State == StatusRunning && hasCap && strings.TrimSpace(st.UUID) != "" {
			matches = append(matches, st.UUID)
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	slices.Sort(matches)
	return matches[0], true
}

// FindPluginByCapability returns the status of any discovered plugin declaring capability (or matching
// the well-known Streamer.bot C# sidecar UUID when awaiting trust before manifest discovery),
// sorted deterministically by UUID.
func (m *Manager) FindPluginByCapability(capability string) (PluginStatus, bool) {
	if m == nil {
		return PluginStatus{}, false
	}
	want := strings.TrimSpace(capability)
	if want == "" {
		return PluginStatus{}, false
	}
	var matches []PluginStatus
	for _, st := range m.Plugins() {
		if slices.Contains(st.RequiredCapabilities, want) ||
			(want == "compat.streamerbot.v1" && strings.EqualFold(strings.TrimSpace(st.UUID), "com.mrpoundsign.towncrier.sbcompat")) {
			matches = append(matches, st)
		}
	}
	if len(matches) == 0 {
		return PluginStatus{}, false
	}
	slices.SortFunc(matches, func(a, b PluginStatus) int {
		return cmp.Compare(strings.ToLower(a.UUID), strings.ToLower(b.UUID))
	})
	return matches[0], true
}

// PluginLogs returns the latest buffered log lines for pluginUUID.
func (m *Manager) PluginLogs(pluginUUID string) []string {
	m.mu.RLock()
	ent := m.entries[strings.TrimSpace(pluginUUID)]
	m.mu.RUnlock()
	if ent == nil || ent.logs == nil {
		return nil
	}
	return ent.logs.Snapshot()
}

// SetPluginEnabled enables or disables a plugin in config and reloads the manager.
func (m *Manager) SetPluginEnabled(pluginUUID string, enabled bool) error {
	uuid := strings.TrimSpace(pluginUUID)
	if uuid == "" {
		return errors.New("plugin UUID cannot be empty")
	}
	if m.opts.Callbacks.UpdateConfig != nil {
		if err := m.opts.Callbacks.UpdateConfig(func(c *config.Config) {
			filtered := make([]string, 0, len(c.Plugins.DisabledPlugins))
			for _, id := range c.Plugins.DisabledPlugins {
				if id != uuid {
					filtered = append(filtered, id)
				}
			}
			if !enabled {
				filtered = append(filtered, uuid)
			}
			c.Plugins.DisabledPlugins = filtered
		}); err != nil {
			return err
		}
	}
	return m.reloadPlugin(uuid)
}

// TrustNativePlugin records user approval for a native plugin's current binary SHA-256 and reloads that plugin.
func (m *Manager) TrustNativePlugin(pluginUUID string) error {
	uuid := strings.TrimSpace(pluginUUID)
	m.mu.RLock()
	ent := m.entries[uuid]
	m.mu.RUnlock()
	if ent == nil {
		return fmt.Errorf("unknown plugin %q", uuid)
	}
	ent.mu.RLock()
	rt := ent.runtime
	hash := ent.binarySHA256
	dirHash := ent.dirSHA256
	binPath := ent.binaryPath
	ent.mu.RUnlock()
	if rt != pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE {
		return errors.New("only native plugins require trust approval")
	}
	if hash == "" || dirHash == "" {
		return errors.New("native plugin binary hash unavailable")
	}

	if m.opts.Callbacks.UpdateConfig != nil {
		if err := m.opts.Callbacks.UpdateConfig(func(c *config.Config) {
			if c.Plugins.TrustedNative == nil {
				c.Plugins.TrustedNative = make(map[string]config.TrustedNativePlugin)
			}
			c.Plugins.TrustedNative[uuid] = config.TrustedNativePlugin{
				SHA256:     hash,
				DirSHA256:  dirHash,
				ApprovedAt: time.Now().UTC().Format(time.RFC3339),
				BinaryPath: binPath,
			}
		}); err != nil {
			return err
		}
	}
	return m.reloadPlugin(uuid)
}

// RevokeNativeTrust removes trust approval for a native plugin and reloads that plugin.
func (m *Manager) RevokeNativeTrust(pluginUUID string) error {
	uuid := strings.TrimSpace(pluginUUID)
	if m.opts.Callbacks.UpdateConfig != nil {
		if err := m.opts.Callbacks.UpdateConfig(func(c *config.Config) {
			pin := c.Plugins.TrustedNative[uuid]
			if pin.PackageSHA256 != "" {
				pin.SHA256 = ""
				c.Plugins.TrustedNative[uuid] = pin
			} else {
				delete(c.Plugins.TrustedNative, uuid)
			}
		}); err != nil {
			return err
		}
	}
	return m.reloadPlugin(uuid)
}

type configActionFileOverridesContextKey struct{}

// InvokeConfigAction dispatches an interactive button action from Settings -> Plugins -> Configure.
func (m *Manager) InvokeConfigAction(ctx context.Context, pluginUUID, actionKey string, settings *pluginv1.SettingsMap) error {
	uuid := strings.TrimSpace(pluginUUID)
	m.mu.RLock()
	ent := m.entries[uuid]
	m.mu.RUnlock()
	if ent == nil {
		return fmt.Errorf("unknown plugin %q", uuid)
	}
	ent.mu.RLock()
	be := ent.backend
	st := ent.state
	manifest := ent.manifest
	ent.mu.RUnlock()
	if be == nil || st != StatusRunning {
		return fmt.Errorf("plugin %q is not running", ent.name)
	}
	if settings != nil && manifest != nil {
		fileKeys := schemaFileKeys(manifest.GetGlobalSettingsSchema())
		if len(fileKeys) > 0 {
			overrides := make(map[string]string, len(fileKeys))
			vals := settings.GetValues()
			for fk := range fileKeys {
				if sv, ok := vals[fk]; ok && sv != nil {
					overrides[fk] = strings.TrimSpace(sv.GetStringVal())
				}
			}
			if len(overrides) > 0 {
				ctx = context.WithValue(ctx, configActionFileOverridesContextKey{}, overrides)
			}
		}
	}
	resp, err := be.Dispatch(ctx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnConfigAction{
			OnConfigAction: &pluginv1.OnConfigActionRequest{
				ActionKey: actionKey,
				Settings:  settings,
			},
		},
	})
	if err != nil {
		return err
	}
	if ack := resp.GetAck(); ack != nil && !ack.GetOk() {
		if ack.GetError() != nil {
			return pluginsdk.FromProto(ack.GetError())
		}
		return errors.New("config action failed")
	}
	return nil
}

func (m *Manager) notifyGlobalSettings(pluginUUID string, settings *pluginv1.SettingsMap) error {
	m.mu.RLock()
	ent := m.entries[pluginUUID]
	m.mu.RUnlock()
	if ent == nil {
		return nil
	}
	ent.mu.RLock()
	be := ent.backend
	st := ent.state
	ent.mu.RUnlock()
	if be == nil || st != StatusRunning {
		return nil
	}
	resp, err := be.Dispatch(context.Background(), &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnGlobalSettings{
			OnGlobalSettings: &pluginv1.OnGlobalSettingsRequest{Settings: settings},
		},
	})
	if err != nil {
		return err
	}
	if ack := resp.GetAck(); ack != nil && !ack.GetOk() && ack.GetError() != nil {
		return pluginsdk.FromProto(ack.GetError())
	}
	return nil
}

// DispatchStreamEvent fans out a normalized chat.Event to all running plugins with read_events permission.
func (m *Manager) DispatchStreamEvent(ev *chat.Event) {
	m.DispatchStreamEventWithState(ev, 0, false)
}

// SetAvatarURLResolver registers a hook that maps a normalized event's upstream avatar URL
// to a local same-origin TownCrier avatar endpoint (e.g. /api/overlay/avatar?...).
func (m *Manager) SetAvatarURLResolver(fn func(platform, channel, username, liveURL string) string) {
	m.mu.Lock()
	m.avatarURLResolver = fn
	m.mu.Unlock()
}

func (m *Manager) streamEventToProto(ev *chat.Event) *pluginv1.StreamEvent {
	pbEv := chatEventToProto(ev)
	m.mu.RLock()
	resolver := m.avatarURLResolver
	m.mu.RUnlock()
	if resolver != nil {
		pbEv.AvatarUrl = resolver(ev.Platform, ev.Channel, ev.UserName, pbEv.LiveAvatarUrl)
	}
	return pbEv
}

// DispatchStreamEventWithState fans out a normalized chat.Event along with active live stream session metadata.
func (m *Manager) DispatchStreamEventWithState(ev *chat.Event, streamSessionID int64, streamIsLive bool) {
	if ev == nil {
		return
	}
	pbEv := m.streamEventToProto(ev)
	pbEv.StreamSessionId = streamSessionID
	pbEv.StreamIsLive = streamIsLive
	req := &pluginv1.OnEventRequest{
		Event: &pluginv1.OnEventRequest_StreamEvent{StreamEvent: pbEv},
	}

	m.mu.RLock()
	for _, ent := range m.entries {
		ent.mu.RLock()
		ok := ent.state == StatusRunning && ent.manifest != nil && ent.manifest.GetPermissions().GetReadEvents() &&
			eventSubscribed(ent.manifest.GetSubscribedEvents(), string(ev.Kind))
		ent.mu.RUnlock()
		if ok {
			ent.enqueueEvent(req)
		}
	}
	m.mu.RUnlock()
}

// DispatchModerationEvent fans out a moderation sync event to subscribed plugins.
func (m *Manager) DispatchModerationEvent(ev *chat.ModerationEvent) {
	if ev == nil {
		return
	}
	req := &pluginv1.OnEventRequest{
		Event: &pluginv1.OnEventRequest_ModerationEvent{
			ModerationEvent: &pluginv1.ModerationEvent{
				Platform:        ev.Platform,
				Channel:         ev.Channel,
				Action:          string(ev.Action),
				TargetMessageId: ev.TargetMessageID,
				TargetUserId:    ev.TargetUserID,
				TimestampUnixMs: ev.Timestamp.UnixMilli(),
			},
		},
	}
	m.mu.RLock()
	for _, ent := range m.entries {
		ent.mu.RLock()
		ok := ent.state == StatusRunning && ent.manifest != nil && ent.manifest.GetPermissions().GetReadEvents() &&
			eventSubscribed(ent.manifest.GetSubscribedEvents(), "moderation")
		ent.mu.RUnlock()
		if ok {
			ent.enqueueEvent(req)
		}
	}
	m.mu.RUnlock()
}

// DispatchTTSLifecycle fans out TTS start/finish notifications to subscribed plugins (for music ducking, etc.).
func (m *Manager) DispatchTTSLifecycle(ev *pluginv1.TTSSpeechLifecycleEvent) {
	if ev == nil {
		return
	}
	req := &pluginv1.OnEventRequest{
		Event: &pluginv1.OnEventRequest_TtsLifecycle{TtsLifecycle: ev},
	}
	m.mu.RLock()
	for _, ent := range m.entries {
		ent.mu.RLock()
		ok := ent.state == StatusRunning && ent.manifest != nil && ent.manifest.GetPermissions().GetReadEvents() &&
			eventSubscribed(ent.manifest.GetSubscribedEvents(), "tts_lifecycle")
		ent.mu.RUnlock()
		if ok {
			ent.enqueueEvent(req)
		}
	}
	m.mu.RUnlock()
}

// DispatchMicActivity fans out microphone activity transitions to subscribed plugins (for music ducking, etc.).
func (m *Manager) DispatchMicActivity(ev *pluginv1.MicActivityEvent) {
	if ev == nil {
		return
	}
	req := &pluginv1.OnEventRequest{
		Event: &pluginv1.OnEventRequest_MicActivity{MicActivity: ev},
	}
	m.mu.RLock()
	for _, ent := range m.entries {
		ent.mu.RLock()
		ok := ent.state == StatusRunning && ent.manifest != nil && ent.manifest.GetPermissions().GetReadEvents() &&
			eventSubscribed(ent.manifest.GetSubscribedEvents(), "mic_activity")
		ent.mu.RUnlock()
		if ok {
			ent.enqueueEvent(req)
		}
	}
	m.mu.RUnlock()
}

// DispatchVoiceTranscript fans out finalized STT transcripts to subscribed plugins.
func (m *Manager) DispatchVoiceTranscript(ev *pluginv1.VoiceTranscriptEvent) {
	if ev == nil {
		return
	}
	req := &pluginv1.OnEventRequest{
		Event: &pluginv1.OnEventRequest_VoiceTranscript{VoiceTranscript: ev},
	}
	m.mu.RLock()
	for _, ent := range m.entries {
		ent.mu.RLock()
		ok := ent.state == StatusRunning && ent.manifest != nil && ent.manifest.GetPermissions().GetReadEvents() &&
			eventSubscribed(ent.manifest.GetSubscribedEvents(), "stt_transcript")
		ent.mu.RUnlock()
		if ok {
			ent.enqueueEvent(req)
		}
	}
	m.mu.RUnlock()
}

func eventSubscribed(subs []string, kind string) bool {
	if len(subs) == 0 {
		return true
	}
	for _, s := range subs {
		if s == "*" || strings.EqualFold(strings.TrimSpace(s), kind) {
			return true
		}
	}
	return false
}

func subscribesBeforeTTS(man *pluginv1.Manifest) bool {
	if man == nil {
		return false
	}
	for _, s := range man.GetSubscribedEvents() {
		if strings.EqualFold(strings.TrimSpace(s), "before_tts") || s == "*" {
			return true
		}
	}
	return manifestHasGrantedCapability(man, "bot.before_tts.v1")
}

// InvokeBeforeTTS runs synchronous pre-TTS middleware across subscribed plugins within a strict <= 500ms budget.
// Any plugin returning consume=true halts the pipeline and suppresses TTS for the utterance.
func (m *Manager) InvokeBeforeTTS(
	ctx context.Context,
	ev *chat.Event,
	proposedText string,
	proposedVoice string,
	proposedSpeed float32,
	streamSessionID int64,
	streamIsLive bool,
) (consume bool, finalText string, finalVoice string, finalSpeed float32) {
	finalText = proposedText
	finalVoice = proposedVoice
	finalSpeed = proposedSpeed
	if ev == nil {
		return false, finalText, finalVoice, finalSpeed
	}

	type target struct {
		ent *pluginEntry
		be  pluginBackend
	}
	var targets []target
	m.mu.RLock()
	for _, ent := range m.entries {
		ent.mu.RLock()
		ok := ent.state == StatusRunning && ent.backend != nil && subscribesBeforeTTS(ent.manifest)
		be := ent.backend
		ent.mu.RUnlock()
		if ok {
			targets = append(targets, target{ent: ent, be: be})
		}
	}
	m.mu.RUnlock()
	if len(targets) == 0 {
		return false, finalText, finalVoice, finalSpeed
	}

	budgetCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	pbEv := m.streamEventToProto(ev)
	pbEv.StreamSessionId = streamSessionID
	pbEv.StreamIsLive = streamIsLive

	for _, t := range targets {
		if budgetCtx.Err() != nil {
			break
		}
		resp, err := t.be.Dispatch(budgetCtx, &pluginv1.HostEnvelope{
			Payload: &pluginv1.HostEnvelope_BeforeTts{
				BeforeTts: &pluginv1.BeforeTTSRequest{
					Event:         pbEv,
					ProposedText:  finalText,
					ProposedVoice: finalVoice,
					ProposedSpeed: finalSpeed,
				},
			},
		})
		if err != nil {
			if t.ent != nil && t.ent.logs != nil {
				t.ent.logs.Append("before_tts error: " + err.Error())
			}
			continue
		}
		if bResp := resp.GetBeforeTtsResponse(); bResp != nil {
			if txt := bResp.GetOverrideText(); txt != "" {
				finalText = txt
			}
			if v := strings.TrimSpace(bResp.GetOverrideVoice()); v != "" {
				finalVoice = v
			}
			if sp := bResp.GetOverrideSpeed(); sp > 0 {
				finalSpeed = sp
			}
			if bResp.GetConsume() {
				return true, finalText, finalVoice, finalSpeed
			}
		}
	}
	return false, finalText, finalVoice, finalSpeed
}

// RunPluginAction invokes an action declared by pluginUUID and returns updated arguments and continuation flag.
func (m *Manager) RunPluginAction(ctx context.Context, pluginUUID, actionID string, args *pluginv1.ActionArgs) (bool, *pluginv1.ActionArgs, error) {
	_, be, man, err := m.runningBackend(pluginUUID)
	if err != nil {
		return false, args, err
	}
	hasCap := manifestHasGrantedCapability(man, "bot.actions.v1")
	if len(man.GetActions()) == 0 && !hasCap {
		return false, args, pluginsdk.FromProto(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_CAPABILITY,
			Message: "plugin does not declare any automatable actions",
		})
	}
	resp, err := be.Dispatch(ctx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_RunAction{
			RunAction: &pluginv1.RunActionRequest{
				ActionId: actionID,
				Args:     args,
			},
		},
	})
	if err != nil {
		return false, args, err
	}
	if ack := resp.GetAck(); ack != nil {
		if !ack.GetOk() && ack.GetError() != nil {
			return false, args, pluginsdk.FromProto(ack.GetError())
		}
		return ack.GetOk(), args, nil
	}
	ra := resp.GetRunActionResponse()
	if ra == nil {
		return false, args, errors.New("plugin returned unexpected response for RunAction")
	}
	if ra.GetError() != nil {
		return false, ra.GetUpdatedArgs(), pluginsdk.FromProto(ra.GetError())
	}
	updated := ra.GetUpdatedArgs()
	if updated == nil {
		updated = args
	}
	return ra.GetContinueChain(), updated, nil
}

func (m *Manager) handleHostCall(ctx context.Context, ent *pluginEntry, pEnv *pluginv1.PluginEnvelope) (resp *pluginv1.HostCallResponse) {
	if ent == nil || pEnv == nil {
		return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "invalid host call")
	}
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprintf("recovered panic in handleHostCall: %v", r)
			log.Printf("[PluginHost] %s\n%s", msg, debug.Stack())
			if ent.logs != nil {
				ent.logs.Append(msg)
			}
			resp = hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, msg)
		}
	}()

	ent.mu.RLock()
	uuid := ent.uuid
	manifest := ent.manifest
	rt := ent.runtime
	st := ent.state
	be := ent.backend
	binSHA := ent.binarySHA256
	dirSHA := ent.dirSHA256
	pkgSHA := ent.packageSHA256
	ent.mu.RUnlock()

	if manifest == nil && rt == pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE {
		return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "host calls are not permitted before plugin manifest verification completes")
	}

	perms := manifest.GetPermissions()

	switch pay := pEnv.Payload.(type) {
	case *pluginv1.PluginEnvelope_Log:
		if pay.Log != nil {
			ent.logs.Append(fmt.Sprintf("[%s] %s", strings.TrimPrefix(pay.Log.GetLevel().String(), "LOG_LEVEL_"), pay.Log.GetMessage()))
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_GetGlobalSettings:
		return &pluginv1.HostCallResponse{
			Ok: true,
			Result: &pluginv1.HostCallResponse_GlobalSettings{
				GlobalSettings: &pluginv1.GetGlobalSettingsResponse{
					Settings: m.GetGlobalSettings(uuid),
				},
			},
		}

	case *pluginv1.PluginEnvelope_SaveGlobalSettings:
		if pay.SaveGlobalSettings == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing save_global_settings payload")
		}
		schema := manifest.GetGlobalSettingsSchema()
		if err := m.saveGlobalSettingsWithSchema(uuid, pay.SaveGlobalSettings.GetSettings(), schema); err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_SetTimer:
		if pay.SetTimer == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing set_timer payload")
		}
		if be == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "plugin backend is not active")
		}
		if apiErr := be.SetTimer(pay.SetTimer.GetTimerId(), pay.SetTimer.GetContext(), pay.SetTimer.GetIntervalMs()); apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_HttpRequest:
		if pay.HttpRequest == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing http_request payload")
		}
		enforce := rt == pluginv1.RuntimeKind_RUNTIME_KIND_WASM || len(perms.GetAllowedHosts()) > 0
		var allowed []string
		if perms != nil {
			allowed = perms.GetAllowedHosts()
		}
		if pay.HttpRequest.GetAsync() {
			if st != StatusRunning {
				return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "async HTTP is only permitted while plugin is running")
			}
			if strings.TrimSpace(pay.HttpRequest.GetUrl()) == "" {
				return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "HTTPRequest requires a non-empty URL")
			}
			if enforce && !IsHostAllowed(pay.HttpRequest.GetUrl(), allowed) {
				return &pluginv1.HostCallResponse{
					Ok: false,
					Error: &pluginv1.APIError{
						Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
						Message: fmt.Sprintf("HTTP request to %q blocked by plugin allowed_hosts sandbox", pay.HttpRequest.GetUrl()),
					},
				}
			}
			httpCtx, release, apiErr := ent.acquireAsyncHTTP()
			if apiErr != nil {
				return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
			}
			reqCopy, ok := proto.Clone(pay.HttpRequest).(*pluginv1.HTTPRequest)
			if !ok || reqCopy == nil {
				release()
				return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, "failed cloning http_request")
			}
			allowedCopy := slices.Clone(allowed)
			go func() {
				defer release()
				defer recoverPluginPanic(ent, m, "asyncHTTP", nil)
				resp, _ := ExecuteHTTP(httpCtx, m.httpClient, allowedCopy, enforce, reqCopy)
				if httpCtx.Err() != nil {
					return
				}
				ent.mu.RLock()
				curBe := ent.backend
				st := ent.state
				ent.mu.RUnlock()
				if curBe == nil || st != StatusRunning || httpCtx.Err() != nil {
					return
				}
				releaseDispatch, ok := ent.acquireAsyncHTTPDispatch()
				if !ok {
					return
				}
				defer releaseDispatch()
				if _, err := curBe.Dispatch(httpCtx, &pluginv1.HostEnvelope{
					Payload: &pluginv1.HostEnvelope_OnHttpResult{
						OnHttpResult: &pluginv1.OnHTTPResultRequest{
							AsyncId:  reqCopy.GetAsyncId(),
							Response: resp,
						},
					},
				}); err != nil && httpCtx.Err() == nil && ent.logs != nil {
					ent.logs.Append("async http result dispatch error: " + err.Error())
				}
			}()
			return &pluginv1.HostCallResponse{Ok: true}
		}

		resp, apiErr := ExecuteHTTP(ctx, m.httpClient, allowed, enforce, pay.HttpRequest)
		if apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_HttpResponse{HttpResponse: resp},
		}

	case *pluginv1.PluginEnvelope_Speak:
		if !perms.GetSpeakTts() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare speak_tts permission")
		}
		if pay.Speak == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing speak payload")
		}
		if m.opts.Callbacks.OnSpeak == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "TTS speak callback unavailable")
		}
		err := m.opts.Callbacks.OnSpeak(SpeakRequest{
			PluginUUID: uuid,
			Text:       pay.Speak.GetText(),
			VoiceID:    pay.Speak.GetVoiceId(),
			Speed:      pay.Speak.GetSpeed(),
			Priority:   int(pay.Speak.GetPriority()),
			Username:   pay.Speak.GetUsername(),
		})
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, err.Error())
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_KvGet:
		if !perms.GetKvStorage() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare kv_storage permission")
		}
		if pay.KvGet == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing kv_get payload")
		}
		val, found, apiErr := m.kvStore.Get(ctx, uuid, pay.KvGet.GetKey())
		if apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_KvGet{KvGet: &pluginv1.KVGetResponse{Found: found, Value: val}},
		}

	case *pluginv1.PluginEnvelope_KvSet:
		if !perms.GetKvStorage() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare kv_storage permission")
		}
		if pay.KvSet == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing kv_set payload")
		}
		if apiErr := m.kvStore.Set(ctx, uuid, pay.KvSet.GetKey(), pay.KvSet.GetValue()); apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_KvDelete:
		if !perms.GetKvStorage() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare kv_storage permission")
		}
		if pay.KvDelete == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing kv_delete payload")
		}
		if apiErr := m.kvStore.Delete(ctx, uuid, pay.KvDelete.GetKey()); apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_KvList:
		if !perms.GetKvStorage() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare kv_storage permission")
		}
		if pay.KvList == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing kv_list payload")
		}
		keys, apiErr := m.kvStore.List(ctx, uuid, pay.KvList.GetPrefix(), pay.KvList.GetLimit())
		if apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_KvList{KvList: &pluginv1.KVListResponse{Keys: keys}},
		}

	case *pluginv1.PluginEnvelope_OverlayBroadcast:
		if !perms.GetOverlayBroadcast() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare overlay_broadcast permission")
		}
		if pay.OverlayBroadcast == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing overlay_broadcast payload")
		}
		if m.opts.Callbacks.OnOverlayBroadcast != nil {
			m.opts.Callbacks.OnOverlayBroadcast(uuid, pay.OverlayBroadcast.GetEventName(), pay.OverlayBroadcast.GetJsonPayload())
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_PushUiSnapshot:
		if !perms.GetUiViews() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare ui_views permission")
		}
		if pay.PushUiSnapshot == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing push_ui_snapshot payload")
		}
		m.notifyUIUpdate(PluginUIUpdate{
			PluginUUID: uuid,
			ViewID:     pay.PushUiSnapshot.GetViewId(),
			Snapshot:   pay.PushUiSnapshot,
		})
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_PushUiPatch:
		if !perms.GetUiViews() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare ui_views permission")
		}
		if pay.PushUiPatch == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing push_ui_patch payload")
		}
		m.notifyUIUpdate(PluginUIUpdate{
			PluginUUID: uuid,
			ViewID:     pay.PushUiPatch.GetViewId(),
			Patch:      pay.PushUiPatch,
		})
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_SendChat:
		if !perms.GetSendChat() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare send_chat permission")
		}
		if pay.SendChat == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing send_chat payload")
		}
		if m.opts.Callbacks.OnSendChat == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "send_chat callback unavailable")
		}
		if err := m.opts.Callbacks.OnSendChat(ctx, uuid, pay.SendChat); err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_Moderate:
		if !perms.GetModerate() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare moderate permission")
		}
		if pay.Moderate == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing moderate payload")
		}
		if m.opts.Callbacks.OnModerate == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "moderate callback unavailable")
		}
		if err := m.opts.Callbacks.OnModerate(ctx, uuid, pay.Moderate); err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_GetVar:
		if !perms.GetKvStorage() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare kv_storage permission")
		}
		if pay.GetVar == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing get_var payload")
		}
		if m.opts.Callbacks.OnGetVar == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "get_var callback unavailable")
		}
		val, found, err := m.opts.Callbacks.OnGetVar(ctx, uuid, pay.GetVar)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_GetVar{GetVar: &pluginv1.GetVarResponse{Found: found, Value: val}},
		}

	case *pluginv1.PluginEnvelope_SetVar:
		if !perms.GetKvStorage() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare kv_storage permission")
		}
		if pay.SetVar == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing set_var payload")
		}
		if m.opts.Callbacks.OnSetVar == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "set_var callback unavailable")
		}
		if err := m.opts.Callbacks.OnSetVar(ctx, uuid, pay.SetVar); err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_EmitTrigger:
		if !perms.GetRunActions() && !perms.GetReadEvents() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare run_actions or read_events permission")
		}
		if pay.EmitTrigger == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing emit_trigger payload")
		}
		if m.opts.Callbacks.OnEmitTrigger == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "emit_trigger callback unavailable")
		}
		if err := m.opts.Callbacks.OnEmitTrigger(ctx, uuid, pay.EmitTrigger); err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_RunBotAction:
		if !perms.GetRunActions() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare run_actions permission")
		}
		if pay.RunBotAction == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing run_bot_action payload")
		}
		if m.opts.Callbacks.OnRunBotAction == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "run_bot_action callback unavailable")
		}
		if err := m.opts.Callbacks.OnRunBotAction(ctx, uuid, pay.RunBotAction); err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_UpdateActionVisual:
		if pay.UpdateActionVisual == nil || strings.TrimSpace(pay.UpdateActionVisual.GetActionId()) == "" {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing action_id in update_action_visual")
		}
		cloned, ok := proto.Clone(pay.UpdateActionVisual).(*pluginv1.ActionVisualState)
		if !ok {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, "failed cloning action visual state")
		}
		ent.mu.Lock()
		if ent.actionVisuals == nil {
			ent.actionVisuals = make(map[string]*pluginv1.ActionVisualState)
		}
		ent.actionVisuals[strings.TrimSpace(cloned.GetActionId())] = cloned
		ent.mu.Unlock()
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_ObsRequest:
		if !perms.GetRunActions() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare run_actions permission")
		}
		if pay.ObsRequest == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing obs_request payload")
		}
		if m.opts.Callbacks.OnOBS == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "obs callback unavailable")
		}
		resp, err := m.opts.Callbacks.OnOBS(ctx, uuid, pay.ObsRequest)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_ObsResponse{ObsResponse: resp},
		}

	case *pluginv1.PluginEnvelope_PlaySound:
		if !perms.GetSpeakTts() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare speak_tts permission")
		}
		if pay.PlaySound == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing play_sound payload")
		}
		if m.opts.Callbacks.OnPlaySound == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "play_sound callback unavailable")
		}
		resp, err := m.opts.Callbacks.OnPlaySound(ctx, uuid, pay.PlaySound)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_PlaySound{PlaySound: resp},
		}

	case *pluginv1.PluginEnvelope_GroupRequest:
		if !perms.GetKvStorage() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare kv_storage permission")
		}
		if pay.GroupRequest == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing group_request payload")
		}
		if m.opts.Callbacks.OnGroup == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "group callback unavailable")
		}
		resp, err := m.opts.Callbacks.OnGroup(ctx, uuid, pay.GroupRequest)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_GroupResponse{GroupResponse: resp},
		}

	case *pluginv1.PluginEnvelope_ListVars:
		if !perms.GetKvStorage() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare kv_storage permission")
		}
		if pay.ListVars == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing list_vars payload")
		}
		if m.opts.Callbacks.OnListVars == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "list_vars callback unavailable")
		}
		resp, err := m.opts.Callbacks.OnListVars(ctx, uuid, pay.ListVars)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_ListVars{ListVars: resp},
		}

	case *pluginv1.PluginEnvelope_PlatformAction:
		if !perms.GetRunActions() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare run_actions permission")
		}
		if pay.PlatformAction == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing platform_action payload")
		}
		op, ok := NormalizePlatformActionOp(pay.PlatformAction.GetOperation())
		if !ok {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "platform_action operation must be ASCII")
		}
		if op == "oauth_credentials" {
			if apiErr := AuthorizeOAuthCredentials(m.currentConfig(), rt, st, uuid, manifest, binSHA, dirSHA, pkgSHA); apiErr != nil {
				return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
			}
		}
		if m.opts.Callbacks.OnPlatformAction == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "platform_action callback unavailable")
		}
		resp, err := m.opts.Callbacks.OnPlatformAction(ctx, uuid, pay.PlatformAction)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_PlatformAction{PlatformAction: resp},
		}

	case *pluginv1.PluginEnvelope_BotControl:
		if !perms.GetRunActions() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare run_actions permission")
		}
		if pay.BotControl == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing bot_control payload")
		}
		if m.opts.Callbacks.OnBotControl == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "bot_control callback unavailable")
		}
		resp, err := m.opts.Callbacks.OnBotControl(ctx, uuid, pay.BotControl)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_BotControl{BotControl: resp},
		}

	case *pluginv1.PluginEnvelope_WsConnect:
		if !manifestHasGrantedCapability(manifest, "ws.v1") {
			return &pluginv1.HostCallResponse{
				Ok: false,
				Error: &pluginv1.APIError{
					Code:              pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
					Message:           "plugin does not have ws.v1 capability granted",
					MissingCapability: "ws.v1",
				},
			}
		}
		enforce := rt == pluginv1.RuntimeKind_RUNTIME_KIND_WASM || len(perms.GetAllowedHosts()) > 0
		var allowed []string
		if perms != nil {
			allowed = perms.GetAllowedHosts()
		}
		if apiErr := ent.ws.Connect(allowed, enforce, pay.WsConnect); apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_WsSend:
		if !manifestHasGrantedCapability(manifest, "ws.v1") {
			return &pluginv1.HostCallResponse{
				Ok: false,
				Error: &pluginv1.APIError{
					Code:              pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
					Message:           "plugin does not have ws.v1 capability granted",
					MissingCapability: "ws.v1",
				},
			}
		}
		if apiErr := ent.ws.Send(pay.WsSend); apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_WsClose:
		if !manifestHasGrantedCapability(manifest, "ws.v1") {
			return &pluginv1.HostCallResponse{
				Ok: false,
				Error: &pluginv1.APIError{
					Code:              pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
					Message:           "plugin does not have ws.v1 capability granted",
					MissingCapability: "ws.v1",
				},
			}
		}
		if apiErr := ent.ws.CloseConn(pay.WsClose); apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		return &pluginv1.HostCallResponse{Ok: true}

	case *pluginv1.PluginEnvelope_QueryEventLogs:
		if !perms.GetReadEvents() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare read_events permission")
		}
		if pay.QueryEventLogs == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing query_event_logs payload")
		}
		if m.opts.Callbacks.OnQueryEventLogs == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "query_event_logs callback unavailable")
		}
		req := proto.Clone(pay.QueryEventLogs).(*pluginv1.QueryEventLogsRequest)
		if req.Limit == 0 {
			req.Limit = 1000
		} else if req.Limit > 10000 {
			req.Limit = 10000
		}
		resp, err := m.opts.Callbacks.OnQueryEventLogs(ctx, uuid, req)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_QueryEventLogs{QueryEventLogs: resp},
		}

	case *pluginv1.PluginEnvelope_ListSessions:
		if !perms.GetReadEvents() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare read_events permission")
		}
		if pay.ListSessions == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing list_sessions payload")
		}
		if m.opts.Callbacks.OnListSessions == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "list_sessions callback unavailable")
		}
		req := proto.Clone(pay.ListSessions).(*pluginv1.ListSessionsRequest)
		if req.Limit == 0 {
			req.Limit = 50
		} else if req.Limit > 500 {
			req.Limit = 500
		}
		resp, err := m.opts.Callbacks.OnListSessions(ctx, uuid, req)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_ListSessions{ListSessions: resp},
		}

	case *pluginv1.PluginEnvelope_SaveExportFile:
		if !manifestHasGrantedCapability(manifest, "exports.v1") {
			return &pluginv1.HostCallResponse{
				Ok: false,
				Error: &pluginv1.APIError{
					Code:              pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
					Message:           "plugin does not have exports.v1 capability granted",
					MissingCapability: "exports.v1",
				},
			}
		}
		if pay.SaveExportFile == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "missing save_export_file payload")
		}
		const maxExportBytes = 16 * 1024 * 1024
		data := pay.SaveExportFile.GetData()
		if len(data) == 0 || len(data) > maxExportBytes {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "export file data must be 1 byte to 16 MiB")
		}
		fullPath, apiErr := m.resolveExportWritePath(
			ctx,
			ent,
			uuid,
			manifest,
			m.opts.BaseDir,
			pay.SaveExportFile.GetFilename(),
			pay.SaveExportFile.GetTargetSettingKey(),
		)
		if apiErr != nil {
			return &pluginv1.HostCallResponse{Ok: false, Error: apiErr}
		}
		if err := writeFileAtomic(fullPath, data, 0o600); err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok: true,
			Result: &pluginv1.HostCallResponse_SaveExportFile{
				SaveExportFile: &pluginv1.SaveExportFileResponse{SavedPath: fullPath},
			},
		}

	case *pluginv1.PluginEnvelope_GetOverlayTheme:
		caps := ResolveGrantedCapabilities(manifest.GetRequiredCapabilities(), manifest.GetOptionalCapabilities())
		if !slices.Contains(caps, "core.v1") &&
			!slices.Contains(caps, "exports.v1") &&
			!slices.Contains(caps, "overlay.routes.v1") &&
			!slices.Contains(caps, "overlay.widgets.v1") &&
			!slices.Contains(caps, "overlay.widgets.v2") {
			return &pluginv1.HostCallResponse{
				Ok: false,
				Error: &pluginv1.APIError{
					Code:              pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
					Message:           "plugin does not declare a capability permitting overlay theme access",
					MissingCapability: "core.v1",
				},
			}
		}
		if m.opts.Callbacks.OnGetOverlayTheme == nil {
			return &pluginv1.HostCallResponse{
				Ok: true,
				Result: &pluginv1.HostCallResponse_OverlayTheme{
					OverlayTheme: &pluginv1.GetOverlayThemeResponse{CssVars: map[string]string{}},
				},
			}
		}
		resp, err := m.opts.Callbacks.OnGetOverlayTheme(ctx, uuid)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_OverlayTheme{OverlayTheme: resp},
		}

	case *pluginv1.PluginEnvelope_GetChatFilterConfig:
		if !perms.GetReadEvents() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare read_events permission")
		}
		if m.opts.Callbacks.OnGetChatFilterConfig == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "get_chat_filter_config callback unavailable")
		}
		resp, err := m.opts.Callbacks.OnGetChatFilterConfig(ctx, uuid)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_ChatFilterConfig{ChatFilterConfig: resp},
		}

	case *pluginv1.PluginEnvelope_LlmChat:
		if !perms.GetUseLlm() {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "plugin does not declare use_llm permission")
		}
		if pay.LlmChat == nil || len(pay.LlmChat.GetMessages()) == 0 {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "llm_chat requires at least one message")
		}
		if m.opts.Callbacks.OnLLMChat == nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, "llm_chat callback unavailable")
		}
		resp, err := m.opts.Callbacks.OnLLMChat(ctx, uuid, pay.LlmChat)
		if err != nil {
			return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return &pluginv1.HostCallResponse{
			Ok:     true,
			Result: &pluginv1.HostCallResponse_LlmChat{LlmChat: resp},
		}

	default:
		return hostErrResp(pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_CAPABILITY, fmt.Sprintf("unsupported host call %T in API v%s", pEnv.Payload, HostVersionString()))
	}
}

func sanitizeExportSegment(s, fallback string) string {
	cleaned := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSpace(s))
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return fallback
	}
	return cleaned
}

var allowedCustomExportExts = map[string]bool{
	".txt":  true,
	".html": true,
	".htm":  true,
	".md":   true,
	".json": true,
	".css":  true,
	".svg":  true,
}

func (m *Manager) isAdmittedEntry(ent *pluginEntry) bool {
	if ent == nil || strings.TrimSpace(ent.uuid) == "" {
		return false
	}
	m.mu.RLock()
	admitted := m.entries[ent.uuid] == ent
	m.mu.RUnlock()
	return admitted
}

func (m *Manager) resolveExportWritePath(
	ctx context.Context,
	ent *pluginEntry,
	uuid string,
	manifest *pluginv1.Manifest,
	baseDirRaw string,
	rawFilename string,
	targetSettingKey string,
) (string, *pluginv1.APIError) {
	safeName := sanitizeExportSegment(filepath.Base(strings.ReplaceAll(rawFilename, "\\", "/")), "export.bin")

	defaultExportPath := func() (string, *pluginv1.APIError) {
		baseDir := strings.TrimSpace(baseDirRaw)
		if baseDir == "" {
			return "", &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
				Message: "plugin exports directory unavailable",
			}
		}
		safeUUID := sanitizeExportSegment(uuid, "plugin")
		exportDir := filepath.Join(baseDir, "exports", safeUUID)
		if err := os.MkdirAll(exportDir, 0o755); err != nil {
			return "", &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_INTERNAL,
				Message: err.Error(),
			}
		}
		return filepath.Join(exportDir, safeName), nil
	}

	key := strings.TrimSpace(targetSettingKey)
	if key == "" {
		return defaultExportPath()
	}

	if !m.isAdmittedEntry(ent) {
		return "", &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "plugin instance is not admitted for custom export destinations",
		}
	}

	var schema []*pluginv1.SettingField
	if manifest != nil {
		schema = manifest.GetGlobalSettingsSchema()
	}
	if !schemaFileKeys(schema)[key] {
		return "", &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: fmt.Sprintf("setting key %q is not a declared SETTING_FIELD_TYPE_FILE field", key),
		}
	}

	var configuredPath string
	foundOverride := false
	if overrides, ok := ctx.Value(configActionFileOverridesContextKey{}).(map[string]string); ok {
		if ov, exists := overrides[key]; exists {
			configuredPath = strings.TrimSpace(ov)
			foundOverride = true
		}
	}
	if !foundOverride {
		if cfg := m.currentConfig(); cfg != nil && cfg.Plugins.ApprovedExportPaths != nil {
			if ap := cfg.Plugins.ApprovedExportPaths[uuid]; ap != nil {
				configuredPath = strings.TrimSpace(ap[key])
			}
		}
	}
	if configuredPath == "" {
		return defaultExportPath()
	}

	safeExt := strings.ToLower(filepath.Ext(safeName))
	if !allowedCustomExportExts[safeExt] {
		return "", &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: fmt.Sprintf("export filename extension %q is not permitted for custom paths", safeExt),
		}
	}
	if strings.ContainsRune(configuredPath, 0) {
		return "", &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "configured export path contains invalid NUL byte",
		}
	}
	slashNorm := strings.ReplaceAll(configuredPath, "\\", "/")
	if strings.HasPrefix(slashNorm, "//./") || strings.HasPrefix(slashNorm, "//?/") {
		return "", &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "device namespace paths are not permitted for export",
		}
	}
	for seg := range strings.SplitSeq(slashNorm, "/") {
		if seg == ".." {
			return "", &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
				Message: "configured export path cannot contain parent traversal segments",
			}
		}
	}
	cleaned := filepath.Clean(configuredPath)
	if !filepath.IsAbs(cleaned) {
		return "", &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: fmt.Sprintf("configured export path %q must be an absolute path", configuredPath),
		}
	}

	if linfo, lerr := os.Lstat(cleaned); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
		return "", &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "refusing to export through symlink path",
		}
	}

	endsWithSep := strings.HasSuffix(configuredPath, "/") || strings.HasSuffix(configuredPath, "\\")
	statInfo, statErr := os.Stat(cleaned)
	isDirTarget := endsWithSep || (statErr == nil && statInfo.IsDir()) || (statErr != nil && filepath.Ext(cleaned) == "")

	var fullPath string
	if isDirTarget {
		if err := os.MkdirAll(cleaned, 0o755); err != nil {
			return "", &pluginv1.APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INTERNAL, Message: err.Error()}
		}
		fullPath = filepath.Join(cleaned, safeName)
	} else {
		cfgExt := strings.ToLower(filepath.Ext(cleaned))
		if !allowedCustomExportExts[cfgExt] {
			return "", &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
				Message: fmt.Sprintf("configured export file extension %q is not permitted", cfgExt),
			}
		}
		if strings.EqualFold(cfgExt, safeExt) {
			fullPath = cleaned
		} else {
			stem := strings.TrimSuffix(filepath.Base(cleaned), filepath.Ext(cleaned))
			fullPath = filepath.Join(filepath.Dir(cleaned), stem+safeExt)
		}
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			return "", &pluginv1.APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INTERNAL, Message: err.Error()}
		}
	}

	if linfo, lerr := os.Lstat(fullPath); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
		return "", &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "refusing to overwrite symlink export target",
		}
	}
	return fullPath, nil
}

func writeFileAtomic(fullPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(fullPath)
	tmp, err := os.CreateTemp(dir, ".tc-export-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmpName, perm)
	if err := os.Rename(tmpName, fullPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func hostErrResp(code pluginv1.ErrorCode, msg string) *pluginv1.HostCallResponse {
	return &pluginv1.HostCallResponse{
		Ok: false,
		Error: &pluginv1.APIError{
			Code:    code,
			Message: msg,
		},
	}
}

func (m *Manager) currentConfig() *config.Config {
	if m.opts.Callbacks.GetConfig != nil {
		return m.opts.Callbacks.GetConfig()
	}
	return nil
}

// RestartPlugin reloads and restarts a single plugin without disrupting other running plugins.
func (m *Manager) RestartPlugin(pluginUUID string) error {
	return m.reloadPlugin(pluginUUID)
}

// AllowedHostsForPlugin returns the configured allowed_hosts list and whether host allowlist enforcement applies.
func (m *Manager) AllowedHostsForPlugin(pluginUUID string) ([]string, bool) {
	uuid := strings.TrimSpace(pluginUUID)
	m.mu.RLock()
	ent := m.entries[uuid]
	m.mu.RUnlock()
	if ent == nil {
		return nil, false
	}
	ent.mu.RLock()
	defer ent.mu.RUnlock()
	var allowed []string
	if ent.manifest != nil && ent.manifest.GetPermissions() != nil {
		allowed = slices.Clone(ent.manifest.GetPermissions().GetAllowedHosts())
	}
	enforce := ent.runtime == pluginv1.RuntimeKind_RUNTIME_KIND_WASM || len(allowed) > 0
	return allowed, enforce
}

func (m *Manager) runningBackend(pluginUUID string) (*pluginEntry, pluginBackend, *pluginv1.Manifest, error) {
	uuid := strings.TrimSpace(pluginUUID)
	m.mu.RLock()
	ent := m.entries[uuid]
	m.mu.RUnlock()
	if ent == nil {
		return nil, nil, nil, fmt.Errorf("unknown plugin %q", uuid)
	}
	ent.mu.RLock()
	be := ent.backend
	st := ent.state
	man := ent.manifest
	name := ent.name
	ent.mu.RUnlock()
	if be == nil || st != StatusRunning {
		return ent, nil, man, fmt.Errorf("plugin %q is not running (state=%s)", name, st)
	}
	return ent, be, man, nil
}

// RenderView requests an initial or resync UISnapshot for viewID from a running plugin.
func (m *Manager) RenderView(ctx context.Context, pluginUUID, viewID string) (*pluginv1.UISnapshot, error) {
	_, be, man, err := m.runningBackend(pluginUUID)
	if err != nil {
		return nil, err
	}
	if !man.GetPermissions().GetUiViews() {
		return nil, pluginsdk.FromProto(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "plugin does not declare ui_views permission",
		})
	}
	resp, err := be.Dispatch(ctx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_RenderView{
			RenderView: &pluginv1.RenderViewRequest{ViewId: viewID},
		},
	})
	if err != nil {
		return nil, err
	}
	if ack := resp.GetAck(); ack != nil {
		if !ack.GetOk() {
			if ack.GetError() != nil {
				return nil, pluginsdk.FromProto(ack.GetError())
			}
			return nil, errors.New("plugin rejected RenderView")
		}
		return nil, errors.New("plugin returned empty snapshot for RenderView")
	}
	snap := resp.GetUiSnapshot()
	if snap == nil {
		return nil, errors.New("plugin returned unexpected response for RenderView")
	}
	return snap, nil
}

// SendUIEvent forwards a user interaction event from TownCrier's UI reconciler to a running plugin.
func (m *Manager) SendUIEvent(ctx context.Context, pluginUUID string, ev *pluginv1.UIEvent) (*pluginv1.UISnapshot, *pluginv1.UIPatchBatch, error) {
	if ev == nil {
		return nil, nil, errors.New("nil UIEvent")
	}
	_, be, man, err := m.runningBackend(pluginUUID)
	if err != nil {
		return nil, nil, err
	}
	if !man.GetPermissions().GetUiViews() {
		return nil, nil, pluginsdk.FromProto(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "plugin does not declare ui_views permission",
		})
	}
	resp, err := be.Dispatch(ctx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnUiEvent{OnUiEvent: ev},
	})
	if err != nil {
		return nil, nil, err
	}
	if ack := resp.GetAck(); ack != nil {
		if !ack.GetOk() {
			if ack.GetError() != nil {
				return nil, nil, pluginsdk.FromProto(ack.GetError())
			}
			return nil, nil, errors.New("plugin rejected UIEvent")
		}
		return nil, nil, nil
	}
	return resp.GetUiSnapshot(), resp.GetUiPatch(), nil
}

// GetOverlayAsset requests a plugin-served OBS browser overlay asset (HTML/CSS/JS/image).
func (m *Manager) GetOverlayAsset(ctx context.Context, pluginUUID, assetPath string) (string, []byte, bool, error) {
	_, be, man, err := m.runningBackend(pluginUUID)
	if err != nil {
		return "", nil, false, err
	}
	hasCap := manifestHasGrantedCapability(man, "overlay.routes.v1") ||
		manifestHasGrantedCapability(man, "overlay.widgets.v1") ||
		manifestHasGrantedCapability(man, "overlay.widgets.v2") ||
		len(man.GetOverlayWidgets()) > 0
	if !man.GetPermissions().GetOverlayBroadcast() && !hasCap {
		return "", nil, false, pluginsdk.FromProto(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "plugin does not declare overlay_broadcast, overlay.routes.v1, or overlay.widgets.v1",
		})
	}
	resp, err := be.Dispatch(ctx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_GetOverlayAsset{
			GetOverlayAsset: &pluginv1.GetOverlayAssetRequest{Path: assetPath},
		},
	})
	if err != nil {
		return "", nil, false, err
	}
	if ack := resp.GetAck(); ack != nil {
		if !ack.GetOk() && ack.GetError() != nil {
			return "", nil, false, pluginsdk.FromProto(ack.GetError())
		}
		return "", nil, false, errors.New("plugin returned unexpected ack for GetOverlayAsset")
	}
	assetResp := resp.GetGetOverlayAssetResponse()
	if assetResp == nil {
		return "", nil, false, errors.New("plugin returned empty GetOverlayAsset response")
	}
	if assetResp.GetError() != nil {
		return "", nil, false, pluginsdk.FromProto(assetResp.GetError())
	}
	return assetResp.GetContentType(), assetResp.GetBody(), assetResp.GetFound(), nil
}

// HasRunningOverlayWidgets reports whether any currently running plugin declares OBS overlay widgets.
func (m *Manager) HasRunningOverlayWidgets() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ent := range m.entries {
		if ent == nil {
			continue
		}
		ent.mu.RLock()
		has := ent.state == StatusRunning && ent.manifest != nil && len(ent.manifest.GetOverlayWidgets()) > 0
		ent.mu.RUnlock()
		if has {
			return true
		}
	}
	return false
}

// HasRunningMicActivitySubscribers reports whether any currently running plugin explicitly subscribes to "mic_activity".
func (m *Manager) HasRunningMicActivitySubscribers() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ent := range m.entries {
		if ent == nil {
			continue
		}
		ent.mu.RLock()
		has := false
		if ent.state == StatusRunning && ent.manifest != nil && ent.manifest.GetPermissions().GetReadEvents() {
			for _, sub := range ent.manifest.GetSubscribedEvents() {
				if strings.EqualFold(strings.TrimSpace(sub), "mic_activity") {
					has = true
					break
				}
			}
		}
		ent.mu.RUnlock()
		if has {
			return true
		}
	}
	return false
}

// NotifyOverlayStyleChanged notifies a running plugin that a declared overlay widget's Designer style changed.
func (m *Manager) NotifyOverlayStyleChanged(ctx context.Context, pluginUUID, widgetID string, values map[string]any, customCSS string, useHostTheme bool) error {
	_, be, man, err := m.runningBackend(pluginUUID)
	if err != nil {
		return err
	}
	var schema []*pluginv1.SettingField
	for _, w := range man.GetOverlayWidgets() {
		if w != nil && w.GetId() == widgetID {
			schema = w.GetStyleSchema()
			break
		}
	}
	resp, err := be.Dispatch(ctx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnOverlayStyleChanged{
			OnOverlayStyleChanged: &pluginv1.OnOverlayStyleChangedRequest{
				WidgetId:     widgetID,
				Values:       mapToSettingsProto(values, schema),
				CustomCss:    customCSS,
				UseHostTheme: useHostTheme,
			},
		},
	})
	if err != nil {
		return err
	}
	if ack := resp.GetAck(); ack != nil && !ack.GetOk() {
		if ack.GetError() != nil {
			return pluginsdk.FromProto(ack.GetError())
		}
		return errors.New("plugin rejected overlay style change")
	}
	return nil
}

// InvokeOverlayWidgetAction invokes OnConfigAction on a running plugin using the target overlay widget's StyleSchema.
func (m *Manager) InvokeOverlayWidgetAction(ctx context.Context, pluginUUID, widgetID, actionKey string, values map[string]any) error {
	_, be, man, err := m.runningBackend(pluginUUID)
	if err != nil {
		return err
	}
	var schema []*pluginv1.SettingField
	for _, w := range man.GetOverlayWidgets() {
		if w != nil && w.GetId() == widgetID {
			schema = w.GetStyleSchema()
			break
		}
	}
	resp, err := be.Dispatch(ctx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnConfigAction{
			OnConfigAction: &pluginv1.OnConfigActionRequest{
				ActionKey: actionKey,
				Settings:  mapToSettingsProto(values, schema),
			},
		},
	})
	if err != nil {
		return err
	}
	if ack := resp.GetAck(); ack != nil && !ack.GetOk() {
		if ack.GetError() != nil {
			return pluginsdk.FromProto(ack.GetError())
		}
		return errors.New("overlay widget action failed")
	}
	return nil
}

// SubscribeUIUpdate registers a listener invoked whenever a plugin pushes a UI snapshot or patch batch.
func (m *Manager) SubscribeUIUpdate(fn func(PluginUIUpdate)) func() {
	if fn == nil {
		return func() {}
	}
	id := m.uiSubSeq.Add(1)
	m.uiSubMu.Lock()
	if m.uiListeners == nil {
		m.uiListeners = make(map[uint64]func(PluginUIUpdate))
	}
	m.uiListeners[id] = fn
	m.uiSubMu.Unlock()
	return func() {
		m.uiSubMu.Lock()
		delete(m.uiListeners, id)
		m.uiSubMu.Unlock()
	}
}

func (m *Manager) notifyUIUpdate(upd PluginUIUpdate) {
	m.uiSubMu.Lock()
	fns := make([]func(PluginUIUpdate), 0, len(m.uiListeners))
	for _, fn := range m.uiListeners {
		if fn != nil {
			fns = append(fns, fn)
		}
	}
	m.uiSubMu.Unlock()
	for _, fn := range fns {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[PluginHost] recovered panic in UIUpdate listener: %v\n%s", r, debug.Stack())
				}
			}()
			fn(upd)
		}()
	}
}

// SubscribeStatusChange registers a listener invoked whenever plugin state or settings change.
func (m *Manager) SubscribeStatusChange(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	id := m.subSeq.Add(1)
	m.subMu.Lock()
	if m.listeners == nil {
		m.listeners = make(map[uint64]func())
	}
	m.listeners[id] = fn
	m.subMu.Unlock()
	return func() {
		m.subMu.Lock()
		delete(m.listeners, id)
		m.subMu.Unlock()
	}
}

func (m *Manager) notifyStatusChange() {
	if m.opts.Callbacks.OnStatusChange != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[PluginHost] recovered panic in OnStatusChange callback: %v\n%s", r, debug.Stack())
				}
			}()
			m.opts.Callbacks.OnStatusChange()
		}()
	}
	m.subMu.Lock()
	fns := make([]func(), 0, len(m.listeners))
	for _, fn := range m.listeners {
		if fn != nil {
			fns = append(fns, fn)
		}
	}
	m.subMu.Unlock()
	for _, fn := range fns {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[PluginHost] recovered panic in StatusChange listener: %v\n%s", r, debug.Stack())
				}
			}()
			fn()
		}()
	}
}

func isPluginDisabled(cfg *config.Config, uuid string) bool {
	if cfg == nil || uuid == "" {
		return false
	}
	return slices.Contains(cfg.Plugins.DisabledPlugins, uuid)
}

// AuthorizeOAuthCredentials enforces the full trust-boundary policy for reading
// Twitch OAuth credentials via the Streamer.bot C# sidecar plugin.
func AuthorizeOAuthCredentials(cfg *config.Config, rt pluginv1.RuntimeKind, state RunState, uuid string, manifest *pluginv1.Manifest, binSHA, dirSHA, pkgSHA string) *pluginv1.APIError {
	if state != StatusRunning ||
		rt != pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE ||
		strings.TrimSpace(uuid) != StreamerBotCompatUUID ||
		!manifestHasGrantedCapability(manifest, StreamerBotCompatCapability) {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "oauth_credentials is restricted to the running trusted Streamer.bot C# sidecar plugin",
		}
	}
	if cfg == nil || !cfg.Bot.StreamerBot.AllowCSharpOAuthCredentials {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "oauth_credentials requires explicit opt-in in Bot → SB Compat settings",
		}
	}
	pin, ok := cfg.Plugins.TrustedNative[StreamerBotCompatUUID]
	if !ok || (strings.TrimSpace(pin.PackageSHA256) == "" && strings.TrimSpace(pin.DirSHA256) == "") {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "oauth_credentials requires a complete verified package pin for the Streamer.bot C# sidecar",
		}
	}
	if !isNativeTrusted(cfg, StreamerBotCompatUUID, binSHA, dirSHA, pkgSHA) {
		return &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED,
			Message: "oauth_credentials requires a currently trusted Streamer.bot C# sidecar package",
		}
	}
	return nil
}

// AuthorizeRunningPluginOAuth validates that pluginUUID is a currently running,
// trusted, opted-in Streamer.bot C# sidecar authorized to read OAuth credentials.
func (m *Manager) AuthorizeRunningPluginOAuth(pluginUUID string) error {
	if m == nil {
		return errors.New("plugin manager unavailable")
	}
	uuid := strings.TrimSpace(pluginUUID)
	if uuid != StreamerBotCompatUUID {
		return errors.New("oauth_credentials is restricted to the trusted Streamer.bot C# sidecar plugin")
	}
	ent, _, man, err := m.runningBackend(uuid)
	if err != nil {
		return err
	}
	ent.mu.RLock()
	rt := ent.runtime
	st := ent.state
	binSHA := ent.binarySHA256
	dirSHA := ent.dirSHA256
	pkgSHA := ent.packageSHA256
	ent.mu.RUnlock()
	if apiErr := AuthorizeOAuthCredentials(m.currentConfig(), rt, st, uuid, man, binSHA, dirSHA, pkgSHA); apiErr != nil {
		return errors.New(apiErr.GetMessage())
	}
	return nil
}

func isNativeTrusted(cfg *config.Config, uuid, shaHex, dirHex, pkgHex string) bool {
	if cfg == nil || uuid == "" || shaHex == "" {
		return false
	}
	t, ok := cfg.Plugins.TrustedNative[uuid]
	if !ok || !strings.EqualFold(strings.TrimSpace(t.SHA256), shaHex) {
		return false
	}
	if wantPkg := strings.TrimSpace(t.PackageSHA256); wantPkg != "" {
		if pkgHex == "" || !strings.EqualFold(wantPkg, pkgHex) {
			return false
		}
		return strings.TrimSpace(t.DirSHA256) == "" || strings.EqualFold(strings.TrimSpace(t.DirSHA256), dirHex)
	}
	return dirHex != "" && strings.EqualFold(strings.TrimSpace(t.DirSHA256), dirHex)
}

func discoverPlugins(baseDir string, extraPaths []string) (wasmPaths, nativePaths []string) {
	seenWasm := make(map[string]bool)
	seenNative := make(map[string]bool)

	addWasm := func(p string) {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		if !seenWasm[abs] {
			seenWasm[abs] = true
			wasmPaths = append(wasmPaths, abs)
		}
	}
	addNative := func(p string) {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		if !seenNative[abs] {
			seenNative[abs] = true
			nativePaths = append(nativePaths, abs)
		}
	}

	scanWasmDir := func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			full := filepath.Join(dir, ent.Name())
			if !ent.IsDir() {
				if strings.HasSuffix(strings.ToLower(ent.Name()), ".wasm") {
					addWasm(full)
				}
				continue
			}
			sub, subErr := os.ReadDir(full)
			if subErr != nil {
				continue
			}
			for _, se := range sub {
				if !se.IsDir() && strings.HasSuffix(strings.ToLower(se.Name()), ".wasm") {
					addWasm(filepath.Join(full, se.Name()))
				}
			}
		}
	}

	scanNativeDir := func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			full := filepath.Join(dir, ent.Name())
			if !ent.IsDir() {
				low := strings.ToLower(ent.Name())
				switch {
				case low == "plugin.json":
					addNative(full)
				case strings.HasSuffix(low, ".link.json"):
					resolveNativeLink(full, addNative)
				}
				continue
			}
			cand := filepath.Join(full, "plugin.json")
			if st, statErr := os.Stat(cand); statErr == nil && !st.IsDir() {
				addNative(cand)
			}
		}
	}

	if strings.TrimSpace(baseDir) != "" {
		scanWasmDir(filepath.Join(baseDir, "wasm"))
		scanNativeDir(filepath.Join(baseDir, "native"))
	}
	for _, raw := range extraPaths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			low := strings.ToLower(filepath.Base(p))
			switch {
			case strings.HasSuffix(low, ".wasm"):
				addWasm(p)
			case low == "plugin.json":
				addNative(p)
			case strings.HasSuffix(low, ".link.json"):
				resolveNativeLink(p, addNative)
			}
			continue
		}
		scanWasmDir(p)
		scanNativeDir(p)
	}

	slices.Sort(wasmPaths)
	slices.Sort(nativePaths)
	return wasmPaths, nativePaths
}

type nativeLinkDescriptor struct {
	PluginDir string `json:"plugin_dir"`
}

func resolveNativeLink(linkPath string, addNative func(string)) {
	f, err := os.Open(linkPath)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, 64*1024))
	if err != nil {
		return
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var desc nativeLinkDescriptor
	if err := json.Unmarshal(raw, &desc); err != nil {
		return
	}
	pluginDir := strings.TrimSpace(desc.PluginDir)
	if pluginDir == "" || !filepath.IsAbs(pluginDir) {
		return
	}
	cand := filepath.Join(filepath.Clean(pluginDir), "plugin.json")
	if st, statErr := os.Stat(cand); statErr == nil && !st.IsDir() {
		addNative(cand)
	}
}

func chatEventToProto(ev *chat.Event) *pluginv1.StreamEvent {
	spans := make([]*pluginv1.EmoteSpan, 0, len(ev.EmoteSpans))
	for _, sp := range ev.EmoteSpans {
		spans = append(spans, &pluginv1.EmoteSpan{
			Start: int32(sp.Start),
			End:   int32(sp.End),
			Id:    sp.ID,
			Name:  sp.Name,
			Url:   sp.URL,
		})
	}
	return &pluginv1.StreamEvent{
		Id:                ev.ID,
		Platform:          ev.Platform,
		Channel:           ev.Channel,
		StreamId:          ev.StreamID,
		StreamTitle:       ev.StreamTitle,
		StreamOrientation: ev.StreamOrientation,
		Kind:              string(ev.Kind),
		TimestampUnixMs:   ev.Timestamp.UnixMilli(),
		UserId:            ev.UserID,
		UserName:          ev.UserName,
		DisplayName:       ev.DisplayName,
		Roles:             slices.Clone(ev.Roles),
		FanClubLevel:      int32(ev.FanClubLevel),
		IsBotSignal:       ev.IsBotSignal,
		IsReply:           ev.IsReply,
		ReplyToUser:       ev.ReplyToUser,
		Mentions:          slices.Clone(ev.Mentions),
		Text:              ev.Text,
		EmoteSpans:        spans,
		TranslatedText:    ev.TranslatedText,
		SourceLang:        ev.SourceLang,
		Amount:            ev.Amount,
		UnitAmount:        ev.UnitAmount,
		Currency:          ev.Currency,
		ItemName:          ev.ItemName,
		SubTier:           ev.SubTier,
		Recipient:         ev.Recipient,
		Months:            int32(ev.Months),
		Count:             int32(ev.Count),
		RewardId:          ev.RewardID,
		RewardTitle:       ev.RewardTitle,
		AvatarUrl:         strings.TrimSpace(ev.AvatarURL),
		LiveAvatarUrl:     strings.TrimSpace(ev.AvatarURL),
	}
}
