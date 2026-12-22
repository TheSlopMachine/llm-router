package metrics

import (
	"context"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
)

func chargedBucket(stamp time.Time, charge int64) *MetricBucket {
	counters := func() *record.UsageCounters { return &record.UsageCounters{Requests: 1, ChargeMicroUSD: charge} }
	return &MetricBucket{
		Timestamp: stamp, UsageCounters: record.UsageCounters{Requests: 2, ChargeMicroUSD: charge + 1},
		ByProviderID: map[string]*record.UsageCounters{"demo": counters(), "other": {Requests: 1, ChargeMicroUSD: 1}},
		ByModel:      map[string]*record.UsageCounters{"demo/chat": counters(), "other/chat": {Requests: 1, ChargeMicroUSD: 1}},
		ByTokenID:    map[string]*TokenMetrics{"tok-1": {UsageCounters: *counters()}},
	}
}

func TestSumAddsUpAScope(t *testing.T) {
	service := newTestService(t)
	today := testNow.Truncate(24 * time.Hour)
	yearStart := time.Date(testNow.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	storeBuckets(t, service, chargedBucket(today.Add(time.Hour), 100), chargedBucket(today.Add(-time.Hour), 20))
	// A request that is not stored yet counts too.
	service.recentBuckets[today.Add(2*time.Hour)] = chargedBucket(today.Add(2*time.Hour), 3)

	for name, test := range map[string]struct {
		scope Scope
		from  time.Time
		want  int64
	}{
		"provider today":     {Scope{ProviderID: "demo"}, today, 103},
		"token today":        {Scope{TokenID: "tok-1"}, today, 103},
		"everything today":   {Scope{}, today, 105},
		"provider this year": {Scope{ProviderID: "demo"}, yearStart, 123},
		"unknown provider":   {Scope{ProviderID: "none"}, yearStart, 0},
	} {
		sum, err := service.Sum(context.Background(), test.scope, test.from, today.Add(24*time.Hour))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if sum.ChargeMicroUSD != test.want {
			t.Errorf("%s = %d, want %d", name, sum.ChargeMicroUSD, test.want)
		}
	}
}

func TestBinsSplitAScopeByModel(t *testing.T) {
	service := newTestService(t)
	today := testNow.Truncate(24 * time.Hour)
	storeBuckets(t, service, chargedBucket(today.Add(time.Hour), 100), chargedBucket(today.Add(3*time.Hour), 7))
	span, err := calendar.Calendar{Location: time.UTC, WeekStart: time.Monday}.Span(calendar.Day, 0, testNow)
	if err != nil {
		t.Fatalf("span: %v", err)
	}
	bins, err := service.Bins(context.Background(), Scope{ProviderID: "demo"}, span)
	if err != nil {
		t.Fatalf("bins: %v", err)
	}
	if len(bins) != 24 || bins[1].Total.ChargeMicroUSD != 100 || bins[3].Total.ChargeMicroUSD != 7 || bins[2].Total.Requests != 0 {
		t.Fatalf("bins = %+v", bins)
	}
	if len(bins[1].Models) != 1 || bins[1].Models["demo/chat"].ChargeMicroUSD != 100 {
		t.Fatalf("a provider must split into its own models: %+v", bins[1].Models)
	}
	if bins, err = service.Bins(context.Background(), Scope{TokenID: "tok-1"}, span); err != nil || bins[1].Total.ChargeMicroUSD != 100 || bins[1].Models != nil {
		t.Fatalf("token bins = %+v, %v", bins, err)
	}
}
