package metrics

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// spanTier picks the tier that serves a span: the finest one that is not
// finer than needed and still holds the whole span. Coarse reports that its
// buckets are wider than the bins, so usage lands in the bin where the
// bucket starts.
func spanTier(span calendar.Span, now time.Time) (granularity string, coarse bool) {
	switch {
	case span.BinWidth == calendar.BinMinute && !span.From.Before(now.Add(-minuteRetention)):
		return tierMinute, false
	case span.Period != calendar.Year && !span.From.Before(now.Add(-hourRetention)):
		return tierHour, span.BinWidth == calendar.BinMinute
	default:
		return tierDay, span.BinWidth != calendar.BinDay
	}
}

// QueryUsage returns the usage of each model matching the filters, split into
// the bins of one calendar period. An unknown period or an invalid offset
// matches calendar.ErrPeriodUnknown or calendar.ErrOffsetInvalid.
func (s *Service) QueryUsage(filters models.MetricsFilters) (*models.MetricsUsage, error) {
	ctx := context.Background()
	zone, err := s.calendar(ctx)
	if err != nil {
		return nil, fmt.Errorf("read calendar: %w", err)
	}
	now := s.now()
	span, err := zone.Span(filters.Period, filters.Offset, now)
	if err != nil {
		return nil, err
	}
	granularity, coarse := spanTier(span, now)
	buckets, err := s.fetchBuckets(ctx, granularity, span.From, span.To)
	if err != nil {
		s.logger.Error("Metrics query fails", "operation", "usage", "provider_id", filters.ProviderID, "model", string(filters.Model), "error", err)
		return nil, fmt.Errorf("fetch buckets: %w", err)
	}

	count := len(span.Bins)
	approximate := make([]bool, count)
	binModels := make([]map[models.ModelId]*models.MetricsModelUsage, count)
	for _, bucket := range buckets {
		// The bin before the first one that starts later. Every bucket
		// starts at or after From, where the first bin starts.
		index := sort.Search(count, func(i int) bool { return span.Bins[i].After(bucket.Timestamp) }) - 1
		for name, metrics := range bucket.ByModel {
			model := models.ModelId(name)
			if !usageMatches(model, filters) {
				continue
			}
			approximate[index] = approximate[index] || coarse || bucket.Approximate
			if binModels[index] == nil {
				binModels[index] = make(map[models.ModelId]*models.MetricsModelUsage)
			}
			usage := binModels[index][model]
			if usage == nil {
				usage = &models.MetricsModelUsage{Model: model}
				binModels[index][model] = usage
			}
			usage.Requests += metrics.Requests
			usage.Errors += metrics.Errors
			usage.TokensInput += metrics.TokensInput
			usage.TokensOutput += metrics.TokensOutput
		}
	}

	result := &models.MetricsUsage{
		MetricsPeriod: models.NewMetricsPeriod(zone, span, filters.Offset, now),
		Bins:          make([]models.MetricsUsageBin, count),
	}
	for index := range count {
		usages := make([]models.MetricsModelUsage, 0, len(binModels[index]))
		for _, usage := range binModels[index] {
			usages = append(usages, *usage)
		}
		sort.Slice(usages, func(i, j int) bool {
			if usages[i].Requests != usages[j].Requests {
				return usages[i].Requests > usages[j].Requests
			}
			return usages[i].Model < usages[j].Model
		})
		result.Bins[index] = models.MetricsUsageBin{Start: span.Bins[index], Approximate: approximate[index], Models: usages}
	}
	return result, nil
}

// usageMatches reports whether a model passes the provider and model filters.
// The provider of a model is its ModelId prefix. Virtual models never match.
func usageMatches(model models.ModelId, filters models.MetricsFilters) bool {
	if isVirtualModel(string(model)) || (filters.Model != "" && model != filters.Model) {
		return false
	}
	if filters.ProviderID == "" {
		return true
	}
	providerID, _, err := model.Parse()
	return err == nil && providerID == filters.ProviderID
}

// isVirtualModel reports whether a model id names a virtual model. A virtual
// request a member answered is recorded under the member, so a virtual model
// row holds only requests no member answered.
func isVirtualModel(model string) bool {
	providerID, _, err := models.ModelId(model).Parse()
	return err == nil && providerID == provider.TypeVirtual
}

// DescribePeriod returns the bounds of a calendar period. Its errors match
// those of QueryUsage.
func (s *Service) DescribePeriod(ctx context.Context, period calendar.Period, offset int) (*models.MetricsPeriod, error) {
	zone, err := s.calendar(ctx)
	if err != nil {
		return nil, fmt.Errorf("read calendar: %w", err)
	}
	now := s.now()
	span, err := zone.Span(period, offset, now)
	if err != nil {
		return nil, err
	}
	described := models.NewMetricsPeriod(zone, span, offset, now)
	return &described, nil
}

// QueryLastActivity returns the newest requests that QueryUsage would show
// for the provider and model filters, and the shortest period that holds
// them. The period filter is ignored. It counts requests by the same rule as
// QueryUsage, so the period it leads the dashboard to never comes up empty.
func (s *Service) QueryLastActivity(filters models.MetricsFilters) (*models.MetricsLastActivity, error) {
	at, err := s.lastActivity(filters)
	if err != nil {
		return nil, err
	}
	activity := &models.MetricsLastActivity{At: at, Period: string(calendar.Hour)}
	if at == nil {
		return activity, nil
	}
	zone, err := s.calendar(context.Background())
	if err != nil {
		return nil, fmt.Errorf("read calendar: %w", err)
	}
	now := s.now()
	for _, period := range []calendar.Period{calendar.Hour, calendar.Day, calendar.Week, calendar.Month} {
		span, err := zone.Span(period, 0, now)
		if err != nil {
			return nil, err
		}
		if !at.Before(span.From) {
			activity.Period = string(period)
			return activity, nil
		}
	}
	activity.Period = string(calendar.Year)
	activity.Offset = at.In(zone.Location).Year() - now.In(zone.Location).Year()
	return activity, nil
}

// lastActivity returns the start of the newest bucket with requests that
// match the filters, or nil.
func (s *Service) lastActivity(filters models.MetricsFilters) (*time.Time, error) {
	now := s.now()
	// Finest tier first: the newest requests are in all of them, and the
	// finest one knows their time best.
	for _, tier := range []struct {
		granularity string
		retention   time.Duration
	}{{tierMinute, minuteRetention}, {tierHour, hourRetention}, {tierDay, s.retention}} {
		buckets, err := s.fetchBuckets(context.Background(), tier.granularity, now.Add(-tier.retention), now.Add(time.Minute))
		if err != nil {
			s.logger.Error("Metrics query fails", "operation", "last_activity", "provider_id", filters.ProviderID, "model", string(filters.Model), "error", err)
			return nil, fmt.Errorf("fetch buckets: %w", err)
		}
		for index := len(buckets) - 1; index >= 0; index-- {
			for name, metrics := range buckets[index].ByModel {
				if metrics.Requests > 0 && usageMatches(models.ModelId(name), filters) {
					timestamp := buckets[index].Timestamp
					return &timestamp, nil
				}
			}
		}
	}
	return nil, nil
}

// GetDistinctModels returns a list of unique models from metrics data:
// in-memory buckets plus the SQLite model dimension rows. Virtual models are
// left out, as in QueryUsage.
func (s *Service) GetDistinctModels() ([]string, error) {
	modelSet := make(map[string]bool)
	s.flushMutex.RLock()
	defer s.flushMutex.RUnlock()

	// Check in-memory buckets
	s.mutex.RLock()
	for _, bucket := range s.recentBuckets {
		for model := range bucket.ByModel {
			modelSet[model] = true
		}
	}
	s.mutex.RUnlock()

	// Check SQLite for historical models
	stored, err := s.loadDistinctModelsFromDB()
	if err != nil {
		s.logger.Error("Metrics query fails", "operation", "distinct models", "error", err)
		return nil, err
	}
	for _, model := range stored {
		modelSet[model] = true
	}

	// Convert to slice
	models := make([]string, 0, len(modelSet))
	for model := range modelSet {
		if !isVirtualModel(model) {
			models = append(models, model)
		}
	}

	return models, nil
}

// fetchBuckets returns the buckets of one stored tier that start in
// [start, end), plus the minutes still in memory, in time order.
func (s *Service) fetchBuckets(ctx context.Context, granularity string, start, end time.Time) ([]*MetricBucket, error) {
	var buckets []*MetricBucket
	s.flushMutex.RLock()
	defer s.flushMutex.RUnlock()

	// Clone in-memory buckets under the read lock so callers never race with
	// recordEvent mutating the live bucket fields and maps.
	s.mutex.RLock()
	for timestamp, bucket := range s.recentBuckets {
		if !timestamp.Before(start) && timestamp.Before(end) {
			buckets = append(buckets, cloneMetricBucket(bucket))
		}
	}
	s.mutex.RUnlock()

	// Fetch from database (historical data)
	databaseBuckets, err := s.loadTierBuckets(ctx, granularity, start, end)
	if err != nil {
		return nil, err
	}

	buckets = append(buckets, databaseBuckets...)
	sort.Slice(buckets, func(i, j int) bool {
		return buckets[i].Timestamp.Before(buckets[j].Timestamp)
	})
	return buckets, nil
}

// cloneMetricBucket deep-copies an in-memory bucket for lock-free reading.
func cloneMetricBucket(source *MetricBucket) *MetricBucket {
	copied := &MetricBucket{
		Timestamp:        source.Timestamp,
		TotalRequests:    source.TotalRequests,
		TotalErrors:      source.TotalErrors,
		TokensInput:      source.TokensInput,
		TokensOutput:     source.TokensOutput,
		PeakRequests:     source.PeakRequests,
		PeakInputTokens:  source.PeakInputTokens,
		PeakOutputTokens: source.PeakOutputTokens,
		DurationSum:      source.DurationSum,
		DurationCount:    source.DurationCount,
		Approximate:      source.Approximate,
		ByProviderID:     make(map[string]*ProviderMetrics, len(source.ByProviderID)),
		ByProviderType:   make(map[string]*ProviderMetrics, len(source.ByProviderType)),
		ByModel:          make(map[string]*ModelMetrics, len(source.ByModel)),
		ByTokenID:        make(map[string]*TokenMetrics, len(source.ByTokenID)),
		ErrorsByType:     make(map[string]int64, len(source.ErrorsByType)),
	}
	for key, value := range source.ByProviderID {
		entry := *value
		copied.ByProviderID[key] = &entry
	}
	for key, value := range source.ByProviderType {
		entry := *value
		copied.ByProviderType[key] = &entry
	}
	for key, value := range source.ByModel {
		entry := *value
		copied.ByModel[key] = &entry
	}
	for key, value := range source.ByTokenID {
		entry := *value
		if value.LastUsed != nil {
			lastUsed := *value.LastUsed
			entry.LastUsed = &lastUsed
		}
		copied.ByTokenID[key] = &entry
	}
	for key, value := range source.ErrorsByType {
		copied.ErrorsByType[key] = value
	}
	return copied
}

// TokenUsageInfo contains usage statistics for a token.
type TokenUsageInfo struct {
	Requests int64      `json:"requests"`
	LastUsed *time.Time `json:"last_used,omitempty"`
}

// GetTokenUsage returns usage statistics for each token.
func (s *Service) GetTokenUsage() (map[string]*TokenUsageInfo, error) {
	usage := make(map[string]*TokenUsageInfo)
	s.flushMutex.RLock()
	defer s.flushMutex.RUnlock()

	// Aggregate from in-memory buckets
	s.mutex.RLock()
	for _, bucket := range s.recentBuckets {
		for tokenID, tokenMetrics := range bucket.ByTokenID {
			if usage[tokenID] == nil {
				usage[tokenID] = &TokenUsageInfo{}
			}
			usage[tokenID].Requests += tokenMetrics.Requests

			// Keep most recent LastUsed
			if tokenMetrics.LastUsed != nil {
				if usage[tokenID].LastUsed == nil || tokenMetrics.LastUsed.After(*usage[tokenID].LastUsed) {
					copied := *tokenMetrics.LastUsed
					usage[tokenID].LastUsed = &copied
				}
			}
		}
	}
	s.mutex.RUnlock()

	// Aggregate from database (all historical data)
	databaseUsage, err := s.loadTokenUsageFromDB()
	if err != nil {
		s.logger.Error("Metrics query fails", "operation", "token usage", "error", err)
		return nil, err
	}

	// Merge database usage
	for tokenID, information := range databaseUsage {
		if usage[tokenID] == nil {
			usage[tokenID] = information
		} else {
			usage[tokenID].Requests += information.Requests

			// Keep most recent LastUsed
			if information.LastUsed != nil {
				if usage[tokenID].LastUsed == nil || information.LastUsed.After(*usage[tokenID].LastUsed) {
					usage[tokenID].LastUsed = information.LastUsed
				}
			}
		}
	}

	return usage, nil
}
