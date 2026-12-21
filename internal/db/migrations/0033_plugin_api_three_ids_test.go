package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm/clause"
)

func TestPluginIDPartsFoldToTheThreeForm(t *testing.T) {
	cases := map[string]string{
		"TheSlopMachine/Monosans-Proxy-List": "theslopmachine/monosans-proxy-list",
		"TheSlopMachine/Z.ai":                "theslopmachine/z-ai",
		"llm-router/OpenRouter":              "llm-router/openrouter",
		"llm-router/chat-mock":               "llm-router/chat-mock",
		"no-slash":                           "",
		"Owner/!!!":                          "",
	}
	for id, want := range cases {
		if got := pluginThreeID(id); got != want {
			t.Errorf("pluginThreeID(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestPluginAPIThreeIDsMovesPluginsAndTheirRows(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "plugin-ids.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:24]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	plugins := []pluginThreeIDSnapshot{
		{ID: "TheSlopMachine/Z.ai", DisplayName: "Z.ai", Author: "TheSlopMachine", Version: "1.1.0", PluginAPIVersion: "2.4.0", Source: []byte("old"), InstalledAt: now, UpdatedAt: now},
		{ID: "Tester/Taken", DisplayName: "Taken", Author: "Tester", Version: "1.0.0", PluginAPIVersion: "2.0.0", Source: []byte("old"), InstalledAt: now, UpdatedAt: now},
		{ID: "tester/taken", DisplayName: "Taken", Author: "tester", Version: "3.0.0", PluginAPIVersion: "3.0.0", Source: []byte("new"), InstalledAt: now, UpdatedAt: now},
	}
	if err := query.CreateInBatches(ctx, primary, &plugins, len(plugins)); err != nil {
		t.Fatalf("insert plugins: %v", err)
	}
	host := pluginAllowHostIdentitySnapshot{PluginID: "TheSlopMachine/Z.ai", Host: "api.z.ai"}
	if err := query.Create(ctx, primary, &host); err != nil {
		t.Fatalf("insert host: %v", err)
	}
	stored := pluginStorageIdentitySnapshot{PluginID: "TheSlopMachine/Z.ai", Scope: "state", Key: "cursor", Value: []byte(`"x"`)}
	if err := query.Create(ctx, primary, &stored); err != nil {
		t.Fatalf("insert storage: %v", err)
	}

	if err := migrate.Run(ctx, primary, RegistryDatabase[:25]); err != nil {
		t.Fatalf("apply id migration: %v", err)
	}

	moved, err := query.First[pluginThreeIDSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "theslopmachine/z-ai"})
	if err != nil || moved.Author != "theslopmachine" || string(moved.Source) != "old" {
		t.Fatalf("moved plugin = %+v, err=%v", moved, err)
	}
	if _, err := query.First[pluginThreeIDSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "TheSlopMachine/Z.ai"}); err == nil {
		t.Fatal("the old plugin row survives")
	}
	if hosts, err := query.Find[pluginAllowHostIdentitySnapshot](ctx, primary, clause.Eq{Column: "plugin_id", Value: "theslopmachine/z-ai"}); err != nil || len(hosts) != 1 {
		t.Fatalf("hosts = %+v, err=%v", hosts, err)
	}
	if rows, err := query.Find[pluginStorageIdentitySnapshot](ctx, primary, clause.Eq{Column: "plugin_id", Value: "theslopmachine/z-ai"}); err != nil || len(rows) != 1 {
		t.Fatalf("storage = %+v, err=%v", rows, err)
	}
	if _, err := query.First[pluginThreeIDSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "Tester/Taken"}); err != nil {
		t.Fatalf("a plugin whose new id is taken must stay: %v", err)
	}
}
