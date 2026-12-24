package pluginhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"google.golang.org/protobuf/proto"

	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const (
	wasmHostModuleName    = "towncrier"
	defaultWasmMemoryMB   = 32
	maxWasmMemoryMB       = 256
	pagesPerMB            = 16
	defaultWasmTimeout    = 5 * time.Second
	configActionTimeout   = 20 * time.Second
	wasmActionTimeout     = 60 * time.Second
	wasmLLMActionTimeout  = 180 * time.Second
	minWasmExecBudget     = 50 * time.Millisecond
	wasmShutdownTimeout   = 1 * time.Second
	minTimerInterval      = 250 * time.Millisecond
	maxTimersPerPlugin    = 16
	maxWasmPayloadBytes   = 16 * 1024 * 1024
)

type wasmTimerHandle struct {
	cancel context.CancelFunc
}

type wasmBackend struct {
	mgr   *Manager
	entry *pluginEntry
	path  string

	lifeCtx    context.Context
	lifeCancel context.CancelFunc

	dispatchMu     sync.RWMutex
	dispatchCtx    context.Context
	dispatchCancel context.CancelFunc

	callSem         chan struct{}
	activeHostCtx   context.Context
	rt              wazero.Runtime
	compiled        wazero.CompiledModule
	releaseCache    func()
	mod             api.Module
	allocFn         api.Function
	freeFn          api.Function
	dispatchFn      api.Function
	initialized     bool
	closing         atomic.Bool
	deferredClose   atomic.Bool
	closed          bool
	pendingHostReq  []byte
	pendingHostResp []byte

	timersMu sync.Mutex
	timers   map[string]wasmTimerHandle

	// Test-only hooks for deterministic Dispatch budget verification.
	testTimeoutOverride atomic.Int64
	testOnAcquireWait   atomic.Pointer[func()]
}

func (b *wasmBackend) acquireCallLock(ctx context.Context) error {
	select {
	case b.callSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *wasmBackend) releaseCallLock() {
	if b.deferredClose.Load() && !b.closed {
		b.closed = true
		_ = b.closeRuntimeOnly()
	}
	<-b.callSem
	// Re-check after releasing callSem to eliminate any lost wakeup where Close()
	// stored deferredClose after our pre-release check but before <-b.callSem.
	if b.deferredClose.Load() {
		select {
		case b.callSem <- struct{}{}:
			if !b.closed {
				b.closed = true
				_ = b.closeRuntimeOnly()
			}
			<-b.callSem
		default:
			// Another holder now owns callSem and will observe deferredClose on release.
		}
	}
}

func (b *wasmBackend) currentDispatchContext() (context.Context, context.CancelFunc) {
	b.dispatchMu.RLock()
	defer b.dispatchMu.RUnlock()
	return b.dispatchCtx, b.dispatchCancel
}

func (b *wasmBackend) markInitialized() {
	b.callSem <- struct{}{}
	b.initialized = true
	<-b.callSem
}

// wazeroVersionPrimeOnce works around an upstream data race in wazero@v1.12.0's
// internal/version.GetWazeroVersion, which lazily caches a package-level
// version string without synchronization on the first NewEngine call.
var wazeroVersionPrimeOnce sync.Once

func primeWazeroOnce() {
	wazeroVersionPrimeOnce.Do(func() {
		ctx := context.Background()
		_ = wazero.NewRuntime(ctx).Close(ctx)
	})
}

func newWasmBackend(mgr *Manager, entry *pluginEntry, path string, wasmBytes []byte) (*wasmBackend, *pluginv1.Manifest, *pluginv1.APIError, error) {
	b := &wasmBackend{
		mgr:     mgr,
		entry:   entry,
		path:    path,
		callSem: make(chan struct{}, 1),
		timers:  make(map[string]wasmTimerHandle),
	}

	initialMB := uint32(defaultWasmMemoryMB)
	var binHash string
	if entry != nil {
		binHash = entry.binarySHA256
	}
	if mgr != nil && binHash != "" {
		initialMB = mgr.wasmMemoryHintMB(binHash)
	}

	manifest, apiErr, err := b.instantiateWithMemory(initialMB, wasmBytes)
	if apiErr != nil || err != nil {
		_ = b.Close()
		return nil, manifest, apiErr, err
	}

	wantMB := clampWasmMemoryMB(manifest.GetMaxMemoryMb())
	if mgr != nil && binHash != "" && wantMB != initialMB {
		mgr.setWasmMemoryHintMB(binHash, wantMB)
	}

	if wantMB > initialMB {
		// Keep the first compiled module reference alive across re-instantiation so the
		// second CompileModule hits the shared engine's in-memory cache immediately
		// (even when running without a disk cache), then release the extra reference.
		prevCompiled, prevRelease := b.detachCompiledForReinstantiate()
		defer func() {
			if prevCompiled != nil {
				_ = prevCompiled.Close(context.Background())
			}
			if prevRelease != nil {
				prevRelease()
			}
		}()
		_ = b.closeRuntimeOnly()
		manifest, apiErr, err = b.instantiateWithMemory(wantMB, wasmBytes)
		if apiErr != nil || err != nil {
			_ = b.Close()
			return nil, manifest, apiErr, err
		}
	}

	return b, manifest, nil, nil
}

func (b *wasmBackend) instantiateWithMemory(memoryMB uint32, wasmBytes []byte) (*pluginv1.Manifest, *pluginv1.APIError, error) {
	pages := clampWasmMemoryMB(memoryMB) * pagesPerMB
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	dispCtx, dispCancel := context.WithCancel(lifeCtx)
	b.lifeCtx = lifeCtx
	b.lifeCancel = lifeCancel
	b.dispatchMu.Lock()
	b.dispatchCtx = dispCtx
	b.dispatchCancel = dispCancel
	b.dispatchMu.Unlock()

	rtCfg := wazero.NewRuntimeConfig().
		WithMemoryLimitPages(pages).
		WithCloseOnContextDone(true)
	if b.mgr != nil {
		if cache, release := b.mgr.acquireWasmCompilationCache(); cache != nil {
			rtCfg = rtCfg.WithCompilationCache(cache)
			b.releaseCache = release
		}
	}
	primeWazeroOnce()
	rt := wazero.NewRuntimeWithConfig(lifeCtx, rtCfg)
	b.rt = rt

	if _, err := wasi_snapshot_preview1.Instantiate(lifeCtx, rt); err != nil {
		return nil, nil, fmt.Errorf("init wasi: %w", err)
	}
	if err := b.instantiateHostModule(lifeCtx, rt); err != nil {
		return nil, nil, fmt.Errorf("init host module: %w", err)
	}

	compiled, err := rt.CompileModule(lifeCtx, wasmBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("compile wasm: %w", err)
	}
	b.compiled = compiled

	modCfg := wazero.NewModuleConfig().
		WithName(filepath.Base(b.path)).
		WithStartFunctions("_initialize").
		WithSysWalltime().
		WithSysNanotime().
		WithSysNanosleep().
		WithRandSource(rand.Reader)

	initCtx, initCancel := context.WithTimeout(lifeCtx, defaultWasmTimeout)
	defer initCancel()

	mod, err := rt.InstantiateModule(initCtx, compiled, modCfg)
	if err != nil {
		return nil, nil, fmt.Errorf("instantiate wasm: %w", err)
	}
	b.mod = mod

	if mod.ExportedFunction("_initialize") == nil && mod.ExportedFunction("_start") != nil {
		return nil, &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "WASM module exports WASI command _start instead of reactor _initialize",
			Detail:  "For Go plugins, build with: GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared",
		}, errors.New("unsupported WASI command module")
	}

	abiFn := mod.ExportedFunction("tc_abi_version")
	b.allocFn = mod.ExportedFunction("tc_alloc")
	b.freeFn = mod.ExportedFunction("tc_free")
	b.dispatchFn = mod.ExportedFunction("tc_dispatch")
	if abiFn == nil || b.allocFn == nil || b.dispatchFn == nil {
		return nil, &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION,
			Message: "Missing required TownCrier WASM exports (tc_abi_version, tc_alloc, tc_dispatch)",
			Detail:  "Ensure plugin uses TownCrier pkg/pluginsdk v1.0.0+",
		}, errors.New("missing required WASM exports")
	}

	abiCtx, abiCancel := context.WithTimeout(lifeCtx, defaultWasmTimeout)
	defer abiCancel()
	abiRes, err := abiFn.Call(abiCtx)
	if err != nil || len(abiRes) == 0 {
		return nil, &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION,
			Message: "Failed calling tc_abi_version on WASM module",
			Detail:  fmt.Sprintf("%v", err),
		}, fmt.Errorf("call tc_abi_version: %w", err)
	}
	maj, minHost := pluginsdk.UnpackABIVersion(abiRes[0])
	if apiErr := CheckVersion(maj, minHost); apiErr != nil {
		return nil, apiErr, errors.New(apiErr.GetMessage())
	}

	resp, err := b.Dispatch(lifeCtx, &pluginv1.HostEnvelope{
		RequestId: 1,
		Payload:   &pluginv1.HostEnvelope_GetManifest{GetManifest: &pluginv1.GetManifestRequest{}},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("get manifest: %w", err)
	}
	mResp := resp.GetManifest()
	if mResp == nil {
		return nil, nil, errors.New("plugin returned unexpected response to GetManifest")
	}
	if mResp.GetError() != nil {
		return nil, mResp.GetError(), errors.New(mResp.GetError().GetMessage())
	}
	manifest := mResp.GetManifest()
	if manifest == nil || strings.TrimSpace(manifest.GetUuid()) == "" || strings.TrimSpace(manifest.GetName()) == "" {
		return nil, &pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
			Message: "Plugin manifest must declare non-empty uuid and name",
		}, errors.New("invalid plugin manifest")
	}
	if manifest.GetApiVersion() != nil && manifest.GetApiVersion().GetMajor() > 0 {
		if apiErr := CheckVersion(manifest.GetApiVersion().GetMajor(), manifest.GetApiVersion().GetMinHostMinor()); apiErr != nil {
			return manifest, apiErr, errors.New(apiErr.GetMessage())
		}
	}
	if apiErr := CheckCapabilities(manifest.GetRequiredCapabilities()); apiErr != nil {
		return manifest, apiErr, errors.New(apiErr.GetMessage())
	}
	if apiErr := ValidateManifest(manifest); apiErr != nil {
		return manifest, apiErr, errors.New(apiErr.GetMessage())
	}

	return manifest, nil, nil
}

func (b *wasmBackend) instantiateHostModule(ctx context.Context, rt wazero.Runtime) error {
	builder := rt.NewHostModuleBuilder(wasmHostModuleName)

	builder.NewFunctionBuilder().
		WithFunc(func(callCtx context.Context, m api.Module, reqPtr, reqLen, respPtr, respCap uint32) int32 {
			reqBytes, ok := readWasmMemory(m, reqPtr, reqLen)
			if !ok {
				return -1
			}
			var respBytes []byte
			if len(b.pendingHostResp) > 0 && bytes.Equal(b.pendingHostReq, reqBytes) {
				respBytes = b.pendingHostResp
			} else {
				b.pendingHostReq = nil
				b.pendingHostResp = nil

				var pEnv pluginv1.PluginEnvelope
				var hostResp *pluginv1.HostCallResponse
				if err := proto.Unmarshal(reqBytes, &pEnv); err != nil {
					hostResp = &pluginv1.HostCallResponse{
						Ok: false,
						Error: &pluginv1.APIError{
							Code:    pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT,
							Message: "unmarshal PluginEnvelope: " + err.Error(),
						},
					}
				} else {
					hostCtx := b.activeHostCtx
					if hostCtx == nil {
						hostCtx = callCtx
					}
					if _, isLog := pEnv.Payload.(*pluginv1.PluginEnvelope_Log); !isLog && hostCtx.Err() != nil {
						errCode := pluginv1.ErrorCode_ERROR_CODE_INTERNAL
						if errors.Is(hostCtx.Err(), context.DeadlineExceeded) {
							errCode = pluginv1.ErrorCode_ERROR_CODE_TIMEOUT
						}
						hostResp = hostErrResp(errCode, "host call aborted: "+hostCtx.Err().Error())
					} else {
						hostResp = b.mgr.handleHostCall(hostCtx, b.entry, &pEnv)
					}
				}

				var err error
				respBytes, err = proto.Marshal(hostResp)
				if err != nil {
					return -1
				}
			}
			if uint32(len(respBytes)) > respCap {
				// Retain completed response bytes so the SDK's resize retry doesn't re-run handleHostCall.
				b.pendingHostReq = slices.Clone(reqBytes)
				b.pendingHostResp = respBytes
				// Return -(needed + 1) so even 0-byte or 1-byte buffers are unambiguous vs -1 error.
				return -int32(len(respBytes) + 1)
			}
			b.pendingHostReq = nil
			b.pendingHostResp = nil
			if len(respBytes) > 0 && !m.Memory().Write(respPtr, respBytes) {
				return -1
			}
			return int32(len(respBytes))
		}).
		Export("tc_host_call")

	_, err := builder.Instantiate(ctx)
	return err
}

func wasmEnvelopeTimeout(entry *pluginEntry, env *pluginv1.HostEnvelope) time.Duration {
	useLLM := false
	if entry != nil {
		entry.mu.RLock()
		if entry.manifest != nil && entry.manifest.GetPermissions().GetUseLlm() {
			useLLM = true
		}
		entry.mu.RUnlock()
	}
	if env == nil {
		return defaultWasmTimeout
	}
	switch env.Payload.(type) {
	case *pluginv1.HostEnvelope_OnConfigAction:
		if useLLM {
			return wasmLLMActionTimeout
		}
		return configActionTimeout
	case *pluginv1.HostEnvelope_RunAction:
		if useLLM {
			return wasmLLMActionTimeout
		}
		return wasmActionTimeout
	case *pluginv1.HostEnvelope_OnTimer:
		if useLLM {
			return wasmActionTimeout
		}
	}
	return defaultWasmTimeout
}

type wasmDispatchResult struct {
	env *pluginv1.PluginEnvelope
	err error
}

func (b *wasmBackend) Dispatch(ctx context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
	if env == nil {
		return nil, errors.New("nil HostEnvelope")
	}
	if b.closing.Load() {
		return nil, errors.New("wasm plugin module is closing")
	}
	reqBytes, err := proto.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("marshal HostEnvelope: %w", err)
	}
	if len(reqBytes) > maxWasmPayloadBytes {
		return nil, fmt.Errorf("request payload exceeds %d bytes", maxWasmPayloadBytes)
	}

	guestTimeout := wasmEnvelopeTimeout(b.entry, env)
	if override := time.Duration(b.testTimeoutOverride.Load()); override > 0 {
		guestTimeout = override
	}
	waitTimeout := guestTimeout
	callerDL, hasCallerDL := ctx.Deadline()
	if hasCallerDL {
		rem := time.Until(callerDL)
		if rem <= 0 {
			return nil, context.DeadlineExceeded
		}
		if rem < waitTimeout {
			waitTimeout = rem
		}
	}

	lockCtx, lockCancel := context.WithTimeout(ctx, waitTimeout)
	defer lockCancel()
	dispCtx, _ := b.currentDispatchContext()
	if dispCtx != nil {
		stopLockLink := context.AfterFunc(dispCtx, lockCancel)
		defer stopLockLink()
	}

	if hook := b.testOnAcquireWait.Load(); hook != nil && *hook != nil {
		(*hook)()
	}

	if err := b.acquireCallLock(lockCtx); err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		b.releaseCallLock()
		return nil, err
	}
	if hasCallerDL && time.Until(callerDL) < minWasmExecBudget {
		b.releaseCallLock()
		return nil, context.DeadlineExceeded
	}

	// Retain b.callSem ownership inside the worker goroutine until dispatchLocked
	// (including guest cleanup) finishes, while letting Dispatch return promptly
	// on caller cancellation or deadline without prematurely closing b.mod.
	callCtx, callCancel := context.WithCancel(ctx)
	defer callCancel()
	if dispCtx != nil {
		stopCallLink := context.AfterFunc(dispCtx, callCancel)
		defer stopCallLink()
	}

	resCh := make(chan wasmDispatchResult, 1)
	go func() {
		defer b.releaseCallLock()
		defer recoverPluginPanic(b.entry, b.mgr, "wasm.Dispatch", func(msg string) {
			resCh <- wasmDispatchResult{err: errors.New(msg)}
		})
		out, callErr := b.dispatchLocked(callCtx, reqBytes, guestTimeout, true)
		resCh <- wasmDispatchResult{env: out, err: callErr}
	}()

	select {
	case res := <-resCh:
		return res.env, res.err
	case <-callCtx.Done():
		return nil, callCtx.Err()
	}
}

func (b *wasmBackend) dispatchLocked(ctx context.Context, reqBytes []byte, timeout time.Duration, notifyOnFailure bool) (*pluginv1.PluginEnvelope, error) {
	// Reject normal calls as soon as Close() marks closing=true, while still allowing
	// Close()'s own graceful ShutdownRequest (which passes notifyOnFailure=false).
	if (b.closing.Load() && notifyOnFailure) || b.closed || b.mod == nil || b.allocFn == nil || b.dispatchFn == nil {
		return nil, errors.New("wasm plugin module is closed")
	}
	defer func() {
		b.pendingHostReq = nil
		b.pendingHostResp = nil
	}()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Decouple wazero's module-closing call context from caller cancellation:
	// wazero closes the module permanently if the context passed to Function.Call
	// is canceled. Keep caller cancellation scoped to host calls via activeHostCtx
	// while bounding guest execution with a timeout derived from b.lifeCtx.
	wasmBase := b.lifeCtx
	if wasmBase == nil {
		wasmBase = context.Background()
	}
	wasmCtx, wasmCancel := context.WithTimeout(wasmBase, timeout)
	defer wasmCancel()

	hostCtx, hostCancel := context.WithTimeout(ctx, timeout)
	defer hostCancel()

	b.activeHostCtx = hostCtx
	defer func() { b.activeHostCtx = nil }()

	allocSize := max(uint64(len(reqBytes)), 1)
	allocRes, err := b.allocFn.Call(wasmCtx, allocSize)
	if err != nil || len(allocRes) == 0 || allocRes[0] == 0 {
		err = fmt.Errorf("tc_alloc failed: %w", err)
		if notifyOnFailure {
			return nil, b.handleCallFailure(err)
		}
		return nil, err
	}
	reqPtr := uint32(allocRes[0])
	defer b.freeGuestPtr(reqPtr)

	if len(reqBytes) > 0 && !b.mod.Memory().Write(reqPtr, reqBytes) {
		return nil, errors.New("failed writing request to wasm memory")
	}

	dispRes, err := b.dispatchFn.Call(wasmCtx, uint64(reqPtr), uint64(len(reqBytes)))
	if err != nil {
		err = fmt.Errorf("tc_dispatch failed: %w", err)
		if notifyOnFailure {
			return nil, b.handleCallFailure(err)
		}
		return nil, err
	}
	if len(dispRes) == 0 {
		return nil, errors.New("tc_dispatch returned no result")
	}

	respPtr := uint32(dispRes[0] >> 32)
	respLen := uint32(dispRes[0] & 0xffffffff)
	if respPtr != 0 {
		defer b.freeGuestPtr(respPtr)
	}
	if respLen > maxWasmPayloadBytes {
		return nil, fmt.Errorf("wasm response size %d exceeds limit", respLen)
	}

	respBytes, ok := readWasmMemory(b.mod, respPtr, respLen)
	if !ok {
		return nil, errors.New("failed reading response from wasm memory")
	}

	var out pluginv1.PluginEnvelope
	if err := proto.Unmarshal(respBytes, &out); err != nil {
		return nil, fmt.Errorf("unmarshal PluginEnvelope: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &out, nil
}

func (b *wasmBackend) freeGuestPtr(ptr uint32) {
	if b.freeFn == nil || ptr == 0 || b.lifeCtx == nil || b.lifeCtx.Err() != nil {
		return
	}
	fCtx, cancel := context.WithTimeout(b.lifeCtx, 500*time.Millisecond)
	defer cancel()
	_, _ = b.freeFn.Call(fCtx, uint64(ptr))
}

func (b *wasmBackend) handleCallFailure(err error) error {
	if b.closing.Load() {
		return err
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		b.stopAllTimers()
		b.entry.stopWS()
		b.entry.setError(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_TIMEOUT,
			Message: "WASM plugin call timed out",
			Detail:  err.Error(),
		})
		b.mgr.notifyStatusChange()
	case b.mod != nil && b.mod.IsClosed() && b.lifeCtx != nil && b.lifeCtx.Err() == nil:
		b.stopAllTimers()
		b.entry.stopWS()
		b.entry.setError(&pluginv1.APIError{
			Code:    pluginv1.ErrorCode_ERROR_CODE_INTERNAL,
			Message: "WASM plugin module closed unexpectedly",
			Detail:  err.Error(),
		})
		b.mgr.notifyStatusChange()
	}
	return err
}

func (b *wasmBackend) SetTimer(timerID, ctxStr string, intervalMs uint32) *pluginv1.APIError {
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
	b.timers[cleanID] = wasmTimerHandle{cancel: cancel}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		defer recoverPluginPanic(b.entry, b.mgr, "wasm.Timer", func(_ string) {
			b.stopAllTimers()
		})
		for {
			select {
			case <-tCtx.Done():
				return
			case <-ticker.C:
				_, err := b.dispatchTimer(tCtx, cleanID, ctxStr)
				if tCtx.Err() != nil {
					return
				}
				if err != nil {
					b.entry.logs.Append("timer error: " + err.Error())
					b.stopAllTimers()
					return
				}
			}
		}
	}()
	return nil
}

func (b *wasmBackend) dispatchTimer(tCtx context.Context, cleanID, ctxStr string) (*pluginv1.PluginEnvelope, error) {
	if b.closing.Load() || tCtx.Err() != nil {
		return nil, nil
	}
	reqBytes, err := proto.Marshal(&pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnTimer{
			OnTimer: &pluginv1.OnTimerRequest{
				TimerId: cleanID,
				Context: ctxStr,
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("marshal OnTimer HostEnvelope: %w", err)
	}
	timeout := wasmEnvelopeTimeout(b.entry, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnTimer{
			OnTimer: &pluginv1.OnTimerRequest{TimerId: cleanID, Context: ctxStr},
		},
	})

	baseCtx, _ := b.currentDispatchContext()
	if baseCtx == nil {
		baseCtx = b.lifeCtx
	}
	waitCtx, waitCancel := context.WithTimeout(baseCtx, timeout)
	defer waitCancel()
	stopLink := context.AfterFunc(tCtx, waitCancel)
	defer stopLink()

	if err := b.acquireCallLock(waitCtx); err != nil {
		return nil, nil
	}
	defer b.releaseCallLock()
	if tCtx.Err() != nil {
		return nil, nil
	}
	return b.dispatchLocked(baseCtx, reqBytes, timeout, true)
}

func (b *wasmBackend) stopAllTimers() {
	b.timersMu.Lock()
	for id, h := range b.timers {
		h.cancel()
		delete(b.timers, id)
	}
	b.timersMu.Unlock()
}

func (b *wasmBackend) detachCompiledForReinstantiate() (wazero.CompiledModule, func()) {
	compiled := b.compiled
	release := b.releaseCache
	b.compiled = nil
	b.releaseCache = nil
	return compiled, release
}

func (b *wasmBackend) releaseWasmCache() {
	if b.releaseCache != nil {
		release := b.releaseCache
		b.releaseCache = nil
		release()
	}
}

func (b *wasmBackend) closeRuntimeOnly() error {
	b.stopAllTimers()
	if _, dispCancel := b.currentDispatchContext(); dispCancel != nil {
		dispCancel()
	}
	if b.lifeCancel != nil {
		b.lifeCancel()
	}
	var closeErr error
	if b.rt != nil {
		closeErr = b.rt.Close(context.Background())
		b.rt = nil
		b.mod = nil
	}
	if b.compiled != nil {
		closeErr = errors.Join(closeErr, b.compiled.Close(context.Background()))
		b.compiled = nil
	}
	b.releaseWasmCache()
	return closeErr
}

func (b *wasmBackend) Close() error {
	b.closing.Store(true)
	b.stopAllTimers()
	if _, dispCancel := b.currentDispatchContext(); dispCancel != nil {
		dispCancel()
	}

	shutAcquireCtx, cancel := context.WithTimeout(context.Background(), wasmShutdownTimeout)
	err := b.acquireCallLock(shutAcquireCtx)
	cancel()
	if err != nil {
		// Force-cancel lifeCtx if an in-flight call did not unwind on dispatchCtx alone.
		if b.lifeCancel != nil {
			b.lifeCancel()
		}
		forceCtx, forceCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		fErr := b.acquireCallLock(forceCtx)
		forceCancel()
		if fErr != nil {
			// Schedule runtime and cache-reference cleanup when the in-flight worker
			// eventually unwinds and releases callSem.
			b.deferredClose.Store(true)
			select {
			case b.callSem <- struct{}{}:
				defer b.releaseCallLock()
				if !b.closed {
					b.closed = true
					return b.closeRuntimeOnly()
				}
				return nil
			default:
				return context.DeadlineExceeded
			}
		}
		defer b.releaseCallLock()
		b.closed = true
		return b.closeRuntimeOnly()
	}
	defer b.releaseCallLock()

	if b.closed {
		return nil
	}
	if b.initialized && b.mod != nil && b.allocFn != nil && b.dispatchFn != nil && b.lifeCtx != nil && b.lifeCtx.Err() == nil {
		if reqBytes, err := proto.Marshal(&pluginv1.HostEnvelope{
			Payload: &pluginv1.HostEnvelope_Shutdown{Shutdown: &pluginv1.ShutdownRequest{}},
		}); err == nil && len(reqBytes) <= maxWasmPayloadBytes {
			shutCtx, cancel := context.WithTimeout(b.lifeCtx, wasmShutdownTimeout)
			_, _ = b.dispatchLocked(shutCtx, reqBytes, wasmShutdownTimeout, false)
			cancel()
		}
	}
	b.closed = true

	return b.closeRuntimeOnly()
}

func readWasmMemory(m api.Module, ptr, size uint32) ([]byte, bool) {
	if size == 0 {
		return nil, true
	}
	if m == nil || m.Memory() == nil {
		return nil, false
	}
	raw, ok := m.Memory().Read(ptr, size)
	if !ok {
		return nil, false
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return cp, true
}
