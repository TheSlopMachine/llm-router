package metrics

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

func recordRequests(service *Service, stamp time.Time, count int) {
	for range count {
		service.recordEvent(models.MetricEvent{
			Timestamp: stamp, ProviderID: "demo", ProviderType: "mock", Model: "demo/chat-a", TokenID: "tok-1", TokensInput: 10,
		})
	}
}

// A long stream counts at its start, so it can reach rows stored before.
func TestFlushAddsLateRequestsToStoredRows(t *testing.T) {
	service := newTestService(t)
	flush := func() {
		t.Helper()
		if err := service.flush(); err != nil {
			t.Fatalf("flush: %v", err)
		}
	}
	recordRequests(service, testNow, 3)
	flush()
	recordRequests(service, testNow, 2)
	recordRequests(service, testNow.Add(time.Minute), 4)
	flush()

	for _, granularity := range []calendar.Tier{calendar.TierHour, calendar.TierDay} {
		stored := storedBuckets(t, service, granularity)
		if len(stored) != 1 {
			t.Fatalf("%s tier: got %d buckets, want 1", granularity, len(stored))
		}
		bucket := stored[0]
		if bucket.Requests != 9 || bucket.TokensInput != 90 || bucket.ByModel["demo/chat-a"].Requests != 9 {
			t.Fatalf("%s totals: %+v", granularity, bucket)
		}
		// The busiest minute had 3+2 requests over two flushes.
		if bucket.PeakRequests != 5 || bucket.PeakInputTokens != 50 {
			t.Fatalf("%s peaks: %d requests, %d tokens; want 5, 50", granularity, bucket.PeakRequests, bucket.PeakInputTokens)
		}
		if bucket.ByModel["demo/chat-a"].PeakRequests != 5 || bucket.ByProviderID["demo"].PeakRequests != 5 || bucket.ByTokenID["tok-1"].PeakRequests != 5 {
			t.Fatalf("%s dimension peaks differ from 5", granularity)
		}
	}
	if minutes := storedBuckets(t, service, calendar.TierMinute); len(minutes) != 2 || minutes[0].Requests != 5 {
		t.Fatalf("minute tier: %+v", minutes)
	}
}

func TestFailedFlushKeepsBuckets(t *testing.T) {
	service := newTestService(t)
	recordRequests(service, testNow, 3)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	working := service.sqliteDatabase
	service.sqliteDatabase = working.WithContext(cancelled)
	zone := calendar.Calendar{Location: time.UTC}
	if err := service.addToTiers(cancelled, zone, service.recentBuckets[testNow]); !errors.Is(err, context.Canceled) {
		t.Fatalf("add with a cancelled context: got %v", err)
	}
	service.sqliteDatabase = working

	pending := service.recentBuckets
	service.recentBuckets = make(map[time.Time]*MetricBucket)
	recordRequests(service, testNow, 2)
	service.restoreBuckets(pending)
	if err := service.flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	for _, granularity := range calendar.Tiers {
		stored := storedBuckets(t, service, granularity)
		if len(stored) != 1 || stored[0].Requests != 5 || stored[0].PeakRequests != 5 {
			t.Fatalf("%s tier: %+v, want 5 requests once", granularity, stored)
		}
	}
}

func TestRestoreBucketsDropsOldest(t *testing.T) {
	service := newTestService(t)
	pending := make(map[time.Time]*MetricBucket)
	for index := range maxRecentBuckets + 2 {
		stamp := testNow.Add(time.Duration(index) * time.Minute)
		pending[stamp] = newMetricBucket(stamp)
	}
	service.restoreBuckets(pending)
	if len(service.recentBuckets) != maxRecentBuckets {
		t.Fatalf("got %d buckets, want %d", len(service.recentBuckets), maxRecentBuckets)
	}
	if service.recentBuckets[testNow] != nil || service.recentBuckets[testNow.Add(time.Minute)] != nil {
		t.Fatal("the oldest buckets are still in memory")
	}
}

func TestCleanupKeepsEachTierForItsRetention(t *testing.T) {
	service := newTestService(t)
	service.SetRetention(400 * 24 * time.Hour)
	for _, age := range []time.Duration{time.Hour, 3 * time.Hour, 61 * 24 * time.Hour, 64 * 24 * time.Hour, 399 * 24 * time.Hour, 402 * 24 * time.Hour} {
		recordRequests(service, testNow.Add(-age), 1)
	}
	if err := service.flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if err := service.cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	// The day tier holds today, two days of the hour tier's edge and day 399.
	for granularity, want := range map[calendar.Tier]int{calendar.TierMinute: 1, calendar.TierHour: 3, calendar.TierDay: 4} {
		if got := len(storedBuckets(t, service, granularity)); got != want {
			t.Errorf("%s tier: got %d buckets, want %d", granularity, got, want)
		}
	}
}

func TestTiersFollowTheRouterZone(t *testing.T) {
	service := newTestService(t)
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatalf("load zone: %v", err)
	}
	service.SetCalendar(func(context.Context) (calendar.Calendar, error) {
		return calendar.Calendar{Location: kolkata, WeekStart: time.Monday}, nil
	})
	// 18:29 UTC is 23:59 in Kolkata and 18:30 UTC is midnight there.
	recordRequests(service, time.Date(2026, 6, 15, 18, 29, 0, 0, time.UTC), 1)
	recordRequests(service, time.Date(2026, 6, 15, 18, 30, 0, 0, time.UTC), 2)
	if err := service.flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	days := storedBuckets(t, service, calendar.TierDay)
	if len(days) != 2 || days[0].Requests != 1 || days[1].Requests != 2 {
		t.Fatalf("day tier: %+v", days)
	}
	if want := time.Date(2026, 6, 16, 0, 0, 0, 0, kolkata); !days[1].Timestamp.Equal(want) {
		t.Fatalf("second day starts at %v, want %v", days[1].Timestamp, want)
	}
}
