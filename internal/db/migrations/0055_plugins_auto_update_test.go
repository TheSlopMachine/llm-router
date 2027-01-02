package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
)

func TestPluginsAutoUpdateMigrationAddsColumnWithDefault(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "plugins-auto-update.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:35]); err != nil {
		t.Fatalf("migrate through v35: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	seed := instanceBeforePluginsAutoUpdateSnapshot{
		ID: 1, DisableTelemetry: true, ModelsFilter: "enabled",
		DirectIPv6: true, MaxUploadBytes: 64 << 20, FetchRemoteURLs: true,
		TimeZone: "Europe/Berlin", WeekStart: 1, LogLevel: "debug", UpdatedAt: now,
	}
	if err := query.Create(ctx, primary, &seed); err != nil {
		t.Fatalf("seed instance_settings: %v", err)
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("migrate through v36: %v", err)
	}
	var got instanceWithPluginsAutoUpdateSnapshot
	if err := primary.Table("instance_settings").First(&got, 1).Error; err != nil {
		t.Fatalf("read migrated row: %v", err)
	}
	if got.PluginsAutoUpdate {
		t.Fatal("plugins_auto_update = true, want false")
	}
	if !got.FetchRemoteURLs || got.MaxUploadBytes != 64<<20 || !got.DirectIPv6 || got.ModelsFilter != "enabled" || got.LogLevel != "debug" {
		t.Fatalf("existing settings lost: %+v", got)
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("re-run migrate through v36: %v", err)
	}
}
