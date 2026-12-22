package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/query"
)

func TestDatasetsKeepTheStoredRanking(t *testing.T) {
	ctx := context.Background()
	cache := openIdentityHandle(t, filepath.Join(t.TempDir(), "cache.sqlite3"))
	if err := cache.Migrator().CreateTable(&cacheModelRanking{}); err != nil {
		t.Fatalf("create model_ranking: %v", err)
	}
	downloadedAt := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	if err := query.Create(ctx, cache, &cacheModelRanking{ID: 1, Body: "rank,id", DownloadedAt: downloadedAt}); err != nil {
		t.Fatalf("seed ranking: %v", err)
	}
	if err := upCacheDatasets(cache); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rows, err := query.Find[cacheDataset](ctx, cache)
	if err != nil {
		t.Fatalf("load datasets: %v", err)
	}
	if len(rows) != 1 || rows[0].Name != "ranking" || string(rows[0].Body) != "rank,id" || !rows[0].DownloadedAt.Equal(downloadedAt) {
		t.Fatalf("datasets = %+v, want the ranking", rows)
	}
	if cache.Migrator().HasTable("model_ranking") {
		t.Fatal("model_ranking still exists")
	}
}
