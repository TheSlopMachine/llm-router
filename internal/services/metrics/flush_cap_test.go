package metrics

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
)

func TestFlushCalendarFailureCapsRecentBuckets(t *testing.T) {
	service := newTestService(t)
	service.SetCalendar(func(context.Context) (calendar.Calendar, error) {
		return calendar.Calendar{}, errors.New("calendar down")
	})
	for index := range maxRecentBuckets + 2 {
		stamp := testNow.Add(time.Duration(index) * time.Minute)
		service.recentBuckets[stamp] = newMetricBucket(stamp)
	}
	if err := service.flush(); err == nil {
		t.Fatal("flush succeeded with a failing calendar")
	}
	if len(service.recentBuckets) != maxRecentBuckets {
		t.Fatalf("got %d buckets, want %d", len(service.recentBuckets), maxRecentBuckets)
	}
}
