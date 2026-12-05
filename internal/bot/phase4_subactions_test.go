package bot

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func TestPhase4FileIOBotControlRandomGroupCommentAndCSharpSaveVar(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	tmpDir := t.TempDir()
	quotesFile := filepath.Join(tmpDir, "quotes.txt")
	require.NoError(t, os.WriteFile(quotesFile, []byte("alpha\nbeta\ngamma\n"), 0o644))
	outFile := filepath.Join(tmpDir, "sub", "out.txt")

	var logged []string
	var bcReqs []BotControlRequest

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.CSharpScripts = []config.BotCSharpScriptDef{
		{ID: "cs-bool", Name: "BoolCheck", Code: "public class CPHInline { public bool Check() => false; }"},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-p4-rt",
			Name:    "Phase 4 Runtime",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "s-cmt", Kind: "comment", Enabled: true, Text: "Trace only %user%"},
				{ID: "s-log", Kind: "comment", Enabled: true, Operation: "log", Text: "Hello %user%"},
				{ID: "s-f1", Kind: "file_io", Enabled: true, Operation: "read_random_line", FilePath: quotesFile, SaveVar: "picked"},
				{ID: "s-f2", Kind: "file_io", Enabled: true, Operation: "read_line", FilePath: quotesFile, Value: "1", SaveVar: "secondLine"},
				{ID: "s-f3", Kind: "file_io", Enabled: true, Operation: "write_line", FilePath: outFile, Text: "first"},
				{ID: "s-f4", Kind: "file_io", Enabled: true, Operation: "append_line", FilePath: outFile, Text: "second"},
				{ID: "s-f5", Kind: "file_io", Enabled: true, Operation: "read_lines", FilePath: outFile, SaveVar: "allOut"},
				{ID: "s-bc1", Kind: "bot_control", Enabled: true, Operation: "add_user_to_group", Target: "VIPs", Platform: "twitch", Key: "alice"},
				{ID: "s-bc2", Kind: "bot_control", Enabled: true, Operation: "set_action_enabled", Target: "Other", Mode: "disable"},
				{ID: "s-bc3", Kind: "bot_control", Enabled: true, Operation: "pause_queue", Target: "default"},
				{ID: "s-bc4", Kind: "bot_control", Enabled: true, Operation: "resume_queue", Target: "default"},
				{
					ID:      "s-rg",
					Kind:    "random_group",
					Enabled: true,
					SubActions: []config.BotSubActionDef{
						{ID: "rg-off", Kind: "set_var", Enabled: false, Weight: 100, Scope: "arg", Key: "rgPicked", Value: "disabled"},
						{ID: "rg-on", Kind: "set_var", Enabled: true, Weight: 5, Scope: "arg", Key: "rgPicked", Value: "chosen"},
					},
				},
				{
					ID:             "s-cs",
					Kind:           "plugin_action",
					Enabled:        true,
					PluginUUID:     "com.mrpoundsign.towncrier.sbcompat",
					PluginActionID: "run_csharp_method",
					Params: map[string]string{
						"script_id":       "cs-bool",
						"method":          "Check",
						"save_result_var": "checkOk",
					},
				},
				{ID: "s-after", Kind: "set_var", Enabled: true, Scope: "arg", Key: "ranAfter", Value: "yes"},
			},
		},
	}

	eng := NewEngine(store, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		Logf:      func(format string, args ...any) { logged = append(logged, format) },
		BotControl: func(req BotControlRequest) (bool, error) {
			bcReqs = append(bcReqs, req)
			return true, nil
		},
		RunPluginAction: func(ctx context.Context, pluginUUID, actionID string, args *pluginv1.ActionArgs) (bool, *pluginv1.ActionArgs, error) {
			return false, &pluginv1.ActionArgs{Args: map[string]*pluginv1.ActionValue{}}, nil
		},
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "act-p4-rt", map[string]string{"user": "Alice"})
	require.NoError(t, err)
	require.NotNil(t, res)

	// Verify file I/O results.
	require.Contains(t, []string{"alpha", "beta", "gamma"}, res.FinalArgs["picked"])
	require.Equal(t, "3", res.FinalArgs["lineCount"])
	require.Equal(t, "beta", res.FinalArgs["secondLine"])
	require.Equal(t, "firstsecond", res.FinalArgs["allOut"])

	// Verify append_line after write_line wrote a newline.
	writtenBytes, err := os.ReadFile(outFile)
	require.NoError(t, err)
	require.Equal(t, "firstsecond\n", string(writtenBytes))

	// Verify random_group picked the enabled branch and skipped disabled branch.
	require.Equal(t, "chosen", res.FinalArgs["rgPicked"])

	// Verify save_result_var captured false without stopping the action chain.
	require.Equal(t, "false", res.FinalArgs["checkOk"])
	require.Equal(t, "yes", res.FinalArgs["ranAfter"])

	// Verify user group mutation and BotControl callback.
	require.True(t, store.IsUserInGroupByName("VIPs", "twitch", "alice"))
	require.Equal(t, []BotControlRequest{{Operation: "set_action_enabled", Target: "Other", Mode: "disable"}}, bcReqs)
	require.NotEmpty(t, logged)
}
