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

func TestPluginDockerBudgetsMigrationCreatesTable(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "plugin-docker-budgets.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:31]); err != nil {
		t.Fatalf("migrate through v31: %v", err)
	}
	if primary.Migrator().HasTable("plugin_docker_budgets") {
		t.Fatal("plugin_docker_budgets exists before version 32")
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("migrate through v32: %v", err)
	}
	if !primary.Migrator().HasTable("plugin_docker_budgets") {
		t.Fatal("plugin_docker_budgets missing after version 32")
	}
	now := time.Now().UTC()
	plugin := pluginThreeIDSnapshot{ID: "tester/budget", DisplayName: "Budget", Author: "tester", Version: "1.0.0", PluginAPIVersion: "3.0.0", Source: []byte("return {}"), Declarations: map[string]any{}, InstalledAt: now, UpdatedAt: now}
	if err := query.Create(ctx, primary, &plugin); err != nil {
		t.Fatalf("seed plugin: %v", err)
	}
	row := pluginDockerBudgetSnapshot{PluginID: plugin.ID, CPUMillicores: 2000, MemoryBytes: 1 << 30, UpdatedAt: now}
	if err := query.Create(ctx, primary, &row); err != nil {
		t.Fatalf("seed budget: %v", err)
	}
	if _, err := query.Delete[pluginThreeIDSnapshot](ctx, primary, clause.Eq{Column: "id", Value: plugin.ID}); err != nil {
		t.Fatalf("delete plugin: %v", err)
	}
	count, err := query.Count[pluginDockerBudgetSnapshot](ctx, primary)
	if err != nil {
		t.Fatalf("count budgets: %v", err)
	}
	if count != 0 {
		t.Fatalf("budgets hold %d rows after plugin delete, want 0", count)
	}
}
