package migrations

import (
	"context"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
)

func TestLiftProviderSystemDisableKeepsAdminDisables(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "lift-system-disable.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:16]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for _, row := range []providerInstanceSnapshot{
		{ID: "system", Name: "system", TypeKey: "demo", Disabled: true, DisabledBy: "system", DisabledReason: "doctor: no backend", DisabledAt: &now, CreatedAt: now, UpdatedAt: now},
		{ID: "admin", Name: "admin", TypeKey: "demo", Disabled: true, DisabledBy: "admin", DisabledAt: &now, CreatedAt: now, UpdatedAt: now},
		{ID: "enabled", Name: "enabled", TypeKey: "demo", CreatedAt: now, UpdatedAt: now},
	} {
		if err := query.Create(ctx, primary, &row); err != nil {
			t.Fatalf("insert provider %s: %v", row.ID, err)
		}
	}

	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("apply lift migration: %v", err)
	}

	providers, err := query.Find[providerInstanceSnapshot](ctx, primary)
	if err != nil {
		t.Fatalf("read providers: %v", err)
	}
	disabled := []string{}
	for _, row := range providers {
		if row.Disabled {
			disabled = append(disabled, row.ID)
		}
		if row.ID == "system" && (row.DisabledBy != "" || row.DisabledReason != "" || row.DisabledAt != nil) {
			t.Fatalf("lifted provider keeps disable metadata: %+v", row)
		}
	}
	sort.Strings(disabled)
	if len(disabled) != 1 || disabled[0] != "admin" {
		t.Fatalf("disabled providers: got %v, want [admin]", disabled)
	}
}
