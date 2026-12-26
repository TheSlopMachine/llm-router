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

func TestCachePluginAPIThreeIDsRewritesMixedCaseEntries(t *testing.T) {
	ctx := context.Background()
	cache := openIdentityHandle(t, filepath.Join(t.TempDir(), "cache-plugin-ids.sqlite3"))
	if err := migrate.Run(ctx, cache, RegistryCache[:21]); err != nil {
		t.Fatalf("apply cache migrations through v21: %v", err)
	}
	expiresAt := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	rows := []cachePluginStorage{
		{PluginID: "TheSlopMachine/Monosans-Proxy-List", Scope: "conditional_fetch", Key: "etag", Value: []byte(`"v1"`), ExpiresAt: &expiresAt},
		{PluginID: "TheSlopMachine/Z.ai", Scope: "state", Key: "token", Value: []byte(`"old"`), ExpiresAt: &expiresAt},
		{PluginID: "theslopmachine/z-ai", Scope: "state", Key: "token", Value: []byte(`"new"`), ExpiresAt: &expiresAt},
		{PluginID: "no-slash", Scope: "state", Key: "keep", Value: []byte(`"x"`), ExpiresAt: &expiresAt},
	}
	if err := query.CreateInBatches(ctx, cache, &rows, len(rows)); err != nil {
		t.Fatalf("seed cache plugin storage: %v", err)
	}

	if err := migrate.Run(ctx, cache, RegistryCache); err != nil {
		t.Fatalf("apply cache v22 migration: %v", err)
	}

	moved, err := query.First[cachePluginStorage](
		ctx,
		cache,
		clause.Eq{Column: "plugin_id", Value: "theslopmachine/monosans-proxy-list"},
		clause.Eq{Column: "scope", Value: "conditional_fetch"},
		clause.Eq{Column: "key", Value: "etag"},
	)
	if err != nil || string(moved.Value) != `"v1"` {
		t.Fatalf("moved row = %+v, err=%v", moved, err)
	}
	if _, err := query.First[cachePluginStorage](ctx, cache, clause.Eq{Column: "plugin_id", Value: "TheSlopMachine/Monosans-Proxy-List"}); err == nil {
		t.Fatal("mixed-case row survived migration")
	}

	kept, err := query.First[cachePluginStorage](
		ctx,
		cache,
		clause.Eq{Column: "plugin_id", Value: "theslopmachine/z-ai"},
		clause.Eq{Column: "scope", Value: "state"},
		clause.Eq{Column: "key", Value: "token"},
	)
	if err != nil || string(kept.Value) != `"new"` {
		t.Fatalf("existing lowercase row = %+v, err=%v, want existing value kept", kept, err)
	}
	if _, err := query.First[cachePluginStorage](ctx, cache, clause.Eq{Column: "plugin_id", Value: "TheSlopMachine/Z.ai"}); err == nil {
		t.Fatal("stale conflicting mixed-case row survived migration")
	}

	if _, err := query.First[cachePluginStorage](ctx, cache, clause.Eq{Column: "plugin_id", Value: "no-slash"}); err != nil {
		t.Fatalf("unrewritable plugin id must stay: %v", err)
	}
}
