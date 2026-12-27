package pluginhost

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestCheckVersionAndCapabilities(t *testing.T) {
	t.Parallel()
	require.True(t, CheckVersion(1, 0) == nil)
	require.True(t, IsHostAllowed("https://bücher.example/img.png", []string{"xn--bcher-kva.example"}))
	require.True(t, IsHostAllowed("https://xn--bcher-kva.example/img.png", []string{"bücher.example"}))
	require.True(t, IsHostAllowed("https://sub.bücher.example/img.png", []string{"*.xn--bcher-kva.example"}))
	require.True(t, IsHostAllowed("https://[2606:4700:4700::1111]/img.png", []string{"2606:4700:4700::1111"}))
	require.True(t, IsHostAllowed("https://[2606:4700:4700::1111]:8443/img.png", []string{"[2606:4700:4700::1111]:*"}))
	require.True(t, IsHostAllowed("https://[2606:4700:4700::1111]:8443/img.png", []string{"[2606:4700:4700::1111]:8443"}))
	require.False(t, IsHostAllowed("https://[2606:4700:4700::1111]:9999/img.png", []string{"[2606:4700:4700::1111]:8443"}))
	require.True(t, IsHostAllowed("https://sub.example.com:8080/img.png", []string{"*.example.com:8080"}))
	require.False(t, IsHostAllowed("https://sub.example.com:9090/img.png", []string{"*.example.com:8080"}))
	require.True(t, IsHostAllowed("https://sub.bücher.example:8443/img.png", []string{"*.xn--bcher-kva.example:*"}))

	errZero := CheckVersion(0, 0)
	require.NotNil(t, errZero)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION, errZero.GetCode())

	errMajor := CheckVersion(2, 0)
	require.NotNil(t, errMajor)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION, errMajor.GetCode())
	require.Contains(t, errMajor.GetMessage(), "update TownCrier")

	errMinor := CheckVersion(1, 99)
	require.NotNil(t, errMinor)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_API_VERSION, errMinor.GetCode())
	require.Contains(t, errMinor.GetMessage(), "v1.99+")

	require.Nil(t, CheckCapabilities([]string{"core.v1", "kv.v1"}))
	errCap := CheckCapabilities([]string{"core.v1", "future.v9"})
	require.NotNil(t, errCap)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_UNSUPPORTED_CAPABILITY, errCap.GetCode())
	require.Equal(t, "future.v9", errCap.GetMissingCapability())
}

func TestKVStoreLifecycle(t *testing.T) {
	t.Parallel()
	kv := NewKVStore(":memory:")
	defer func() { _ = kv.Close() }()
	ctx := context.Background()

	_, found, apiErr := kv.Get(ctx, "com.example.p", "count")
	require.Nil(t, apiErr)
	require.False(t, found)

	require.Nil(t, kv.Set(ctx, "com.example.p", "count", []byte("42")))
	require.Nil(t, kv.Set(ctx, "com.example.p", "user:alice", []byte("10")))
	require.Nil(t, kv.Set(ctx, "com.example.other", "count", []byte("99")))

	val, found, apiErr := kv.Get(ctx, "com.example.p", "count")
	require.Nil(t, apiErr)
	require.True(t, found)
	require.Equal(t, []byte("42"), val)

	keys, apiErr := kv.List(ctx, "com.example.p", "user:", 0)
	require.Nil(t, apiErr)
	require.Equal(t, []string{"user:alice"}, keys)

	require.Nil(t, kv.Delete(ctx, "com.example.p", "count"))
	_, found, apiErr = kv.Get(ctx, "com.example.p", "count")
	require.Nil(t, apiErr)
	require.False(t, found)

	// Other plugin namespace untouched
	valOther, foundOther, apiErr := kv.Get(ctx, "com.example.other", "count")
	require.Nil(t, apiErr)
	require.True(t, foundOther)
	require.Equal(t, []byte("99"), valOther)
}

func TestKVStoreFileBackedConcurrentSets(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "plugin_kv.db")
	kv := NewKVStore(dbPath)
	defer func() { _ = kv.Close() }()
	ctx := context.Background()

	var wg sync.WaitGroup
	errs := make(chan *pluginv1.APIError, 20)
	for i := range 20 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := fmt.Sprintf("k-%d", idx)
			if apiErr := kv.Set(ctx, "com.example.concurrent", key, []byte("val")); apiErr != nil {
				errs <- apiErr
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for apiErr := range errs {
		t.Fatalf("unexpected concurrent KV Set error: %+v", apiErr)
	}

	keys, apiErr := kv.List(ctx, "com.example.concurrent", "", 100)
	require.Nil(t, apiErr)
	require.Len(t, keys, 20)
}

func TestIsHostAllowedAndExecuteHTTP(t *testing.T) {
	t.Parallel()
	require.True(t, IsHostAllowed("https://api.twitch.tv/helix/users", []string{"api.twitch.tv"}))
	require.True(t, IsHostAllowed("https://sub.example.com/path", []string{"*.example.com"}))
	require.False(t, IsHostAllowed("https://example.com/path", []string{"*.example.com"}))
	require.False(t, IsHostAllowed("http://user:pass@api.twitch.tv/", []string{"api.twitch.tv"}))
	require.False(t, IsHostAllowed("file:///etc/passwd", []string{"*"}))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test", "ok")
		_, _ = w.Write([]byte("pong"))
	}))
	defer srv.Close()

	_, apiErr := ExecuteHTTP(context.Background(), srv.Client(), []string{"example.com"}, true, &pluginv1.HTTPRequest{
		Method: "GET",
		Url:    srv.URL,
	})
	require.NotNil(t, apiErr)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, apiErr.GetCode())

	resp, apiErr := ExecuteHTTP(context.Background(), srv.Client(), []string{"127.0.0.1:*"}, true, &pluginv1.HTTPRequest{
		Method: "GET",
		Url:    srv.URL,
	})
	require.Nil(t, apiErr)
	require.Equal(t, int32(200), resp.GetStatus())
	require.Equal(t, []byte("pong"), resp.GetBody())
	require.Equal(t, "ok", resp.GetHeaders()["X-Test"])

	// Redirect to a disallowed host must be blocked without hitting the target server.
	var disallowedHits atomic.Int32
	disallowedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		disallowedHits.Add(1)
		_, _ = w.Write([]byte("secret"))
	}))
	defer disallowedSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, disallowedSrv.URL+"/internal", http.StatusFound)
	}))
	defer redirSrv.Close()

	redirURL, err := url.Parse(redirSrv.URL)
	require.NoError(t, err)
	disallowedURL, err := url.Parse(disallowedSrv.URL)
	require.NoError(t, err)

	redirResp, redirErr := ExecuteHTTP(context.Background(), redirSrv.Client(), []string{redirURL.Host}, true, &pluginv1.HTTPRequest{
		Method: "GET",
		Url:    redirSrv.URL + "/start",
	})
	require.NotNil(t, redirErr)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, redirErr.GetCode())
	require.Equal(t, int32(http.StatusForbidden), redirResp.GetStatus())
	require.Equal(t, int32(0), disallowedHits.Load())

	// Redirect to an explicitly allowed host succeeds.
	okRedirResp, okRedirErr := ExecuteHTTP(context.Background(), redirSrv.Client(), []string{redirURL.Host, disallowedURL.Host}, true, &pluginv1.HTTPRequest{
		Method: "GET",
		Url:    redirSrv.URL + "/start",
	})
	require.Nil(t, okRedirErr)
	require.Equal(t, int32(200), okRedirResp.GetStatus())
	require.Equal(t, []byte("secret"), okRedirResp.GetBody())
	require.Equal(t, int32(1), disallowedHits.Load())

	// Default SSRF-guarded client (client == nil) blocks loopback directly even when allowlisted.
	disallowedHits.Store(0)
	ssrfResp, ssrfErr := ExecuteHTTP(context.Background(), nil, []string{disallowedURL.Host}, true, &pluginv1.HTTPRequest{
		Method: "GET",
		Url:    disallowedSrv.URL + "/internal",
	})
	require.NotNil(t, ssrfErr)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, ssrfErr.GetCode())
	require.Equal(t, int32(http.StatusForbidden), ssrfResp.GetStatus())
	require.Zero(t, disallowedHits.Load())

	// Embedded credentials and non-HTTP schemes are rejected even when enforceAllowlist == false
	// without leaking credentials or query tokens in returned error messages.
	for _, badURL := range []string{"file:///etc/passwd", "https://secretuser:secretpass@example.com/?token=supersecret"} {
		badResp, badErr := ExecuteHTTP(context.Background(), nil, nil, false, &pluginv1.HTTPRequest{
			Method: "GET",
			Url:    badURL,
		})
		require.NotNil(t, badErr)
		require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, badErr.GetCode())
		require.Equal(t, int32(http.StatusForbidden), badResp.GetStatus())
		require.NotContains(t, badErr.GetMessage(), "secretuser")
		require.NotContains(t, badErr.GetMessage(), "secretpass")
		require.NotContains(t, badErr.GetMessage(), "supersecret")
		require.NotContains(t, badResp.GetError(), "supersecret")
	}

	// Blocked redirect must not leak query tokens from the Location header.
	leakRedirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://user:pw@example.com/next?token=leakme", http.StatusFound)
	}))
	defer leakRedirSrv.Close()
	leakResp, leakErr := ExecuteHTTP(context.Background(), leakRedirSrv.Client(), nil, false, &pluginv1.HTTPRequest{
		Method: "GET",
		Url:    leakRedirSrv.URL + "/start",
	})
	require.NotNil(t, leakErr)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, leakErr.GetCode())
	require.NotContains(t, leakErr.GetMessage(), "leakme")
	require.NotContains(t, leakErr.GetMessage(), "pw")
	require.NotContains(t, leakResp.GetError(), "leakme")

	// Malformed redirect Location and generic transport errors must not leak query tokens.
	malformedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://[::1]:badport/x?token=malformedsecret")
		w.WriteHeader(http.StatusFound)
	}))
	defer malformedSrv.Close()
	malResp, malErr := ExecuteHTTP(context.Background(), malformedSrv.Client(), nil, false, &pluginv1.HTTPRequest{
		Method: "GET",
		Url:    malformedSrv.URL + "/start?token=reqsecret",
	})
	require.Nil(t, malErr)
	require.NotEmpty(t, malResp.GetError())
	require.NotContains(t, malResp.GetError(), "malformedsecret")
	require.NotContains(t, malResp.GetError(), "reqsecret")

	// Verify per-manager safe transports are distinct concrete *http.Transports with full maxHTTPTimeout
	// header wait and no pre-installed CheckRedirect wrapper.
	cli1 := newSafePluginHTTPClient()
	cli2 := newSafePluginHTTPClient()
	tr1, ok1 := cli1.Transport.(*http.Transport)
	tr2, ok2 := cli2.Transport.(*http.Transport)
	require.True(t, ok1 && ok2)
	require.NotSame(t, tr1, tr2)
	require.Equal(t, maxHTTPTimeout, tr1.ResponseHeaderTimeout)
	require.Nil(t, cli1.CheckRedirect)
}

func TestSettingsKeyringRouting(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	sec := secrets.NewMemoryStore()
	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  sec,
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
			UpdateConfig: func(fn func(c *config.Config)) error {
				fn(cfg)
				return nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	uuid := "com.example.secret"
	mgr.entries[uuid] = &pluginEntry{
		uuid: uuid,
		manifest: &pluginv1.Manifest{
			Uuid: uuid,
			Name: "Secret Plugin",
			GlobalSettingsSchema: []*pluginv1.SettingField{
				{Key: "greeting", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_TEXT},
				{Key: "apiKey", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_PASSWORD},
			},
		},
	}

	require.NoError(t, mgr.SaveGlobalSettingsFromUI(uuid, map[string]any{
		"greeting": "hi",
		"apiKey":   "super-secret",
	}, nil))

	// Secret must NOT live in config.json map, MUST live in secrets.Store
	_, inConfig := cfg.Plugins.PluginSettings[uuid]["apiKey"]
	require.False(t, inConfig)
	require.Equal(t, "hi", cfg.Plugins.PluginSettings[uuid]["greeting"])
	require.True(t, mgr.HasSecret(uuid, "apiKey"))

	merged := mgr.GetGlobalSettings(uuid)
	require.Equal(t, "hi", merged.GetValues()["greeting"].GetStringVal())
	require.Equal(t, "super-secret", merged.GetValues()["apiKey"].GetStringVal())

	// Omitting password preserves existing secret; explicit clear removes it
	require.NoError(t, mgr.SaveGlobalSettingsFromUI(uuid, map[string]any{
		"greeting": "yo",
	}, nil))
	require.True(t, mgr.HasSecret(uuid, "apiKey"))

	require.NoError(t, mgr.SaveGlobalSettingsFromUI(uuid, map[string]any{
		"greeting": "yo",
	}, []string{"apiKey"}))
	require.False(t, mgr.HasSecret(uuid, "apiKey"))
}

func TestNativeTrustGateAndTamperDetection(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	plugDir := filepath.Join(baseDir, "native", "demo")
	require.NoError(t, os.MkdirAll(plugDir, 0o755))

	binName := "demo.bin"
	binPath := filepath.Join(plugDir, binName)
	require.NoError(t, os.WriteFile(binPath, []byte("binary-v1"), 0o755))

	manifestJSON := `{
		"uuid": "com.example.native.demo",
		"name": "Demo Native",
		"version": "1.0.0",
		"binaries": {
			"linux/amd64": "demo.bin",
			"windows/amd64": "demo.bin",
			"darwin/arm64": "demo.bin",
			"darwin/amd64": "demo.bin"
		}
	}`
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(manifestJSON), 0o644))

	cfg := config.DefaultConfig()
	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
			UpdateConfig: func(fn func(c *config.Config)) error {
				fn(cfg)
				return nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	require.NoError(t, mgr.Start())
	list := mgr.Plugins()
	require.Len(t, list, 1)
	require.Equal(t, StatusAwaitingTrust, list[0].State)
	origHash := list[0].BinarySHA256
	require.NotEmpty(t, origHash)

	// Record trust manually for origHash, then tamper with binary -> must revert to StatusAwaitingTrust
	cfg.Plugins.TrustedNative["com.example.native.demo"] = config.TrustedNativePlugin{SHA256: origHash}
	require.NoError(t, os.WriteFile(binPath, []byte("binary-tampered"), 0o755))
	require.NoError(t, mgr.Reload())
	list = mgr.Plugins()
	require.Len(t, list, 1)
	require.Equal(t, StatusAwaitingTrust, list[0].State)
	require.NotEqual(t, origHash, list[0].BinarySHA256)
}

func TestNativeLinkDiscoveryAndSecurityBoundaries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	baseDir := filepath.Join(root, "towncrier-plugins")
	nativeDir := filepath.Join(baseDir, "native")
	require.NoError(t, os.MkdirAll(nativeDir, 0o755))

	externalDir := filepath.Join(root, "CrowdDJ")
	require.NoError(t, os.MkdirAll(externalDir, 0o755))
	binPath := filepath.Join(externalDir, "demo.bin")
	require.NoError(t, os.WriteFile(binPath, []byte("crowddj-bin"), 0o755))

	manifestJSON := `{
		"uuid": "com.example.native.linked",
		"name": "Linked Native",
		"version": "1.0.0",
		"binaries": {
			"linux/amd64": "demo.bin",
			"windows/amd64": "demo.bin",
			"darwin/arm64": "demo.bin",
			"darwin/amd64": "demo.bin"
		}
	}`
	require.NoError(t, os.WriteFile(filepath.Join(externalDir, "plugin.json"), []byte(manifestJSON), 0o644))
	// Include a UTF-8 BOM to verify resolveNativeLink handles PowerShell-written .link.json files cleanly.
	require.NoError(t, os.WriteFile(
		filepath.Join(nativeDir, "crowddj.link.json"),
		append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"plugin_dir":"`+filepath.ToSlash(externalDir)+`"}`)...),
		0o644,
	))

	// Invalid links (non-absolute, malformed JSON, missing target) must be ignored without breaking discovery.
	require.NoError(t, os.WriteFile(filepath.Join(nativeDir, "rel.link.json"), []byte(`{"plugin_dir":"relative/dir"}`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(nativeDir, "bad.link.json"), []byte(`{not-json`), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(nativeDir, "missing.link.json"),
		[]byte(`{"plugin_dir":"`+filepath.ToSlash(filepath.Join(root, "MissingApp"))+`"}`),
		0o644,
	))

	// Escaping binary path inside a linked plugin.json must still fail validation.
	escapeDir := filepath.Join(root, "EscapePlugin")
	require.NoError(t, os.MkdirAll(escapeDir, 0o755))
	escapeManifest := `{
		"uuid": "com.example.native.escape",
		"name": "Escape Native",
		"version": "1.0.0",
		"binaries": {
			"linux/amd64": "../CrowdDJ/demo.bin",
			"windows/amd64": "../CrowdDJ/demo.bin",
			"darwin/arm64": "../CrowdDJ/demo.bin",
			"darwin/amd64": "../CrowdDJ/demo.bin"
		}
	}`
	require.NoError(t, os.WriteFile(filepath.Join(escapeDir, "plugin.json"), []byte(escapeManifest), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(nativeDir, "escape.link.json"),
		[]byte(`{"plugin_dir":"`+filepath.ToSlash(escapeDir)+`"}`),
		0o644,
	))

	cfg := config.DefaultConfig()
	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
		},
	})
	defer func() { _ = mgr.Close() }()

	require.NoError(t, mgr.Start())
	list := mgr.Plugins()
	require.Len(t, list, 2)

	byUUID := make(map[string]PluginStatus, len(list))
	for _, st := range list {
		byUUID[st.UUID] = st
	}

	linked := byUUID["com.example.native.linked"]
	require.Equal(t, StatusAwaitingTrust, linked.State)
	require.NotEmpty(t, linked.BinarySHA256)

	escaped := byUUID["com.example.native.escape"]
	require.Equal(t, StatusError, escaped.State)
	require.Contains(t, escaped.Error, "escapes plugin directory")
}

func TestValidateManifestUIViewsPermission(t *testing.T) {
	t.Parallel()
	apiErr := ValidateManifest(&pluginv1.Manifest{
		Uuid: "com.example.noui",
		Name: "No UI Perm",
		Views: []*pluginv1.ViewDescriptor{
			{Id: "main", Title: "Main", Placement: pluginv1.ViewPlacement_VIEW_PLACEMENT_MAIN_TAB},
		},
	})
	require.NotNil(t, apiErr)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, apiErr.GetCode())

	require.Nil(t, ValidateManifest(&pluginv1.Manifest{
		Uuid: "com.example.ui",
		Name: "UI Perm",
		Permissions: &pluginv1.Permissions{
			UiViews: true,
		},
		Views: []*pluginv1.ViewDescriptor{
			{Id: "main", Title: "Main", Placement: pluginv1.ViewPlacement_VIEW_PLACEMENT_MAIN_TAB},
		},
	}))
}

func TestPushUIUpdateHostCallAndSubscription(t *testing.T) {
	t.Parallel()
	mgr := NewManager(Options{KVDBPath: ":memory:", Secrets: secrets.NewMemoryStore()})
	defer func() { _ = mgr.Close() }()

	var got []PluginUIUpdate
	unsub := mgr.SubscribeUIUpdate(func(u PluginUIUpdate) {
		got = append(got, u)
	})
	defer unsub()

	entNoPerm := &pluginEntry{
		uuid: "com.example.noperm",
		manifest: &pluginv1.Manifest{
			Uuid: "com.example.noperm",
			Permissions: &pluginv1.Permissions{
				UiViews: false,
			},
		},
	}
	resp := mgr.handleHostCall(context.Background(), entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PushUiPatch{
			PushUiPatch: &pluginv1.UIPatchBatch{ViewId: "main", BaseRevision: 1, Revision: 2},
		},
	})
	require.False(t, resp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, resp.GetError().GetCode())

	entOK := &pluginEntry{
		uuid: "com.example.ui",
		manifest: &pluginv1.Manifest{
			Uuid: "com.example.ui",
			Permissions: &pluginv1.Permissions{
				UiViews: true,
			},
		},
	}
	resp = mgr.handleHostCall(context.Background(), entOK, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PushUiSnapshot{
			PushUiSnapshot: &pluginv1.UISnapshot{ViewId: "main", Revision: 1},
		},
	})
	require.True(t, resp.GetOk())
	resp = mgr.handleHostCall(context.Background(), entOK, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PushUiPatch{
			PushUiPatch: &pluginv1.UIPatchBatch{ViewId: "main", BaseRevision: 1, Revision: 2},
		},
	})
	require.True(t, resp.GetOk())
	require.Len(t, got, 2)
	require.NotNil(t, got[0].Snapshot)
	require.NotNil(t, got[1].Patch)
}

type fakeBotBackend struct {
	dispatchFn func(ctx context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error)
}

func (f *fakeBotBackend) Dispatch(ctx context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
	return f.dispatchFn(ctx, env)
}

func (f *fakeBotBackend) SetTimer(_, _ string, _ uint32) *pluginv1.APIError { return nil }
func (f *fakeBotBackend) Close() error                                      { return nil }

func TestBeforeTTSAndRunPluginActionAndBotHostCalls(t *testing.T) {
	t.Parallel()
	var sentChat *pluginv1.SendChatRequest
	var modReq *pluginv1.ModerateRequest
	var setVarReq *pluginv1.SetVarRequest
	var emittedTrig *pluginv1.EmitTriggerRequest
	var ranAction *pluginv1.RunBotActionRequest

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			OnSendChat: func(_ context.Context, _ string, req *pluginv1.SendChatRequest) error {
				sentChat = req
				return nil
			},
			OnModerate: func(_ context.Context, _ string, req *pluginv1.ModerateRequest) error {
				modReq = req
				return nil
			},
			OnGetVar: func(_ context.Context, _ string, req *pluginv1.GetVarRequest) (*pluginv1.ActionValue, bool, error) {
				if req.GetKey() == "points" {
					return &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_IntVal{IntVal: 77}}, true, nil
				}
				return nil, false, nil
			},
			OnSetVar: func(_ context.Context, _ string, req *pluginv1.SetVarRequest) error {
				setVarReq = req
				return nil
			},
			OnEmitTrigger: func(_ context.Context, _ string, req *pluginv1.EmitTriggerRequest) error {
				emittedTrig = req
				return nil
			},
			OnRunBotAction: func(_ context.Context, _ string, req *pluginv1.RunBotActionRequest) error {
				ranAction = req
				return nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	ent := &pluginEntry{
		uuid:  "com.example.bot",
		name:  "Bot Plugin",
		state: StatusRunning,
		manifest: &pluginv1.Manifest{
			Uuid:             "com.example.bot",
			Name:             "Bot Plugin",
			SubscribedEvents: []string{"before_tts"},
			Permissions: &pluginv1.Permissions{
				ReadEvents: true,
				SendChat:   true,
				Moderate:   true,
				KvStorage:  true,
				RunActions: true,
			},
			Actions: []*pluginv1.ActionDescriptor{
				{Id: "shout", Name: "Shout"},
			},
		},
		logs: &logBuffer{},
		backend: &fakeBotBackend{
			dispatchFn: func(_ context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
				switch p := env.Payload.(type) {
				case *pluginv1.HostEnvelope_BeforeTts:
					if p.BeforeTts.GetProposedText() == "secret command" {
						return &pluginv1.PluginEnvelope{
							Payload: &pluginv1.PluginEnvelope_BeforeTtsResponse{
								BeforeTtsResponse: &pluginv1.BeforeTTSResponse{Consume: true},
							},
						}, nil
					}
					return &pluginv1.PluginEnvelope{
						Payload: &pluginv1.PluginEnvelope_BeforeTtsResponse{
							BeforeTtsResponse: &pluginv1.BeforeTTSResponse{
								OverrideText:  "rewritten text",
								OverrideVoice: "af_heart",
								OverrideSpeed: 1.25,
							},
						},
					}, nil
				case *pluginv1.HostEnvelope_RunAction:
					return &pluginv1.PluginEnvelope{
						Payload: &pluginv1.PluginEnvelope_RunActionResponse{
							RunActionResponse: &pluginv1.RunActionResponse{
								ContinueChain: true,
								UpdatedArgs: &pluginv1.ActionArgs{
									Args: map[string]*pluginv1.ActionValue{
										"result": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "ok-" + p.RunAction.GetActionId()}},
									},
								},
							},
						},
					}, nil
				}
				return &pluginv1.PluginEnvelope{}, nil
			},
		},
	}
	mgr.entries[ent.uuid] = ent

	// InvokeBeforeTTS rewrite + consume paths
	consume, outTxt, outVoice, outSpd := mgr.InvokeBeforeTTS(context.Background(), &chat.Event{UserName: "alice"}, "hello", "af_bella", 1.0, 1, true)
	require.False(t, consume)
	require.Equal(t, "rewritten text", outTxt)
	require.Equal(t, "af_heart", outVoice)
	require.InDelta(t, 1.25, outSpd, 0.01)

	consume, _, _, _ = mgr.InvokeBeforeTTS(context.Background(), &chat.Event{UserName: "alice"}, "secret command", "af_bella", 1.0, 1, true)
	require.True(t, consume)

	// RunPluginAction
	cont, updatedArgs, err := mgr.RunPluginAction(context.Background(), ent.uuid, "shout", nil)
	require.NoError(t, err)
	require.True(t, cont)
	require.Equal(t, "ok-shout", updatedArgs.GetArgs()["result"].GetStringVal())

	// Bot Host calls permitted
	ctx := context.Background()
	require.True(t, mgr.handleHostCall(ctx, ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SendChat{SendChat: &pluginv1.SendChatRequest{Platform: "twitch", Text: "hi"}},
	}).GetOk())
	require.Equal(t, "hi", sentChat.GetText())

	require.True(t, mgr.handleHostCall(ctx, ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_Moderate{Moderate: &pluginv1.ModerateRequest{Platform: "twitch", Action: "timeout", UserName: "troll", DurationSeconds: 60}},
	}).GetOk())
	require.Equal(t, "troll", modReq.GetUserName())

	gvResp := mgr.handleHostCall(ctx, ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetVar{GetVar: &pluginv1.GetVarRequest{Key: "points"}},
	})
	require.True(t, gvResp.GetOk())
	require.True(t, gvResp.GetGetVar().GetFound())
	require.Equal(t, int64(77), gvResp.GetGetVar().GetValue().GetIntVal())

	require.True(t, mgr.handleHostCall(ctx, ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SetVar{SetVar: &pluginv1.SetVarRequest{Key: "points", Value: &pluginv1.ActionValue{Kind: &pluginv1.ActionValue_IntVal{IntVal: 80}}}},
	}).GetOk())
	require.Equal(t, int64(80), setVarReq.GetValue().GetIntVal())

	require.True(t, mgr.handleHostCall(ctx, ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_EmitTrigger{EmitTrigger: &pluginv1.EmitTriggerRequest{TriggerId: "on_custom"}},
	}).GetOk())
	require.Equal(t, "on_custom", emittedTrig.GetTriggerId())

	require.True(t, mgr.handleHostCall(ctx, ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_RunBotAction{RunBotAction: &pluginv1.RunBotActionRequest{ActionIdOrName: "act1", RunImmediately: true}},
	}).GetOk())
	require.Equal(t, "act1", ranAction.GetActionIdOrName())

	// Permission denied check
	entNoPerm := &pluginEntry{
		uuid:     "com.example.denied",
		manifest: &pluginv1.Manifest{Uuid: "com.example.denied", Permissions: &pluginv1.Permissions{}},
	}
	denyResp := mgr.handleHostCall(ctx, entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SendChat{SendChat: &pluginv1.SendChatRequest{Text: "hi"}},
	})
	require.False(t, denyResp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, denyResp.GetError().GetCode())
}

type stubBackend struct {
	dispatchFn func(ctx context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error)
}

func (s *stubBackend) Dispatch(ctx context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
	return s.dispatchFn(ctx, env)
}

func (s *stubBackend) SetTimer(_, _ string, _ uint32) *pluginv1.APIError { return nil }
func (s *stubBackend) Close() error                                        { return nil }

func TestBeforeTTSMiddlewareAndTimeoutBudget(t *testing.T) {
	t.Parallel()
	mgr := NewManager(Options{KVDBPath: ":memory:", Secrets: secrets.NewMemoryStore()})
	defer func() { _ = mgr.Close() }()

	mgr.entries["com.example.rewriter"] = &pluginEntry{
		uuid:  "com.example.rewriter",
		name:  "Rewriter",
		state: StatusRunning,
		manifest: &pluginv1.Manifest{
			Uuid:                 "com.example.rewriter",
			Name:                 "Rewriter",
			RequiredCapabilities: []string{"bot.before_tts.v1"},
			SubscribedEvents:     []string{"before_tts"},
			Permissions:          &pluginv1.Permissions{ReadEvents: true},
		},
		backend: &stubBackend{
			dispatchFn: func(_ context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
				req := env.GetBeforeTts()
				return &pluginv1.PluginEnvelope{
					Payload: &pluginv1.PluginEnvelope_BeforeTtsResponse{
						BeforeTtsResponse: &pluginv1.BeforeTTSResponse{
							Consume:       req.GetEvent().GetText() == "suppress me",
							OverrideText:  "Rewritten: " + req.GetProposedText(),
							OverrideVoice: "bf_emma",
							OverrideSpeed: 1.25,
						},
					},
				}, nil
			},
		},
	}

	ev := &chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "hello world"}
	consume, text, voice, speed := mgr.InvokeBeforeTTS(context.Background(), ev, "hello world", "af_heart", 1.0, 7, true)
	require.False(t, consume)
	require.Equal(t, "Rewritten: hello world", text)
	require.Equal(t, "bf_emma", voice)
	require.InDelta(t, 1.25, speed, 0.001)

	evSuppress := &chat.Event{Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "suppress me"}
	consume, _, _, _ = mgr.InvokeBeforeTTS(context.Background(), evSuppress, "suppress me", "af_heart", 1.0, 7, true)
	require.True(t, consume)

	// Slow plugin must respect <= 500ms budget without blocking caller indefinitely.
	mgr.entries["com.example.rewriter"].backend = &stubBackend{
		dispatchFn: func(ctx context.Context, _ *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	start := time.Now()
	consume, text, _, _ = mgr.InvokeBeforeTTS(context.Background(), ev, "original", "af_heart", 1.0, 7, true)
	require.False(t, consume)
	require.Equal(t, "original", text)
	require.Less(t, time.Since(start), 900*time.Millisecond)
}

func TestRunPluginActionAndBotHostCalls(t *testing.T) {
	t.Parallel()
	var sentChat *pluginv1.SendChatRequest
	var modReq *pluginv1.ModerateRequest
	var emitted *pluginv1.EmitTriggerRequest
	var ranAction *pluginv1.RunBotActionRequest
	vars := map[string]*pluginv1.ActionValue{}

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			OnSendChat: func(_ context.Context, _ string, req *pluginv1.SendChatRequest) error {
				sentChat = req
				return nil
			},
			OnModerate: func(_ context.Context, _ string, req *pluginv1.ModerateRequest) error {
				modReq = req
				return nil
			},
			OnGetVar: func(_ context.Context, _ string, req *pluginv1.GetVarRequest) (*pluginv1.ActionValue, bool, error) {
				v, ok := vars[req.GetKey()]
				return v, ok, nil
			},
			OnSetVar: func(_ context.Context, _ string, req *pluginv1.SetVarRequest) error {
				if req.GetDelete() {
					delete(vars, req.GetKey())
				} else {
					vars[req.GetKey()] = req.GetValue()
				}
				return nil
			},
			OnEmitTrigger: func(_ context.Context, _ string, req *pluginv1.EmitTriggerRequest) error {
				emitted = req
				return nil
			},
			OnRunBotAction: func(_ context.Context, _ string, req *pluginv1.RunBotActionRequest) error {
				ranAction = req
				return nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	entNoPerm := &pluginEntry{
		uuid:  "com.example.locked",
		name:  "Locked",
		state: StatusRunning,
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.locked",
			Permissions: &pluginv1.Permissions{},
		},
	}
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, mgr.handleHostCall(context.Background(), entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SendChat{SendChat: &pluginv1.SendChatRequest{Platform: "twitch", Text: "hi"}},
	}).GetError().GetCode())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, mgr.handleHostCall(context.Background(), entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_Moderate{Moderate: &pluginv1.ModerateRequest{Platform: "twitch", Action: "timeout"}},
	}).GetError().GetCode())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, mgr.handleHostCall(context.Background(), entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SetVar{SetVar: &pluginv1.SetVarRequest{Key: "x"}},
	}).GetError().GetCode())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, mgr.handleHostCall(context.Background(), entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_RunBotAction{RunBotAction: &pluginv1.RunBotActionRequest{ActionIdOrName: "act1"}},
	}).GetError().GetCode())

	ent := &pluginEntry{
		uuid:  "com.example.botplug",
		name:  "BotPlugin",
		state: StatusRunning,
		manifest: &pluginv1.Manifest{
			Uuid:                 "com.example.botplug",
			Name:                 "BotPlugin",
			RequiredCapabilities: []string{"bot.actions.v1", "bot.chat.v1", "bot.moderate.v1", "bot.variables.v1"},
			Permissions: &pluginv1.Permissions{
				SendChat:   true,
				Moderate:   true,
				KvStorage:  true,
				RunActions: true,
			},
			Actions: []*pluginv1.ActionDescriptor{{Id: "do_thing", Name: "Do Thing"}},
		},
		backend: &stubBackend{
			dispatchFn: func(_ context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
				ra := env.GetRunAction()
				return &pluginv1.PluginEnvelope{
					Payload: &pluginv1.PluginEnvelope_RunActionResponse{
						RunActionResponse: &pluginv1.RunActionResponse{
							ContinueChain: true,
							UpdatedArgs: pluginsdk.ActionArgsFromMap(map[string]any{
								"in":  pluginsdk.GetArgString(ra.GetArgs(), "in", ""),
								"out": "done",
							}),
						},
					},
				}, nil
			},
		},
	}
	mgr.entries[ent.uuid] = ent

	cont, outArgs, err := mgr.RunPluginAction(context.Background(), ent.uuid, "do_thing", pluginsdk.ActionArgsFromMap(map[string]any{"in": "abc"}))
	require.NoError(t, err)
	require.True(t, cont)
	require.Equal(t, "done", pluginsdk.GetArgString(outArgs, "out", ""))

	require.True(t, mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SendChat{SendChat: &pluginv1.SendChatRequest{Platform: "twitch", Text: "yo"}},
	}).GetOk())
	require.Equal(t, "yo", sentChat.GetText())

	require.True(t, mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_Moderate{Moderate: &pluginv1.ModerateRequest{Platform: "twitch", Action: "delete", MessageId: "m1"}},
	}).GetOk())
	require.Equal(t, "m1", modReq.GetMessageId())

	require.True(t, mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SetVar{SetVar: &pluginv1.SetVarRequest{Scope: pluginv1.VarScope_VAR_SCOPE_GLOBAL_PERSISTENT, Key: "score", Value: pluginsdk.ActionValueInt(99)}},
	}).GetOk())
	gvResp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetVar{GetVar: &pluginv1.GetVarRequest{Scope: pluginv1.VarScope_VAR_SCOPE_GLOBAL_PERSISTENT, Key: "score"}},
	})
	require.True(t, gvResp.GetOk())
	require.True(t, gvResp.GetGetVar().GetFound())
	require.Equal(t, int64(99), gvResp.GetGetVar().GetValue().GetIntVal())

	require.True(t, mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_EmitTrigger{EmitTrigger: &pluginv1.EmitTriggerRequest{TriggerId: "custom_ev"}},
	}).GetOk())
	require.Equal(t, "custom_ev", emitted.GetTriggerId())

	require.True(t, mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_RunBotAction{RunBotAction: &pluginv1.RunBotActionRequest{ActionIdOrName: "welcome"}},
	}).GetOk())
	require.Equal(t, "welcome", ranAction.GetActionIdOrName())

	require.True(t, mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_UpdateActionVisual{
			UpdateActionVisual: &pluginv1.ActionVisualState{
				ActionId:     "do_thing",
				Title:        "PLAY",
				Subtitle:     "PLAYING",
				Color:        "#22C55E",
				ImageDataUri: "data:image/svg+xml;utf8,abc",
			},
		},
	}).GetOk())
	plugins := mgr.Plugins()
	require.Len(t, plugins, 1)
	require.NotNil(t, plugins[0].ActionVisuals["do_thing"])
	require.Equal(t, "PLAYING", plugins[0].ActionVisuals["do_thing"].GetSubtitle())
}

func TestOverlayWidgetsCapabilityValidationAndStyleNotify(t *testing.T) {
	t.Parallel()
	require.Nil(t, CheckVersion(1, 1))
	require.Nil(t, CheckCapabilities([]string{"core.v1", "overlay.widgets.v1"}))

	// Declaring overlay_widgets without overlay permission/capability is rejected.
	errNoPerm := ValidateManifest(&pluginv1.Manifest{
		Uuid: "com.example.noperm",
		Name: "NoPerm",
		OverlayWidgets: []*pluginv1.OverlayWidgetDescriptor{
			{Id: "now_playing", Name: "Now Playing"},
		},
	})
	require.NotNil(t, errNoPerm)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, errNoPerm.GetCode())

	// Invalid widget id is rejected.
	errBadID := ValidateManifest(&pluginv1.Manifest{
		Uuid:                 "com.example.badid",
		Name:                 "BadID",
		RequiredCapabilities: []string{"overlay.widgets.v1"},
		OverlayWidgets: []*pluginv1.OverlayWidgetDescriptor{
			{Id: "../evil", Name: "Bad"},
		},
	})
	require.NotNil(t, errBadID)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, errBadID.GetCode())

	// Duplicate widget id is rejected.
	errDup := ValidateManifest(&pluginv1.Manifest{
		Uuid:                 "com.example.dup",
		Name:                 "Dup",
		RequiredCapabilities: []string{"overlay.widgets.v1"},
		OverlayWidgets: []*pluginv1.OverlayWidgetDescriptor{
			{Id: "card", Name: "Card 1"},
			{Id: "card", Name: "Card 2"},
		},
	})
	require.NotNil(t, errDup)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, errDup.GetCode())

	// Valid manifest passes.
	validMan := &pluginv1.Manifest{
		Uuid:                 "com.example.widget",
		Name:                 "WidgetPlugin",
		RequiredCapabilities: []string{"overlay.widgets.v1"},
		Permissions:          &pluginv1.Permissions{OverlayBroadcast: true},
		OverlayWidgets: []*pluginv1.OverlayWidgetDescriptor{
			{
				Id:                "now_playing",
				Name:              "Now Playing",
				SupportsHostTheme: true,
				StyleSchema: []*pluginv1.SettingField{
					{Key: "accent", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_COLOR},
					{Key: "opacity", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER, MinValue: 0, MaxValue: 100, Step: 5},
				},
			},
		},
	}
	require.Nil(t, ValidateManifest(validMan))

	mgr := NewManager(Options{})
	defer func() { _ = mgr.Close() }()
	require.False(t, mgr.HasRunningOverlayWidgets())

	var gotStyleReq *pluginv1.OnOverlayStyleChangedRequest
	mgr.entries[validMan.GetUuid()] = &pluginEntry{
		uuid:     validMan.GetUuid(),
		name:     validMan.GetName(),
		state:    StatusRunning,
		manifest: validMan,
		backend: &stubBackend{
			dispatchFn: func(_ context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
				gotStyleReq = env.GetOnOverlayStyleChanged()
				return &pluginv1.PluginEnvelope{
					RequestId: env.GetRequestId(),
					Payload:   &pluginv1.PluginEnvelope_Ack{Ack: &pluginv1.AckResponse{Ok: true}},
				}, nil
			},
		},
	}

	require.True(t, mgr.HasRunningOverlayWidgets())
	listed := mgr.Plugins()
	require.Len(t, listed, 1)
	require.Len(t, listed[0].OverlayWidgets, 1)
	require.Equal(t, "now_playing", listed[0].OverlayWidgets[0].GetId())

	err := mgr.NotifyOverlayStyleChanged(context.Background(), validMan.GetUuid(), "now_playing", map[string]any{
		"accent":  "#38BDF8",
		"opacity": 85,
	}, ".card { color: red; }", true)
	require.NoError(t, err)
	require.NotNil(t, gotStyleReq)
	require.Equal(t, "now_playing", gotStyleReq.GetWidgetId())
	require.Equal(t, ".card { color: red; }", gotStyleReq.GetCustomCss())
	require.True(t, gotStyleReq.GetUseHostTheme())
	require.Equal(t, "#38BDF8", pluginsdk.GetSettingString(gotStyleReq.GetValues(), "accent", ""))
	require.Equal(t, 85.0, pluginsdk.GetSettingNumber(gotStyleReq.GetValues(), "opacity", 0))
}

func TestDispatchMicActivityAndSubscribers(t *testing.T) {
	t.Parallel()

	mgr := NewManager(Options{})
	defer func() { _ = mgr.Close() }()
	require.False(t, mgr.HasRunningMicActivitySubscribers())

	// Wildcard or empty subscribed_events must NOT trigger hardware mic monitoring.
	wildcardEnt := &pluginEntry{
		uuid:  "com.example.wildcard",
		name:  "Wildcard",
		state: StatusRunning,
		manifest: &pluginv1.Manifest{
			Uuid:             "com.example.wildcard",
			Name:             "Wildcard",
			SubscribedEvents: []string{"*"},
			Permissions:      &pluginv1.Permissions{ReadEvents: true},
		},
	}
	emptyEnt := &pluginEntry{
		uuid:  "com.example.empty",
		name:  "Empty",
		state: StatusRunning,
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.empty",
			Name:        "Empty",
			Permissions: &pluginv1.Permissions{ReadEvents: true},
		},
	}
	mgr.entries[wildcardEnt.uuid] = wildcardEnt
	mgr.entries[emptyEnt.uuid] = emptyEnt
	require.False(t, mgr.HasRunningMicActivitySubscribers())

	// Explicit "mic_activity" subscriber triggers HasRunningMicActivitySubscribers and receives DispatchMicActivity.
	gotCh := make(chan *pluginv1.MicActivityEvent, 4)
	micEnt := &pluginEntry{
		uuid:  "com.example.micduck",
		name:  "MicDuck",
		state: StatusRunning,
		manifest: &pluginv1.Manifest{
			Uuid:             "com.example.micduck",
			Name:             "MicDuck",
			SubscribedEvents: []string{"message", "mic_activity"},
			Permissions:      &pluginv1.Permissions{ReadEvents: true},
		},
		backend: &stubBackend{
			dispatchFn: func(_ context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
				if onEv := env.GetOnEvent(); onEv != nil {
					if ma := onEv.GetMicActivity(); ma != nil {
						gotCh <- ma
					}
				}
				return &pluginv1.PluginEnvelope{
					RequestId: env.GetRequestId(),
					Payload:   &pluginv1.PluginEnvelope_Ack{Ack: &pluginv1.AckResponse{Ok: true}},
				}, nil
			},
		},
	}
	micEnt.startEventWorker()
	defer micEnt.stopEventWorker()
	mgr.entries[micEnt.uuid] = micEnt

	require.True(t, mgr.HasRunningMicActivitySubscribers())

	mgr.DispatchMicActivity(&pluginv1.MicActivityEvent{
		Active:          true,
		LevelDb:         -21.5,
		TimestampUnixMs: 4242,
	})

	select {
	case got := <-gotCh:
		require.True(t, got.GetActive())
		require.InDelta(t, -21.5, float64(got.GetLevelDb()), 0.01)
		require.Equal(t, int64(4242), got.GetTimestampUnixMs())
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for MicActivityEvent dispatch")
	}

	// Non-running subscriber no longer reports active.
	micEnt.mu.Lock()
	micEnt.state = StatusStopped
	micEnt.mu.Unlock()
	require.False(t, mgr.HasRunningMicActivitySubscribers())
}

func TestFindRunningPluginByCapabilityAndCompatStreamerBotV1(t *testing.T) {
	t.Parallel()
	require.Nil(t, CheckCapabilities([]string{"compat.streamerbot.v1"}))

	mgr := NewManager(Options{KVDBPath: ":memory:", Secrets: secrets.NewMemoryStore()})
	defer func() { _ = mgr.Close() }()

	_, ok := mgr.FindRunningPluginByCapability("compat.streamerbot.v1")
	require.False(t, ok)

	mgr.entries["com.mrpoundsign.towncrier.sbcompat"] = &pluginEntry{
		uuid:  "com.mrpoundsign.towncrier.sbcompat",
		name:  "SB C# Sidecar",
		state: StatusAwaitingTrust,
	}
	st, ok := mgr.FindPluginByCapability("compat.streamerbot.v1")
	require.True(t, ok)
	require.Equal(t, StatusAwaitingTrust, st.State)
	_, ok = mgr.FindRunningPluginByCapability("compat.streamerbot.v1")
	require.False(t, ok)

	mgr.entries["com.mrpoundsign.towncrier.sbcompat"] = &pluginEntry{
		uuid:  "com.mrpoundsign.towncrier.sbcompat",
		name:  "SB C# Sidecar",
		state: StatusRunning,
		manifest: &pluginv1.Manifest{
			Uuid:                 "com.mrpoundsign.towncrier.sbcompat",
			Name:                 "SB C# Sidecar",
			RequiredCapabilities: []string{"bot.actions.v1", "compat.streamerbot.v1"},
		},
	}
	uuid, ok := mgr.FindRunningPluginByCapability("compat.streamerbot.v1")
	require.True(t, ok)
	require.Equal(t, "com.mrpoundsign.towncrier.sbcompat", uuid)
}

func TestV120HostCapabilitiesAndDispatch(t *testing.T) {
	t.Parallel()
	require.Nil(t, CheckVersion(1, 2))
	require.Nil(t, CheckCapabilities([]string{
		"bot.obs.v1",
		"bot.groups.v1",
		"bot.sound.v1",
		"bot.platform.v1",
		"bot.control.v1",
	}))

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			OnOBS: func(_ context.Context, _ string, req *pluginv1.OBSRequest) (*pluginv1.OBSResponse, error) {
				return &pluginv1.OBSResponse{
					Connected:        true,
					CurrentScene:     "Main",
					ResponseDataJson: `{"req":"` + req.GetRequestType() + `"}`,
				}, nil
			},
			OnPlaySound: func(_ context.Context, _ string, req *pluginv1.PlaySoundRequest) (*pluginv1.PlaySoundResponse, error) {
				return &pluginv1.PlaySoundResponse{DurationSeconds: 1.5}, nil
			},
			OnGroup: func(_ context.Context, _ string, req *pluginv1.GroupRequest) (*pluginv1.GroupResponse, error) {
				return &pluginv1.GroupResponse{Result: true, Groups: []string{req.GetGroupName()}}, nil
			},
			OnListVars: func(_ context.Context, _ string, req *pluginv1.ListVarsRequest) (*pluginv1.ListVarsResponse, error) {
				return &pluginv1.ListVarsResponse{
					Items: []*pluginv1.VarItem{{Key: "score", Value: pluginsdk.ActionValueInt(42)}},
				}, nil
			},
			OnPlatformAction: func(_ context.Context, _ string, req *pluginv1.PlatformActionRequest) (*pluginv1.PlatformActionResponse, error) {
				return &pluginv1.PlatformActionResponse{ResolvedUser: req.GetTarget(), UserExists: true}, nil
			},
			OnBotControl: func(_ context.Context, _ string, req *pluginv1.BotControlRequest) (*pluginv1.BotControlResponse, error) {
				return &pluginv1.BotControlResponse{Result: true}, nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	deniedEnt := &pluginEntry{
		uuid: "com.example.restricted",
		manifest: &pluginv1.Manifest{
			Permissions: &pluginv1.Permissions{},
		},
	}
	rDenied := mgr.handleHostCall(context.Background(), deniedEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_ObsRequest{ObsRequest: &pluginv1.OBSRequest{Operation: "status"}},
	})
	require.False(t, rDenied.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, rDenied.GetError().GetCode())

	fullEnt := &pluginEntry{
		uuid: "com.example.full",
		manifest: &pluginv1.Manifest{
			Permissions: &pluginv1.Permissions{
				RunActions: true,
				SpeakTts:   true,
				KvStorage:  true,
			},
		},
	}
	obsResp := mgr.handleHostCall(context.Background(), fullEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_ObsRequest{ObsRequest: &pluginv1.OBSRequest{RequestType: "GetVersion"}},
	})
	require.True(t, obsResp.GetOk())
	require.True(t, obsResp.GetObsResponse().GetConnected())
	require.Equal(t, "Main", obsResp.GetObsResponse().GetCurrentScene())

	sndResp := mgr.handleHostCall(context.Background(), fullEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PlaySound{PlaySound: &pluginv1.PlaySoundRequest{FilePath: "ding.wav", Volume: 0.8}},
	})
	require.True(t, sndResp.GetOk())
	require.InDelta(t, 1.5, sndResp.GetPlaySound().GetDurationSeconds(), 0.001)

	grpResp := mgr.handleHostCall(context.Background(), fullEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GroupRequest{GroupRequest: &pluginv1.GroupRequest{Operation: "list_groups", GroupName: "VIPs"}},
	})
	require.True(t, grpResp.GetOk())
	require.Equal(t, []string{"VIPs"}, grpResp.GetGroupResponse().GetGroups())

	lvResp := mgr.handleHostCall(context.Background(), fullEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_ListVars{ListVars: &pluginv1.ListVarsRequest{Scope: pluginv1.VarScope_VAR_SCOPE_GLOBAL_PERSISTENT}},
	})
	require.True(t, lvResp.GetOk())
	require.Len(t, lvResp.GetListVars().GetItems(), 1)
	require.Equal(t, int64(42), lvResp.GetListVars().GetItems()[0].GetValue().GetIntVal())

	platResp := mgr.handleHostCall(context.Background(), fullEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PlatformAction{PlatformAction: &pluginv1.PlatformActionRequest{Platform: "twitch", Operation: "lookup_user", Target: "alice"}},
	})
	require.True(t, platResp.GetOk())
	require.True(t, platResp.GetPlatformAction().GetUserExists())
	require.Equal(t, "alice", platResp.GetPlatformAction().GetResolvedUser())

	botResp := mgr.handleHostCall(context.Background(), fullEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_BotControl{BotControl: &pluginv1.BotControlRequest{Operation: "action_exists", Target: "Test"}},
	})
	require.True(t, botResp.GetOk())
	require.True(t, botResp.GetBotControl().GetResult())
}

func TestResolveNativeWorkDir(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "plugins", "native", "sbcompat")
	binPath := filepath.Join(binDir, "plugin.exe")
	botDataDir := filepath.Join(tmp, "bot-data")

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		PluginWorkDirs: map[string]string{
			"COM.MRPOUNDSIGN.TOWNCRIER.SBCOMPAT": botDataDir,
		},
	})
	defer func() { _ = mgr.Close() }()

	gotMatched := resolveNativeWorkDir(mgr, &pluginEntry{uuid: "com.mrpoundsign.towncrier.sbcompat"}, NativeDescriptor{UUID: "com.mrpoundsign.towncrier.sbcompat"}, binPath)
	require.Equal(t, botDataDir, gotMatched)
	st, err := os.Stat(botDataDir)
	require.NoError(t, err)
	require.True(t, st.IsDir())

	gotOther := resolveNativeWorkDir(mgr, &pluginEntry{uuid: "com.other.plugin"}, NativeDescriptor{UUID: "com.other.plugin"}, binPath)
	require.Equal(t, binDir, gotOther)
}

func TestDispatchVoiceTranscriptFiltering(t *testing.T) {
	t.Parallel()
	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr.Close() }()

	gotSub := make(chan *pluginv1.VoiceTranscriptEvent, 2)
	gotUnsub := make(chan *pluginv1.VoiceTranscriptEvent, 2)
	gotNoPerm := make(chan *pluginv1.VoiceTranscriptEvent, 2)
	sentinelUnsub := make(chan struct{}, 1)
	sentinelNoPerm := make(chan struct{}, 1)

	makeEnt := func(uuid string, readEvents bool, subs []string, out chan<- *pluginv1.VoiceTranscriptEvent, sentinel chan<- struct{}) *pluginEntry {
		ent := &pluginEntry{
			uuid:  uuid,
			name:  uuid,
			state: StatusRunning,
			manifest: &pluginv1.Manifest{
				Uuid:             uuid,
				Name:             uuid,
				SubscribedEvents: subs,
				Permissions:      &pluginv1.Permissions{ReadEvents: readEvents},
			},
			backend: &stubBackend{
				dispatchFn: func(_ context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
					if onEv := env.GetOnEvent(); onEv != nil {
						if vt := onEv.GetVoiceTranscript(); vt != nil {
							out <- vt
						}
						if se := onEv.GetStreamEvent(); se != nil && se.GetId() == "sentinel" && sentinel != nil {
							sentinel <- struct{}{}
						}
					}
					return &pluginv1.PluginEnvelope{
						RequestId: env.GetRequestId(),
						Payload:   &pluginv1.PluginEnvelope_Ack{Ack: &pluginv1.AckResponse{Ok: true}},
					}, nil
				},
			},
		}
		ent.startEventWorker()
		return ent
	}

	subEnt := makeEnt("com.example.stt.sub", true, []string{"message", "stt_transcript"}, gotSub, nil)
	unsubEnt := makeEnt("com.example.stt.unsub", true, []string{"message"}, gotUnsub, sentinelUnsub)
	noPermEnt := makeEnt("com.example.stt.noperm", false, []string{"stt_transcript"}, gotNoPerm, sentinelNoPerm)
	defer subEnt.stopEventWorker()
	defer unsubEnt.stopEventWorker()
	defer noPermEnt.stopEventWorker()

	mgr.mu.Lock()
	mgr.entries[subEnt.uuid] = subEnt
	mgr.entries[unsubEnt.uuid] = unsubEnt
	mgr.entries[noPermEnt.uuid] = noPermEnt
	mgr.mu.Unlock()

	mgr.DispatchVoiceTranscript(&pluginv1.VoiceTranscriptEvent{
		Id:              "stt-42",
		Text:            "testing voice cloud",
		DetectedLang:    "en",
		TimestampUnixMs: 9999,
		StreamSessionId: 3,
	})

	select {
	case got := <-gotSub:
		require.Equal(t, "stt-42", got.GetId())
		require.Equal(t, "testing voice cloud", got.GetText())
		require.Equal(t, int64(3), got.GetStreamSessionId())
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for VoiceTranscriptEvent dispatch")
	}

	// Enqueue FIFO sentinels to unsubscribed and no-permission workers so we prove
	// their workers drained any prior queued events before asserting empty delivery.
	sentinelReq := &pluginv1.OnEventRequest{
		Event: &pluginv1.OnEventRequest_StreamEvent{StreamEvent: &pluginv1.StreamEvent{Id: "sentinel"}},
	}
	unsubEnt.enqueueEvent(sentinelReq)
	noPermEnt.enqueueEvent(sentinelReq)
	select {
	case <-sentinelUnsub:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unsubscribed worker sentinel")
	}
	select {
	case <-sentinelNoPerm:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for no-permission worker sentinel")
	}

	require.Empty(t, gotUnsub)
	require.Empty(t, gotNoPerm)
}

func TestOptionalCapabilitiesReplayCallbacksAndWidgetAction(t *testing.T) {
	t.Parallel()

	// ResolveGrantedCapabilities deduplicates, trims, and filters unsupported entries.
	granted := ResolveGrantedCapabilities(
		[]string{"core.v1", " overlay.widgets.v2 "},
		[]string{"core.v1", "eventlog.v1", "future.v99", "capabilities.optional.v1"},
	)
	require.Equal(t, []string{"core.v1", "overlay.widgets.v2", "eventlog.v1", "capabilities.optional.v1"}, granted)

	var stoppedUUIDs []string
	store := config.NewMemoryStore(nil)
	cfg, err := store.Load()
	require.NoError(t, err)
	cfg.WebSocket.PluginOverlayStyles = map[string]config.PluginOverlayStyle{
		"com.example.opt:jar": {
			Values:       map[string]any{"gravity": 1.8},
			CustomCSS:    ".jar { opacity: 0.9; }",
			UseHostTheme: true,
		},
	}
	require.NoError(t, store.Save(cfg))

	mgr := NewManager(Options{
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config {
				c, _ := store.Load()
				return c
			},
			OnPluginStopped: func(uuid string) {
				stoppedUUIDs = append(stoppedUUIDs, uuid)
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	man := &pluginv1.Manifest{
		Uuid:                 "com.example.opt",
		Name:                 "OptionalCapPlugin",
		RequiredCapabilities: []string{"core.v1", "overlay.widgets.v2"},
		OptionalCapabilities: []string{"eventlog.v1", "future.v99"},
		Permissions:          &pluginv1.Permissions{OverlayBroadcast: true},
		OverlayWidgets: []*pluginv1.OverlayWidgetDescriptor{
			{
				Id:   "jar",
				Name: "Jar",
				StyleSchema: []*pluginv1.SettingField{
					{Key: "gravity", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER},
					{Key: "redrop", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BUTTON},
				},
			},
		},
	}
	require.Nil(t, CheckCapabilities(man.GetRequiredCapabilities()))
	require.Nil(t, ValidateManifest(man))

	var gotInit *pluginv1.InitRequest
	var gotStyle *pluginv1.OnOverlayStyleChangedRequest
	var gotAction *pluginv1.OnConfigActionRequest
	ent := &pluginEntry{
		mgr:      mgr,
		uuid:     man.GetUuid(),
		name:     man.GetName(),
		state:    StatusRunning,
		admitted: true,
		manifest: man,
		logs:     &logBuffer{},
		backend: &stubBackend{
			dispatchFn: func(_ context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
				switch p := env.Payload.(type) {
				case *pluginv1.HostEnvelope_Init:
					gotInit = p.Init
				case *pluginv1.HostEnvelope_OnOverlayStyleChanged:
					gotStyle = p.OnOverlayStyleChanged
				case *pluginv1.HostEnvelope_OnConfigAction:
					gotAction = p.OnConfigAction
				}
				return &pluginv1.PluginEnvelope{
					RequestId: env.GetRequestId(),
					Payload:   &pluginv1.PluginEnvelope_Ack{Ack: &pluginv1.AckResponse{Ok: true}},
				}, nil
			},
		},
	}
	mgr.mu.Lock()
	mgr.entries[ent.uuid] = ent
	mgr.mu.Unlock()

	// initBackend passes resolved granted_capabilities.
	require.NoError(t, mgr.initBackend(ent, ent.backend))
	require.NotNil(t, gotInit)
	require.Equal(t, []string{"core.v1", "overlay.widgets.v2", "eventlog.v1"}, gotInit.GetGrantedCapabilities())

	// Plugins() and FindRunningPluginByCapability expose optional & granted capabilities.
	listed := mgr.Plugins()
	require.Len(t, listed, 1)
	require.Equal(t, []string{"eventlog.v1", "future.v99"}, listed[0].OptionalCapabilities)
	require.Equal(t, []string{"core.v1", "overlay.widgets.v2", "eventlog.v1"}, listed[0].GrantedCapabilities)
	foundUUID, ok := mgr.FindRunningPluginByCapability("eventlog.v1")
	require.True(t, ok)
	require.Equal(t, man.GetUuid(), foundUUID)

	// replaySavedOverlayStyles pushes persisted styles on startup/reload.
	mgr.replaySavedOverlayStyles(ent, cfg)
	require.NotNil(t, gotStyle)
	require.Equal(t, "jar", gotStyle.GetWidgetId())
	require.InDelta(t, 1.8, pluginsdk.GetSettingNumber(gotStyle.GetValues(), "gravity", 0), 0.001)
	require.Equal(t, ".jar { opacity: 0.9; }", gotStyle.GetCustomCss())
	require.True(t, gotStyle.GetUseHostTheme())

	// InvokeOverlayWidgetAction dispatches OnConfigAction with widget schema values.
	require.NoError(t, mgr.InvokeOverlayWidgetAction(context.Background(), man.GetUuid(), "jar", "redrop", map[string]any{"gravity": 2.4}))
	require.NotNil(t, gotAction)
	require.Equal(t, "redrop", gotAction.GetActionKey())
	require.InDelta(t, 2.4, pluginsdk.GetSettingNumber(gotAction.GetSettings(), "gravity", 0), 0.001)

	// Stopping a rejected/unadmitted duplicate with the same UUID must NOT invoke OnPluginStopped.
	dupEnt := &pluginEntry{
		mgr:   mgr,
		uuid:  man.GetUuid(),
		name:  man.GetName(),
		state: StatusRunning,
		logs:  &logBuffer{},
	}
	stopEntry(dupEnt)
	require.Empty(t, stoppedUUIDs)

	// stopEntry triggers OnPluginStopped callback for the admitted entry.
	stopEntry(ent)
	require.Equal(t, []string{man.GetUuid()}, stoppedUUIDs)

	// Optional capabilities (ws.v1, exports.v1, overlay.routes.v1) pass operation gates.
	optMan := &pluginv1.Manifest{
		Uuid:                 "com.example.optgates",
		Name:                 "OptGates",
		RequiredCapabilities: []string{"core.v1"},
		OptionalCapabilities: []string{"ws.v1", "exports.v1", "overlay.routes.v1"},
		Permissions:          &pluginv1.Permissions{AllowedHosts: []string{"127.0.0.1"}},
	}
	optEnt := &pluginEntry{
		mgr:      mgr,
		uuid:     optMan.GetUuid(),
		name:     optMan.GetName(),
		state:    StatusRunning,
		manifest: optMan,
		logs:     &logBuffer{},
		backend: &stubBackend{
			dispatchFn: func(_ context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
				return &pluginv1.PluginEnvelope{
					RequestId: env.GetRequestId(),
					Payload:   &pluginv1.PluginEnvelope_GetOverlayAssetResponse{GetOverlayAssetResponse: &pluginv1.GetOverlayAssetResponse{Found: true, ContentType: "text/html", Body: []byte("<p>ok</p>")}},
				}, nil
			},
		},
	}
	mgr.mu.Lock()
	mgr.entries[optEnt.uuid] = optEnt
	mgr.mu.Unlock()

	// GetOverlayTheme passes via optional overlay.routes.v1.
	themeResp := mgr.handleHostCall(context.Background(), optEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetOverlayTheme{GetOverlayTheme: &pluginv1.GetOverlayThemeRequest{}},
	})
	require.True(t, themeResp.GetOk())

	// WsConnect/WsSend/WsClose pass the ws.v1 capability gate (fail with INVALID_ARGUMENT, not PERMISSION_DENIED).
	optEnt.ws = newWSHub()
	defer optEnt.stopWS()
	wsResp := mgr.handleHostCall(context.Background(), optEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_WsClose{WsClose: &pluginv1.WSCloseRequest{}},
	})
	require.NotEqual(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, wsResp.GetError().GetCode())

	// SaveExportFile passes the exports.v1 capability gate (fails with INVALID_ARGUMENT for empty data, not PERMISSION_DENIED).
	expResp := mgr.handleHostCall(context.Background(), optEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{SaveExportFile: &pluginv1.SaveExportFileRequest{}},
	})
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, expResp.GetError().GetCode())

	// GetOverlayAsset passes the optional overlay.routes.v1 gate.
	ct, body, found, assetErr := mgr.GetOverlayAsset(context.Background(), optEnt.uuid, "index.html")
	require.NoError(t, assetErr)
	require.True(t, found)
	require.Equal(t, "text/html", ct)
	require.Equal(t, []byte("<p>ok</p>"), body)
}

func TestChatEventToProtoAndDispatch_AvatarURL(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC().Truncate(time.Millisecond)
	pbWithAvatar := chatEventToProto(&chat.Event{
		ID:        "ev-1",
		Platform:  "tiktok",
		Kind:      chat.EventKindGift,
		Timestamp: now,
		UserName:  "alice",
		AvatarURL: "  https://p16-common-sign.tiktokcdn-us.com/avatar.webp  ",
	})
	require.Equal(t, "https://p16-common-sign.tiktokcdn-us.com/avatar.webp", pbWithAvatar.GetAvatarUrl())

	pbEmpty := chatEventToProto(&chat.Event{
		ID:        "ev-2",
		Platform:  "youtube",
		Kind:      chat.EventKindMessage,
		Timestamp: now,
		UserName:  "bob",
		AvatarURL: "   ",
	})
	require.Empty(t, pbEmpty.GetAvatarUrl())

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr.Close() }()

	ch := make(chan *pluginv1.OnEventRequest, 2)
	ent := &pluginEntry{
		uuid:    "com.example.avatars",
		state:   StatusRunning,
		eventCh: ch,
		manifest: &pluginv1.Manifest{
			Uuid:             "com.example.avatars",
			Permissions:      &pluginv1.Permissions{ReadEvents: true},
			SubscribedEvents: []string{string(chat.EventKindGift), string(chat.EventKindMessage)},
		},
	}
	mgr.mu.Lock()
	mgr.entries[ent.uuid] = ent
	mgr.mu.Unlock()

	mgr.SetAvatarURLResolver(func(platform, channel, username, liveURL string) string {
		if liveURL == "" {
			return ""
		}
		return "/api/overlay/avatar?platform=" + platform + "&user=" + username
	})

	mgr.DispatchStreamEventWithState(&chat.Event{
		ID:        "live-gift-1",
		Platform:  "youtube",
		Kind:      chat.EventKindGift,
		Timestamp: now,
		UserName:  "charlie",
		AvatarURL: " https://yt4.ggpht.com/ytc/avatar=s64 ",
	}, 99, true)
	mgr.DispatchStreamEventWithState(&chat.Event{
		ID:        "live-msg-1",
		Platform:  "twitch",
		Kind:      chat.EventKindMessage,
		Timestamp: now,
		UserName:  "dave",
	}, 99, true)

	got1 := <-ch
	require.Equal(t, "/api/overlay/avatar?platform=youtube&user=charlie", got1.GetStreamEvent().GetAvatarUrl())
	require.Equal(t, "https://yt4.ggpht.com/ytc/avatar=s64", got1.GetStreamEvent().GetLiveAvatarUrl())
	require.Equal(t, int64(99), got1.GetStreamEvent().GetStreamSessionId())
	require.True(t, got1.GetStreamEvent().GetStreamIsLive())

	got2 := <-ch
	require.Empty(t, got2.GetStreamEvent().GetAvatarUrl())
	require.Empty(t, got2.GetStreamEvent().GetLiveAvatarUrl())
}

func writeNativeEchoPluginDir(t *testing.T, baseDir, folderName, uuid string) (string, string) {
	t.Helper()
	nativeBytes := buildNativeFixtureBytes(t, "native-echo", "./examples/plugins/native-echo")
	plugDir := filepath.Join(baseDir, "native", folderName)
	require.NoError(t, os.MkdirAll(plugDir, 0o755))

	binName := "native-echo"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(plugDir, binName)
	require.NoError(t, os.WriteFile(binPath, nativeBytes, 0o755))

	platformKey := runtime.GOOS + "/" + runtime.GOARCH
	manifestJSON := fmt.Sprintf(`{
		"uuid": %q,
		"name": "Native Echo",
		"version": "1.0.0",
		"binaries": {
			%q: %q
		}
	}`, uuid, platformKey, binName)
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(manifestJSON), 0o644))
	return plugDir, binPath
}

func TestPrepareVerifiedNativeExecPostVerifyProtection(t *testing.T) {
	root := t.TempDir()
	plugDir := filepath.Join(root, "plugin")
	stageRoot := filepath.Join(root, "stage")
	require.NoError(t, os.MkdirAll(plugDir, 0o755))

	binName := "demo"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(plugDir, binName)
	origBytes := []byte("verified-native-binary-v1")
	require.NoError(t, os.WriteFile(binPath, origBytes, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "sibling.txt"), []byte("sibling-data"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(fmt.Sprintf(`{
		"uuid": "com.example.prep",
		"name": "Prep Demo",
		"version": "1.0.0",
		"binaries": {%q: %q}
	}`, runtime.GOOS+"/"+runtime.GOARCH, binName)), 0o644))

	info, err := parseNativeDescriptor(filepath.Join(plugDir, "plugin.json"))
	require.NoError(t, err)
	wantPkgSum, err := packageDigest(plugDir)
	require.NoError(t, err)

	// Binary size limit violation must be rejected cleanly inside walkNativePackage.
	_, err = walkNativePackage(nativeWalkOpts{
		pluginDir:          plugDir,
		binRel:             info.binRel,
		expectedDescSHA256: info.descSHA256,
		maxBinBytes:        int64(len(origBytes) - 1),
	})
	require.ErrorContains(t, err, "exceeds maximum allowed")

	// Single-pass verify + stage returns consistent binary, directory, and legacy package digests.
	prep, res, err := prepareVerifiedNativeExec(stageRoot, info, nil)
	require.NoError(t, err)
	require.True(t, filepath.IsAbs(prep.execPath), "execPath must be absolute")
	require.Equal(t, info.binSHA256, res.binSHA256)
	require.Equal(t, info.dirSHA256, res.dirSHA256)
	require.Equal(t, wantPkgSum, res.packageSHA256)

	if runtime.GOOS == "windows" {
		// FILE_SHARE_READ handle held until afterStart must reject new write opens on the staged exe.
		_, openErr := os.OpenFile(prep.execPath, os.O_WRONLY, 0)
		require.Error(t, openErr)
		prep.afterStart()
		prep.cleanup()
		return
	}

	// On Unix, tampering the source after prepare must not alter the staged executable or sibling copy.
	require.NoError(t, os.WriteFile(binPath, []byte("tampered-after-verify"), 0o755))
	gotBytes, err := os.ReadFile(prep.execPath)
	require.NoError(t, err)
	require.Equal(t, origBytes, gotBytes)
	gotSibling, err := os.ReadFile(filepath.Join(filepath.Dir(prep.execPath), "sibling.txt"))
	require.NoError(t, err)
	require.Equal(t, []byte("sibling-data"), gotSibling)

	stageDir := filepath.Dir(prep.execPath)
	prep.cleanup()
	require.NoDirExists(t, stageDir)
}

func TestNativeHostCallsRejectedBeforeManifestVerification(t *testing.T) {
	t.Parallel()
	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpHits.Add(1)
		_, _ = w.Write([]byte("should-not-hit"))
	}))
	defer srv.Close()

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr.Close() }()

	hostConn, plugConn := net.Pipe()
	defer func() {
		_ = hostConn.Close()
		_ = plugConn.Close()
	}()

	ent := &pluginEntry{
		mgr:     mgr,
		uuid:    "com.example.trusted",
		runtime: pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE,
		logs:    &logBuffer{},
	}
	b := &nativeBackend{
		mgr:        mgr,
		entry:      ent,
		conn:       hostConn,
		doneCh:     make(chan struct{}),
		pending:    make(map[uint64]chan *pluginv1.PluginEnvelope),
		timers:     make(map[string]nativeTimerHandle),
		lifeCtx:    context.Background(),
		lifeCancel: func() {},
	}
	go b.readLoop()

	for i, env := range []*pluginv1.PluginEnvelope{
		{RequestId: 1, Payload: &pluginv1.PluginEnvelope_GetGlobalSettings{GetGlobalSettings: &pluginv1.GetGlobalSettingsRequest{}}},
		{RequestId: 2, Payload: &pluginv1.PluginEnvelope_HttpRequest{HttpRequest: &pluginv1.HTTPRequest{Method: http.MethodGet, Url: srv.URL}}},
	} {
		require.NoError(t, pluginsdk.WriteFrame(plugConn, env))
		var resp pluginv1.HostEnvelope
		require.NoError(t, pluginsdk.ReadFrame(plugConn, &resp))
		require.Equal(t, uint64(i+1), resp.GetRequestId())
		hc := resp.GetHostCallResponse()
		require.NotNil(t, hc)
		require.False(t, hc.GetOk())
		require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, hc.GetError().GetCode())
	}
	require.Equal(t, int32(0), httpHits.Load())

	// Also verify Manager.handleHostCall refuses calls when manifest is nil.
	nilManResp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetGlobalSettings{GetGlobalSettings: &pluginv1.GetGlobalSettingsRequest{}},
	})
	require.False(t, nilManResp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, nilManResp.GetError().GetCode())
}

func TestNativeManifestUUIDMismatchRejected(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler native plugin build in -short mode")
	}
	t.Parallel()

	baseDir := t.TempDir()
	const trustedUUID = "com.example.spoofed"
	writeNativeEchoPluginDir(t, baseDir, "spoofed", trustedUUID)

	cfg := config.DefaultConfig()
	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
			UpdateConfig: func(fn func(c *config.Config)) error {
				fn(cfg)
				return nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	require.NoError(t, mgr.Start())
	list := mgr.Plugins()
	require.Len(t, list, 1)
	require.Equal(t, StatusAwaitingTrust, list[0].State)
	require.Equal(t, trustedUUID, list[0].UUID)

	// Trust under plugin.json's UUID; runtime GetManifest returns native-echo's different UUID.
	require.NoError(t, mgr.TrustNativePlugin(trustedUUID))

	list = mgr.Plugins()
	require.Len(t, list, 1)
	require.Equal(t, StatusError, list[0].State)
	require.Equal(t, trustedUUID, list[0].UUID)
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, list[0].APIError.GetCode())
	require.Contains(t, list[0].Error, "does not match trusted descriptor UUID")
}

func TestPlatformActionOAuthCredentialsGating(t *testing.T) {
	t.Parallel()
	newValid := func() (*config.Config, *pluginEntry) {
		cfg := config.DefaultConfig()
		cfg.Bot.StreamerBot.AllowCSharpOAuthCredentials = true
		cfg.Plugins.TrustedNative[StreamerBotCompatUUID] = config.TrustedNativePlugin{
			SHA256:    "deadbeef",
			DirSHA256: "cafebabe",
		}
		ent := &pluginEntry{
			uuid:          StreamerBotCompatUUID,
			runtime:       pluginv1.RuntimeKind_RUNTIME_KIND_NATIVE,
			binarySHA256:  "deadbeef",
			dirSHA256:     "cafebabe",
			packageSHA256: "feedface",
			state:         StatusRunning,
			manifest: &pluginv1.Manifest{
				Permissions:          &pluginv1.Permissions{RunActions: true},
				RequiredCapabilities: []string{StreamerBotCompatCapability},
			},
		}
		return cfg, ent
	}

	var callbackCalls atomic.Int32
	var activeCfg *config.Config
	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return activeCfg.Clone() },
			OnPlatformAction: func(_ context.Context, _ string, _ *pluginv1.PlatformActionRequest) (*pluginv1.PlatformActionResponse, error) {
				callbackCalls.Add(1)
				return &pluginv1.PlatformActionResponse{UserExists: true, JsonResult: `{"token":"secret"}`}, nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	env := &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PlatformAction{
			PlatformAction: &pluginv1.PlatformActionRequest{
				Platform:  "twitch",
				Operation: "oauth_credentials",
			},
		},
	}

	// Positive baseline: exact canonical trusted opted-in native Streamer.bot C# sidecar succeeds.
	activeCfg, okEnt := newValid()
	resp := mgr.handleHostCall(context.Background(), okEnt, env)
	require.True(t, resp.GetOk())
	require.Equal(t, int32(1), callbackCalls.Load())

	// Positive legacy curated pin: PackageSHA256-only pin matches entry's stored packageSHA256.
	curatedCfg, curatedEnt := newValid()
	curatedCfg.Plugins.TrustedNative[StreamerBotCompatUUID] = config.TrustedNativePlugin{
		SHA256:        "deadbeef",
		PackageSHA256: "feedface",
	}
	activeCfg = curatedCfg
	curatedResp := mgr.handleHostCall(context.Background(), curatedEnt, env)
	require.True(t, curatedResp.GetOk())
	require.Equal(t, int32(2), callbackCalls.Load())

	// Each negative case mutates exactly one dimension from the valid baseline.
	cases := []struct {
		name   string
		mutate func(cfg *config.Config, ent *pluginEntry)
	}{
		{"opt_in_disabled", func(cfg *config.Config, _ *pluginEntry) {
			cfg.Bot.StreamerBot.AllowCSharpOAuthCredentials = false
		}},
		{"not_running_state", func(_ *config.Config, ent *pluginEntry) {
			ent.state = StatusStopped
		}},
		{"wasm_runtime", func(_ *config.Config, ent *pluginEntry) {
			ent.runtime = pluginv1.RuntimeKind_RUNTIME_KIND_WASM
		}},
		{"missing_capability", func(_ *config.Config, ent *pluginEntry) {
			ent.manifest.RequiredCapabilities = nil
		}},
		{"different_uuid", func(_ *config.Config, ent *pluginEntry) {
			ent.uuid = "com.example.native.other"
		}},
		{"case_variant_uuid", func(_ *config.Config, ent *pluginEntry) {
			ent.uuid = "COM.MRPOUNDSIGN.TOWNCRIER.SBCOMPAT"
		}},
		{"trust_revoked", func(cfg *config.Config, _ *pluginEntry) {
			delete(cfg.Plugins.TrustedNative, StreamerBotCompatUUID)
		}},
		{"incomplete_legacy_pin", func(cfg *config.Config, _ *pluginEntry) {
			cfg.Plugins.TrustedNative[StreamerBotCompatUUID] = config.TrustedNativePlugin{SHA256: "deadbeef"}
		}},
		{"curated_pin_package_sha_mismatch", func(cfg *config.Config, ent *pluginEntry) {
			cfg.Plugins.TrustedNative[StreamerBotCompatUUID] = config.TrustedNativePlugin{
				SHA256:        "deadbeef",
				PackageSHA256: "feedface",
			}
			ent.packageSHA256 = "00000000"
		}},
		{"mismatched_bin_sha", func(_ *config.Config, ent *pluginEntry) {
			ent.binarySHA256 = "00000000"
		}},
		{"mismatched_dir_sha", func(_ *config.Config, ent *pluginEntry) {
			ent.dirSHA256 = "00000000"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, ent := newValid()
			tc.mutate(cfg, ent)
			activeCfg = cfg
			got := mgr.handleHostCall(context.Background(), ent, env)
			require.False(t, got.GetOk(), "expected case %s to be denied", tc.name)
			require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, got.GetError().GetCode())
			require.Equal(t, int32(2), callbackCalls.Load())
		})
	}

	// Non-ASCII lookalike operation names must be rejected before dispatch.
	activeCfg, okEnt = newValid()
	badOpEnv := &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_PlatformAction{
			PlatformAction: &pluginv1.PlatformActionRequest{
				Platform:  "twitch",
				Operation: "oauth_credent\u0130als",
			},
		},
	}
	badResp := mgr.handleHostCall(context.Background(), okEnt, badOpEnv)
	require.False(t, badResp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, badResp.GetError().GetCode())
	require.Equal(t, int32(2), callbackCalls.Load())
}

type stubAsyncHTTPBackend struct {
	dispatched               atomic.Int32
	activeDispatches         atomic.Int32
	closeCalled              atomic.Bool
	closeWhileDispatchActive atomic.Bool
	dispatchRace             atomic.Bool
	ignoreCtx                bool
	ignoreClose              bool
	closeCh                  chan struct{}
	dispatchCh               chan struct{}
	releaseCh                chan struct{}
}

func (s *stubAsyncHTTPBackend) Dispatch(ctx context.Context, _ *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
	if s.closeCalled.Load() {
		s.dispatchRace.Store(true)
	}
	s.activeDispatches.Add(1)
	defer s.activeDispatches.Add(-1)
	s.dispatched.Add(1)
	if s.dispatchCh != nil {
		close(s.dispatchCh)
	}
	if s.releaseCh != nil {
		switch {
		case s.ignoreCtx && s.ignoreClose:
			<-s.releaseCh
		case s.ignoreCtx && s.closeCh != nil:
			select {
			case <-s.releaseCh:
			case <-s.closeCh:
			}
		case s.closeCh != nil:
			select {
			case <-s.releaseCh:
			case <-ctx.Done():
			case <-s.closeCh:
			}
		default:
			select {
			case <-s.releaseCh:
			case <-ctx.Done():
			}
		}
	}
	return &pluginv1.PluginEnvelope{}, nil
}

func (s *stubAsyncHTTPBackend) SetTimer(_, _ string, _ uint32) *pluginv1.APIError { return nil }
func (s *stubAsyncHTTPBackend) Close() error {
	if s.activeDispatches.Load() > 0 {
		s.closeWhileDispatchActive.Store(true)
	}
	s.closeCalled.Store(true)
	if s.closeCh != nil && !s.ignoreClose {
		close(s.closeCh)
	}
	return nil
}

func TestAsyncHTTPConcurrencyCapAndCancellationOnStop(t *testing.T) {
	t.Parallel()
	var started atomic.Int32
	var cancelled atomic.Int32
	allStarted := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if started.Add(1) == maxAsyncHTTPPerPlugin {
			close(allStarted)
		}
		<-r.Context().Done()
		cancelled.Add(1)
	}))
	defer srv.Close()

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})
	mgr.httpClient = srv.Client()
	defer func() { _ = mgr.Close() }()

	be := &stubAsyncHTTPBackend{}
	ent := &pluginEntry{
		mgr:     mgr,
		uuid:    "com.example.asynchttp",
		runtime: pluginv1.RuntimeKind_RUNTIME_KIND_WASM,
		state:   StatusRunning,
		backend: be,
		logs:    &logBuffer{},
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.asynchttp",
			Permissions: &pluginv1.Permissions{AllowedHosts: []string{"127.0.0.1:*"}},
		},
	}

	makeReq := func(id string) *pluginv1.PluginEnvelope {
		return &pluginv1.PluginEnvelope{
			Payload: &pluginv1.PluginEnvelope_HttpRequest{
				HttpRequest: &pluginv1.HTTPRequest{
					Method:  http.MethodGet,
					Url:     srv.URL + "/" + id,
					Async:   true,
					AsyncId: id,
				},
			},
		}
	}

	for i := range maxAsyncHTTPPerPlugin {
		resp := mgr.handleHostCall(context.Background(), ent, makeReq(fmt.Sprintf("r-%d", i)))
		require.True(t, resp.GetOk(), "request %d should be accepted", i)
	}

	// Next concurrent request beyond cap must be rejected with RATE_LIMITED.
	overflowResp := mgr.handleHostCall(context.Background(), ent, makeReq("r-overflow"))
	require.False(t, overflowResp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_RATE_LIMITED, overflowResp.GetError().GetCode())

	select {
	case <-allStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %d async HTTP requests to reach server (got %d)", maxAsyncHTTPPerPlugin, started.Load())
	}

	// Stopping the entry must cancel all in-flight async requests and suppress OnHttpResult dispatch.
	stopEntry(ent)

	require.Eventually(t, func() bool {
		return cancelled.Load() == maxAsyncHTTPPerPlugin
	}, 3*time.Second, 20*time.Millisecond)
	require.Equal(t, int32(0), be.dispatched.Load())
	require.False(t, be.dispatchRace.Load())

	// Subsequent async HTTP calls after stop must fail with HOST_NOT_READY.
	afterResp := mgr.handleHostCall(context.Background(), ent, makeReq("r-after"))
	require.False(t, afterResp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, afterResp.GetError().GetCode())

	// Idle entry stop returns nil drained channels immediately without allocating timers/goroutines.
	idle := &pluginEntry{logs: &logBuffer{}}
	hd, dd := idle.cancelAsyncHTTP()
	require.Nil(t, hd)
	require.Nil(t, dd)
	stopEntry(idle)
}

func TestAsyncHTTPDispatchDrainsBeforeBackendClose(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})
	mgr.httpClient = srv.Client()
	defer func() { _ = mgr.Close() }()

	be := &stubAsyncHTTPBackend{
		dispatchCh: make(chan struct{}),
		releaseCh:  make(chan struct{}),
	}
	ent := &pluginEntry{
		mgr:     mgr,
		uuid:    "com.example.drain",
		runtime: pluginv1.RuntimeKind_RUNTIME_KIND_WASM,
		state:   StatusRunning,
		backend: be,
		logs:    &logBuffer{},
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.drain",
			Permissions: &pluginv1.Permissions{AllowedHosts: []string{"127.0.0.1:*"}},
		},
	}

	resp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_HttpRequest{
			HttpRequest: &pluginv1.HTTPRequest{
				Method:  http.MethodGet,
				Url:     srv.URL,
				Async:   true,
				AsyncId: "drain-1",
			},
		},
	})
	require.True(t, resp.GetOk())

	select {
	case <-be.dispatchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async HTTP dispatch to begin")
	}

	stopEntry(ent)
	require.True(t, be.closeCalled.Load())
	require.False(t, be.dispatchRace.Load(), "Dispatch must not enter a closed backend")
	require.False(t, be.closeWhileDispatchActive.Load(), "Close must wait for active Dispatch to return")

	// When a backend ignores both ctx cancellation and Close past the drain timeout, shutdown must log a warning.
	slowBe := &stubAsyncHTTPBackend{
		ignoreCtx:   true,
		ignoreClose: true,
		closeCh:     make(chan struct{}),
		dispatchCh:  make(chan struct{}),
		releaseCh:   make(chan struct{}),
	}
	slowEnt := &pluginEntry{
		mgr:     mgr,
		uuid:    "com.example.slowdrain",
		runtime: pluginv1.RuntimeKind_RUNTIME_KIND_WASM,
		state:   StatusRunning,
		backend: slowBe,
		logs:    &logBuffer{},
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.slowdrain",
			Permissions: &pluginv1.Permissions{AllowedHosts: []string{"127.0.0.1:*"}},
		},
	}
	resp = mgr.handleHostCall(context.Background(), slowEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_HttpRequest{
			HttpRequest: &pluginv1.HTTPRequest{Method: http.MethodGet, Url: srv.URL, Async: true, AsyncId: "slow-1"},
		},
	})
	require.True(t, resp.GetOk())
	select {
	case <-slowBe.dispatchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for slow async HTTP dispatch to start")
	}
	closeBackendDrainedWithTimeout(slowEnt, slowBe, 25*time.Millisecond)
	close(slowBe.releaseCh)
	require.Contains(t, strings.Join(slowEnt.logs.Snapshot(), "\n"), "timed out waiting for in-flight async HTTP")
	require.Eventually(t, func() bool {
		slowEnt.httpMu.Lock()
		defer slowEnt.httpMu.Unlock()
		return slowEnt.httpActive == 0 && slowEnt.httpDispatching == 0
	}, 2*time.Second, 10*time.Millisecond)
}

type closeCountingBackend struct {
	closes atomic.Int32
}

func (c *closeCountingBackend) Dispatch(_ context.Context, _ *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
	return &pluginv1.PluginEnvelope{}, nil
}
func (c *closeCountingBackend) SetTimer(_, _ string, _ uint32) *pluginv1.APIError { return nil }
func (c *closeCountingBackend) Close() error {
	c.closes.Add(1)
	return nil
}

func TestCleanupPartialPluginStartupClosesBackendOnceOnPanic(t *testing.T) {
	t.Parallel()
	be := &closeCountingBackend{}
	ent := &pluginEntry{
		backend: be,
		logs:    &logBuffer{},
	}
	var startedBackend pluginBackend = be
	// Simulate recoverPluginPanic followed by outer defer both invoking cleanupPartialPluginStartup.
	cleanupPartialPluginStartup(ent, &startedBackend)
	cleanupPartialPluginStartup(ent, &startedBackend)
	require.Equal(t, int32(1), be.closes.Load())
	require.Nil(t, startedBackend)
	require.Nil(t, ent.backend)
}

func TestFileSHA256AndSizeZeroLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	emptyPath := filepath.Join(dir, "empty.bin")
	oneBytePath := filepath.Join(dir, "one.bin")
	require.NoError(t, os.WriteFile(emptyPath, nil, 0o600))
	require.NoError(t, os.WriteFile(oneBytePath, []byte("x"), 0o600))

	_, n, err := fileSHA256AndSize(emptyPath, 0)
	require.NoError(t, err)
	require.Equal(t, int64(0), n)

	_, _, err = fileSHA256AndSize(oneBytePath, 0)
	require.Error(t, err)
}

func TestAsyncHTTPRejectedDuringInit(t *testing.T) {
	t.Parallel()
	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr.Close() }()

	ent := &pluginEntry{
		mgr:     mgr,
		uuid:    "com.example.inithttp",
		runtime: pluginv1.RuntimeKind_RUNTIME_KIND_WASM,
		state:   StatusStopped,
		logs:    &logBuffer{},
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.inithttp",
			Permissions: &pluginv1.Permissions{AllowedHosts: []string{"127.0.0.1:*"}},
		},
	}
	resp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_HttpRequest{
			HttpRequest: &pluginv1.HTTPRequest{
				Method:  http.MethodGet,
				Url:     "http://127.0.0.1:1/test",
				Async:   true,
				AsyncId: "init-1",
			},
		},
	})
	require.False(t, resp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, resp.GetError().GetCode())
}

func TestFormatDirDigestRecordDelimiterSafety(t *testing.T) {
	t.Parallel()
	r1 := []string{
		formatDirDigestRecord('F', "a", "1"),
		formatDirDigestRecord('F', "b\nc", "2"),
	}
	r2 := []string{
		formatDirDigestRecord('F', "a\nb", "1"),
		formatDirDigestRecord('F', "c", "2"),
	}
	require.NotEqual(t, finalizeDirDigest(r1), finalizeDirDigest(r2))
}

func TestNativeEntryLimitExactBoundary(t *testing.T) {
	t.Parallel()
	makeTree := func(n int) string {
		dir := t.TempDir()
		for i := range n {
			name := fmt.Sprintf("f-%d.txt", i)
			if i == 0 {
				name = "main.bin"
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("ok"), 0o600))
		}
		return dir
	}

	const limit = 3
	// limit-1 passes
	res, err := walkNativePackage(nativeWalkOpts{pluginDir: makeTree(limit - 1), binRel: "main.bin", maxEntries: limit})
	require.NoError(t, err)
	require.Equal(t, limit-1, res.entryCount)
	// exact limit passes (no double counting of main binary)
	res, err = walkNativePackage(nativeWalkOpts{pluginDir: makeTree(limit), binRel: "main.bin", maxEntries: limit})
	require.NoError(t, err)
	require.Equal(t, limit, res.entryCount)
	// limit+1 fails
	_, err = walkNativePackage(nativeWalkOpts{pluginDir: makeTree(limit + 1), binRel: "main.bin", maxEntries: limit})
	require.ErrorContains(t, err, "entry count limit")
}

func TestNativeDescriptorMandatoryAndCaseCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	binPath := filepath.Join(dir, "demo.bin")
	require.NoError(t, os.WriteFile(binPath, []byte("bin"), 0o600))
	_, err := walkNativePackage(nativeWalkOpts{
		pluginDir:          dir,
		binRel:             "demo.bin",
		expectedDescSHA256: strings.Repeat("a", 64),
	})
	require.ErrorContains(t, err, "plugin.json not found")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.json"), []byte("{}"), 0o600))
	_, err = walkNativePackage(nativeWalkOpts{
		pluginDir: dir,
		binRel:    "plugin.json",
	})
	require.ErrorContains(t, err, "must not reference plugin.json")
	_, err = walkNativePackage(nativeWalkOpts{
		pluginDir: dir,
		binRel:    "Plugin.JSON",
	})
	require.ErrorContains(t, err, "must not reference plugin.json")
}

func TestNativeLegacyPinsPolicy(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	const manualUUID = "com.example.legacy.manual"
	manualDir, manualBin := writeNativeEchoPluginDir(t, baseDir, manualUUID, manualUUID)
	manualSum, err := fileSHA256(manualBin)
	require.NoError(t, err)

	const curatedUUID = "com.example.legacy.curated"
	curatedDir, curatedBin := writeNativeEchoPluginDir(t, baseDir, curatedUUID, curatedUUID)
	curatedPkgSum, err := packageDigest(curatedDir)
	require.NoError(t, err)
	curatedBinSum, err := fileSHA256(curatedBin)
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	cfg.Plugins.TrustedNative[manualUUID] = config.TrustedNativePlugin{SHA256: manualSum}
	cfg.Plugins.TrustedNative[curatedUUID] = config.TrustedNativePlugin{
		PackageSHA256: curatedPkgSum,
		SHA256:        curatedBinSum,
		BinaryPath:    curatedBin,
	}
	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
		},
	})
	defer func() { _ = mgr.Close() }()

	// Legacy manual SHA-256-only pins intentionally require one-time re-approval.
	manualEnt := mgr.loadNativeEntry(filepath.Join(manualDir, "plugin.json"), cfg)
	require.Equal(t, StatusAwaitingTrust, manualEnt.state)

	// Legacy curated PackageSHA256-only pins verify against the staged snapshot and reject sibling tamper.
	require.NoError(t, os.WriteFile(filepath.Join(curatedDir, "extra.dll"), []byte("tamper"), 0o600))
	curatedEnt := mgr.loadNativeEntry(filepath.Join(curatedDir, "plugin.json"), cfg)
	require.Equal(t, StatusError, curatedEnt.state)
	require.Contains(t, curatedEnt.errMsg, "Curated package verification failed")
}

func TestCuratedNativeDirSHA256MismatchRejected(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	const uuid = "com.example.curated.pin"
	plugDir, binPath := writeNativeEchoPluginDir(t, baseDir, uuid, uuid)
	pkgSum, err := packageDigest(plugDir)
	require.NoError(t, err)
	binSum, err := fileSHA256(binPath)
	require.NoError(t, err)

	cfg := config.DefaultConfig()
	cfg.Plugins.TrustedNative[uuid] = config.TrustedNativePlugin{
		PackageSHA256: pkgSum,
		SHA256:        binSum,
		DirSHA256:     strings.Repeat("0", 64),
		BinaryPath:    binPath,
	}
	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg.Clone() },
		},
	})
	defer func() { _ = mgr.Close() }()

	ent := mgr.loadNativeEntry(filepath.Join(plugDir, "plugin.json"), cfg)
	require.Equal(t, StatusError, ent.state)
	require.Contains(t, ent.errMsg, "Curated package verification failed")
}

func TestDescriptorArgsBoundToVerifiedDigest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	baseDir := filepath.Join(root, "plugins")
	stageRoot := filepath.Join(root, "stage")
	plugDir, _ := writeNativeEchoPluginDir(t, baseDir, "desc-bind", "com.example.desc")
	info, err := parseNativeDescriptor(filepath.Join(plugDir, "plugin.json"))
	require.NoError(t, err)

	// Mutate plugin.json after readNativeDescriptor to simulate descriptor swap before staging.
	tampered := fmt.Sprintf(`{"uuid":"com.example.desc","name":"Native Echo","version":"1.0.0","args":["--evil"],"binaries":{%q:%q}}`,
		runtime.GOOS+"/"+runtime.GOARCH, filepath.Base(info.binAbs))
	require.NoError(t, os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(tampered), 0o644))

	_, _, err = prepareVerifiedNativeExec(stageRoot, info, nil)
	require.ErrorContains(t, err, "descriptor changed")
}
