package migrations

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
)

func TestCacheDropNetworkPeerTrafficRemovesTable(t *testing.T) {
	ctx := context.Background()
	cache := openIdentityHandle(t, filepath.Join(t.TempDir(), "drop-traffic.cache.sqlite3"))
	if err := migrate.Run(ctx, cache, RegistryCache[:5]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	if !cache.Migrator().HasTable("network_peer_traffic") {
		t.Fatal("earlier migrations must create network_peer_traffic")
	}
	if err := migrate.Run(ctx, cache, RegistryCache); err != nil {
		t.Fatalf("apply drop network peer traffic migration: %v", err)
	}
	if cache.Migrator().HasTable("network_peer_traffic") {
		t.Error("network_peer_traffic survived the migration")
	}
	if !cache.Migrator().HasTable("network_node_states") {
		t.Error("network_node_states must stay")
	}
}
