package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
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

func TestPhaiTingParityFixes(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID: "act-2param", Name: "2 Param", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-2p", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "p1=%param1%|p2=%param2%|m0=%match[0]%|m1=%match[1]%"},
			},
		},
		{
			ID: "act-spotlight", Name: "Spotlight Command", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-sp", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "spot=%spotlightUser%|sub=%isSubscriber%|sub2=%isSubscribed%|bc=%broadcaster%|bcId=%broadcasterId%"},
			},
		},
		{
			ID: "act-vtimer", Name: "Visual Timer", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-vt", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "vt=%match[1]%"},
			},
		},
		{
			ID: "act-note", Name: "Stream Notes", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID: "s-note-reply", Kind: "if_else", Enabled: true,
					LHS: "%reply.msgBody%", Operator: "empty",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "s-note-no-reply", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "note:%rawInput%|msg=%message%|bc=%broadcaster%|ug=%userGroups%|reply=none"},
					},
					ElseSubActions: []config.BotSubActionDef{
						{ID: "s-note-with-reply", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "note:%rawInput%|msg=%message%|bc=%broadcaster%|ru=%reply.userName%|rb=%reply.msgBody%"},
					},
				},
			},
		},
		{
			ID: "act-unset", Name: "Unset And Voice", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID: "s-unset-check", Kind: "if_else", Enabled: true,
					LHS: "%neverSetVar%", Operator: "empty",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "s-unset-empty", Kind: "set_var", Enabled: true, Scope: "arg", Key: "unsetResult", Value: "empty"},
					},
					ElseSubActions: []config.BotSubActionDef{
						{ID: "s-unset-not-empty", Kind: "set_var", Enabled: true, Scope: "arg", Key: "unsetResult", Value: "not-empty"},
					},
				},
				{
					ID: "s-not-empty-check", Kind: "if_else", Enabled: true,
					LHS: "%neverSetVar%", Operator: "not_empty",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "s-not-empty-then", Kind: "set_var", Enabled: true, Scope: "arg", Key: "notEmptyResult", Value: "truthy"},
					},
					ElseSubActions: []config.BotSubActionDef{
						{ID: "s-not-empty-else", Kind: "set_var", Enabled: true, Scope: "arg", Key: "notEmptyResult", Value: "falsy"},
					},
				},
				{
					ID: "s-lit-pct-check", Kind: "if_else", Enabled: true,
					LHS: "%not a token%", Operator: "empty",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "s-lit-empty", Kind: "set_var", Enabled: true, Scope: "arg", Key: "litResult", Value: "empty"},
					},
					ElseSubActions: []config.BotSubActionDef{
						{ID: "s-lit-not-empty", Kind: "set_var", Enabled: true, Scope: "arg", Key: "litResult", Value: "literal"},
					},
				},
				{
					ID: "s-user-eq", Kind: "if_else", Enabled: true,
					LHS: "%user%", Operator: "eq", RHS: "",
					ThenSubActions: []config.BotSubActionDef{
						{ID: "s-user-blank", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "voice:nouser|bc=%broadcaster%|tr=%transcript%"},
					},
					ElseSubActions: []config.BotSubActionDef{
						{ID: "s-user-present", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "voice:user=%user%"},
					},
				},
			},
		},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-2p", Name: "2 Param", Enabled: true, Trigger: `!2param (?<param1>\S+)(\s+(?<param2>\S+))?`, MatchMode: "regex", ActionID: "act-2param"},
		{ID: "cmd-sp", Name: "Spotlight", Enabled: true, Trigger: `!spotlight @?(?<spotlightUser>.*)`, MatchMode: "regex", ActionID: "act-spotlight"},
		{ID: "cmd-vt", Name: "Visual Timer", Enabled: true, Trigger: `!vtimer (.*)`, MatchMode: "regex", ActionID: "act-vtimer"},
		{ID: "cmd-note", Name: "Stream Notes", Enabled: true, Trigger: "!note", MatchMode: "prefix", ActionID: "act-note"},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-clip", Name: "Voice Clip", Enabled: true, Phrase: "clip it", MatchMode: "contains", IgnoreWakeWord: true, ActionID: "act-unset"},
	}

	var mu sync.Mutex
	var sent []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		LookupBroadcasterInfo: func(platform string) (string, string, string) {
			if platform == "twitch" {
				return "999", "mrpoundsign", "MrPoundsign"
			}
			return "", "", ""
		},
		SendChat: func(_ context.Context, _ string, _ string, text, _ string, _ bool, _ string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
	})
	defer func() { _ = eng.Close() }()

	// 1. Regex commands with .NET named captures & %match[N]% + subscriber/broadcaster aliases.
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Kind:        chat.EventKindMessage,
		UserID:      "u1",
		UserName:    "alice",
		DisplayName: "Alice",
		Roles:       []string{"subscriber"},
		Text:        "!2param foo bar",
	})
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Kind:        chat.EventKindMessage,
		UserID:      "u1",
		UserName:    "alice",
		DisplayName: "Alice",
		Roles:       []string{"subscriber"},
		Text:        "!spotlight @Bob",
	})
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Kind:        chat.EventKindMessage,
		UserID:      "u1",
		UserName:    "alice",
		DisplayName: "Alice",
		Text:        "!vtimer 5:00",
	})

	// 2. Twitch reply strips leading @replyUser before prefix command matching while keeping full %message%.
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Kind:        chat.EventKindMessage,
		UserID:      "u2",
		UserName:    "bob",
		DisplayName: "Bob",
		IsReply:     true,
		ReplyToUser: "KarenChauDesigns",
		ReplyToText: "Check this out",
		Text:        "@KarenChauDesigns !note great idea",
	})
	// Non-reply @mention before !note must NOT match prefix command.
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Kind:        chat.EventKindMessage,
		UserID:      "u2",
		UserName:    "bob",
		DisplayName: "Bob",
		IsReply:     false,
		Text:        "@KarenChauDesigns !note should not fire",
	})
	// Non-reply !note must have empty %reply.msgBody% and %userGroups%.
	eng.OnEvent(&chat.Event{
		Platform:    "twitch",
		Kind:        chat.EventKindMessage,
		UserID:      "u2",
		UserName:    "bob",
		DisplayName: "Bob",
		Text:        "!note solo note",
	})

	// 3. Voice trigger seeds %user%="" and %broadcaster%.
	ev := eng.OnVoiceTranscript("Clip it.")
	require.True(t, ev.Matches[0].Fired)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 6
	}, 2*time.Second, 10*time.Millisecond)

	mu.Lock()
	gotSent := append([]string(nil), sent...)
	mu.Unlock()
	require.Contains(t, gotSent, "p1=foo|p2=bar|m0=!2param foo bar|m1=foo")
	require.Contains(t, gotSent, "spot=Bob|sub=true|sub2=true|bc=mrpoundsign|bcId=999")
	require.Contains(t, gotSent, "vt=5:00")
	require.Contains(t, gotSent, "note:great idea|msg=@KarenChauDesigns !note great idea|bc=mrpoundsign|ru=KarenChauDesigns|rb=Check this out")
	require.Contains(t, gotSent, "note:solo note|msg=!note solo note|bc=mrpoundsign|ug=|reply=none")
	require.Contains(t, gotSent, "voice:nouser|bc=mrpoundsign|tr=Clip it.")

	// 4. TestActionByID injects broadcaster args and empty/not_empty handles unresolved single %token%.
	testRes, err := eng.TestActionByID(context.Background(), "act-unset", nil)
	require.NoError(t, err)
	require.Equal(t, "completed", testRes.Status)
	require.Equal(t, "empty", testRes.FinalArgs["unsetResult"])
	require.Equal(t, "falsy", testRes.FinalArgs["notEmptyResult"])
	require.Equal(t, "literal", testRes.FinalArgs["litResult"])
	require.Equal(t, "mrpoundsign", testRes.FinalArgs["broadcaster"])
	require.Equal(t, "999", testRes.FinalArgs["broadcasterId"])
}

func TestJSONAwareInterpolationEscapesQuotesBackslashesAndNewlines(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	type capturedHTTP struct {
		Path string
		Body string
	}
	var httpMu sync.Mutex
	var gotHTTP []capturedHTTP
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		httpMu.Lock()
		gotHTTP = append(gotHTTP, capturedHTTP{Path: r.URL.Path, Body: string(raw)})
		httpMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer httpSrv.Close()

	var obsMu sync.Mutex
	var gotOBSData json.RawMessage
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
				RequestType string          `json:"requestType"`
				RequestID   string          `json:"requestId"`
				RequestData json.RawMessage `json:"requestData"`
			}
			_ = json.Unmarshal(reqEnv.D, &req)
			if req.RequestType == "SetInputSettings" {
				obsMu.Lock()
				gotOBSData = append([]byte(nil), req.RequestData...)
				obsMu.Unlock()
			}
			_ = sendObsTestMsg(ws, 7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  map[string]any{},
			})
		}
	}))
	defer obsSrv.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID: "act-json", Name: "JSON Interpolation", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID: "http-json", Kind: "http_request", Enabled: true,
					Method: "POST", URL: httpSrv.URL + "/json",
					Headers: map[string]string{"Content-Type": "application/json"},
					Body:    `{"content":"%prefix% %streamNote%"}`,
				},
				{
					ID: "http-plain", Kind: "http_request", Enabled: true,
					Method: "POST", URL: httpSrv.URL + "/plain",
					Headers: map[string]string{"Content-Type": "text/plain"},
					Body:    `{"raw":"%rawText%"}`,
				},
				{
					ID: "http-num", Kind: "http_request", Enabled: true,
					Method: "POST", URL: httpSrv.URL + "/num",
					Headers: map[string]string{"Content-Type": "application/json"},
					Body:    `{"count": %n%}`,
				},
				{
					ID: "ov-json", Kind: "overlay_broadcast", Enabled: true,
					PluginUUID: "ov-plug", EventName: "note",
					Payload: `{"text":"%streamNote%"}`,
				},
				{
					ID: "obs-json", Kind: "obs", Enabled: true,
					OBSOperation:   "custom_request",
					OBSRequestType: "SetInputSettings",
					OBSRequestData: `{"inputName":"Browser","inputSettings":{"url":"%localPath%"}}`,
				},
			},
		},
	}

	var ovMu sync.Mutex
	var gotOverlay string
	connectedCh := make(chan struct{}, 1)
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		OverlayBroadcast: func(_, _, jsonPayload string) {
			ovMu.Lock()
			gotOverlay = jsonPayload
			ovMu.Unlock()
		},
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

	specialNote := "Line 1 \"quoted\" <tag> & C:\\notes\nLine 2"
	localPath := `C:\overlays\"timer".html`
	res, err := eng.TestActionByID(context.Background(), "act-json", map[string]string{
		"prefix":     "Note:",
		"streamNote": specialNote,
		"rawText":    `say "hi"`,
		"n":          "42",
		"localPath":  localPath,
	})
	require.NoError(t, err)
	require.Equal(t, "completed", res.Status)

	httpMu.Lock()
	require.Len(t, gotHTTP, 3)
	require.Equal(t, "/json", gotHTTP[0].Path)
	require.NotContains(t, gotHTTP[0].Body, `\u0026`)
	require.NotContains(t, gotHTTP[0].Body, `\u003c`)
	var parsedHTTP map[string]string
	require.NoError(t, json.Unmarshal([]byte(gotHTTP[0].Body), &parsedHTTP))
	require.Equal(t, "Note: "+specialNote, parsedHTTP["content"])

	require.Equal(t, "/plain", gotHTTP[1].Path)
	require.Equal(t, `{"raw":"say "hi""}`, gotHTTP[1].Body)

	require.Equal(t, "/num", gotHTTP[2].Path)
	require.Equal(t, `{"count":42}`, gotHTTP[2].Body)
	httpMu.Unlock()

	ovMu.Lock()
	var parsedOv map[string]string
	require.NoError(t, json.Unmarshal([]byte(gotOverlay), &parsedOv))
	require.Equal(t, specialNote, parsedOv["text"])
	ovMu.Unlock()

	obsMu.Lock()
	var parsedOBS struct {
		InputName     string            `json:"inputName"`
		InputSettings map[string]string `json:"inputSettings"`
	}
	require.NoError(t, json.Unmarshal(gotOBSData, &parsedOBS))
	require.Equal(t, "Browser", parsedOBS.InputName)
	require.Equal(t, localPath, parsedOBS.InputSettings["url"])
	obsMu.Unlock()
}

func TestCommunityAuditRuntimeSubActionsAndTriggers(t *testing.T) {
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	require.NoError(t, st.AddUserToGroup("VIPs", "twitch", "u-1", "Alice"))

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user":{"name":"Alice","level":9}}`))
	}))
	defer apiSrv.Close()

	var sentReplyID string
	var cooldownFired atomic.Bool

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.AllowRunProgram = false
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-ping", Name: "Ping", Group: "Utility", Enabled: true, Trigger: "!ping", GlobalCooldownSec: 60, ActionID: "act-noop"},
	}
	cfg.Bot.Triggers = []config.BotTriggerDef{
		{ID: "trg-cd", Name: "Cooldown", Enabled: true, Source: "plugin_trigger", EventKind: "command_cooldown", ActionID: "act-cd"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-noop", Name: "Noop", Enabled: true},
		{
			ID: "act-cd", Name: "OnCooldown", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "cd-1", Kind: "set_var", Enabled: true, Scope: "global_ephemeral", Key: "cdHit", Value: "%command%"},
			},
		},
		{
			ID: "act-parity", Name: "Parity", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "q-add", Kind: "quote", Enabled: true, Operation: "add", Text: "Quote one"},
				{ID: "q-get", Kind: "quote", Enabled: true, Operation: "get", Mode: "by_id", Value: "%quoteId%"},
				{ID: "q-del", Kind: "quote", Enabled: true, Operation: "delete", Value: "%quoteId%"},
				{ID: "bc-uig", Kind: "bot_control", Enabled: true, Operation: "user_in_group", Target: "VIPs", Platform: "twitch", Key: "Alice"},
				{ID: "bc-gc", Kind: "bot_control", Enabled: true, Operation: "get_commands", Target: "Utility", SaveVar: "utilCmds"},
				{ID: "sc-1", Kind: "send_chat", Enabled: true, Platform: "twitch", Text: "reply", ReplyToMessageID: "%msgId%"},
				{ID: "ht-1", Kind: "http_request", Enabled: true, Method: "GET", URL: apiSrv.URL, SaveVar: "api", ParseJSON: true},
				{ID: "id-1", Kind: "input_dialog", Enabled: true, Title: "Ask", DefaultValue: "fallbackVal", SaveVar: "dlgVal"},
				{ID: "rp-1", Kind: "run_program", Enabled: true, Approved: false, FilePath: "cmd.exe", ProgramArgs: "/c echo hi"},
				{ID: "dv-1", Kind: "deck_visual", Enabled: true, TargetActionID: "btn-ext", DeckVisual: &config.BotDeckVisualDef{Title: "T1"}},
				{ID: "dv-2", Kind: "deck_visual", Enabled: true, TargetActionID: "btn-ext", DeckVisual: &config.BotDeckVisualDef{Subtitle: "S1"}},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg.Clone() },
		SendChat: func(_ context.Context, _, _, _, replyToMsgID string, _ bool, _ string) error {
			sentReplyID = replyToMsgID
			return nil
		},
	})
	eng.SetHTTPClient(apiSrv.Client())
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-parity", map[string]string{
		"platform": "twitch",
		"user":     "Alice",
		"userId":   "u-1",
		"msgId":    "msg-99",
	})
	require.NoError(t, err)
	require.Equal(t, "Quote one", res.FinalArgs["quote"])
	require.Equal(t, "True", res.FinalArgs["quoteFound"])
	require.Equal(t, "True", res.FinalArgs["quoteDeleted"])
	require.Equal(t, "True", res.FinalArgs["inGroup"])
	require.Equal(t, "!ping", res.FinalArgs["utilCmds"])
	require.Equal(t, "msg-99", sentReplyID)
	require.Equal(t, "Alice", res.FinalArgs["api.user.name"])
	require.Equal(t, "9", res.FinalArgs["api.user.level"])
	require.Equal(t, "fallbackVal", res.FinalArgs["dlgVal"])

	// Sequential deck_visual updates merge title + subtitle cleanly.
	vis, ok := eng.ActionVisual("btn-ext")
	require.True(t, ok)
	require.Equal(t, "T1", vis.Title)
	require.Equal(t, "S1", vis.Subtitle)

	// Command cooldown fires command_cooldown trigger.
	eng.OnEvent(&chat.Event{Kind: chat.EventKindMessage, Platform: "twitch", UserID: "u-1", UserName: "Alice", Text: "!ping"})
	eng.OnEvent(&chat.Event{Kind: chat.EventKindMessage, Platform: "twitch", UserID: "u-1", UserName: "Alice", Text: "!ping"})
	require.Eventually(t, func() bool {
		if gv, gOk := st.GetGlobalVar("cdHit", true); gOk && gv.Value == "!ping" {
			cooldownFired.Store(true)
			return true
		}
		return false
	}, 2*time.Second, 10*time.Millisecond)
	require.True(t, cooldownFired.Load())

	// InputDialog interactive callback & RunProgram opt-in gate checks via direct execution.
	execSt := &execState{args: map[string]string{}, platform: "twitch"}
	eng.bridge.PromptInput = func(_ context.Context, _, _, _ string) (string, bool) {
		return "typed", true
	}
	eng.execInputDialogSubAction(context.Background(), config.BotSubActionDef{Title: "Prompt", DefaultValue: "def", SaveVar: "ans"}, execSt)
	require.Equal(t, "typed", execSt.args["ans"])
	require.Equal(t, "False", execSt.args["inputCanceled"])

	eng.bridge.PromptInput = func(_ context.Context, _, _, def string) (string, bool) {
		return def, false
	}
	eng.execInputDialogSubAction(context.Background(), config.BotSubActionDef{Title: "Prompt", DefaultValue: "def", SaveVar: "ans"}, execSt)
	require.Equal(t, "def", execSt.args["ans"])
	require.Equal(t, "True", execSt.args["inputCanceled"])

	// RunProgram gated unless BOTH AllowRunProgram and Approved are true.
	traceRes := &ActionRunResult{}
	gatedSt := &execState{args: map[string]string{}, trace: traceRes}
	eng.execRunProgramSubAction(context.Background(), cfg.Bot, config.BotSubActionDef{FilePath: "echo", Approved: true}, gatedSt)
	require.Equal(t, StepStatusWarning, traceRes.Steps[0].Status)
}

func TestHTTPRequestAutoContentTypeAndLogging(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	type capturedReq struct {
		Path        string
		ContentType string
		Custom      string
		Body        string
	}
	var mu sync.Mutex
	var got []capturedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, capturedReq{
			Path:        r.URL.Path,
			ContentType: r.Header.Get("Content-Type"),
			Custom:      r.Header.Get("X-Custom"),
			Body:        string(raw),
		})
		mu.Unlock()
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("bad angle"))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID: "act-http-ct", Name: "HTTP Auto CT", Enabled: true,
			SubActions: []config.BotSubActionDef{
				{
					ID: "h-obj", Kind: "http_request", Enabled: true,
					Method: "POST", URL: srv.URL + "/obj",
					Body: `{"angle": %arg0%}`,
				},
				{
					ID: "h-arr", Kind: "http_request", Enabled: true,
					Method: "POST", URL: srv.URL + "/arr",
					Body: `[1, 2, %arg0%]`,
				},
				{
					ID: "h-form", Kind: "http_request", Enabled: true,
					Method: "POST", URL: srv.URL + "/form",
					Body: `angle=%arg0%`,
				},
				{
					ID: "h-override", Kind: "http_request", Enabled: true,
					Method: "POST", URL: srv.URL + "/override",
					Headers: map[string]string{
						"content-type": "text/plain",
						"X-Custom":     "val-%arg0%",
						"   ":          "ignored",
					},
					Body: `{"angle": %arg0%}`,
				},
				{
					ID: "h-fail", Kind: "http_request", Enabled: true,
					Method: "POST", URL: srv.URL + "/fail?api_key=secretToken",
					Body: `{"angle": %arg0%}`,
				},
				{
					ID: "h-get", Kind: "http_request", Enabled: true,
					Method: "GET", URL: srv.URL + "/get",
					Body: `{"angle": %arg0%}`,
				},
				{
					ID: "h-delete", Kind: "http_request", Enabled: true,
					Method: "DELETE", URL: srv.URL + "/delete",
					Body: `{"angle": %arg0%}`,
				},
				{
					ID: "h-empty-ct", Kind: "http_request", Enabled: true,
					Method: "POST", URL: srv.URL + "/empty-ct",
					Headers: map[string]string{"Content-Type": ""},
					Body:    `{"angle": %arg0%}`,
				},
			},
		},
	}

	var logMu sync.Mutex
	var logs []string
	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	})
	eng.SetHTTPClient(srv.Client())
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-http-ct", map[string]string{"arg0": "90"})
	require.NoError(t, err)
	require.Len(t, res.Steps, 8)
	require.Equal(t, StepStatusOK, res.Steps[0].Status)
	require.Equal(t, StepStatusOK, res.Steps[1].Status)
	require.Equal(t, StepStatusOK, res.Steps[2].Status)
	require.Equal(t, StepStatusOK, res.Steps[3].Status)
	require.Equal(t, StepStatusWarning, res.Steps[4].Status)
	require.Equal(t, StepStatusOK, res.Steps[5].Status)
	require.Equal(t, StepStatusOK, res.Steps[6].Status)
	require.Equal(t, StepStatusOK, res.Steps[7].Status)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, got, 8)

	require.Equal(t, "/obj", got[0].Path)
	require.Equal(t, "application/json", got[0].ContentType)
	require.Equal(t, `{"angle":90}`, got[0].Body)

	require.Equal(t, "/arr", got[1].Path)
	require.Equal(t, "application/json", got[1].ContentType)
	require.Equal(t, `[1,2,90]`, got[1].Body)

	require.Equal(t, "/form", got[2].Path)
	require.NotEqual(t, "application/json", got[2].ContentType)
	require.Equal(t, `angle=90`, got[2].Body)

	require.Equal(t, "/override", got[3].Path)
	require.Equal(t, "text/plain", got[3].ContentType)
	require.Equal(t, "val-90", got[3].Custom)
	require.Equal(t, `{"angle": 90}`, got[3].Body)

	require.Equal(t, "/fail", got[4].Path)
	require.Equal(t, "application/json", got[4].ContentType)

	require.Equal(t, "/get", got[5].Path)
	require.NotEqual(t, "application/json", got[5].ContentType)

	require.Equal(t, "/delete", got[6].Path)
	require.NotEqual(t, "application/json", got[6].ContentType)

	require.Equal(t, "/empty-ct", got[7].Path)
	require.Equal(t, "", got[7].ContentType)

	logMu.Lock()
	defer logMu.Unlock()
	require.Len(t, logs, 1)
	require.Contains(t, logs[0], "400")
	require.Contains(t, logs[0], "bad angle")
	require.NotContains(t, logs[0], "secretToken")
	require.Contains(t, logs[0], "?[REDACTED]")

	redactedUpper := sanitizeBotLogError("HTTPS://user:myPass@example.test/hook?api_key=myToken")
	require.NotContains(t, redactedUpper, "myPass")
	require.NotContains(t, redactedUpper, "myToken")
	require.Contains(t, redactedUpper, "REDACTED@example.test/[REDACTED]?[REDACTED]")
}

func TestJSONAwareUnquotedPlaceholderEscaping(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	require.NoError(t, st.SetGlobalVar("deaths", "int", "7", false))

	eng := NewEngine(st, HostBridge{})
	defer func() { _ = eng.Close() }()

	makeState := func(args map[string]string) *execState {
		return &execState{args: args}
	}

	// 1. Valid numeric unquoted placeholder stays a JSON number.
	got := eng.interpolateJSONAware(`{"angle": %arg0%}`, makeState(map[string]string{"arg0": "90"}))
	require.Equal(t, `{"angle":90}`, got)

	// 2. Injection attempt cannot add keys or break JSON; encoded as escaped string.
	got = eng.interpolateJSONAware(`{"angle": %arg0%}`, makeState(map[string]string{"arg0": `90,"extra":true`}))
	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &parsed))
	require.Len(t, parsed, 1)
	require.Equal(t, `90,"extra":true`, parsed["angle"])

	// 3. Mixed unquoted + quoted template keeps numeric primitive AND escapes quoted string.
	rawUser := "a\"b\\c\nd"
	got = eng.interpolateJSONAware(`{"angle": %arg0%, "user": "%user%"}`, makeState(map[string]string{
		"arg0": "90",
		"user": rawUser,
	}))
	parsed = nil
	require.NoError(t, json.Unmarshal([]byte(got), &parsed))
	require.Len(t, parsed, 2)
	require.Equal(t, float64(90), parsed["angle"])
	require.Equal(t, rawUser, parsed["user"])

	// 4. Valid JSON primitives emit natively.
	primCases := []struct {
		val  string
		want string
	}{
		{"true", `{"v":true}`},
		{"false", `{"v":false}`},
		{"null", `{"v":null}`},
		{"0", `{"v":0}`},
		{"-12.5", `{"v":-12.5}`},
		{"1.5e2", `{"v":1.5e2}`},
	}
	for _, tc := range primCases {
		require.Equal(t, tc.want, eng.interpolateJSONAware(`{"v": %v%}`, makeState(map[string]string{"v": tc.val})), "val=%q", tc.val)
	}

	// 5. Invalid JSON numbers, empty/unresolved tokens, and object injection encode as JSON strings.
	strCases := []struct {
		tmpl string
		args map[string]string
		want string
	}{
		{`{"v": %v%}`, map[string]string{"v": "090"}, "090"},
		{`{"v": %v%}`, map[string]string{"v": "+90"}, "+90"},
		{`{"v": %v%}`, map[string]string{"v": "NaN"}, "NaN"},
		{`{"v": %v%}`, map[string]string{"v": "Infinity"}, "Infinity"},
		{`{"v": %v%}`, map[string]string{"v": ""}, ""},
		{`{"v": %missing%}`, map[string]string{}, "%missing%"},
		{`{"v": %v%}`, map[string]string{"v": `{"a":1}`}, `{"a":1}`},
	}
	for _, tc := range strCases {
		out := eng.interpolateJSONAware(tc.tmpl, makeState(tc.args))
		var obj map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &obj), "tmpl=%q args=%v out=%q", tc.tmpl, tc.args, out)
		require.Len(t, obj, 1)
		s, ok := obj["v"].(string)
		require.True(t, ok, "expected string for tmpl=%q args=%v, got %T (%v)", tc.tmpl, tc.args, obj["v"], obj["v"])
		require.Equal(t, tc.want, s)
	}

	// 6. Unquoted ~global~ and $math(...)$ emit as JSON numbers.
	require.Equal(t, `{"deaths":7}`, eng.interpolateJSONAware(`{"deaths": ~deaths~}`, makeState(map[string]string{})))
	require.Equal(t, `{"double":180}`, eng.interpolateJSONAware(`{"double": $math(%arg0% * 2)$}`, makeState(map[string]string{"arg0": "90"})))

	// 7. Sentinel-collision resistance: literal, \uXXXX-escaped literal, and runtime values stay untouched.
	got = eng.interpolateJSONAware(`{"lit":"__TC_JSON_PH_0__","esc":"\u005f_TC_JSON_PH_0__","val":"%v%","n":%arg0%}`, makeState(map[string]string{
		"v":    "__TC_JSON_PH_0__",
		"arg0": "42",
	}))
	var colObj map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &colObj))
	require.Equal(t, "__TC_JSON_PH_0__", colObj["lit"])
	require.Equal(t, "__TC_JSON_PH_0__", colObj["esc"])
	require.Equal(t, "__TC_JSON_PH_0__", colObj["val"])
	require.Equal(t, float64(42), colObj["n"])
}
