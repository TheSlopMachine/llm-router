package migrations

import (
	"path/filepath"
	"testing"
)

func TestCredentialBlocksReplaceParks(t *testing.T) {
	cache := openIdentityHandle(t, filepath.Join(t.TempDir(), "cache.sqlite3"))
	migrator := cache.Migrator()
	if err := migrator.CreateTable(&cacheScopedCredentialPark{}, &cacheMeterState{}); err != nil {
		t.Fatalf("create old tables: %v", err)
	}
	if err := migrator.RenameTable("credential_parks_scoped", "credential_parks"); err != nil {
		t.Fatalf("rename parks: %v", err)
	}
	if err := upCacheCredentialBlocks(cache); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if migrator.HasTable("credential_parks") || !migrator.HasTable("credential_blocks") {
		t.Fatal("blocks must replace parks")
	}
	if !migrator.HasColumn(&meterRefusalsColumn{}, "refusals") {
		t.Fatal("meter_states has no refusals")
	}
}
