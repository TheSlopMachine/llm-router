package metrics

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestStartStopNoTickerRace(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	for i := 0; i < 20; i++ {
		service := New(database, slog.Default())
		service.Start()
		service.Stop()
	}
}

func TestFetchBucketsConcurrentRecordEvent(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service := New(database, slog.Default())
	now := time.Now().UTC().Truncate(time.Minute)

	service.recordEvent(models.MetricEvent{
		Timestamp:    now,
		ProviderID:   "demo",
		ProviderType: "mock",
		Model:        "demo/model-a",
		TokenID:      "tok-1",
		TokensInput:  10,
		Duration:     time.Millisecond,
	})

	stop := make(chan struct{})
	var waitGroup sync.WaitGroup
	waitGroup.Add(2)

	go func() {
		defer waitGroup.Done()
		for i := 0; i < 500; i++ {
			service.recordEvent(models.MetricEvent{
				Timestamp:    now,
				ProviderID:   "demo",
				ProviderType: "mock",
				Model:        models.ModelId("demo/model-" + string(rune('a'+(i%5)))),
				TokenID:      "tok-1",
				TokensInput:  1,
				TokensOutput: 2,
				Duration:     time.Millisecond,
				ErrorType:    "rate_limit",
			})
		}
		close(stop)
	}()

	go func() {
		defer waitGroup.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if _, err := service.QueryUsage(models.MetricsFilters{TimeRange: models.TimeRangeHour}); err != nil {
					t.Errorf("QueryUsage failed: %v", err)
					return
				}
				if _, err := service.QueryLastActivity(models.MetricsFilters{ProviderID: "demo", Model: "demo/model-a"}); err != nil {
					t.Errorf("QueryLastActivity failed: %v", err)
					return
				}
				if _, err := service.GetTokenUsage(); err != nil {
					t.Errorf("GetTokenUsage failed: %v", err)
					return
				}
			}
		}
	}()

	waitGroup.Wait()
}

func TestCompressOldBucketsRollsUpAtomically(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service := New(database, slog.Default())
	ctx := context.Background()
	window := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	first := buildDimensionBucket(window)
	first.TotalRequests = 3
	second := buildDimensionBucket(window.Add(30 * time.Minute))
	second.TotalRequests = 7
	if err := service.persistBucketSQLite(ctx, first, "30m"); err != nil {
		t.Fatalf("persist first: %v", err)
	}
	if err := service.persistBucketSQLite(ctx, second, "30m"); err != nil {
		t.Fatalf("persist second: %v", err)
	}

	if err := service.compressOldBuckets(window.Add(2*time.Hour), "30m", "2h", 2*time.Hour); err != nil {
		t.Fatalf("compressOldBuckets: %v", err)
	}

	rolled, err := service.loadBucket(window, "2h")
	if err != nil {
		t.Fatalf("load rolled bucket: %v", err)
	}
	if rolled.TotalRequests != 10 {
		t.Fatalf("rolled TotalRequests = %d, want 10", rolled.TotalRequests)
	}
	remaining, err := service.loadBucketsByGranularitySQLite(ctx, window.Add(2*time.Hour), "30m")
	if err != nil {
		t.Fatalf("load remaining 30m: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("remaining 30m buckets = %d, want 0", len(remaining))
	}
}
