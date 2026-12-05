package migrations

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
)

func TestVirtualAutoSortKeepsExistingOrderByHand(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "virtual-auto-sort.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:17]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	if err := primary.Exec("INSERT INTO virtual_models (id, name, name_key, description, instruction, disabled, version, created_at, updated_at) VALUES ('mine', 'Mine', 'mine', '', '', false, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)").Error; err != nil {
		t.Fatalf("insert virtual model: %v", err)
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("apply virtual auto sort migration: %v", err)
	}
	var autoSort bool
	if err := primary.Raw("SELECT auto_sort FROM virtual_models WHERE id = 'mine'").Scan(&autoSort).Error; err != nil {
		t.Fatalf("read auto_sort: %v", err)
	}
	if autoSort {
		t.Fatal("existing virtual model sorts automatically, want its order by hand kept")
	}
}
