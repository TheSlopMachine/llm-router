package metrics

import (
	"log/slog"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestUsageBinWidth(t *testing.T) {
	end := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		span time.Duration
		want time.Duration
	}{
		{span: time.Hour, want: time.Minute},
		{span: 24 * time.Hour, want: 30 * time.Minute},
		{span: 7 * 24 * time.Hour, want: 2 * time.Hour},
		{span: 20 * 24 * time.Hour, want: 6 * time.Hour},
		{span: 28 * 24 * time.Hour, want: 12 * time.Hour},
		{span: 31 * 24 * time.Hour, want: 12 * time.Hour},
		{span: 90 * 24 * time.Hour, want: 24 * time.Hour},
	}
	for _, test := range tests {
		got := usageBinWidth(end.Add(-test.span), end)
		if got != test.want {
			t.Errorf("span %v: got %v, want %v", test.span, got, test.want)
		}
		if got%bucketWidthAt(test.span) != 0 {
			t.Errorf("span %v: width %v splits a stored bucket", test.span, got)
		}
	}
}

func TestQueryUsage(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service := New(database, slog.Default())
	stamp := time.Now().UTC().Truncate(30 * time.Minute).Add(-3 * time.Hour)
	for _, bucketStamp := range []time.Time{stamp, stamp.Add(time.Minute)} {
		bucket := buildDimensionBucket(bucketStamp)
		// a virtual request no member answered: usage leaves it out
		bucket.ByModel["virtual/fallback"] = &ModelMetrics{Requests: 1, Errors: 1}
		if err := service.persistBucket(bucket, "1m"); err != nil {
			t.Fatalf("persist %v: %v", bucketStamp, err)
		}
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

	tests := []struct {
		name    string
		filters models.MetricsFilters
		want    []models.MetricsModelUsage
	}{
		{name: "unfiltered", filters: models.MetricsFilters{}, want: []models.MetricsModelUsage{
			{Model: "demo/chat-a", Requests: 6, TokensInput: 160, TokensOutput: 80},
			{Model: "demo/chat-b", Requests: 2, Errors: 2, TokensInput: 40, TokensOutput: 20},
		}},
		{name: "provider", filters: models.MetricsFilters{ProviderID: "demo"}, want: []models.MetricsModelUsage{
			{Model: "demo/chat-a", Requests: 6, TokensInput: 160, TokensOutput: 80},
			{Model: "demo/chat-b", Requests: 2, Errors: 2, TokensInput: 40, TokensOutput: 20},
		}},
		{name: "model", filters: models.MetricsFilters{Model: "demo/chat-b"}, want: []models.MetricsModelUsage{
			{Model: "demo/chat-b", Requests: 2, Errors: 2, TokensInput: 40, TokensOutput: 20},
		}},
		{name: "other provider", filters: models.MetricsFilters{ProviderID: "other"}, want: nil},
		{name: "virtual model", filters: models.MetricsFilters{Model: "virtual/fallback"}, want: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.filters.TimeRange = models.TimeRange1Day
			usage, err := service.QueryUsage(test.filters)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			if usage.BinSeconds != int64((30 * time.Minute).Seconds()) {
				t.Fatalf("bin seconds: got %d", usage.BinSeconds)
			}
			width := time.Duration(usage.BinSeconds) * time.Second
			var filled []models.MetricsUsageBin
			for index, bin := range usage.Bins {
				if bin.Models == nil {
					t.Fatalf("bin %d: models must be an empty array, not null", index)
				}
				if index > 0 && !bin.Start.Equal(usage.Bins[index-1].Start.Add(width)) {
					t.Fatalf("bin %d starts at %v, want %v", index, bin.Start, usage.Bins[index-1].Start.Add(width))
				}
				if len(bin.Models) > 0 {
					filled = append(filled, bin)
				}
			}
			if usage.Bins[0].Start.After(usage.From) || usage.Bins[len(usage.Bins)-1].Start.After(usage.To) {
				t.Fatalf("bins %v..%v do not cover %v..%v", usage.Bins[0].Start, usage.Bins[len(usage.Bins)-1].Start, usage.From, usage.To)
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

func TestQueryLastActivity(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	service := New(database, slog.Default())

	empty, err := service.QueryLastActivity(models.MetricsFilters{})
	if err != nil {
		t.Fatalf("empty: %v", err)
	}
	if empty != nil {
		t.Fatalf("empty: got %v, want nil", *empty)
	}

	now := time.Now().UTC().Truncate(time.Minute)
	older := now.Add(-10 * 24 * time.Hour)
	newer := now.Add(-3 * time.Hour)
	expired := now.Add(-RetentionPeriod - 24*time.Hour)
	for _, stamp := range []time.Time{expired, older, newer} {
		if err := service.persistBucket(buildDimensionBucket(stamp), "1m"); err != nil {
			t.Fatalf("persist %v: %v", stamp, err)
		}
	}
	idle := &MetricBucket{Timestamp: now.Add(-time.Hour)}
	if err := service.persistBucket(idle, "1m"); err != nil {
		t.Fatalf("persist idle: %v", err)
	}
	// Requests the usage chart leaves out never count as activity.
	hidden := &MetricBucket{
		Timestamp:     now.Add(-30 * time.Minute),
		TotalRequests: 2,
		ByProviderID:  map[string]*ProviderMetrics{"demo": {Requests: 2}},
		ByModel:       map[string]*ModelMetrics{"virtual/auto": {Requests: 2}},
	}
	if err := service.persistBucket(hidden, "1m"); err != nil {
		t.Fatalf("persist hidden: %v", err)
	}

	tests := []struct {
		name    string
		filters models.MetricsFilters
		want    *time.Time
	}{
		{name: "unfiltered", filters: models.MetricsFilters{}, want: &newer},
		{name: "provider", filters: models.MetricsFilters{ProviderID: "demo"}, want: &newer},
		{name: "model", filters: models.MetricsFilters{Model: "demo/chat-a"}, want: &newer},
		{name: "unknown provider", filters: models.MetricsFilters{ProviderID: "missing"}, want: nil},
		{name: "unknown model", filters: models.MetricsFilters{Model: "demo/missing"}, want: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := service.QueryLastActivity(test.filters)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			if test.want == nil {
				if got != nil {
					t.Fatalf("got %v, want nil", *got)
				}
				return
			}
			if got == nil || !got.Equal(*test.want) {
				t.Fatalf("got %v, want %v", got, *test.want)
			}
		})
	}
}
