package migrations

import (
	"path/filepath"
	"testing"
)

func TestModelAccountStatusMigration(t *testing.T) {
	cache := openIdentityHandle(t, filepath.Join(t.TempDir(), "cache.sqlite3"))
	migrator := cache.Migrator()
	if err := migrator.CreateTable(&cacheCredentialBlock{}); err != nil {
		t.Fatalf("create credential_blocks: %v", err)
	}
	if err := upCacheModelAccountStatus(cache); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := upCacheModelAccountStatus(cache); err != nil {
		t.Fatalf("re-run migrate: %v", err)
	}
	if !migrator.HasColumn(&cacheCredentialBlockCodeColumn{}, "code") {
		t.Fatal("credential_blocks has no code column")
	}
	if !migrator.HasTable("model_check_states") {
		t.Fatal("model_check_states table was not created")
	}
}
