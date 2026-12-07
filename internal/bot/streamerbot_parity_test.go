package bot

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/bot/obs"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestWhileLoopAndIterationCap(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-while-count",
			Name:    "While Counter",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "init", Kind: "set_var", Enabled: true, Scope: "arg", Key: "count", VarKind: "int", Value: "0"},
				{
					ID: "loop", Kind: "while", Enabled: true, LHS: "%count%", Operator: "lt", RHS: "3",
					SubActions: []config.BotSubActionDef{
						{ID: "bump", Kind: "set_var", Enabled: true, Scope: "arg", Key: "count", VarKind: "int", Value: "$math(%count%+1)$"},
					},
				},
			},
		},
		{
			ID:      "act-while-cap",
			Name:    "While Cap",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "init", Kind: "set_var", Enabled: true, Scope: "arg", Key: "loops", VarKind: "int", Value: "0"},
				{
					ID: "loop-forever", Kind: "while", Enabled: true, LHS: "1", Operator: "eq", RHS: "1",
					SubActions: []config.BotSubActionDef{
						{ID: "bump", Kind: "set_var", Enabled: true, Scope: "arg", Key: "loops", VarKind: "int", Value: "$math(%loops%+1)$"},
					},
				},
			},
		},
	}

	eng := NewEngine(store, HostBridge{GetConfig: func() *config.Config { return cfg }})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-while-count", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)
	require.Equal(t, "3", res.FinalArgs["count"])

	resCap, err := eng.TestActionByID(context.Background(), "act-while-cap", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", resCap.Status)
	require.Equal(t, strconv.Itoa(maxWhileIterations), resCap.FinalArgs["loops"])
}

func TestDelayExprDefaultValueFileFolderExistsRegexCapturesAndNotification(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	tmpDir := t.TempDir()
	existingFile := filepath.Join(tmpDir, "present.txt")
	require.NoError(t, os.WriteFile(existingFile, []byte("ok"), 0o644))
	missingFile := filepath.Join(tmpDir, "missing.txt")
	existingDir := filepath.Join(tmpDir, "sub")
	require.NoError(t, os.MkdirAll(existingDir, 0o755))
	missingDir := filepath.Join(tmpDir, "nosub")

	var notifMu sync.Mutex
	var gotNotifs [][2]string

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-parity",
			Name:    "Parity SubActions",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "d1", Kind: "delay", Enabled: true, DelayExpr: "$math(2+3)$"},
				{ID: "sv-empty", Kind: "set_var", Enabled: true, Scope: "arg", Key: "fallbackEmpty", Value: "%global.missingKey%", DefaultValue: "defaultVal"},
				{ID: "sv-set", Kind: "set_var", Enabled: true, Scope: "arg", Key: "fallbackKeep", Value: "actualVal", DefaultValue: "defaultVal"},
				{ID: "fe1", Kind: "file_io", Enabled: true, Operation: "file_exists", FilePath: existingFile, SaveVar: "hasFile"},
				{ID: "fe2", Kind: "file_io", Enabled: true, Operation: "file_exists", FilePath: missingFile, SaveVar: "noFile"},
				{ID: "de1", Kind: "file_io", Enabled: true, Operation: "folder_exists", FilePath: existingDir, SaveVar: "hasDir"},
				{ID: "de2", Kind: "file_io", Enabled: true, Operation: "folder_exists", FilePath: missingDir, SaveVar: "noDir"},
				{
					ID: "rx1", Kind: "if_else", Enabled: true,
					LHS: "%inputText%", Operator: "regex", RHS: `^(?<timerHours>\d+)h(\d+)m$`,
					ThenSubActions: []config.BotSubActionDef{
						{ID: "n1", Kind: "notification", Enabled: true, Title: "Timer %timerHours%", Text: "Match %match[0]% / %match[2]%"},
					},
				},
			},
		},
	}

	eng := NewEngine(store, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SendNotification: func(title, body string) {
			notifMu.Lock()
			gotNotifs = append(gotNotifs, [2]string{title, body})
			notifMu.Unlock()
		},
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-parity", map[string]string{
		"inputText": "02h15m",
	})
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)
	require.Equal(t, "defaultVal", res.FinalArgs["fallbackEmpty"])
	require.Equal(t, "actualVal", res.FinalArgs["fallbackKeep"])
	require.Equal(t, "True", res.FinalArgs["hasFile"])
	require.Equal(t, "False", res.FinalArgs["noFile"])
	require.Equal(t, "True", res.FinalArgs["hasDir"])
	require.Equal(t, "False", res.FinalArgs["noDir"])
	require.Equal(t, "02", res.FinalArgs["timerHours"])
	require.Equal(t, "02h15m", res.FinalArgs["match[0]"])
	require.Equal(t, "15", res.FinalArgs["match[2]"])

	notifMu.Lock()
	require.Equal(t, [][2]string{{"Timer 02", "Match 02h15m / 15"}}, gotNotifs)
	notifMu.Unlock()
}

func TestTriggersFirstWordsOutgoingRaidTimerAndEventArgs(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	require.NoError(t, store.AddUserToGroup("Supporters", "twitch", "u1", "chatter1"))
	require.NoError(t, store.AddUserToGroup("VIPs", "twitch", "u1", "chatter1"))

	var mu sync.Mutex
	sentChats := make([]string, 0)

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-hi", Name: "HiCmd", Enabled: true, Trigger: "!hi", ActionID: "act-hi"},
	}
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{ID: "trg-fw", Name: "First Words", Enabled: true, Source: "platform_event", EventKind: "first_words", ActionID: "act-fw"},
		{ID: "trg-out-raid", Name: "Outgoing Raid", Enabled: true, Source: "platform_event", EventKind: "outgoing_raid", ActionID: "act-out-raid"},
	}
	cfg.Bot.Timers = []config.BotTimerDef{
		{ID: "tm-1", Name: "Reminder", Enabled: true, IntervalSeconds: 10, ActionID: "act-timer"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID: "act-hi", Name: "Hi Action", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-hi", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "cmd:%triggerName%|%userGroups%|%reply.userName%|%reply.msgBody%"},
			},
		},
		{
			ID: "act-fw", Name: "First Words Action", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-fw", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "fw:%user%:%triggerName%:%userGroups%"},
			},
		},
		{
			ID: "act-out-raid", Name: "Outgoing Raid Action", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-raid", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "raid:%user%:%viewers%:%triggerName%"},
			},
		},
		{
			ID: "act-timer", Name: "Timer Action", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-tm", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "tm:%triggerName%"},
			},
		},
	}

	eng := NewEngine(store, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SendChat: func(_ context.Context, _ string, _ string, text string, _ string, _ bool, _ string) error {
			mu.Lock()
			sentChats = append(sentChats, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	// First chat message by u1 -> triggers First Words AND Command !hi with reply metadata + userGroups.
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Kind:        chat.EventKindMessage,
		UserID:      "u1",
		UserName:    "chatter1",
		DisplayName: "Chatter1",
		IsReply:     true,
		ReplyToUser: "ParentUser",
		ReplyToText: "ParentBody",
		Text:        "!hi",
	})

	// Second chat message by u1 in same session -> First Words must NOT fire again.
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Kind:        chat.EventKindMessage,
		UserID:      "u1",
		UserName:    "chatter1",
		DisplayName: "Chatter1",
		Text:        "hello again",
	})

	// Outgoing raid event -> triggers outgoing_raid.
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Kind:        chat.EventKindOutgoingRaid,
		UserID:      "target-1",
		UserName:    "targetchan",
		DisplayName: "TargetChan",
		Count:       42,
	})

	// Trigger timer evaluation past interval.
	now := time.Now()
	eng.evaluateTimers(now)
	eng.evaluateTimers(now.Add(11 * time.Second))

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sentChats) == 4
	}, 2*time.Second, 10*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, sentChats, "cmd:Command|Supporters,VIPs|ParentUser|ParentBody")
	require.Contains(t, sentChats, "fw:chatter1:First Words:Supporters,VIPs")
	require.Contains(t, sentChats, "raid:targetchan:42:outgoing_raid")
	require.Contains(t, sentChats, "tm:Timed Actions")
}

func TestOBSToggleStreamModes(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var reqMu sync.Mutex
	var reqTypes []string
	streamActive := false
	obsSrv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer func() { _ = ws.Close() }()
		_ = sendObsTestMsg(ws, 0, map[string]any{"obsWebSocketVersion": "5.0.0", "rpcVersion": 1})
		_, _ = recvObsTestMsg(ws)
		_ = sendObsTestMsg(ws, 2, map[string]any{"negotiatedRpcVersion": 1})
		for {
			reqEnv, rErr := recvObsTestMsg(ws)
			if rErr != nil {
				return
			}
			var req struct {
				RequestType string `json:"requestType"`
				RequestID   string `json:"requestId"`
			}
			_ = json.Unmarshal(reqEnv.D, &req)
			reqMu.Lock()
			if req.RequestType == "StartStream" || req.RequestType == "StopStream" || req.RequestType == "ToggleStream" {
				reqTypes = append(reqTypes, req.RequestType)
			}
			reqMu.Unlock()
			respData := map[string]any{}
			switch req.RequestType {
			case "GetStreamStatus":
				respData["outputActive"] = streamActive
			case "StartStream":
				streamActive = true
			case "StopStream":
				streamActive = false
			case "ToggleStream":
				streamActive = !streamActive
				respData["outputActive"] = streamActive
			}
			_ = sendObsTestMsg(ws, 7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  respData,
			})
		}
	}))
	defer obsSrv.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID: "act-stream-modes", Name: "Stream Modes", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "obs", Enabled: true, OBSOperation: "toggle_stream", OBSMode: "start"},
				{ID: "s2", Kind: "obs", Enabled: true, OBSOperation: "toggle_stream", OBSMode: "stop"},
				{ID: "s3", Kind: "obs", Enabled: true, OBSOperation: "toggle_stream"},
			},
		},
	}

	connectedCh := make(chan struct{}, 1)
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		OnOBSEvent: func(ev obs.Event) {
			if ev.Type == "Connected" {
				select {
				case connectedCh <- struct{}{}:
				default:
				}
			}
		},
	})
	defer func() { _ = eng.Close() }()

	host, portStr, _ := net.SplitHostPort(obsSrv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	require.NoError(t, eng.OBSClient().Connect(context.Background(), host, port, ""))
	select {
	case <-connectedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OBS Connected")
	}

	res, err := eng.TestActionByID(context.Background(), "act-stream-modes", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)

	reqMu.Lock()
	defer reqMu.Unlock()
	require.Equal(t, []string{"StartStream", "StopStream", "ToggleStream"}, reqTypes)
}

func TestSensitiveVariableTraceMaskingAndLiveInterpolation(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Variables = []config.BotVariableDef{
		{Name: "apiKey", Scope: "global", Kind: "string", DefaultValue: "init-key", Sensitive: true},
		{Name: "sessToken", Scope: "session", Kind: "string", DefaultValue: "init-tok", Sensitive: true},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-sec",
			Name:    "Sensitive Flow",
			Enabled: true,
			Variables: []config.BotVariableDef{
				{Name: "localSec", Scope: "action", Kind: "string", DefaultValue: "loc-init", Sensitive: true},
			},
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "set_var", Enabled: true, Scope: "global_persistent", Key: "apiKey", Value: "super-secret-123"},
				{ID: "s2", Kind: "set_var", Enabled: true, Scope: "session", Key: "sessToken", Value: "sess-secret-456"},
				{ID: "s3", Kind: "set_var", Enabled: true, Scope: "action", Key: "localSec", Value: "local-secret-789"},
				{ID: "s4", Kind: "set_var", Enabled: true, Scope: "arg", Key: "combined", Value: "%global.apiKey%|%session.sessToken%|%action.localSec%"},
			},
		},
	}

	require.NoError(t, st.SetGlobalVar("apiKey", "string", "old-key", false))

	eng := NewEngine(st, HostBridge{GetConfig: func() *config.Config { return cfg }})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-sec", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)

	// Runtime interpolation sees real values, while stored DB keeps real secrets.
	require.Equal(t, "super-secret-123|sess-secret-456|local-secret-789", res.FinalArgs["combined"])
	gv, ok := st.GetGlobalVar("apiKey", false)
	require.True(t, ok)
	require.Equal(t, "super-secret-123", gv.Value)

	// FinalActionVars and VarChanges mask sensitive values while preserving empty as empty.
	require.Equal(t, SensitiveValueMask, res.FinalActionVars["localSec"])
	require.Len(t, res.VarChanges, 4)
	for _, vc := range res.VarChanges[:3] {
		require.True(t, vc.Sensitive)
		require.Equal(t, SensitiveValueMask, vc.After)
		require.NotContains(t, vc.After, "secret")
	}
	require.False(t, res.VarChanges[3].Sensitive)
	require.Equal(t, SensitiveValueMask, res.VarChanges[0].Before)
	require.Equal(t, "", res.VarChanges[1].Before)
	require.Equal(t, SensitiveValueMask, res.VarChanges[2].Before)

	// Trace step details for sensitive set_var steps must not leak secret values.
	for _, step := range res.Steps[:3] {
		require.Contains(t, step.Detail, SensitiveValueMask)
		require.NotContains(t, step.Detail, "super-secret-123")
		require.NotContains(t, step.Detail, "sess-secret-456")
		require.NotContains(t, step.Detail, "local-secret-789")
	}
}

func TestNestedRunActionPreservesCallerActionNameAndRelativeBotDataDir(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	botDataDir := filepath.Join(t.TempDir(), "bot-data")
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-caller",
			Name:    "Stream Notes with Discord",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "call-helper", Kind: "run_action", Enabled: true, TargetActionID: "act-helper"},
				{ID: "caller-capture", Kind: "set_var", Enabled: true, Scope: "arg", Key: "callerAfterHelper", Value: "%actionName%|%actionId%"},
				{ID: "rel-write", Kind: "file_io", Enabled: true, Operation: "write_line", FilePath: filepath.Join("config", "%actionName%.config"), Text: "ok=true"},
				{ID: "rel-exists", Kind: "file_io", Enabled: true, Operation: "file_exists", FilePath: filepath.Join("config", "%actionName%.config"), SaveVar: "cfgExists"},
				{ID: "rel-read", Kind: "file_io", Enabled: true, Operation: "read_lines", FilePath: filepath.Join("config", "%actionName%.config"), SaveVar: "cfgContent"},
			},
		},
		{
			ID:      "act-helper",
			Name:    "[Utilities] Configuration Helper",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "helper-capture", Kind: "set_var", Enabled: true, Scope: "arg", Key: "helperSawAction", Value: "%actionName%|%actionId%"},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig:  func() *config.Config { return cfg },
		BotDataDir: botDataDir,
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-caller", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)

	// Helper and subsequent caller steps both saw the caller's actionName and actionId.
	require.Equal(t, "Stream Notes with Discord|act-caller", res.FinalArgs["helperSawAction"])
	require.Equal(t, "Stream Notes with Discord|act-caller", res.FinalArgs["callerAfterHelper"])

	// Helper's trace step still records its own action name for Test Run debugging.
	var helperStepFound bool
	for _, step := range res.Steps {
		if step.Kind == "set_var" && step.ActionName == "[Utilities] Configuration Helper" {
			helperStepFound = true
		}
	}
	require.True(t, helperStepFound)

	// Relative file_io paths resolve inside BotDataDir instead of process CWD.
	require.Equal(t, "True", res.FinalArgs["cfgExists"])
	require.Equal(t, "ok=true", res.FinalArgs["cfgContent"])
	diskBytes, err := os.ReadFile(filepath.Join(botDataDir, "config", "Stream Notes with Discord.config"))
	require.NoError(t, err)
	require.Contains(t, string(diskBytes), "ok=true")
}
