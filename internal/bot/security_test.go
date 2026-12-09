package bot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func TestFileIOSecurityBoundaries(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	root := t.TempDir()
	botDataDir := filepath.Join(root, "bot-data")
	notesDir := filepath.Join(root, "notes")
	require.NoError(t, os.MkdirAll(botDataDir, 0o755))
	require.NoError(t, os.MkdirAll(notesDir, 0o755))

	secretFile := filepath.Join(root, "secret.txt")
	require.NoError(t, os.WriteFile(secretFile, []byte("top-secret"), 0o600))
	insideFile := filepath.Join(botDataDir, "safe.txt")
	require.NoError(t, os.WriteFile(insideFile, []byte("hello-safe"), 0o600))

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "file-sec",
			Name:    "File Security",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				// 1. Relative traversal escaping BotDataDir must be blocked.
				{ID: "rel-escape", Kind: "file_io", Enabled: true, Operation: "read_text", FilePath: filepath.Join("..", "secret.txt"), SaveVar: "leakedRel"},
				// 2. Relative template interpolated to an absolute path must be blocked.
				{ID: "rel-abs", Kind: "file_io", Enabled: true, Operation: "read_text", FilePath: "%userInput%", SaveVar: "leakedAbs"},
				// 3. Absolute template with %var% escaping its static base dir must be blocked.
				{ID: "abs-escape", Kind: "file_io", Enabled: true, Operation: "read_text", FilePath: filepath.Join(notesDir, "%evilName%.txt"), SaveVar: "leakedTpl"},
				// 4. Valid relative path inside BotDataDir succeeds.
				{ID: "rel-ok", Kind: "file_io", Enabled: true, Operation: "read_text", FilePath: "safe.txt", SaveVar: "safeRel"},
				// 5. Literal absolute path without %var% succeeds.
				{ID: "abs-ok", Kind: "file_io", Enabled: true, Operation: "read_text", FilePath: secretFile, SaveVar: "literalAbs"},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig:  func() *config.Config { return cfg },
		BotDataDir: botDataDir,
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "file-sec", map[string]string{
		"userInput": secretFile,
		"evilName":  filepath.Join("..", "secret"),
	})
	require.NoError(t, err)
	require.Empty(t, res.FinalArgs["leakedRel"])
	require.Empty(t, res.FinalArgs["leakedAbs"])
	require.Empty(t, res.FinalArgs["leakedTpl"])
	require.Equal(t, "hello-safe", res.FinalArgs["safeRel"])
	require.Equal(t, "top-secret", res.FinalArgs["literalAbs"])

	require.Len(t, res.Steps, 5)
	require.Equal(t, StepStatusError, res.Steps[0].Status)
	require.Equal(t, StepStatusError, res.Steps[1].Status)
	require.Equal(t, StepStatusError, res.Steps[2].Status)
	require.Equal(t, StepStatusOK, res.Steps[3].Status)
	require.Equal(t, StepStatusOK, res.Steps[4].Status)
}

func TestRunProgramSecurityHardening(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.AllowRunProgram = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "prog-sec",
			Name:    "Program Security",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				{ID: "interp-prog", Kind: "run_program", Enabled: true, Approved: true, FilePath: "%customBin%", ProgramArgs: "hi"},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "prog-sec", map[string]string{
		"customBin": "/bin/echo",
	})
	require.NoError(t, err)
	require.Len(t, res.Steps, 1)
	require.Equal(t, StepStatusWarning, res.Steps[0].Status)
	require.Contains(t, res.Steps[0].Detail, "cannot contain variable placeholders")

	// Splitting before interpolation keeps spaces/quotes inside a single argv token.
	gotArgs := splitAndInterpolateProgramArgs(`--user %user% --msg "%rawInput%"`, func(tok string) string {
		switch tok {
		case "%user%":
			return "alice --admin"
		case "%rawInput%":
			return `hello "world" --flag`
		default:
			return tok
		}
	})
	require.Equal(t, []string{"--user", "alice --admin", "--msg", `hello "world" --flag`}, gotArgs)
}

func TestHTTPRequestAuthorityProtection(t *testing.T) {
	t.Parallel()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var hitCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitCount.Add(1)
		_, _ = w.Write([]byte("ok:" + r.URL.Path + "?" + r.URL.RawQuery))
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "http-sec",
			Name:    "HTTP Security",
			Enabled: true,
			SubActions: []config.BotSubActionDef{
				// Authority override via userinfo injection (no '@' in template authority) must be blocked.
				{ID: "auth-hijack", Kind: "http_request", Enabled: true, Method: "GET", URL: "https://api.example.com%user%", SaveVar: "badRes"},
				// Subdomain placeholder injecting '@' userinfo + '#' must also be blocked.
				{ID: "sub-hijack", Kind: "http_request", Enabled: true, Method: "GET", URL: "https://%sub%.example.com/items", SaveVar: "badSubRes"},
				// Control character injection must be blocked.
				{ID: "crlf-inject", Kind: "http_request", Enabled: true, Method: "GET", URL: srv.URL + "/%badQuery%", SaveVar: "crlfRes"},
				// Normal path/query interpolation succeeds.
				{ID: "ok-req", Kind: "http_request", Enabled: true, Method: "GET", URL: srv.URL + "/items/%item%?q=%q%", SaveVar: "goodRes"},
			},
		},
	}

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
	})
	defer func() { _ = eng.Close() }()

	res, err := eng.TestActionByID(context.Background(), "http-sec", map[string]string{
		"user":     "@127.0.0.1:8765/api/panic",
		"sub":      "foo@127.0.0.1:8765#",
		"badQuery": "foo\r\nX-Injected: 1",
		"item":     "42",
		"q":        "hello",
	})
	require.NoError(t, err)
	require.Equal(t, int32(1), hitCount.Load())
	require.Empty(t, res.FinalArgs["badRes"])
	require.Empty(t, res.FinalArgs["badSubRes"])
	require.Empty(t, res.FinalArgs["crlfRes"])
	require.Equal(t, "ok:/items/42?q=hello", res.FinalArgs["goodRes"])

	require.Len(t, res.Steps, 4)
	require.Equal(t, StepStatusWarning, res.Steps[0].Status)
	require.Contains(t, res.Steps[0].Detail, "Blocked:")
	require.Equal(t, StepStatusWarning, res.Steps[1].Status)
	require.Contains(t, res.Steps[1].Detail, "Blocked:")
	require.Equal(t, StepStatusWarning, res.Steps[2].Status)
	require.Equal(t, StepStatusOK, res.Steps[3].Status)
}
