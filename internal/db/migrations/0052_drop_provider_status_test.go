package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
)

func TestDropProviderStatusMigrationDropsColumnAndKeepsChildren(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "drop-provider-status.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:33]); err != nil {
		t.Fatalf("migrate through v33: %v", err)
	}
	if !primary.Migrator().HasColumn(&providerStatusSnapshot{}, "status_json") {
		t.Fatal("status_json missing before version 34")
	}
	now := time.Now().UTC().Truncate(time.Second)
	instance := providerInstanceSnapshot{ID: "demo", Name: "Demo", TypeKey: "demo", CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, primary, &instance); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	child := modelOverrideSnapshot{ProviderID: "demo", ModelName: "gpt-4o", Disabled: false, Custom: false, DisplayName: "GPT-4o"}
	if err := query.Create(ctx, primary, &child); err != nil {
		t.Fatalf("seed child row: %v", err)
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("migrate through v34: %v", err)
	}
	if primary.Migrator().HasColumn(&providerStatusSnapshot{}, "status_json") {
		t.Fatal("status_json remains after version 34")
	}
	count, err := query.Count[modelOverrideSnapshot](ctx, primary)
	if err != nil {
		t.Fatalf("count child rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("child rows after version 34 = %d, want 1", count)
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("re-run migrate through v34: %v", err)
	}
}
