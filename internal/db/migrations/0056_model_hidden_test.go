package migrations

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
)

func TestModelHiddenDefaultsExistingRowsVisible(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "model-hidden.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:36]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	if err := primary.Exec("INSERT INTO provider_instances (id, name, type_key, disable_failed_credentials, disabled, disabled_by, disabled_reason, is_ui_readonly, is_ui_hidden, icon_url, created_at, updated_at) VALUES ('p1', 'Provider', 'custom', false, false, '', '', false, false, '', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)").Error; err != nil {
		t.Fatalf("insert provider instance: %v", err)
	}
	if err := primary.Exec("INSERT INTO model_overrides (provider_id, model_name, disabled, custom, display_name) VALUES ('p1', 'm1', false, false, '')").Error; err != nil {
		t.Fatalf("insert model override: %v", err)
	}
	if err := primary.Exec("INSERT INTO virtual_models (id, name, name_key, description, instruction, disabled, auto_sort, version, created_at, updated_at) VALUES ('vm1', 'VM', 'vm', '', '', false, false, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)").Error; err != nil {
		t.Fatalf("insert virtual model: %v", err)
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("apply model hidden migration: %v", err)
	}
	var overrideHidden bool
	if err := primary.Raw("SELECT hidden FROM model_overrides WHERE provider_id = 'p1' AND model_name = 'm1'").Scan(&overrideHidden).Error; err != nil {
		t.Fatalf("read model_overrides.hidden: %v", err)
	}
	if overrideHidden {
		t.Fatal("existing model override became hidden, want false")
	}
	var virtualHidden bool
	if err := primary.Raw("SELECT hidden FROM virtual_models WHERE id = 'vm1'").Scan(&virtualHidden).Error; err != nil {
		t.Fatalf("read virtual_models.hidden: %v", err)
	}
	if virtualHidden {
		t.Fatal("existing virtual model became hidden, want false")
	}
}
