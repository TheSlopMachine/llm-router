package migrations

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db/migrate"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// seedOldMetricBuckets stores buckets of every old width.
func seedOldMetricBuckets(t *testing.T, cache *gorm.DB) {
	t.Helper()
	ctx := context.Background()
	seeds := []struct {
		granularity string
		start       time.Time
		requests    int64
	}{
		{"1m", time.Date(2026, 12, 21, 22, 59, 0, 0, time.UTC), 3},
		{"30m", time.Date(2026, 12, 21, 21, 0, 0, 0, time.UTC), 5},
		{"30m", time.Date(2026, 12, 21, 21, 30, 0, 0, time.UTC), 7},
		{"2h", time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC), 11},
		{"6h", time.Date(2026, 11, 3, 18, 0, 0, 0, time.UTC), 100},
	}
	for _, seed := range seeds {
		lastUsed := seed.start.Add(time.Minute)
		bucket := cacheMetricBucket{Granularity: seed.granularity, Timestamp: seed.start, TotalRequests: seed.requests, TokensInput: 10*seed.requests + 1, DurationSumMicroseconds: 1001, DurationCount: seed.requests, PeakRequests: 2}
		if err := query.Create(ctx, cache, &bucket); err != nil {
			t.Fatalf("seed bucket: %v", err)
		}
		provider := cacheMetricBucketProvider{Granularity: seed.granularity, Timestamp: seed.start, Dimension: "provider_id", Key: "demo", Requests: seed.requests}
		if err := query.Create(ctx, cache, &provider); err != nil {
			t.Fatalf("seed provider: %v", err)
		}
		model := cacheMetricBucketModel{Granularity: seed.granularity, Timestamp: seed.start, ModelID: "demo/chat", Requests: seed.requests, TokensInput: 10*seed.requests + 1}
		if err := query.Create(ctx, cache, &model); err != nil {
			t.Fatalf("seed model: %v", err)
		}
		token := cacheMetricBucketToken{Granularity: seed.granularity, Timestamp: seed.start, TokenID: "token", Requests: seed.requests, LastUsed: &lastUsed}
		if err := query.Create(ctx, cache, &token); err != nil {
			t.Fatalf("seed token: %v", err)
		}
		errorType := cacheMetricBucketErrorType{Granularity: seed.granularity, Timestamp: seed.start, ErrorType: "rate_limit", Count: seed.requests}
		if err := query.Create(ctx, cache, &errorType); err != nil {
			t.Fatalf("seed error type: %v", err)
		}
	}
}

func TestCalendarMetricBucketsKeepTotals(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"UTC", "Europe/Berlin", "Asia/Kolkata", "Asia/Kathmandu"} {
		t.Run(name, func(t *testing.T) {
			location, err := time.LoadLocation(name)
			if err != nil {
				t.Fatal(err)
			}
			zone := calendar.Calendar{Location: location, WeekStart: time.Monday}
			cache := openIdentityHandle(t, filepath.Join(t.TempDir(), "buckets.cache.sqlite3"))
			if err := migrate.Run(ctx, cache, RegistryCache[:13]); err != nil {
				t.Fatalf("apply earlier migrations: %v", err)
			}
			seedOldMetricBuckets(t, cache)
			if err := cache.Transaction(func(transaction *gorm.DB) error {
				return convertMetricBuckets(transaction, zone)
			}); err != nil {
				t.Fatalf("convert: %v", err)
			}

			for _, granularity := range []string{"1h", "1d"} {
				only := clause.Eq{Column: "granularity", Value: granularity}
				buckets, err := query.Find[calendarMetricBucket](ctx, cache, only)
				if err != nil {
					t.Fatal(err)
				}
				var requests, tokens, duration, approximate int64
				for _, bucket := range buckets {
					want := zone.HourStart(bucket.Timestamp)
					if granularity == "1d" {
						want = zone.DayStart(bucket.Timestamp)
					}
					if !bucket.Timestamp.Equal(want) {
						t.Errorf("%s bucket at %v is not aligned, want %v", granularity, bucket.Timestamp, want)
					}
					requests += bucket.TotalRequests
					tokens += bucket.TokensInput
					duration += bucket.DurationSumMicroseconds
					if bucket.Approximate {
						approximate += bucket.TotalRequests
					}
				}
				if requests != 126 || tokens != 1265 || duration != 5005 {
					t.Errorf("%s totals: %d requests, %d tokens, %d microseconds", granularity, requests, tokens, duration)
				}
				if approximate != 111 {
					t.Errorf("%s: %d requests are approximate, want 111", granularity, approximate)
				}

				var children [4]int64
				providers, err := query.Find[cacheMetricBucketProvider](ctx, cache, only)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range providers {
					children[0] += row.Requests
				}
				modelRows, err := query.Find[cacheMetricBucketModel](ctx, cache, only)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range modelRows {
					children[1] += row.Requests
				}
				tokenRows, err := query.Find[cacheMetricBucketToken](ctx, cache, only)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range tokenRows {
					children[2] += row.Requests
					if row.LastUsed == nil {
						t.Errorf("%s token row at %v lost its last use", granularity, row.Timestamp)
					}
				}
				errorRows, err := query.Find[cacheMetricBucketErrorType](ctx, cache, only)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range errorRows {
					children[3] += row.Count
				}
				if children != [4]int64{126, 126, 126, 126} {
					t.Errorf("%s dimension totals: %v", granularity, children)
				}
			}

			left, err := query.Find[calendarMetricBucket](ctx, cache)
			if err != nil {
				t.Fatal(err)
			}
			for _, bucket := range left {
				switch bucket.Granularity {
				case "1m", "1h", "1d":
				default:
					t.Errorf("old %s bucket at %v survived", bucket.Granularity, bucket.Timestamp)
				}
			}
		})
	}
}
