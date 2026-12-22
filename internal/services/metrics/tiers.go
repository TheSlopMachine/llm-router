package metrics

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Granularities of the stored tiers. Every request counts once in each tier,
// so a query must read exactly one of them.
const (
	tierMinute = "1m"
	tierHour   = "1h"
	tierDay    = "1d"
)

// Retention of the two fine tiers. The day tier keeps Service.retention.
const (
	minuteRetention = 2 * time.Hour
	hourRetention   = 62 * 24 * time.Hour
)

// maxRecentBuckets bounds in-memory retention when SQLite writes fail
// persistently (24 hours of 1-minute buckets).
const maxRecentBuckets = 24 * 60

// tierStart is the start of the bucket that holds the moment in a tier.
func tierStart(zone calendar.Calendar, granularity string, moment time.Time) time.Time {
	switch granularity {
	case tierHour:
		return zone.HourStart(moment)
	case tierDay:
		return zone.DayStart(moment)
	default:
		return moment.Truncate(time.Minute)
	}
}

// flush adds every in-memory bucket to the stored tiers. Requests count at
// their start time, so a long stream reaches a minute, hour or day that was
// stored before: a flush adds to the rows and never replaces them.
func (s *Service) flush() error {
	if s.sqliteDatabase == nil {
		return nil
	}
	ctx := context.Background()
	zone, err := s.calendar(ctx)
	if err != nil {
		return fmt.Errorf("read calendar: %w", err)
	}

	// Readers wait, so they never see a bucket twice or not at all.
	s.flushMutex.Lock()
	defer s.flushMutex.Unlock()
	s.mutex.Lock()
	pending := s.recentBuckets
	s.recentBuckets = make(map[time.Time]*MetricBucket)
	s.mutex.Unlock()

	total := len(pending)
	for timestamp, bucket := range pending {
		if err := s.addToTiers(ctx, zone, bucket); err != nil {
			s.logger.Error("Metrics flush fails", "operation", "flush", "timestamp", timestamp, "count", total, "error", err)
			s.restoreBuckets(pending)
			return err
		}
		delete(pending, timestamp)
	}
	s.logger.Debug("Metrics flush succeeded", "operation", "flush", "count", total)
	return nil
}

// restoreBuckets returns buckets to memory after a failed flush and drops
// the oldest ones above maxRecentBuckets.
func (s *Service) restoreBuckets(pending map[time.Time]*MetricBucket) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for timestamp, bucket := range pending {
		if current := s.recentBuckets[timestamp]; current != nil {
			mergeBucket(bucket, current)
			raisePeaks(bucket)
		}
		s.recentBuckets[timestamp] = bucket
	}
	dropped := 0
	for len(s.recentBuckets) > maxRecentBuckets {
		var oldest time.Time
		for timestamp := range s.recentBuckets {
			if oldest.IsZero() || timestamp.Before(oldest) {
				oldest = timestamp
			}
		}
		delete(s.recentBuckets, oldest)
		dropped++
	}
	if dropped > 0 {
		s.logger.Warn("Metrics oldest buckets evicted after persist failures", "operation", "evict", "count", dropped)
	}
}

// addToTiers adds one minute bucket to its minute, hour and day rows in one
// transaction.
func (s *Service) addToTiers(ctx context.Context, zone calendar.Calendar, bucket *MetricBucket) error {
	return s.sqliteDatabase.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		addition := cloneMetricBucket(bucket)
		for _, granularity := range []string{tierMinute, tierHour, tierDay} {
			start := tierStart(zone, granularity, bucket.Timestamp).UTC()
			stored, err := s.loadTierBucket(ctx, transaction, start, granularity)
			if err != nil {
				return err
			}
			mergeBucket(stored, addition)
			if granularity == tierMinute {
				// Peaks are per minute, so they follow from the whole
				// minute, not from the part this flush adds.
				raisePeaks(stored)
				addition = cloneMetricBucket(bucket)
				copyPeaks(addition, stored)
			}
			if err := s.writeBucket(ctx, transaction, stored, granularity); err != nil {
				return err
			}
		}
		return nil
	})
}

// loadTierBucket loads one stored bucket, or an empty one.
func (s *Service) loadTierBucket(ctx context.Context, transaction *gorm.DB, start time.Time, granularity string) (*MetricBucket, error) {
	row, err := query.First[record.MetricBucket](ctx, transaction,
		clause.Eq{Column: "granularity", Value: granularity},
		clause.Eq{Column: "timestamp", Value: start},
	)
	if err != nil {
		translated := db.Translate(err)
		if errors.Is(translated, apierrors.ErrNotFound) {
			return newMetricBucket(start), nil
		}
		return nil, fmt.Errorf("load %s bucket: %w", granularity, translated)
	}
	bucket := toMetricBucket(row)
	if err := s.attachBucketDimensions(ctx, transaction, []record.MetricBucket{row}, []*MetricBucket{bucket}); err != nil {
		return nil, fmt.Errorf("load %s bucket dimensions: %w", granularity, err)
	}
	return bucket, nil
}

// cleanup deletes rows past the retention of their tier.
func (s *Service) cleanup() error {
	now := s.now()
	for _, tier := range []struct {
		granularity string
		retention   time.Duration
	}{
		{tierMinute, minuteRetention},
		{tierHour, min(hourRetention, s.retention)},
		{tierDay, s.retention},
	} {
		if err := s.deleteBucketsOlderThan(tier.granularity, now.Add(-tier.retention)); err != nil {
			return err
		}
	}
	return nil
}

// newMetricBucket returns an empty bucket.
func newMetricBucket(start time.Time) *MetricBucket {
	return &MetricBucket{
		Timestamp:      start,
		ByProviderID:   make(map[string]*ProviderMetrics),
		ByProviderType: make(map[string]*ProviderMetrics),
		ByModel:        make(map[string]*ModelMetrics),
		ByTokenID:      make(map[string]*TokenMetrics),
		ErrorsByType:   make(map[string]int64),
	}
}

// entryOf returns the entry of a key and creates it when missing.
func entryOf[T any](entries map[string]*T, key string) *T {
	entry := entries[key]
	if entry == nil {
		entry = new(T)
		entries[key] = entry
	}
	return entry
}

// mergeBucket adds the counters of source to destination and keeps the
// higher peaks. The timestamp of destination stays.
func mergeBucket(destination, source *MetricBucket) {
	destination.TotalRequests += source.TotalRequests
	destination.TotalErrors += source.TotalErrors
	destination.TokensInput += source.TokensInput
	destination.TokensOutput += source.TokensOutput
	destination.PeakRequests = max(destination.PeakRequests, source.PeakRequests)
	destination.PeakInputTokens = max(destination.PeakInputTokens, source.PeakInputTokens)
	destination.PeakOutputTokens = max(destination.PeakOutputTokens, source.PeakOutputTokens)
	destination.DurationSum += source.DurationSum
	destination.DurationCount += source.DurationCount
	destination.Approximate = destination.Approximate || source.Approximate
	for key, metrics := range source.ByProviderID {
		mergeProviderMetrics(entryOf(destination.ByProviderID, key), metrics)
	}
	for key, metrics := range source.ByProviderType {
		mergeProviderMetrics(entryOf(destination.ByProviderType, key), metrics)
	}
	for key, metrics := range source.ByModel {
		mergeModelMetrics(entryOf(destination.ByModel, key), metrics)
	}
	for key, metrics := range source.ByTokenID {
		mergeTokenMetrics(entryOf(destination.ByTokenID, key), metrics)
	}
	for errorType, count := range source.ErrorsByType {
		destination.ErrorsByType[errorType] += count
	}
}

func mergeProviderMetrics(destination, source *ProviderMetrics) {
	destination.Requests += source.Requests
	destination.Errors += source.Errors
	destination.TokensInput += source.TokensInput
	destination.TokensOutput += source.TokensOutput
	destination.PeakRequests = max(destination.PeakRequests, source.PeakRequests)
	destination.PeakInputTokens = max(destination.PeakInputTokens, source.PeakInputTokens)
	destination.PeakOutputTokens = max(destination.PeakOutputTokens, source.PeakOutputTokens)
	destination.DurationSum += source.DurationSum
	destination.DurationCount += source.DurationCount
}

func mergeModelMetrics(destination, source *ModelMetrics) {
	destination.Requests += source.Requests
	destination.Errors += source.Errors
	destination.TokensInput += source.TokensInput
	destination.TokensOutput += source.TokensOutput
	destination.PeakRequests = max(destination.PeakRequests, source.PeakRequests)
	destination.PeakInputTokens = max(destination.PeakInputTokens, source.PeakInputTokens)
	destination.PeakOutputTokens = max(destination.PeakOutputTokens, source.PeakOutputTokens)
}

func mergeTokenMetrics(destination, source *TokenMetrics) {
	destination.Requests += source.Requests
	destination.Errors += source.Errors
	destination.TokensInput += source.TokensInput
	destination.TokensOutput += source.TokensOutput
	destination.PeakRequests = max(destination.PeakRequests, source.PeakRequests)
	destination.PeakInputTokens = max(destination.PeakInputTokens, source.PeakInputTokens)
	destination.PeakOutputTokens = max(destination.PeakOutputTokens, source.PeakOutputTokens)
	if source.LastUsed != nil && (destination.LastUsed == nil || source.LastUsed.After(*destination.LastUsed)) {
		lastUsed := *source.LastUsed
		destination.LastUsed = &lastUsed
	}
}

// raisePeaks sets the peaks of a one-minute bucket to its totals.
func raisePeaks(bucket *MetricBucket) {
	bucket.PeakRequests, bucket.PeakInputTokens, bucket.PeakOutputTokens = bucket.TotalRequests, bucket.TokensInput, bucket.TokensOutput
	for _, entries := range []map[string]*ProviderMetrics{bucket.ByProviderID, bucket.ByProviderType} {
		for _, metrics := range entries {
			metrics.PeakRequests, metrics.PeakInputTokens, metrics.PeakOutputTokens = metrics.Requests, metrics.TokensInput, metrics.TokensOutput
		}
	}
	for _, metrics := range bucket.ByModel {
		metrics.PeakRequests, metrics.PeakInputTokens, metrics.PeakOutputTokens = metrics.Requests, metrics.TokensInput, metrics.TokensOutput
	}
	for _, metrics := range bucket.ByTokenID {
		metrics.PeakRequests, metrics.PeakInputTokens, metrics.PeakOutputTokens = metrics.Requests, metrics.TokensInput, metrics.TokensOutput
	}
}

// copyPeaks gives destination the peaks source has for the same entries.
// Source must hold every entry of destination.
func copyPeaks(destination, source *MetricBucket) {
	destination.PeakRequests, destination.PeakInputTokens, destination.PeakOutputTokens = source.PeakRequests, source.PeakInputTokens, source.PeakOutputTokens
	copyProviders := func(destination, source map[string]*ProviderMetrics) {
		for key, metrics := range destination {
			from := source[key]
			metrics.PeakRequests, metrics.PeakInputTokens, metrics.PeakOutputTokens = from.PeakRequests, from.PeakInputTokens, from.PeakOutputTokens
		}
	}
	copyProviders(destination.ByProviderID, source.ByProviderID)
	copyProviders(destination.ByProviderType, source.ByProviderType)
	for key, metrics := range destination.ByModel {
		from := source.ByModel[key]
		metrics.PeakRequests, metrics.PeakInputTokens, metrics.PeakOutputTokens = from.PeakRequests, from.PeakInputTokens, from.PeakOutputTokens
	}
	for key, metrics := range destination.ByTokenID {
		from := source.ByTokenID[key]
		metrics.PeakRequests, metrics.PeakInputTokens, metrics.PeakOutputTokens = from.PeakRequests, from.PeakInputTokens, from.PeakOutputTokens
	}
}
