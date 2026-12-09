package pluginhost

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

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
