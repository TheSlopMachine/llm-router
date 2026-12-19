package metrics

import (
	"context"
	"fmt"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// maxRecentBuckets bounds in-memory retention when SQLite writes fail
// persistently (24 hours of 1-minute buckets).
const maxRecentBuckets = 24 * 60

// evictOverflowBuckets drops the oldest in-memory buckets when persistent
// flush failures push recentBuckets past maxRecentBuckets.
func (s *Service) evictOverflowBuckets() {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	excess := len(s.recentBuckets) - maxRecentBuckets
	if excess <= 0 {
		return
	}
	dropped := 0
	for dropped < excess {
		var oldest time.Time
		first := true
		for timestamp := range s.recentBuckets {
			if first || timestamp.Before(oldest) {
				oldest = timestamp
				first = false
			}
		}
		if first {
			break
		}
		delete(s.recentBuckets, oldest)
		dropped++
	}
	if dropped > 0 {
		s.logger.Warn("Metrics oldest buckets evicted after persist failures", "operation", "evict", "count", dropped)
	}
}

// compressAndPersist compresses old in-memory buckets and persists them to SQLite.
func (s *Service) compressAndPersist() error {
	now := time.Now()
	cutoff := now.Add(-memoryWindow)

	s.mutex.Lock()
	var toCompress []*MetricBucket
	var toDelete []time.Time

	for timestamp, bucket := range s.recentBuckets {
		if timestamp.Before(cutoff) {
			toCompress = append(toCompress, bucket)
			toDelete = append(toDelete, timestamp)
		}
	}
	s.mutex.Unlock()

	if len(toCompress) == 0 {
		s.logger.Debug("Metrics compress skipped", "operation", "compress", "granularity", "30m", "cutoff", cutoff)
		return nil
	}

	// Group into 30-minute windows and compress
	grouped := s.groupBuckets(toCompress, 30*time.Minute)
	for windowStart, buckets := range grouped {
		compressed := s.compressBuckets(buckets, 30*time.Minute)
		if err := s.persistBucket(compressed, "30m"); err != nil {
			s.logger.Error("Metrics bucket persist fails", "operation", "compress", "granularity", "30m", "timestamp", windowStart, "count", len(buckets), "error", err)
			s.evictOverflowBuckets()
			return fmt.Errorf("persist 30m bucket: %w", err)
		}
	}

	// Evict from memory only after durable writes.
	s.mutex.Lock()
	for _, timestamp := range toDelete {
		delete(s.recentBuckets, timestamp)
	}
	s.mutex.Unlock()

	s.logger.Debug("Metrics buckets compressed", "operation", "compress", "granularity", "30m", "count", len(toCompress), "cutoff", cutoff)
	return nil
}

// groupBuckets groups buckets into time windows.
func (s *Service) groupBuckets(buckets []*MetricBucket, window time.Duration) map[time.Time][]*MetricBucket {
	grouped := make(map[time.Time][]*MetricBucket)
	for _, bucket := range buckets {
		windowStart := bucket.Timestamp.Truncate(window)
		grouped[windowStart] = append(grouped[windowStart], bucket)
	}
	return grouped
}

// compressBuckets aggregates multiple buckets into one.
func (s *Service) compressBuckets(buckets []*MetricBucket, targetInterval time.Duration) *MetricBucket {
	if len(buckets) == 0 {
		return nil
	}

	// Use the first bucket's truncated timestamp as the base
	compressed := &MetricBucket{
		Timestamp:      buckets[0].Timestamp.Truncate(targetInterval),
		ByProviderID:   make(map[string]*ProviderMetrics),
		ByProviderType: make(map[string]*ProviderMetrics),
		ByModel:        make(map[string]*ModelMetrics),
		ByTokenID:      make(map[string]*TokenMetrics),
		ErrorsByType:   make(map[string]int64),
	}

	for _, bucket := range buckets {
		// Aggregate totals (sum), peaks (max per-minute)
		compressed.TotalRequests += bucket.TotalRequests
		compressed.TotalErrors += bucket.TotalErrors
		compressed.TokensInput += bucket.TokensInput
		compressed.TokensOutput += bucket.TokensOutput
		compressed.PeakRequests = maxInt64(compressed.PeakRequests, bucket.PeakRequests)
		compressed.PeakInputTokens = maxInt64(compressed.PeakInputTokens, bucket.PeakInputTokens)
		compressed.PeakOutputTokens = maxInt64(compressed.PeakOutputTokens, bucket.PeakOutputTokens)
		compressed.DurationSum += bucket.DurationSum
		compressed.DurationCount += bucket.DurationCount

		// Aggregate provider ID metrics
		for id, providerMetrics := range bucket.ByProviderID {
			if compressed.ByProviderID[id] == nil {
				compressed.ByProviderID[id] = &ProviderMetrics{}
			}
			s.mergeProviderMetrics(compressed.ByProviderID[id], providerMetrics)
		}

		// Aggregate provider type metrics
		for providerType, providerMetrics := range bucket.ByProviderType {
			if compressed.ByProviderType[providerType] == nil {
				compressed.ByProviderType[providerType] = &ProviderMetrics{}
			}
			s.mergeProviderMetrics(compressed.ByProviderType[providerType], providerMetrics)
		}

		// Aggregate model metrics
		for model, modelMetrics := range bucket.ByModel {
			if compressed.ByModel[model] == nil {
				compressed.ByModel[model] = &ModelMetrics{}
			}
			s.mergeModelMetrics(compressed.ByModel[model], modelMetrics)
		}

		// Aggregate token metrics
		for tokenID, tokenMetrics := range bucket.ByTokenID {
			if compressed.ByTokenID[tokenID] == nil {
				compressed.ByTokenID[tokenID] = &TokenMetrics{}
			}
			s.mergeTokenMetrics(compressed.ByTokenID[tokenID], tokenMetrics)
		}

		// Aggregate error types
		for errorType, count := range bucket.ErrorsByType {
			compressed.ErrorsByType[errorType] += count
		}
	}

	return compressed
}

// mergeProviderMetrics merges source into destination.
func (s *Service) mergeProviderMetrics(destination, source *ProviderMetrics) {
	destination.Requests += source.Requests
	destination.Errors += source.Errors
	destination.TokensInput += source.TokensInput
	destination.TokensOutput += source.TokensOutput
	destination.PeakRequests = maxInt64(destination.PeakRequests, source.PeakRequests)
	destination.PeakInputTokens = maxInt64(destination.PeakInputTokens, source.PeakInputTokens)
	destination.PeakOutputTokens = maxInt64(destination.PeakOutputTokens, source.PeakOutputTokens)
	destination.DurationSum += source.DurationSum
	destination.DurationCount += source.DurationCount
}

// mergeModelMetrics merges source into destination.
func (s *Service) mergeModelMetrics(destination, source *ModelMetrics) {
	destination.Requests += source.Requests
	destination.Errors += source.Errors
	destination.TokensInput += source.TokensInput
	destination.TokensOutput += source.TokensOutput
	destination.PeakRequests = maxInt64(destination.PeakRequests, source.PeakRequests)
	destination.PeakInputTokens = maxInt64(destination.PeakInputTokens, source.PeakInputTokens)
	destination.PeakOutputTokens = maxInt64(destination.PeakOutputTokens, source.PeakOutputTokens)
}

// mergeTokenMetrics merges source into destination.
func (s *Service) mergeTokenMetrics(destination, source *TokenMetrics) {
	destination.Requests += source.Requests
	destination.Errors += source.Errors
	destination.TokensInput += source.TokensInput
	destination.TokensOutput += source.TokensOutput
	destination.PeakRequests = maxInt64(destination.PeakRequests, source.PeakRequests)
	destination.PeakInputTokens = maxInt64(destination.PeakInputTokens, source.PeakInputTokens)
	destination.PeakOutputTokens = maxInt64(destination.PeakOutputTokens, source.PeakOutputTokens)

	// Keep the most recent LastUsed timestamp
	if source.LastUsed != nil {
		if destination.LastUsed == nil || source.LastUsed.After(*destination.LastUsed) {
			destination.LastUsed = source.LastUsed
		}
	}
}

// compressOldBuckets compresses buckets of one granularity into another.
func (s *Service) compressOldBuckets(cutoff time.Time, fromGranularity, toGranularity string, targetInterval time.Duration) error {
	// Load buckets from SQLite with dimensions so rollups preserve them.
	buckets, err := s.loadBucketsByGranularitySQLite(context.Background(), cutoff, fromGranularity)
	if err != nil {
		s.logger.Error("Metrics bucket load fails", "operation", "compress", "granularity", fromGranularity, "cutoff", cutoff, "error", err)
		return fmt.Errorf("load buckets: %w", err)
	}

	if len(buckets) == 0 {
		s.logger.Debug("Metrics compress skipped", "operation", "compress", "granularity", toGranularity, "cutoff", cutoff)
		return nil
	}

	// Group and compress
	grouped := s.groupBuckets(buckets, targetInterval)
	ctx := context.Background()
	if s.sqliteDatabase == nil {
		s.logger.Warn("Metrics compression skipped", "operation", "compress", "granularity", toGranularity, "cutoff", cutoff)
		return nil
	}
	// Roll up and remove source buckets in one transaction so a partial
	// failure cannot overwrite a target window with only surviving rows.
	if err := s.sqliteDatabase.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		for windowStart, group := range grouped {
			compressed := s.compressBuckets(group, targetInterval)
			rows := []record.MetricBucket{toMetricBucketRecord(compressed, toGranularity)}
			if err := query.CreateInBatches(ctx, transaction, &rows, metricBucketBatchSize(), clause.OnConflict{
				Columns:   []clause.Column{{Name: "granularity"}, {Name: "timestamp"}},
				UpdateAll: true,
			}); err != nil {
				s.logger.Error("Metrics bucket persist fails", "operation", "compress", "granularity", toGranularity, "timestamp", windowStart, "count", len(group), "error", err)
				return fmt.Errorf("persist %s bucket: %w", toGranularity, db.Translate(err))
			}
			if err := s.persistMetricBucketDimensions(ctx, transaction, compressed, toGranularity); err != nil {
				s.logger.Error("Metrics bucket persist fails", "operation", "compress", "granularity", toGranularity, "timestamp", windowStart, "count", len(group), "error", err)
				return fmt.Errorf("persist %s bucket: %w", toGranularity, err)
			}
		}
		for _, bucket := range buckets {
			if _, err := query.Delete[record.MetricBucket](ctx, transaction,
				clause.Eq{Column: "granularity", Value: fromGranularity},
				clause.Eq{Column: "timestamp", Value: bucket.Timestamp.UTC()},
			); err != nil {
				s.logger.Error("Metrics bucket delete fails", "operation", "compress", "granularity", fromGranularity, "timestamp", bucket.Timestamp, "error", err)
				return fmt.Errorf("delete old bucket: %w", db.Translate(err))
			}
		}
		return nil
	}); err != nil {
		return err
	}

	s.logger.Debug("Metrics old buckets compressed", "operation", "compress", "granularity", toGranularity, "count", len(buckets), "cutoff", cutoff)
	return nil
}
