package pluginhost

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
)

func TestEventLogRPCs_PermissionsAndLimitClamping(t *testing.T) {
	var gotQueryLimit uint32
	var gotSessionsLimit uint32

	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			OnQueryEventLogs: func(_ context.Context, _ string, req *pluginv1.QueryEventLogsRequest) (*pluginv1.QueryEventLogsResponse, error) {
				gotQueryLimit = req.GetLimit()
				return &pluginv1.QueryEventLogsResponse{
					TotalCount: 1,
					Entries: []*pluginv1.EventLogEntry{
						{Id: "e1", Platform: "twitch", Channel: "mrpoundsign", Kind: "message", RawText: "hello world"},
					},
				}, nil
			},
			OnListSessions: func(_ context.Context, _ string, req *pluginv1.ListSessionsRequest) (*pluginv1.ListSessionsResponse, error) {
				gotSessionsLimit = req.GetLimit()
				return &pluginv1.ListSessionsResponse{
					Sessions: []*pluginv1.StreamSessionInfo{
						{Id: 42, Platforms: []string{"twitch"}, Channels: []string{"mrpoundsign"}},
					},
				}, nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	entNoPerm := &pluginEntry{
		uuid: "com.example.noperm",
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.noperm",
			Permissions: &pluginv1.Permissions{ReadEvents: false},
		},
	}

	resp := mgr.handleHostCall(context.Background(), entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_QueryEventLogs{
			QueryEventLogs: &pluginv1.QueryEventLogsRequest{},
		},
	})
	require.False(t, resp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, resp.GetError().GetCode())

	resp = mgr.handleHostCall(context.Background(), entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_ListSessions{
			ListSessions: &pluginv1.ListSessionsRequest{},
		},
	})
	require.False(t, resp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, resp.GetError().GetCode())

	entOK := &pluginEntry{
		uuid: "com.example.reader",
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.reader",
			Permissions: &pluginv1.Permissions{ReadEvents: true},
		},
	}

	resp = mgr.handleHostCall(context.Background(), entOK, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_QueryEventLogs{
			QueryEventLogs: &pluginv1.QueryEventLogsRequest{Limit: 99999},
		},
	})
	require.True(t, resp.GetOk())
	require.Equal(t, uint32(10000), gotQueryLimit)
	require.Len(t, resp.GetQueryEventLogs().GetEntries(), 1)
	require.Equal(t, "hello world", resp.GetQueryEventLogs().GetEntries()[0].GetRawText())

	resp = mgr.handleHostCall(context.Background(), entOK, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_ListSessions{
			ListSessions: &pluginv1.ListSessionsRequest{Limit: 9999},
		},
	})
	require.True(t, resp.GetOk())
	require.Equal(t, uint32(500), gotSessionsLimit)
	require.Len(t, resp.GetListSessions().GetSessions(), 1)
	require.Equal(t, int64(42), resp.GetListSessions().GetSessions()[0].GetId())
}

func TestSaveExportFile_SanitizationAndPermissions(t *testing.T) {
	baseDir := t.TempDir()
	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
	})
	defer func() { _ = mgr.Close() }()

	entNoCap := &pluginEntry{
		uuid: "com.example.nocap",
		manifest: &pluginv1.Manifest{
			Uuid:                 "com.example.nocap",
			RequiredCapabilities: []string{"core.v1"},
		},
	}
	resp := mgr.handleHostCall(context.Background(), entNoCap, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{
			SaveExportFile: &pluginv1.SaveExportFileRequest{Filename: "cloud.svg", Data: []byte("<svg/>")},
		},
	})
	require.False(t, resp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, resp.GetError().GetCode())

	entOK := &pluginEntry{
		uuid: "com.example.exporter",
		manifest: &pluginv1.Manifest{
			Uuid:                 "com.example.exporter",
			RequiredCapabilities: []string{"core.v1", "exports.v1"},
		},
	}
	resp = mgr.handleHostCall(context.Background(), entOK, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{
			SaveExportFile: &pluginv1.SaveExportFileRequest{
				Filename: "../../evil/my cloud.svg",
				Data:     []byte("<svg>ok</svg>"),
			},
		},
	})
	require.True(t, resp.GetOk())
	savedPath := resp.GetSaveExportFile().GetSavedPath()
	expectedDir := filepath.Join(baseDir, "exports", "com.example.exporter")
	require.Equal(t, filepath.Join(expectedDir, "my_cloud.svg"), savedPath)
	raw, err := os.ReadFile(savedPath)
	require.NoError(t, err)
	require.Equal(t, []byte("<svg>ok</svg>"), raw)
}

func TestGetChatFilterConfig_PermissionsAndPayload(t *testing.T) {
	mgr := NewManager(Options{
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			OnGetChatFilterConfig: func(_ context.Context, _ string) (*pluginv1.GetChatFilterConfigResponse, error) {
				return &pluginv1.GetChatFilterConfigResponse{
					IgnoredPrefixes:     []string{"!", "!tts"},
					BotCommandTriggers:  []string{"!so", "!lurk"},
					CustomBots:          []string{"octothorpebot"},
					BroadcasterAccounts: []string{"mrpoundsign"},
				}, nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	entNoPerm := &pluginEntry{
		uuid: "com.example.noperm",
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.noperm",
			Permissions: &pluginv1.Permissions{ReadEvents: false},
		},
	}
	resp := mgr.handleHostCall(context.Background(), entNoPerm, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetChatFilterConfig{
			GetChatFilterConfig: &pluginv1.GetChatFilterConfigRequest{},
		},
	})
	require.False(t, resp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, resp.GetError().GetCode())

	entOK := &pluginEntry{
		uuid: "com.example.reader",
		manifest: &pluginv1.Manifest{
			Uuid:        "com.example.reader",
			Permissions: &pluginv1.Permissions{ReadEvents: true},
		},
	}
	resp = mgr.handleHostCall(context.Background(), entOK, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetChatFilterConfig{
			GetChatFilterConfig: &pluginv1.GetChatFilterConfigRequest{},
		},
	})
	require.True(t, resp.GetOk())
	cfg := resp.GetChatFilterConfig()
	require.Equal(t, []string{"!", "!tts"}, cfg.GetIgnoredPrefixes())
	require.Equal(t, []string{"!so", "!lurk"}, cfg.GetBotCommandTriggers())
	require.Equal(t, []string{"octothorpebot"}, cfg.GetCustomBots())
	require.Equal(t, []string{"mrpoundsign"}, cfg.GetBroadcasterAccounts())
}

func TestSaveExportFile_TargetSettingKeySecurityAndOverlayThemeAndTZ(t *testing.T) {
	baseDir := t.TempDir()
	customDir := filepath.Join(t.TempDir(), "end-stream")
	explicitFile := filepath.Join(t.TempDir(), "scene", "outro.html")

	cfg := config.DefaultConfig()
	uuid := "com.example.endstream"

	schema := []*pluginv1.SettingField{
		{Key: "output_path", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_FILE},
		{Key: "plain_text", Type: pluginv1.SettingFieldType_SETTING_FIELD_TYPE_TEXT},
	}

	mgr := NewManager(Options{
		BaseDir:  baseDir,
		KVDBPath: ":memory:",
		Secrets:  secrets.NewMemoryStore(),
		Callbacks: HostCallbacks{
			GetConfig: func() *config.Config { return cfg },
			UpdateConfig: func(fn func(c *config.Config)) error {
				fn(cfg)
				return nil
			},
			OnGetOverlayTheme: func(_ context.Context, _ string) (*pluginv1.GetOverlayThemeResponse, error) {
				return &pluginv1.GetOverlayThemeResponse{
					CssVars: map[string]string{
						"--tc-bg":   "rgba(99, 3, 13, 1.00)",
						"--tc-text": "#ffffff",
					},
				}, nil
			},
		},
	})
	defer func() { _ = mgr.Close() }()

	ent := &pluginEntry{
		uuid: uuid,
		manifest: &pluginv1.Manifest{
			Uuid:                 uuid,
			RequiredCapabilities: []string{"core.v1", "exports.v1"},
			GlobalSettingsSchema: schema,
		},
	}
	mgr.mu.Lock()
	mgr.entries[uuid] = ent
	mgr.mu.Unlock()

	// 0. Legacy/guest-written value in PluginSettings WITHOUT ApprovedExportPaths is NOT trusted for custom writes.
	legacyDir := t.TempDir()
	cfg.Plugins.PluginSettings[uuid] = map[string]any{
		"output_path": legacyDir,
		"plain_text":  "hello",
	}
	respLegacy := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{
			SaveExportFile: &pluginv1.SaveExportFileRequest{
				Filename:         "end_stream_summary.html",
				Data:             []byte("legacy-fallback"),
				TargetSettingKey: "output_path",
			},
		},
	})
	require.True(t, respLegacy.GetOk())
	require.Equal(t, filepath.Join(baseDir, "exports", uuid, "end_stream_summary.html"), respLegacy.GetSaveExportFile().GetSavedPath())
	_, err := os.Stat(filepath.Join(legacyDir, "end_stream_summary.html"))
	require.ErrorIs(t, err, os.ErrNotExist)

	// Approve customDir via SaveGlobalSettingsFromUI.
	require.NoError(t, mgr.SaveGlobalSettingsFromUI(uuid, map[string]any{
		"output_path": customDir,
	}, nil))

	// Unadmitted competing entry claiming the same UUID is rejected for custom export paths.
	unadmittedEnt := &pluginEntry{
		uuid:     uuid,
		manifest: ent.manifest,
	}
	unadmittedResp := mgr.handleHostCall(context.Background(), unadmittedEnt, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{
			SaveExportFile: &pluginv1.SaveExportFileRequest{
				Filename:         "end_stream_summary.html",
				Data:             []byte("spoof"),
				TargetSettingKey: "output_path",
			},
		},
	})
	require.False(t, unadmittedResp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, unadmittedResp.GetError().GetCode())

	// 1. User-approved directory setting target writes safely under customDir.
	resp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{
			SaveExportFile: &pluginv1.SaveExportFileRequest{
				Filename:         "end_stream_summary.html",
				Data:             []byte("<html>ok</html>"),
				TargetSettingKey: "output_path",
			},
		},
	})
	require.True(t, resp.GetOk())
	require.Equal(t, filepath.Join(customDir, "end_stream_summary.html"), resp.GetSaveExportFile().GetSavedPath())
	gotBytes, err := os.ReadFile(filepath.Join(customDir, "end_stream_summary.html"))
	require.NoError(t, err)
	require.Equal(t, []byte("<html>ok</html>"), gotBytes)

	// 2. Guest SaveGlobalSettings must NOT overwrite a SETTING_FIELD_TYPE_FILE key or ApprovedExportPaths.
	evilDir := t.TempDir()
	saveResp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveGlobalSettings{
			SaveGlobalSettings: &pluginv1.SaveGlobalSettingsRequest{
				Settings: &pluginv1.SettingsMap{
					Values: map[string]*pluginv1.SettingValue{
						"output_path": {Kind: &pluginv1.SettingValue_StringVal{StringVal: evilDir}},
						"plain_text":  {Kind: &pluginv1.SettingValue_StringVal{StringVal: "updated"}},
					},
				},
			},
		},
	})
	require.True(t, saveResp.GetOk())
	require.Equal(t, customDir, cfg.Plugins.PluginSettings[uuid]["output_path"])
	require.Equal(t, customDir, cfg.Plugins.ApprovedExportPaths[uuid]["output_path"])
	require.Equal(t, "updated", cfg.Plugins.PluginSettings[uuid]["plain_text"])

	// 3. Explicit file setting writes exact file and sibling extension for alternate formats.
	require.NoError(t, mgr.SaveGlobalSettingsFromUI(uuid, map[string]any{
		"output_path": explicitFile,
	}, nil))
	respHTML := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{
			SaveExportFile: &pluginv1.SaveExportFileRequest{
				Filename:         "end_stream_summary.html",
				Data:             []byte("<p>hi</p>"),
				TargetSettingKey: "output_path",
			},
		},
	})
	require.True(t, respHTML.GetOk())
	require.Equal(t, explicitFile, respHTML.GetSaveExportFile().GetSavedPath())

	respTXT := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{
			SaveExportFile: &pluginv1.SaveExportFileRequest{
				Filename:         "end_stream_summary.txt",
				Data:             []byte("hi"),
				TargetSettingKey: "output_path",
			},
		},
	})
	require.True(t, respTXT.GetOk())
	require.Equal(t, filepath.Join(filepath.Dir(explicitFile), "outro.txt"), respTXT.GetSaveExportFile().GetSavedPath())

	// 4. InvokeConfigAction trusted context override honors unsaved UI path immediately.
	unsavedDir := filepath.Join(t.TempDir(), "unsaved")
	var gotOverridePath string
	ent.backend = &fakeBotBackend{
		dispatchFn: func(ctx context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
			r := mgr.handleHostCall(ctx, ent, &pluginv1.PluginEnvelope{
				Payload: &pluginv1.PluginEnvelope_SaveExportFile{
					SaveExportFile: &pluginv1.SaveExportFileRequest{
						Filename:         "end_stream_summary.txt",
						Data:             []byte("from-ui-button"),
						TargetSettingKey: "output_path",
					},
				},
			})
			gotOverridePath = r.GetSaveExportFile().GetSavedPath()
			return &pluginv1.PluginEnvelope{
				RequestId: env.GetRequestId(),
				Payload:   &pluginv1.PluginEnvelope_Ack{Ack: &pluginv1.AckResponse{Ok: true}},
			}, nil
		},
	}
	ent.state = StatusRunning
	require.NoError(t, mgr.InvokeConfigAction(context.Background(), uuid, "test_btn", &pluginv1.SettingsMap{
		Values: map[string]*pluginv1.SettingValue{
			"output_path": {Kind: &pluginv1.SettingValue_StringVal{StringVal: unsavedDir}},
		},
	}))
	require.Equal(t, filepath.Join(unsavedDir, "end_stream_summary.txt"), gotOverridePath)

	// 5. Security rejections: non-FILE setting key, relative path, traversal, disallowed extension, symlink.
	badKeyResp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_SaveExportFile{
			SaveExportFile: &pluginv1.SaveExportFileRequest{
				Filename:         "end_stream_summary.txt",
				Data:             []byte("x"),
				TargetSettingKey: "plain_text",
			},
		},
	})
	require.False(t, badKeyResp.GetOk())
	require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, badKeyResp.GetError().GetCode())

	for _, badPath := range []string{"relative/path.txt", baseDir + "/../escape.txt", filepath.Join(baseDir, "payload.exe")} {
		cfg.Plugins.ApprovedExportPaths[uuid]["output_path"] = badPath
		badResp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
			Payload: &pluginv1.PluginEnvelope_SaveExportFile{
				SaveExportFile: &pluginv1.SaveExportFileRequest{
					Filename:         "end_stream_summary.txt",
					Data:             []byte("x"),
					TargetSettingKey: "output_path",
				},
			},
		})
		require.False(t, badResp.GetOk(), "expected rejection for %q", badPath)
		require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, badResp.GetError().GetCode())
	}

	realTarget := filepath.Join(t.TempDir(), "real.txt")
	linkPath := filepath.Join(t.TempDir(), "link.txt")
	if err := os.WriteFile(realTarget, []byte("orig"), 0o600); err == nil {
		if symErr := os.Symlink(realTarget, linkPath); symErr == nil {
			cfg.Plugins.ApprovedExportPaths[uuid]["output_path"] = linkPath
			symResp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
				Payload: &pluginv1.PluginEnvelope_SaveExportFile{
					SaveExportFile: &pluginv1.SaveExportFileRequest{
						Filename:         "end_stream_summary.txt",
						Data:             []byte("overwrite"),
						TargetSettingKey: "output_path",
					},
				},
			})
			require.False(t, symResp.GetOk())
			require.Equal(t, pluginv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, symResp.GetError().GetCode())
		}
	}

	// Restore valid approved path and verify nativeBackend propagates unsaved InvokeConfigAction overrides cleanly.
	require.NoError(t, mgr.SaveGlobalSettingsFromUI(uuid, map[string]any{
		"output_path": customDir,
	}, nil))
	hostConn, pluginConn := net.Pipe()
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	nb := &nativeBackend{
		mgr:        mgr,
		entry:      ent,
		conn:       hostConn,
		doneCh:     make(chan struct{}),
		pending:    make(map[uint64]chan *pluginv1.PluginEnvelope),
		timers:     make(map[string]nativeTimerHandle),
		lifeCtx:    lifeCtx,
		lifeCancel: lifeCancel,
	}
	close(nb.doneCh)
	ent.backend = nb
	ent.state = StatusRunning
	defer func() {
		lifeCancel()
		_ = pluginConn.Close()
		_ = hostConn.Close()
	}()
	nb.allowHostCalls()
	go nb.readLoop()

	nativeUnsavedDir := t.TempDir()
	afterConfigActionCh := make(chan struct{})
	var closeAfterOnce sync.Once
	closeAfterConfigAction := func() {
		closeAfterOnce.Do(func() {
			close(afterConfigActionCh)
		})
	}
	defer closeAfterConfigAction()
	peerErrCh := make(chan error, 1)
	go func() {
		var hEnv pluginv1.HostEnvelope
		if err := pluginsdk.ReadFrame(pluginConn, &hEnv); err != nil {
			peerErrCh <- err
			return
		}
		if err := pluginsdk.WriteFrame(pluginConn, &pluginv1.PluginEnvelope{
			RequestId: 901,
			Payload: &pluginv1.PluginEnvelope_SaveExportFile{
				SaveExportFile: &pluginv1.SaveExportFileRequest{
					Filename:         "native_outro.txt",
					Data:             []byte("during-config-action"),
					TargetSettingKey: "output_path",
				},
			},
		}); err != nil {
			peerErrCh <- err
			return
		}
		var hcResp pluginv1.HostEnvelope
		if err := pluginsdk.ReadFrame(pluginConn, &hcResp); err != nil {
			peerErrCh <- err
			return
		}
		if got := hcResp.GetHostCallResponse().GetSaveExportFile().GetSavedPath(); got != filepath.Join(nativeUnsavedDir, "native_outro.txt") {
			peerErrCh <- os.ErrInvalid
			return
		}
		if err := pluginsdk.WriteFrame(pluginConn, &pluginv1.PluginEnvelope{
			RequestId: hEnv.GetRequestId(),
			Payload:   &pluginv1.PluginEnvelope_Ack{Ack: &pluginv1.AckResponse{Ok: true}},
		}); err != nil {
			peerErrCh <- err
			return
		}
		// Subsequent call outside OnConfigAction must revert to customDir (no lingering override).
		<-afterConfigActionCh
		if err := pluginsdk.WriteFrame(pluginConn, &pluginv1.PluginEnvelope{
			RequestId: 902,
			Payload: &pluginv1.PluginEnvelope_SaveExportFile{
				SaveExportFile: &pluginv1.SaveExportFileRequest{
					Filename:         "after_outro.txt",
					Data:             []byte("after-config-action"),
					TargetSettingKey: "output_path",
				},
			},
		}); err != nil {
			peerErrCh <- err
			return
		}
		var hcAfter pluginv1.HostEnvelope
		if err := pluginsdk.ReadFrame(pluginConn, &hcAfter); err != nil {
			peerErrCh <- err
			return
		}
		if got := hcAfter.GetHostCallResponse().GetSaveExportFile().GetSavedPath(); got != filepath.Join(customDir, "after_outro.txt") {
			peerErrCh <- os.ErrInvalid
			return
		}
		peerErrCh <- nil
	}()

	errInvoke := mgr.InvokeConfigAction(context.Background(), uuid, "test_native_btn", &pluginv1.SettingsMap{
		Values: map[string]*pluginv1.SettingValue{
			"output_path": {Kind: &pluginv1.SettingValue_StringVal{StringVal: nativeUnsavedDir}},
		},
	})
	closeAfterConfigAction()
	require.NoError(t, errInvoke)
	require.NoError(t, <-peerErrCh)

	// 6. GetOverlayTheme returns resolved CSS variables.
	themeResp := mgr.handleHostCall(context.Background(), ent, &pluginv1.PluginEnvelope{
		Payload: &pluginv1.PluginEnvelope_GetOverlayTheme{
			GetOverlayTheme: &pluginv1.GetOverlayThemeRequest{},
		},
	})
	require.True(t, themeResp.GetOk())
	require.Equal(t, "rgba(99, 3, 13, 1.00)", themeResp.GetOverlayTheme().GetCssVars()["--tc-bg"])
	require.Equal(t, "#ffffff", themeResp.GetOverlayTheme().GetCssVars()["--tc-text"])

	// 7. initBackend sends host timezone name and offset.
	var gotTZName string
	var gotTZOff int32
	ent.backend = &fakeBotBackend{
		dispatchFn: func(_ context.Context, env *pluginv1.HostEnvelope) (*pluginv1.PluginEnvelope, error) {
			if initReq := env.GetInit(); initReq != nil {
				gotTZName = initReq.GetHostTzName()
				gotTZOff = initReq.GetHostUtcOffsetSeconds()
			}
			return &pluginv1.PluginEnvelope{
				RequestId: env.GetRequestId(),
				Payload:   &pluginv1.PluginEnvelope_Ack{Ack: &pluginv1.AckResponse{Ok: true}},
			}, nil
		},
	}
	require.NoError(t, mgr.initBackend(ent, ent.backend))
	wantTZName, wantTZOff := time.Now().Zone()
	require.Equal(t, wantTZName, gotTZName)
	require.Equal(t, int32(wantTZOff), gotTZOff)
}
