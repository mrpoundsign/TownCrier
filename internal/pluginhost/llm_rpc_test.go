package pluginhost

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestLLMChatRPC_PermissionsAndDispatch(t *testing.T) {
	var seenReq *pluginv1.LLMChatRequest

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			OnLLMChat: func(_ context.Context, _ string, req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
				seenReq = req
				return &pluginv1.LLMChatResponse{
					Content:      "Hello from mock LLM",
					Model:        "gemma4:12b",
					Provider:     "MockOllama",
					PromptTokens: 42,
					EvalTokens:   8,
					LatencyMs:    120,
				}, nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	entNoPerm := &pluginEntry{
		uuid: "com.example.nollm",
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.nollm",
			Permissions: &pluginv1.Permissions{UseLlm: false},
		},
	}

	resp := mgr.handleHostCall(context.Background(), entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_LlmChat{
			LlmChat: &pluginv1.LLMChatRequest{
				Messages: []*pluginv1.LLMChatMessage{{Role: "user", Content: "hi"}},
			},
		},
	})
	require.False(t, resp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, resp.GetError().GetCode())

	entOK := &pluginEntry{
		uuid: "com.example.llm",
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.llm",
			Permissions: &pluginv1.Permissions{UseLlm: true},
		},
	}

	// Empty messages should return INVALID_ARGUMENT.
	resp = mgr.handleHostCall(context.Background(), entOK, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_LlmChat{
			LlmChat: &pluginv1.LLMChatRequest{},
		},
	})
	require.False(t, resp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, resp.GetError().GetCode())

	resp = mgr.handleHostCall(context.Background(), entOK, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_LlmChat{
			LlmChat: &pluginv1.LLMChatRequest{
				Priority: pluginv1.LLMPriority_LLM_PRIORITY_LOW,
				Messages: []*pluginv1.LLMChatMessage{{Role: "user", Content: "summarize"}},
			},
		},
	})
	require.True(t, resp.GetOk())
	require.NotNil(t, seenReq)
	require.Equal(t, pluginv1.LLMPriority_LLM_PRIORITY_LOW, seenReq.GetPriority())
	require.Equal(t, "Hello from mock LLM", resp.GetLlmChat().GetContent())
	require.Equal(t, "gemma4:12b", resp.GetLlmChat().GetModel())
}

func TestWasmLLMChatOneShotTimerRetryAndShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e WASM plugin build in -short mode")
	}
	t.Parallel()

	root := repoRootFromPluginHost(t)
	tmp := t.TempDir()
	baseDir := filepath.Join(tmp, "plugins")
	kvDBPath := filepath.Join(tmp, "plugins_kv.db")
	wasmDir := filepath.Join(baseDir, "wasm", "llmplugin")
	dupWasmDir := filepath.Join(baseDir, "wasm", "llmplugin-dup")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))
	require.NoError(t, os.MkdirAll(dupWasmDir, 0o755))

	wasmOut := filepath.Join(wasmDir, "llmplugin.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildmode=c-shared", "-ldflags=-s -w", "-o", wasmOut, "./internal/pluginhost/testdata/llmplugin")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	outLog, err := cmd.CombinedOutput()
	require.NoError(t, err, "build testdata/llmplugin failed: %s", string(outLog))

	// Write a second copy with the same UUID to verify rejected duplicate instances do not execute Shutdown.
	wasmBytes, err := os.ReadFile(wasmOut)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dupWasmDir, "llmplugin.wasm"), wasmBytes, 0o644))

	const uuid = "com.github.mrpoundsign.towncrier.test.llmplugin"
	var (
		mu       sync.Mutex
		seenReqs []*pluginv1.LLMChatRequest
		bigCount int
		cfg      = config.DefaultConfig()
	)
	sec := secrets.NewMemoryStore()

	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: kvDBPath,
		Secrets:  sec,
		Callbacks: HostCallbacks{
			AppVersion: "v1.6.0-test",
			GetConfig: func() *config.Config {
				mu.Lock()
				defer mu.Unlock()
				return cfg.Clone()
			},
			UpdateConfig: func(fn func(c *config.Config)) error {
				mu.Lock()
				fn(cfg)
				mu.Unlock()
				return nil
			},
			OnLLMChat: func(_ context.Context, _ string, req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
				mu.Lock()
				seenReqs = append(seenReqs, req)
				prompt := req.GetMessages()[0].GetContent()
				if prompt == "big prompt" {
					bigCount++
					n := bigCount
					mu.Unlock()
					// >4096 bytes triggers SDK buffer resize retry; response length changes per call
					// so a double-invocation would fail or diverge.
					return &pluginv1.LLMChatResponse{
						Content: strings.Repeat("A", 5000+n),
						Model:   "gemma4:12b",
					}, nil
				}
				mu.Unlock()
				return &pluginv1.LLMChatResponse{
					Content: "echo:" + prompt,
					Model:   "gemma4:12b",
				}, nil
			},
		},
	})

	require.NoError(t, mgr.Start())

	// Wait for the 250ms one-shot timer scheduled in Init() to fire, self-cancel, call LLMChat, and persist KV.
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seenReqs) >= 1
	}, 5*time.Second, 25*time.Millisecond)

	// Invoke RunAction("ping_llm") -> verifies LLM_PRIORITY_LOW and returned arg.
	cont, upd, err := mgr.RunPluginAction(context.Background(), uuid, "ping_llm", &pluginv1.ActionArgs{
		Args: map[string]*pluginv1.ActionValue{
			"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "action ping"}},
		},
	})
	require.NoError(t, err)
	require.True(t, cont)
	require.Equal(t, "echo:action ping", upd.GetArgs()["reply"].GetStringVal())

	// Invoke >4096-byte response to verify host caches completed bytes across WASM buffer resize retry
	// without re-invoking OnLLMChat.
	cont, upd, err = mgr.RunPluginAction(context.Background(), uuid, "ping_llm", &pluginv1.ActionArgs{
		Args: map[string]*pluginv1.ActionValue{
			"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "big prompt"}},
		},
	})
	require.NoError(t, err)
	require.True(t, cont)
	require.Len(t, upd.GetArgs()["reply"].GetStringVal(), 5001)

	// Confirm the one-shot timer did not fire repeatedly and big prompt invoked OnLLMChat once.
	time.Sleep(350 * time.Millisecond)
	mu.Lock()
	require.Equal(t, 1, bigCount)
	require.Len(t, seenReqs, 3)
	for _, r := range seenReqs {
		require.Equal(t, pluginv1.LLMPriority_LLM_PRIORITY_LOW, r.GetPriority())
	}
	mu.Unlock()

	// Closing dispatches HostEnvelope_Shutdown ONLY for the admitted instance (not the rejected duplicate)
	// and preserves PASSWORD-field redaction even though m.entries is already cleared.
	require.NoError(t, mgr.Close())

	kv := NewKVStore(kvDBPath)
	defer func() { _ = kv.Close() }()

	timerVal, found, apiErr := kv.Get(context.Background(), uuid, "timer_ok")
	require.Nil(t, apiErr)
	require.True(t, found)
	require.Equal(t, "echo:timer ping", string(timerVal))

	shutVal, found, apiErr := kv.Get(context.Background(), uuid, "shutdown_ok")
	require.Nil(t, apiErr)
	require.True(t, found)
	require.Equal(t, "saved", string(shutVal))

	shutCountVal, found, apiErr := kv.Get(context.Background(), uuid, "shutdown_count")
	require.Nil(t, apiErr)
	require.True(t, found)
	require.Equal(t, "1", string(shutCountVal))

	secretVal, err := sec.Get(pluginSecretKey(uuid, "secret_key"))
	require.NoError(t, err)
	require.Equal(t, "top-secret-shutdown-value", secretVal)

	mu.Lock()
	savedMap := cfg.Plugins.PluginSettings[uuid]
	mu.Unlock()
	require.NotNil(t, savedMap)
	require.Equal(t, "saved-on-shutdown", savedMap["note"])
	_, leaked := savedMap["secret_key"]
	require.False(t, leaked, "PASSWORD field saved during Shutdown leaked into plaintext PluginSettings")
}

func TestWasmEnvelopeTimeout_LLMGrantsExtendedBudget(t *testing.T) {
	nonLLM := &pluginEntry{
		manifest: &pluginv1.Manifest{Permissions: &pluginv1.Permissions{UseLlm: false}},
	}
	withLLM := &pluginEntry{
		manifest: &pluginv1.Manifest{Permissions: &pluginv1.Permissions{UseLlm: true}},
	}
	runEnv := &pluginv1.HostEnvelope{Payload: &pluginv1.HostEnvelope_RunAction{RunAction: &pluginv1.RunActionRequest{ActionId: "a"}}}
	cfgEnv := &pluginv1.HostEnvelope{Payload: &pluginv1.HostEnvelope_OnConfigAction{OnConfigAction: &pluginv1.OnConfigActionRequest{ActionKey: "k"}}}
	tmrEnv := &pluginv1.HostEnvelope{Payload: &pluginv1.HostEnvelope_OnTimer{OnTimer: &pluginv1.OnTimerRequest{TimerId: "t"}}}

	require.Equal(t, wasmActionTimeout, wasmEnvelopeTimeout(nonLLM, runEnv))
	require.Equal(t, configActionTimeout, wasmEnvelopeTimeout(nonLLM, cfgEnv))
	require.Equal(t, defaultWasmTimeout, wasmEnvelopeTimeout(nonLLM, tmrEnv))

	require.Equal(t, wasmLLMActionTimeout, wasmEnvelopeTimeout(withLLM, runEnv))
	require.Equal(t, wasmLLMActionTimeout, wasmEnvelopeTimeout(withLLM, cfgEnv))
	require.Equal(t, wasmActionTimeout, wasmEnvelopeTimeout(withLLM, tmrEnv))
}

func TestWasmLLMCallLock_RespectsCallerDeadlineAndCancelsOnClose(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e WASM plugin build in -short mode")
	}
	t.Parallel()

	root := repoRootFromPluginHost(t)
	tmp := t.TempDir()
	baseDir := filepath.Join(tmp, "plugins")
	wasmDir := filepath.Join(baseDir, "wasm", "llmplugin")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))

	wasmOut := filepath.Join(wasmDir, "llmplugin.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildmode=c-shared", "-ldflags=-s -w", "-o", wasmOut, "./internal/pluginhost/testdata/llmplugin")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	outLog, err := cmd.CombinedOutput()
	require.NoError(t, err, "build testdata/llmplugin failed: %s", string(outLog))

	const uuid = "com.github.mrpoundsign.towncrier.test.llmplugin"
	cfg := config.DefaultConfig()
	hangEntered := make(chan struct{})
	var hangOnce sync.Once

	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			AppVersion: "v1.6.0-test",
			GetConfig:  func() *config.Config { return cfg.Clone() },
			OnLLMChat: func(ctx context.Context, _ string, req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
				if len(req.GetMessages()) > 0 && req.GetMessages()[0].GetContent() == "hang" {
					hangOnce.Do(func() { close(hangEntered) })
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return &pluginv1.LLMChatResponse{Content: "ok", Model: "mock"}, nil
			},
		},
	})

	require.NoError(t, mgr.Start())

	// Start a blocking LLM action holding the WASM call lock.
	actionDone := make(chan error, 1)
	go func() {
		_, _, err := mgr.RunPluginAction(context.Background(), uuid, "ping_llm", &pluginv1.ActionArgs{
			Args: map[string]*pluginv1.ActionValue{
				"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "hang"}},
			},
		})
		actionDone <- err
	}()

	select {
	case <-hangEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for WASM LLM call to enter hang state")
	}

	// A concurrent short-budget Dispatch (e.g. BeforeTTS 100ms) must fail at its deadline, not wait 180s.
	mgr.mu.RLock()
	ent := mgr.entries[uuid]
	mgr.mu.RUnlock()
	require.NotNil(t, ent)

	startWait := time.Now()
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	_, dispErr := ent.backend.Dispatch(shortCtx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_BeforeTts{
			BeforeTts: &pluginv1.BeforeTTSRequest{ProposedText: "hello"},
		},
	})
	shortCancel()
	require.ErrorIs(t, dispErr, context.DeadlineExceeded)
	require.Less(t, time.Since(startWait), 2*time.Second)

	// Closing the manager must cancel the in-flight 180s LLM call and finish quickly.
	closeStart := time.Now()
	require.NoError(t, mgr.Close())
	require.Less(t, time.Since(closeStart), 3*time.Second)

	select {
	case actErr := <-actionDone:
		require.Error(t, actErr)
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight RunAction did not unwind after Close")
	}
}

func TestWasmCallLock_FreshExecBudgetAfterWaitAndTightDeadlineSkip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e WASM plugin build in -short mode")
	}
	t.Parallel()

	root := repoRootFromPluginHost(t)
	tmp := t.TempDir()
	baseDir := filepath.Join(tmp, "plugins")
	wasmDir := filepath.Join(baseDir, "wasm", "llmplugin")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))

	wasmOut := filepath.Join(wasmDir, "llmplugin.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildmode=c-shared", "-ldflags=-s -w", "-o", wasmOut, "./internal/pluginhost/testdata/llmplugin")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	outLog, err := cmd.CombinedOutput()
	require.NoError(t, err, "build testdata/llmplugin failed: %s", string(outLog))

	const uuid = "com.github.mrpoundsign.towncrier.test.llmplugin"
	cfg := config.DefaultConfig()
	releaseLLM := make(chan struct{})
	llmEntered := make(chan struct{})
	var enteredOnce sync.Once

	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			AppVersion: "v1.6.0-test",
			GetConfig:  func() *config.Config { return cfg.Clone() },
			OnLLMChat: func(ctx context.Context, _ string, req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
				prompt := ""
				if len(req.GetMessages()) > 0 {
					prompt = req.GetMessages()[0].GetContent()
				}
				switch prompt {
				case "wait":
					enteredOnce.Do(func() { close(llmEntered) })
					select {
					case <-releaseLLM:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				case "slow":
					// Exceeds what would remain of a shared 250ms timeout after a ~170ms lock wait,
					// proving the queued call receives a fresh 250ms execution budget after acquiring callSem.
					select {
					case <-time.After(120 * time.Millisecond):
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					return &pluginv1.LLMChatResponse{Content: "slow-ok", Model: "mock"}, nil
				}
				return &pluginv1.LLMChatResponse{Content: "ok", Model: "mock"}, nil
			},
		},
	})
	require.NoError(t, mgr.Start())
	defer func() { _ = mgr.Close() }()

	mgr.mu.RLock()
	ent := mgr.entries[uuid]
	mgr.mu.RUnlock()
	require.NotNil(t, ent)

	wb, ok := ent.backend.(*wasmBackend)
	require.True(t, ok)
	defer func() {
		wb.testTimeoutOverride.Store(0)
		wb.testOnAcquireWait.Store(nil)
	}()

	// 1. A tight caller deadline (< minWasmExecBudget) must return DeadlineExceeded without poisoning the WASM module.
	tightCtx, tightCancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	_, tightErr := ent.backend.Dispatch(tightCtx, &pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_BeforeTts{
			BeforeTts: &pluginv1.BeforeTTSRequest{ProposedText: "tight"},
		},
	})
	tightCancel()
	require.ErrorIs(t, tightErr, context.DeadlineExceeded)

	ent.mu.RLock()
	require.Equal(t, StatusRunning, ent.state)
	ent.mu.RUnlock()

	// 2. While an LLM call holds the call lock, a queued RunAction must receive a fresh exec budget once released.
	llmDone := make(chan error, 1)
	go func() {
		_, _, runErr := mgr.RunPluginAction(context.Background(), uuid, "ping_llm", &pluginv1.ActionArgs{
			Args: map[string]*pluginv1.ActionValue{
				"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "wait"}},
			},
		})
		llmDone <- runErr
	}()

	select {
	case <-llmEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for LLM call")
	}

	wb.testTimeoutOverride.Store(int64(250 * time.Millisecond))
	call2Waiting := make(chan struct{})
	var waitOnce sync.Once
	waitHook := func() {
		waitOnce.Do(func() { close(call2Waiting) })
	}
	wb.testOnAcquireWait.Store(&waitHook)

	type slowRes struct {
		reply string
		err   error
	}
	slowDone := make(chan slowRes, 1)
	go func() {
		_, updated, runErr := mgr.RunPluginAction(context.Background(), uuid, "ping_llm", &pluginv1.ActionArgs{
			Args: map[string]*pluginv1.ActionValue{
				"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "slow"}},
			},
		})
		slowDone <- slowRes{reply: updated.GetArgs()["reply"].GetStringVal(), err: runErr}
	}()

	select {
	case <-call2Waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for queued call to reach callSem")
	}
	wb.testOnAcquireWait.Store(nil)

	// Wait 170ms behind call 1 (< 250ms wait budget), then release; 170ms + 120ms = 290ms > 250ms,
	// so this would fail under a shared wait+exec budget and only succeeds with a fresh exec budget.
	time.Sleep(170 * time.Millisecond)
	close(releaseLLM)

	require.NoError(t, <-llmDone)
	slow := <-slowDone
	require.NoError(t, slow.err)
	require.Equal(t, "slow-ok", slow.reply)
	wb.testTimeoutOverride.Store(0)

	ent.mu.RLock()
	require.Equal(t, StatusRunning, ent.state)
	ent.mu.RUnlock()

	// 3. Subsequent RunPluginAction succeeds cleanly.
	cont, updated, err := mgr.RunPluginAction(context.Background(), uuid, "ping_llm", &pluginv1.ActionArgs{
		Args: map[string]*pluginv1.ActionValue{
			"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "ping"}},
		},
	})
	require.NoError(t, err)
	require.True(t, cont)
	require.Equal(t, "ok", updated.GetArgs()["reply"].GetStringVal())
}

func TestWasmPluginCancelHostCallDoesNotCloseModule(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e WASM plugin build in -short mode")
	}
	t.Parallel()

	root := repoRootFromPluginHost(t)
	tmp := t.TempDir()
	baseDir := filepath.Join(tmp, "plugins")
	wasmDir := filepath.Join(baseDir, "wasm", "llmplugin")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))

	wasmOut := filepath.Join(wasmDir, "llmplugin.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildmode=c-shared", "-ldflags=-s -w", "-o", wasmOut, "./internal/pluginhost/testdata/llmplugin")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	outLog, err := cmd.CombinedOutput()
	require.NoError(t, err, "build testdata/llmplugin failed: %s", string(outLog))

	const uuid = "com.github.mrpoundsign.towncrier.test.llmplugin"
	cfg := config.DefaultConfig()
	entered := make(chan struct{})
	var enteredOnce sync.Once

	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			AppVersion: "v1.6.0-test",
			GetConfig:  func() *config.Config { return cfg.Clone() },
			OnLLMChat: func(ctx context.Context, _ string, req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
				var prompt string
				if len(req.GetMessages()) > 0 {
					prompt = req.GetMessages()[0].GetContent()
				}
				if prompt == "cancel-me" {
					enteredOnce.Do(func() { close(entered) })
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return &pluginv1.LLMChatResponse{
					Content: "echo:" + prompt,
					Model:   "gemma4:12b",
				}, nil
			},
		},
	})

	require.NoError(t, mgr.Start())
	t.Cleanup(func() { _ = mgr.Close() })

	callCtx, cancelCall := context.WithCancel(context.Background())
	defer cancelCall()

	firstDone := make(chan error, 1)
	go func() {
		_, _, runErr := mgr.RunPluginAction(callCtx, uuid, "ping_llm", &pluginv1.ActionArgs{
			Args: map[string]*pluginv1.ActionValue{
				"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "cancel-me"}},
			},
		})
		firstDone <- runErr
	}()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for WASM plugin to enter OnLLMChat")
	}

	cancelCall()

	select {
	case firstErr := <-firstDone:
		require.ErrorIs(t, firstErr, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("canceled RunPluginAction did not return promptly")
	}

	// Module must remain open and healthy after caller-initiated cancellation.
	cont, upd, err := mgr.RunPluginAction(context.Background(), uuid, "ping_llm", &pluginv1.ActionArgs{
		Args: map[string]*pluginv1.ActionValue{
			"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "after-cancel"}},
		},
	})
	require.NoError(t, err)
	require.True(t, cont)
	require.Equal(t, "echo:after-cancel", upd.GetArgs()["reply"].GetStringVal())
}

func TestWasmPluginCallerDeadlineDoesNotCloseModule(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e WASM plugin build in -short mode")
	}
	t.Parallel()

	root := repoRootFromPluginHost(t)
	tmp := t.TempDir()
	baseDir := filepath.Join(tmp, "plugins")
	wasmDir := filepath.Join(baseDir, "wasm", "llmplugin")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))

	wasmOut := filepath.Join(wasmDir, "llmplugin.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildmode=c-shared", "-ldflags=-s -w", "-o", wasmOut, "./internal/pluginhost/testdata/llmplugin")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	outLog, err := cmd.CombinedOutput()
	require.NoError(t, err, "build testdata/llmplugin failed: %s", string(outLog))

	const uuid = "com.github.mrpoundsign.towncrier.test.llmplugin"
	cfg := config.DefaultConfig()
	entered := make(chan struct{})
	releaseHost := make(chan struct{})
	var enteredOnce, releaseOnce, secondOnce sync.Once
	secondStarted := make(chan struct{})
	closeRelease := func() { releaseOnce.Do(func() { close(releaseHost) }) }

	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			AppVersion: "v1.6.0-test",
			GetConfig:  func() *config.Config { return cfg.Clone() },
			OnLLMChat: func(_ context.Context, _ string, req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
				var prompt string
				if len(req.GetMessages()) > 0 {
					prompt = req.GetMessages()[0].GetContent()
				}
				if prompt == "deadline-me" {
					enteredOnce.Do(func() { close(entered) })
					<-releaseHost
					return &pluginv1.LLMChatResponse{Content: "late", Model: "gemma4:12b"}, nil
				}
				if prompt == "after-deadline" {
					secondOnce.Do(func() { close(secondStarted) })
				}
				return &pluginv1.LLMChatResponse{
					Content: "echo:" + prompt,
					Model:   "gemma4:12b",
				}, nil
			},
		},
	})

	require.NoError(t, mgr.Start())
	t.Cleanup(func() {
		closeRelease()
		_ = mgr.Close()
	})

	callCtx, cancelCall := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancelCall()

	firstDone := make(chan error, 1)
	go func() {
		_, _, runErr := mgr.RunPluginAction(callCtx, uuid, "ping_llm", &pluginv1.ActionArgs{
			Args: map[string]*pluginv1.ActionValue{
				"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "deadline-me"}},
			},
		})
		firstDone <- runErr
	}()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for WASM plugin to enter OnLLMChat")
	}

	// Caller deadline must return promptly even while the guest/host callback is still running.
	select {
	case firstErr := <-firstDone:
		require.ErrorIs(t, firstErr, context.DeadlineExceeded)
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("timed-out RunPluginAction did not return promptly while guest was busy")
	}

	// While the first guest still owns the serialized call slot, a subsequent call must queue cleanly.
	type secondResult struct {
		cont bool
		upd  *pluginv1.ActionArgs
		err  error
	}
	secondDone := make(chan secondResult, 1)
	go func() {
		cont, upd, runErr := mgr.RunPluginAction(context.Background(), uuid, "ping_llm", &pluginv1.ActionArgs{
			Args: map[string]*pluginv1.ActionValue{
				"prompt": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "after-deadline"}},
			},
		})
		secondDone <- secondResult{cont: cont, upd: upd, err: runErr}
	}()

	select {
	case <-secondStarted:
		t.Fatal("second call ran concurrently while first guest still owned serialized call lock")
	case <-time.After(150 * time.Millisecond):
	}

	// Releasing the first callback lets it unwind without closing b.mod, freeing the lock for the second call.
	closeRelease()

	select {
	case res := <-secondDone:
		require.NoError(t, res.err)
		require.True(t, res.cont)
		require.Equal(t, "echo:after-deadline", res.upd.GetArgs()["reply"].GetStringVal())
	case <-time.After(5 * time.Second):
		t.Fatal("second RunPluginAction did not complete after first guest unwound")
	}
}
