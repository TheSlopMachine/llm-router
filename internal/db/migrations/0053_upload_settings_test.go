package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
)

func TestUploadSettingsMigrationAddsColumnsWithDefaults(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "upload-settings.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:34]); err != nil {
		t.Fatalf("migrate through v34: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	seed := instanceBeforeUploadSettingsSnapshot{
		ID: 1, DisableTelemetry: true, ModelsFilter: "enabled",
		DirectIPv6: true, TimeZone: "Europe/Berlin", WeekStart: 1, LogLevel: "debug", UpdatedAt: now,
	}
	if err := query.Create(ctx, primary, &seed); err != nil {
		t.Fatalf("seed instance_settings: %v", err)
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("migrate through v35: %v", err)
	}
	var got instanceWithUploadSettingsSnapshot
	if err := primary.Table("instance_settings").First(&got, 1).Error; err != nil {
		t.Fatalf("read migrated row: %v", err)
	}
	if got.MaxUploadBytes != defaultMaxUploadBytesMigration {
		t.Fatalf("max_upload_bytes = %d, want %d", got.MaxUploadBytes, defaultMaxUploadBytesMigration)
	}
	if got.FetchRemoteURLs {
		t.Fatal("fetch_remote_urls = true, want false")
	}
	if !got.DirectIPv6 || got.ModelsFilter != "enabled" || got.LogLevel != "debug" {
		t.Fatalf("existing settings lost: %+v", got)
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("re-run migrate through v35: %v", err)
	}
}
