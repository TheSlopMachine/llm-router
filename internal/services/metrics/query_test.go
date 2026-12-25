package metrics

import (
	"errors"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestQueryUsage(t *testing.T) {
	service := newTestService(t)
	stamp := time.Date(2026, 6, 16, 12, 0, 0, 0, time.UTC)
	for _, bucketStamp := range []time.Time{stamp, stamp.Add(time.Minute)} {
		bucket := buildDimensionBucket(bucketStamp)
		// a virtual request no member answered: usage leaves it out
		bucket.ByModel["virtual/fallback"] = &record.UsageCounters{Requests: 1, Errors: 1}
		storeBuckets(t, service, bucket)
	}
	distinct, err := service.GetDistinctModels()
	if err != nil {
		t.Fatalf("distinct models: %v", err)
	}
	for _, model := range distinct {
		if model == "virtual/fallback" {
			t.Fatalf("distinct models %v list a virtual model", distinct)
		}
	}

	chatA := models.MetricsModelUsage{Model: "demo/chat-a", MetricsCounters: models.MetricsCounters{Requests: 6, TokensInput: 160, TokensOutput: 80}}
	chatB := models.MetricsModelUsage{Model: "demo/chat-b", MetricsCounters: models.MetricsCounters{Requests: 2, Errors: 2, TokensInput: 40, TokensOutput: 20}}
	tests := []struct {
		name    string
		filters models.MetricsFilters
		want    []models.MetricsModelUsage
	}{
		{name: "unfiltered", filters: models.MetricsFilters{}, want: []models.MetricsModelUsage{chatA, chatB}},
		{name: "provider", filters: models.MetricsFilters{ProviderID: "demo"}, want: []models.MetricsModelUsage{chatA, chatB}},
		{name: "model", filters: models.MetricsFilters{Model: "demo/chat-b"}, want: []models.MetricsModelUsage{chatB}},
		{name: "other provider", filters: models.MetricsFilters{ProviderID: "other"}, want: nil},
		{name: "virtual model", filters: models.MetricsFilters{Model: "virtual/fallback"}, want: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.filters.Period = calendar.Day
			usage, err := service.QueryUsage(test.filters)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			if usage.BinWidth != string(calendar.BinHour) || len(usage.Bins) != 24 {
				t.Fatalf("got %d bins of %s, want 24 of 1h", len(usage.Bins), usage.BinWidth)
			}
			var filled []models.MetricsUsageBin
			for index, bin := range usage.Bins {
				if bin.Models == nil {
					t.Fatalf("bin %d: models must be an empty array, not null", index)
				}
				if bin.Approximate {
					t.Fatalf("bin %d is approximate", index)
				}
				if len(bin.Models) > 0 {
					filled = append(filled, bin)
				}
			}
			if test.want == nil {
				if len(filled) != 0 {
					t.Fatalf("got %+v, want no usage", filled)
				}
				return
			}
			if len(filled) != 1 || !filled[0].Start.Equal(stamp) {
				t.Fatalf("filled bins: %+v, want one at %v", filled, stamp)
			}
			got := filled[0].Models
			if len(got) != len(test.want) {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
			for index := range got {
				if got[index] != test.want[index] {
					t.Fatalf("model %d: got %+v, want %+v", index, got[index], test.want[index])
				}
			}
		})
	}
}

func TestQueryUsageRejectsInvalidPeriod(t *testing.T) {
	service := newTestService(t)
	if _, err := service.QueryUsage(models.MetricsFilters{Period: "decade"}); !errors.Is(err, calendar.ErrPeriodUnknown) {
		t.Fatalf("unknown period: got %v", err)
	}
	if _, err := service.QueryUsage(models.MetricsFilters{Period: calendar.Day, Offset: 1}); !errors.Is(err, calendar.ErrOffsetInvalid) {
		t.Fatalf("future offset: got %v", err)
	}
}

// A period whose fine tier has expired is served by a wider one and says so.
func TestQueryUsageTierFallback(t *testing.T) {
	service := newTestService(t)
	lastHour := testNow.Add(-time.Hour)
	fiveHoursAgo := testNow.Add(-5 * time.Hour)
	yesterday := testNow.AddDate(0, 0, -1)
	longAgo := testNow.AddDate(0, 0, -100)
	storeBuckets(t, service,
		buildDimensionBucket(lastHour), buildDimensionBucket(fiveHoursAgo),
		buildDimensionBucket(yesterday), buildDimensionBucket(longAgo))
	if err := service.cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	tests := []struct {
		name        string
		period      calendar.Period
		offset      int
		start       time.Time
		approximate bool
	}{
		{name: "minutes kept", period: calendar.Hour, offset: -1, start: lastHour},
		{name: "minutes expired", period: calendar.Hour, offset: -5, start: fiveHoursAgo.Truncate(time.Hour), approximate: true},
		{name: "hours kept", period: calendar.Day, offset: -1, start: yesterday.Truncate(time.Hour)},
		{name: "hours expired", period: calendar.Day, offset: -100, start: longAgo.Truncate(24 * time.Hour), approximate: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			usage, err := service.QueryUsage(models.MetricsFilters{Period: test.period, Offset: test.offset})
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			var filled []models.MetricsUsageBin
			for _, bin := range usage.Bins {
				if len(bin.Models) > 0 {
					filled = append(filled, bin)
				}
			}
			if len(filled) != 1 {
				t.Fatalf("filled bins: %+v, want one", filled)
			}
			if !filled[0].Start.Equal(test.start) || filled[0].Approximate != test.approximate {
				t.Fatalf("got bin at %v, approximate %v; want %v, %v", filled[0].Start, filled[0].Approximate, test.start, test.approximate)
			}
		})
	}
}

func TestQueryLastActivity(t *testing.T) {
	service := newTestService(t)

	empty, err := service.QueryLastActivity(models.MetricsFilters{})
	if err != nil {
		t.Fatalf("empty: %v", err)
	}
	if empty.At != nil || empty.Period != "hour" || empty.Offset != 0 {
		t.Fatalf("empty: got %+v, want no time and the current hour", empty)
	}

	expired := testNow.Add(-DefaultRetention - 48*time.Hour)
	storeBuckets(t, service, buildDimensionBucket(expired))
	// Requests the usage chart leaves out never count as activity.
	hidden := newMetricBucket(testNow.Add(-30 * time.Minute))
	hidden.Requests = 2
	hidden.ByProviderID["demo"] = &record.UsageCounters{Requests: 2}
	hidden.ByModel["virtual/auto"] = &record.UsageCounters{Requests: 2}
	storeBuckets(t, service, newMetricBucket(testNow.Add(-time.Hour)), hidden)

	check := func(name string, filters models.MetricsFilters, want *time.Time) {
		t.Helper()
		activity, err := service.QueryLastActivity(filters)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := activity.At
		switch {
		case want == nil && got != nil:
			t.Fatalf("%s: got %v, want nil", name, *got)
		case want != nil && (got == nil || !got.Equal(*want)):
			t.Fatalf("%s: got %v, want %v", name, got, *want)
		}
	}
	check("expired and hidden only", models.MetricsFilters{}, nil)

	// Each newer request is found in the finest tier that still holds it.
	for _, step := range []struct {
		name  string
		stamp time.Time
		want  time.Time
	}{
		{name: "day tier", stamp: testNow.AddDate(0, 0, -100), want: testNow.AddDate(0, 0, -100).Truncate(24 * time.Hour)},
		{name: "hour tier", stamp: testNow.AddDate(0, 0, -10), want: testNow.AddDate(0, 0, -10).Truncate(time.Hour)},
		{name: "minute tier", stamp: testNow.Add(-90 * time.Minute), want: testNow.Add(-90 * time.Minute)},
	} {
		storeBuckets(t, service, buildDimensionBucket(step.stamp))
		check(step.name, models.MetricsFilters{}, &step.want)
		check(step.name+" provider", models.MetricsFilters{ProviderID: "demo"}, &step.want)
		check(step.name+" model", models.MetricsFilters{Model: "demo/chat-a"}, &step.want)
	}
	check("unknown provider", models.MetricsFilters{ProviderID: "missing"}, nil)
	check("unknown model", models.MetricsFilters{Model: "demo/missing"}, nil)
}

// The period named by the last activity always shows it.
func TestLastActivityPeriodHoldsIt(t *testing.T) {
	for _, test := range []struct {
		stamp  time.Time
		period calendar.Period
		offset int
	}{
		{stamp: testNow.Add(-10 * time.Minute), period: calendar.Hour},
		{stamp: testNow.Add(-31 * time.Minute), period: calendar.Day},
		{stamp: testNow.AddDate(0, 0, -1), period: calendar.Week},
		{stamp: testNow.AddDate(0, 0, -10), period: calendar.Month},
		{stamp: testNow.AddDate(0, 0, -100), period: calendar.Year},
		{stamp: testNow.AddDate(-1, 0, 0), period: calendar.Year, offset: -1},
	} {
		service := newTestService(t)
		storeBuckets(t, service, buildDimensionBucket(test.stamp))
		activity, err := service.QueryLastActivity(models.MetricsFilters{})
		if err != nil {
			t.Fatalf("%v: %v", test.stamp, err)
		}
		if activity.Period != string(test.period) || activity.Offset != test.offset {
			t.Errorf("%v: got %s %d, want %s %d", test.stamp, activity.Period, activity.Offset, test.period, test.offset)
		}
		usage, err := service.QueryUsage(models.MetricsFilters{Period: calendar.Period(activity.Period), Offset: activity.Offset})
		if err != nil {
			t.Fatalf("%v: %v", test.stamp, err)
		}
		shown := false
		for _, bin := range usage.Bins {
			shown = shown || len(bin.Models) > 0
		}
		if !shown {
			t.Errorf("%v: the period shows no usage", test.stamp)
		}
	}
}

func TestQueryUsageCustomRange(t *testing.T) {
	service := newTestService(t)
	stamp := time.Date(2026, 6, 14, 15, 0, 0, 0, time.UTC)
	storeBuckets(t, service, buildDimensionBucket(stamp))

	usage, err := service.QueryUsage(models.MetricsFilters{From: "2026-06-14", To: "2026-06-16"})
	if err != nil {
		t.Fatalf("custom range query: %v", err)
	}
	if usage.Period != string(calendar.Custom) || usage.BinWidth != string(calendar.BinFourHours) || len(usage.Bins) != 18 {
		t.Fatalf("got period=%s width=%s bins=%d, want custom/4h/18", usage.Period, usage.BinWidth, len(usage.Bins))
	}
	if usage.Total.Requests != 4 {
		t.Fatalf("total requests = %d, want 4", usage.Total.Requests)
	}
	if _, err := service.QueryUsage(models.MetricsFilters{From: "2026-06-16", To: "2026-06-14"}); !errors.Is(err, calendar.ErrRangeInvalid) {
		t.Fatalf("inverted range: got %v", err)
	}
	if _, err := service.QueryUsage(models.MetricsFilters{From: "2026-06-14"}); !errors.Is(err, calendar.ErrRangeInvalid) {
		t.Fatalf("missing to: got %v", err)
	}
}
