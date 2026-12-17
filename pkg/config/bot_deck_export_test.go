package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMigratesBotDeckExportsOnce(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	rawJSON := `{
  "version": 2,
  "bot": {
    "enabled": true,
    "actions": [
      {
        "id": "act-default-visual",
        "name": "Default Visual Action",
        "enabled": true,
        "deck_visual": {
          "title": "MIC",
          "icon": "mic"
        }
      },
      {
        "id": "act-self-step",
        "name": "Self Visual Step",
        "enabled": true,
        "sub_actions": [
          {
            "id": "sa-self",
            "kind": "deck_visual",
            "enabled": true,
            "deck_visual": {
              "title": "SELF"
            }
          }
        ]
      },
      {
        "id": "act-targeted-id",
        "name": "Targeted By ID",
        "enabled": true
      },
      {
        "id": "act-targeted-name",
        "name": "Targeted By Name",
        "enabled": true
      },
      {
        "id": "act-caller",
        "name": "Caller Action",
        "enabled": true,
        "sub_actions": [
          {
            "id": "sa-branch",
            "kind": "if_else",
            "enabled": true,
            "then_sub_actions": [
              {
                "id": "sa-target-id",
                "kind": "deck_visual",
                "enabled": true,
                "target_action_id": "act-targeted-id",
                "deck_visual": {
                  "subtitle": "LIVE"
                }
              }
            ],
            "else_sub_actions": [
              {
                "id": "sa-target-name",
                "kind": "deck_visual",
                "enabled": true,
                "target_action_id": "targeted by name",
                "deck_visual": {
                  "color": "#22C55E"
                }
              }
            ]
          }
        ]
      },
      {
        "id": "act-library",
        "name": "Internal Helper",
        "enabled": true,
        "sub_actions": [
          {
            "id": "sa-lib",
            "kind": "set_var",
            "enabled": true,
            "key": "helper",
            "value": "1"
          }
        ]
      }
    ]
  }
}`
	if err := os.WriteFile(cfgPath, []byte(rawJSON), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !loaded.Bot.DeckExportMigrated {
		t.Fatal("expected DeckExportMigrated = true after Load")
	}

	byID := make(map[string]BotActionDef, len(loaded.Bot.Actions))
	for _, a := range loaded.Bot.Actions {
		byID[a.ID] = a
	}

	for _, id := range []string{"act-default-visual", "act-self-step", "act-targeted-id", "act-targeted-name"} {
		if !byID[id].ExposeToDeck {
			t.Errorf("expected %s to migrate to ExposeToDeck = true", id)
		}
	}
	for _, id := range []string{"act-caller", "act-library"} {
		if byID[id].ExposeToDeck {
			t.Errorf("expected %s to remain ExposeToDeck = false", id)
		}
	}

	// Explicitly uncheck a visual action and verify reloading preserves false.
	for i := range loaded.Bot.Actions {
		if loaded.Bot.Actions[i].ID == "act-default-visual" {
			loaded.Bot.Actions[i].ExposeToDeck = false
		}
	}
	if err := Save(cfgPath, loaded); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() reload error = %v", err)
	}
	for _, a := range reloaded.Bot.Actions {
		if a.ID == "act-default-visual" && a.ExposeToDeck {
			t.Fatal("expected user-unchecked ExposeToDeck = false to persist across reload")
		}
	}
}
