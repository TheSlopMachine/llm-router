package metrics

import (
	"fmt"
	"sort"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// usageMaxBins caps the bin count of a usage query.
const usageMaxBins = 90

// usageBinWidths are the bin widths a usage query picks from, narrowest first.
var usageBinWidths = []time.Duration{
	time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 48 * time.Hour,
}

// usageBinWidth is the narrowest width that splits the range into at most
// usageMaxBins bins and is a multiple of the widest stored bucket in it. A
// bin then always holds whole buckets, so bins of equal width hold equal time.
func usageBinWidth(start, end time.Time) time.Duration {
	span := end.Sub(start)
	floor := bucketWidthAt(span)
	for _, width := range usageBinWidths {
		if width >= floor && width%floor == 0 && span <= width*usageMaxBins {
			return width
		}
	}
	return usageBinWidths[len(usageBinWidths)-1]
}

// QueryUsage returns the usage of each model matching the filters, split into
// bins of equal width over the time range.
func (s *Service) QueryUsage(filters models.MetricsFilters) (*models.MetricsUsage, error) {
	start, end := filters.TimeRange.Bounds()
	buckets, err := s.fetchBuckets(start, end)
	if err != nil {
		s.logger.Error("Metrics query fails", "operation", "usage", "provider_id", filters.ProviderID, "model", string(filters.Model), "error", err)
		return nil, fmt.Errorf("fetch buckets: %w", err)
	}

	width := usageBinWidth(start, end)
	first := start.Truncate(width)
	if end.Before(first) {
		return nil, fmt.Errorf("invalid usage range %s to %s", start, end)
	}
	count := int(end.Sub(first)/width) + 1
	binModels := make([]map[models.ModelId]*models.MetricsModelUsage, count)
	for _, bucket := range buckets {
		index := int(bucket.Timestamp.Sub(first) / width)
		if index < 0 || index >= count {
			rangeErr := fmt.Errorf("bucket %s outside usage range %s to %s", bucket.Timestamp, start, end)
			s.logger.Error("Metrics query fails", "operation", "usage", "provider_id", filters.ProviderID, "model", string(filters.Model), "error", rangeErr)
			return nil, rangeErr
		}
		for name, metrics := range bucket.ByModel {
			model := models.ModelId(name)
			if !usageMatches(model, filters) {
				continue
			}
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
		From:       start,
		To:         end,
		BinSeconds: int64(width / time.Second),
		Bins:       make([]models.MetricsUsageBin, count),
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
		result.Bins[index] = models.MetricsUsageBin{Start: first.Add(time.Duration(index) * width), Models: usages}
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

// QueryLastActivity returns the start of the newest bucket with requests
// matching the provider and model filters, or nil when the retention period
// holds none. The time range filter is ignored.
func (s *Service) QueryLastActivity(filters models.MetricsFilters) (*time.Time, error) {
	end := time.Now()
	buckets, err := s.fetchBuckets(end.Add(-RetentionPeriod), end)
	if err != nil {
		s.logger.Error("Metrics query fails", "operation", "last_activity", "provider_id", filters.ProviderID, "model", string(filters.Model), "error", err)
		return nil, fmt.Errorf("fetch buckets: %w", err)
	}
	var latest *time.Time
	for _, bucket := range s.applyFilters(buckets, filters) {
		if bucket.TotalRequests == 0 {
			continue
		}
		if latest == nil || bucket.Timestamp.After(*latest) {
			timestamp := bucket.Timestamp
			latest = &timestamp
		}
	}
	return latest, nil
}

// GetDistinctModels returns a list of unique models from metrics data:
// in-memory buckets plus the SQLite model dimension rows. Virtual models are
// left out, as in QueryUsage.
func (s *Service) GetDistinctModels() ([]string, error) {
	modelSet := make(map[string]bool)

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

// fetchBuckets retrieves buckets from memory and database for the given time range.
func (s *Service) fetchBuckets(start, end time.Time) ([]*MetricBucket, error) {
	var buckets []*MetricBucket

	// Clone in-memory buckets under the read lock so callers never race with
	// recordEvent mutating the live bucket fields and maps.
	s.mutex.RLock()
	for timestamp, bucket := range s.recentBuckets {
		if (timestamp.Equal(start) || timestamp.After(start)) && (timestamp.Equal(end) || timestamp.Before(end)) {
			buckets = append(buckets, cloneMetricBucket(bucket))
		}
	}
	s.mutex.RUnlock()

	// Fetch from database (historical data)
	databaseBuckets, err := s.loadBucketsInRange(start, end)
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

// applyFilters filters buckets based on provider and model.
func (s *Service) applyFilters(buckets []*MetricBucket, filters models.MetricsFilters) []*MetricBucket {
	if filters.ProviderID == "" && filters.Model == "" {
		return buckets
	}

	var filtered []*MetricBucket
	for _, bucket := range buckets {
		filteredBucket := s.filterBucket(bucket, filters)
		if filteredBucket != nil {
			filtered = append(filtered, filteredBucket)
		}
	}

	return filtered
}

// filterBucket creates a filtered copy of a bucket based on filters.
func (s *Service) filterBucket(bucket *MetricBucket, filters models.MetricsFilters) *MetricBucket {
	filtered := &MetricBucket{
		Timestamp:      bucket.Timestamp,
		ByProviderID:   make(map[string]*ProviderMetrics),
		ByProviderType: make(map[string]*ProviderMetrics),
		ByModel:        make(map[string]*ModelMetrics),
		ErrorsByType:   make(map[string]int64),
	}

	// Filter by provider ID
	if filters.ProviderID != "" {
		if providerMetrics, exists := bucket.ByProviderID[filters.ProviderID]; exists {
			filtered.TotalRequests = providerMetrics.Requests
			filtered.TotalErrors = providerMetrics.Errors
			filtered.TokensInput = providerMetrics.TokensInput
			filtered.TokensOutput = providerMetrics.TokensOutput
			filtered.PeakRequests = providerMetrics.PeakRequests
			filtered.PeakInputTokens = providerMetrics.PeakInputTokens
			filtered.PeakOutputTokens = providerMetrics.PeakOutputTokens
			filtered.DurationSum = providerMetrics.DurationSum
			filtered.DurationCount = providerMetrics.DurationCount
		} else {
			return nil
		}
	} else {
		filtered.TotalRequests = bucket.TotalRequests
		filtered.TotalErrors = bucket.TotalErrors
		filtered.TokensInput = bucket.TokensInput
		filtered.TokensOutput = bucket.TokensOutput
		filtered.PeakRequests = bucket.PeakRequests
		filtered.PeakInputTokens = bucket.PeakInputTokens
		filtered.PeakOutputTokens = bucket.PeakOutputTokens
		filtered.DurationSum = bucket.DurationSum
		filtered.DurationCount = bucket.DurationCount
	}

	// Filter by model
	if filters.Model != "" {
		if modelMetrics, exists := bucket.ByModel[string(filters.Model)]; exists {
			filtered.TotalRequests = modelMetrics.Requests
			filtered.TotalErrors = modelMetrics.Errors
			filtered.TokensInput = modelMetrics.TokensInput
			filtered.TokensOutput = modelMetrics.TokensOutput
			filtered.PeakRequests = modelMetrics.PeakRequests
			filtered.PeakInputTokens = modelMetrics.PeakInputTokens
			filtered.PeakOutputTokens = modelMetrics.PeakOutputTokens
		} else {
			return nil
		}
	}

	return filtered
}

// TokenUsageInfo contains usage statistics for a token.
type TokenUsageInfo struct {
	Requests int64      `json:"requests"`
	LastUsed *time.Time `json:"last_used,omitempty"`
}

// GetTokenUsage returns usage statistics for each token.
func (s *Service) GetTokenUsage() (map[string]*TokenUsageInfo, error) {
	usage := make(map[string]*TokenUsageInfo)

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
