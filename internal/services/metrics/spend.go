package metrics

import (
	"context"
	"fmt"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// Scope selects the requests of one provider or one router token. The zero
// Scope selects all requests.
type Scope struct {
	ProviderID string
	TokenID    string
}

// counters returns what the scope adds up to in a bucket.
func (scope Scope) counters(bucket *MetricBucket) record.UsageCounters {
	switch {
	case scope.ProviderID != "":
		if counters := bucket.ByProviderID[scope.ProviderID]; counters != nil {
			return *counters
		}
	case scope.TokenID != "":
		if metrics := bucket.ByTokenID[scope.TokenID]; metrics != nil {
			return metrics.UsageCounters
		}
	default:
		return bucket.UsageCounters
	}
	return record.UsageCounters{}
}

// Calendar returns the current router calendar.
func (s *Service) Calendar(ctx context.Context) (calendar.Calendar, error) {
	return s.calendar(ctx)
}

// Sum adds up the requests of a scope that started in [from, to). Both ends
// must be local day starts, or lie within the retention of the hour tier.
func (s *Service) Sum(ctx context.Context, scope Scope, from, to time.Time) (record.UsageCounters, error) {
	tier := calendar.TierDay
	if s.now().Sub(from) < calendar.TierHour.Retention(s.retention) {
		tier = calendar.TierHour
	}
	buckets, err := s.fetchBuckets(ctx, tier, from, to)
	if err != nil {
		return record.UsageCounters{}, fmt.Errorf("sum usage: %w", err)
	}
	var total record.UsageCounters
	for _, bucket := range buckets {
		total.Add(scope.counters(bucket))
	}
	return total, nil
}

// BinUsage is what a scope used in one bin. Models holds the split per
// model; a token has none, because history keeps no model per token.
type BinUsage struct {
	Total       record.UsageCounters
	Models      map[models.ModelId]record.UsageCounters
	Approximate bool
}

// Bins splits the requests of a scope into the bins of a span.
func (s *Service) Bins(ctx context.Context, scope Scope, span calendar.Span) ([]BinUsage, error) {
	tier, coarse := span.Tier(s.now())
	buckets, err := s.fetchBuckets(ctx, tier, span.From, span.To)
	if err != nil {
		return nil, fmt.Errorf("split usage: %w", err)
	}
	bins := make([]BinUsage, len(span.Bins))
	for _, bucket := range buckets {
		counters := scope.counters(bucket)
		if counters == (record.UsageCounters{}) {
			continue
		}
		bin := &bins[span.BinIndex(bucket.Timestamp)]
		bin.Total.Add(counters)
		bin.Approximate = bin.Approximate || coarse || bucket.Approximate
		if scope.TokenID != "" {
			continue
		}
		if bin.Models == nil {
			bin.Models = map[models.ModelId]record.UsageCounters{}
		}
		for name, counters := range bucket.ByModel {
			model := models.ModelId(name)
			if !usageMatches(model, models.MetricsFilters{ProviderID: scope.ProviderID}) {
				continue
			}
			sum := bin.Models[model]
			sum.Add(*counters)
			bin.Models[model] = sum
		}
	}
	return bins, nil
}
