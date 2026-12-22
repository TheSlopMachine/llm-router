package metrics

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// testNow is a Tuesday afternoon.
var testNow = time.Date(2026, 6, 16, 15, 30, 0, 0, time.UTC)

// newTestService returns a service with a UTC calendar and a clock that
// stands at testNow.
func newTestService(t *testing.T) *Service {
	t.Helper()
	service := New(testutil.SetupTestSQLite(t), slog.Default())
	service.now = func() time.Time { return testNow }
	service.SetCalendar(func(context.Context) (calendar.Calendar, error) {
		return calendar.Calendar{Location: time.UTC, WeekStart: time.Monday}, nil
	})
	return service
}

// storeBuckets flushes minute buckets into the stored tiers.
func storeBuckets(t *testing.T, service *Service, buckets ...*MetricBucket) {
	t.Helper()
	for _, bucket := range buckets {
		service.recentBuckets[bucket.Timestamp] = bucket
	}
	if err := service.flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
}

// storedBuckets loads every stored bucket of a tier.
func storedBuckets(t *testing.T, service *Service, granularity string) []*MetricBucket {
	t.Helper()
	buckets, err := service.loadTierBuckets(context.Background(), granularity, testNow.AddDate(-10, 0, 0), testNow.AddDate(1, 0, 0))
	if err != nil {
		t.Fatalf("load %s tier: %v", granularity, err)
	}
	return buckets
}

func buildDimensionBucket(stamp time.Time) *MetricBucket {
	lastUsed := stamp.Add(time.Minute)
	return &MetricBucket{
		Timestamp:     stamp,
		UsageCounters: record.UsageCounters{Requests: 4, Errors: 1, TokensInput: 100, TokensOutput: 50},
		ByProviderID: map[string]*record.UsageCounters{
			"demo": {Requests: 4, Errors: 1, TokensInput: 100, TokensOutput: 50},
		},
		ByProviderType: map[string]*record.UsageCounters{
			"mock": {Requests: 4, Errors: 1, TokensInput: 100, TokensOutput: 50},
		},
		ByModel: map[string]*record.UsageCounters{
			"demo/chat-a": {Requests: 3, TokensInput: 80, TokensOutput: 40},
			"demo/chat-b": {Requests: 1, Errors: 1, TokensInput: 20, TokensOutput: 10},
		},
		ByTokenID: map[string]*TokenMetrics{
			"tok-1": {UsageCounters: record.UsageCounters{Requests: 4, TokensInput: 100, TokensOutput: 50}, LastUsed: &lastUsed},
		},
		ErrorsByType: map[string]int64{"rate_limit": 1},
	}
}

func TestDimensionsRoundTripThroughSQLite(t *testing.T) {
	service := newTestService(t)
	storeBuckets(t, service, buildDimensionBucket(testNow))

	for _, granularity := range []string{tierMinute, tierHour, tierDay} {
		stored := storedBuckets(t, service, granularity)
		if len(stored) != 1 {
			t.Fatalf("%s tier: got %d buckets, want 1", granularity, len(stored))
		}
		loaded := stored[0]
		if loaded.Requests != 4 || loaded.TokensInput != 100 {
			t.Fatalf("%s base row: %+v", granularity, loaded)
		}
		if loaded.ByProviderID["demo"] == nil || loaded.ByProviderID["demo"].Requests != 4 {
			t.Fatalf("%s provider dimension: %+v", granularity, loaded.ByProviderID)
		}
		if loaded.ByProviderType["mock"] == nil || loaded.ByProviderType["mock"].Requests != 4 {
			t.Fatalf("%s provider type dimension: %+v", granularity, loaded.ByProviderType)
		}
		if len(loaded.ByModel) != 2 || loaded.ByModel["demo/chat-a"] == nil || loaded.ByModel["demo/chat-a"].Requests != 3 {
			t.Fatalf("%s model dimension: %+v", granularity, loaded.ByModel)
		}
		if loaded.ByTokenID["tok-1"] == nil || loaded.ByTokenID["tok-1"].Requests != 4 {
			t.Fatalf("%s token dimension: %+v", granularity, loaded.ByTokenID)
		}
		if loaded.ErrorsByType["rate_limit"] != 1 {
			t.Fatalf("%s error dimension: %+v", granularity, loaded.ErrorsByType)
		}
	}

	distinct, err := service.GetDistinctModels()
	if err != nil {
		t.Fatalf("distinct: %v", err)
	}
	if len(distinct) != 2 {
		t.Fatalf("distinct models: %v", distinct)
	}

	// Every tier holds the requests, but they count once.
	usage, err := service.GetTokenUsage()
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if usage["tok-1"] == nil || usage["tok-1"].Requests != 4 || usage["tok-1"].LastUsed == nil {
		t.Fatalf("token usage: %+v", usage)
	}
}

func TestRecordRequestSurfacesInUsage(t *testing.T) {
	service := newTestService(t)
	service.RecordRequest(models.MetricEvent{
		Timestamp:   testNow,
		ProviderID:  "demo",
		Model:       "demo/chat-a",
		TokenID:     "tok-1",
		TokensInput: 10, TokensCachedInput: 4, TokensCacheWrite: 1, TokensReasoning: 2,
		Amounts: models.RequestAmounts{Priced: true, Reported: true, ValueMicroUSD: 1_500_000, ChargeMicroUSD: 500_000, OverageMicroUSD: 250_000},
	})
	service.drainEvents()

	counters := models.MetricsCounters{
		Requests: 1, TokensInput: 10, TokensCachedInput: 4, TokensCacheWrite: 1, TokensReasoning: 2,
		ValueUSD: 1.5, ChargeUSD: 0.5, OverageUSD: 0.25, PricedRequests: 1, ReportedRequests: 1,
	}
	want := models.MetricsModelUsage{Model: "demo/chat-a", MetricsCounters: counters}
	check := func(place string) {
		t.Helper()
		for _, period := range []calendar.Period{calendar.Hour, calendar.Day, calendar.Week, calendar.Month, calendar.Year} {
			usage, err := service.QueryUsage(models.MetricsFilters{Period: period})
			if err != nil {
				t.Fatalf("%s %s: %v", place, period, err)
			}
			var found []models.MetricsModelUsage
			for _, bin := range usage.Bins {
				found = append(found, bin.Models...)
			}
			if usage.Total != counters {
				t.Fatalf("%s %s: total %+v, want %+v", place, period, usage.Total, counters)
			}
			if len(found) != 1 || found[0] != want {
				t.Fatalf("%s %s: %+v, want %+v", place, period, found, want)
			}
		}
	}
	check("in memory")
	if err := service.flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	check("stored")
}
