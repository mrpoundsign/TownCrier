package pluginhost

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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

func TestWasmLLMChatOneShotTimerAndShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e WASM plugin build in -short mode")
	}
	t.Parallel()

	root := repoRootFromPluginHost(t)
	tmp := t.TempDir()
	baseDir := filepath.Join(tmp, "plugins")
	kvDBPath := filepath.Join(tmp, "plugins_kv.db")
	wasmDir := filepath.Join(baseDir, "wasm", "llmplugin")
	require.NoError(t, os.MkdirAll(wasmDir, 0o755))

	wasmOut := filepath.Join(wasmDir, "llmplugin.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildmode=c-shared", "-ldflags=-s -w", "-o", wasmOut, "./internal/pluginhost/testdata/llmplugin")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	outLog, err := cmd.CombinedOutput()
	require.NoError(t, err, "build testdata/llmplugin failed: %s", string(outLog))

	const uuid = "com.github.mrpoundsign.towncrier.test.llmplugin"
	var (
		mu       sync.Mutex
		seenReqs []*pluginv1.LLMChatRequest
		cfg      = config.DefaultConfig()
	)

	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: kvDBPath,
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			AppVersion:   "v1.6.0-test",
			GetConfig:    func() *config.Config { return cfg.Clone() },
			UpdateConfig: func(_ func(c *config.Config)) error { return nil },
			OnLLMChat: func(_ context.Context, _ string, req *pluginv1.LLMChatRequest) (*pluginv1.LLMChatResponse, error) {
				mu.Lock()
				seenReqs = append(seenReqs, req)
				mu.Unlock()
				prompt := req.GetMessages()[0].GetContent()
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

	// Confirm the one-shot timer did not fire repeatedly while action ran.
	time.Sleep(350 * time.Millisecond)
	mu.Lock()
	require.Len(t, seenReqs, 2)
	for _, r := range seenReqs {
		require.Equal(t, pluginv1.LLMPriority_LLM_PRIORITY_LOW, r.GetPriority())
	}
	mu.Unlock()

	// Closing dispatches HostEnvelope_Shutdown so Shutdown() can flush state into plugins_kv.db.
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
}
