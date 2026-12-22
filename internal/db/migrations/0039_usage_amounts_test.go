package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"gorm.io/gorm/clause"
)

func TestUsageAmountsKeepCountersAndStartUnpriced(t *testing.T) {
	ctx := context.Background()
	cache := openIdentityHandle(t, filepath.Join(t.TempDir(), "amounts.cache.sqlite3"))
	if err := migrate.Run(ctx, cache, RegistryCache[:15]); err != nil {
		t.Fatalf("apply earlier migrations: %v", err)
	}
	start := time.Date(2026, 12, 21, 22, 0, 0, 0, time.UTC)
	bucket := cacheMetricBucket{Granularity: "1h", Timestamp: start, TotalRequests: 3, TotalErrors: 1, TokensInput: 10}
	if err := query.Create(ctx, cache, &bucket); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}
	model := cacheMetricBucketModel{Granularity: "1h", Timestamp: start, ModelID: "demo/chat", Requests: 3, Errors: 1, TokensInput: 10}
	if err := query.Create(ctx, cache, &model); err != nil {
		t.Fatalf("seed model: %v", err)
	}
	if err := migrate.Run(ctx, cache, RegistryCache[:16]); err != nil {
		t.Fatalf("add amounts: %v", err)
	}
	want := record.UsageCounters{Requests: 3, Errors: 1, TokensInput: 10}
	buckets, err := query.Find[record.MetricBucket](ctx, cache, clause.Eq{Column: "granularity", Value: "1h"})
	if err != nil || len(buckets) != 1 || buckets[0].UsageCounters != want {
		t.Fatalf("buckets = %+v, %v, want counters %+v", buckets, err, want)
	}
	modelRows, err := query.Find[record.MetricBucketModel](ctx, cache, clause.Eq{Column: "granularity", Value: "1h"})
	if err != nil || len(modelRows) != 1 || modelRows[0].UsageCounters != want {
		t.Fatalf("models = %+v, %v, want counters %+v", modelRows, err, want)
	}
}
