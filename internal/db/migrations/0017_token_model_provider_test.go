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

func TestTokenModelProviderKeepsRowsOfExistingProviders(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "token-model-provider.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:15]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for _, id := range []string{"kept", "custom:local"} {
		instance := providerInstanceSnapshot{ID: id, Name: id, TypeKey: "demo", CreatedAt: now, UpdatedAt: now}
		if err := query.Create(ctx, primary, &instance); err != nil {
			t.Fatalf("insert provider %s: %v", id, err)
		}
	}
	token := routerTokenSnapshot{ID: "token", Name: "token", TokenHash: "hash", CreatedAt: now}
	if err := query.Create(ctx, primary, &token); err != nil {
		t.Fatalf("insert token: %v", err)
	}
	rows := []tokenAllowedModelSnapshot{
		{TokenID: "token", ModelID: "kept/model"},
		{TokenID: "token", ModelID: "custom:local/org/model"},
		{TokenID: "token", ModelID: "removed/model"},
		{TokenID: "token", ModelID: "no-separator"},
		{TokenID: "token", ModelID: "kept/"},
	}
	if err := query.CreateInBatches(ctx, primary, &rows, len(rows)); err != nil {
		t.Fatalf("insert allowed models: %v", err)
	}

	if err := migrate.Run(ctx, primary, RegistryDatabase[:16]); err != nil {
		t.Fatalf("apply token model provider migration: %v", err)
	}

	migrated, err := query.Find[tokenAllowedModelProviderSnapshot](ctx, primary)
	if err != nil {
		t.Fatalf("read allowed models: %v", err)
	}
	got := map[string]string{}
	for _, row := range migrated {
		got[row.ModelID] = row.ProviderID
	}
	want := map[string]string{"kept/model": "kept", "custom:local/org/model": "custom:local"}
	if len(got) != len(want) || got["kept/model"] != "kept" || got["custom:local/org/model"] != "custom:local" {
		t.Fatalf("allowed models: got %v, want %v", got, want)
	}

	if _, err := query.Delete[providerInstanceSnapshot](ctx, primary, clause.Eq{Column: "id", Value: "kept"}); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	remaining, err := query.Find[tokenAllowedModelProviderSnapshot](ctx, primary)
	if err != nil {
		t.Fatalf("read allowed models after delete: %v", err)
	}
	if len(remaining) != 1 || remaining[0].ProviderID != "custom:local" {
		t.Fatalf("provider delete must cascade: got %+v", remaining)
	}
}
