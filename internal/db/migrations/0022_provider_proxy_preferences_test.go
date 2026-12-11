package migrations

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
)

func TestProviderProxyPreferencesMigrationDefaults(t *testing.T) {
	ctx := context.Background()
	primary := openIdentityHandle(t, filepath.Join(t.TempDir(), "provider-proxy-prefs.sqlite3"))
	if err := migrate.Run(ctx, primary, RegistryDatabase[:18]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	if err := primary.Exec("INSERT INTO provider_instances (id, name, type_key, disable_failed_credentials, disabled, disabled_by, disabled_reason, is_ui_readonly, is_ui_hidden, icon_url, created_at, updated_at) VALUES ('custom', 'Custom', 'custom', false, false, '', '', false, false, '', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)").Error; err != nil {
		t.Fatalf("insert provider: %v", err)
	}
	if err := migrate.Run(ctx, primary, RegistryDatabase); err != nil {
		t.Fatalf("apply provider proxy preferences migration: %v", err)
	}
	var row struct {
		ProxyFallback         string
		ProxyStickyTTLSeconds int
	}
	if err := primary.Raw("SELECT proxy_fallback, proxy_sticky_ttl_seconds FROM provider_instances WHERE id = 'custom'").Scan(&row).Error; err != nil {
		t.Fatalf("read proxy columns: %v", err)
	}
	if row.ProxyFallback != "" || row.ProxyStickyTTLSeconds != 0 {
		t.Fatalf("unexpected defaults: %+v", row)
	}
}
