package metrics

import (
	"context"
	"fmt"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// maxFlushBatchSize keeps one insert below the SQLite parameter limit.
const maxFlushBatchSize = 500

// Provider dimensions: both share one table.
const (
	dimensionProviderID   = "provider_id"
	dimensionProviderType = "provider_type"
)

// toMetricBucket converts one stored row to an in-memory bucket without its
// dimensions.
func toMetricBucket(row record.MetricBucket) *MetricBucket {
	bucket := newMetricBucket(row.Timestamp)
	bucket.UsageCounters = row.UsageCounters
	bucket.DurationSum = row.DurationSumMicroseconds
	bucket.DurationCount = row.DurationCount
	bucket.Approximate = row.Approximate
	return bucket
}

// writeBucket replaces one stored bucket and its dimension rows.
func (s *Service) writeBucket(ctx context.Context, transaction *gorm.DB, bucket *MetricBucket, granularity calendar.Tier) error {
	timestamp := bucket.Timestamp.UTC()
	row := record.MetricBucket{
		Granularity: granularity, Timestamp: timestamp, UsageCounters: bucket.UsageCounters,
		DurationSumMicroseconds: bucket.DurationSum, DurationCount: bucket.DurationCount, Approximate: bucket.Approximate,
	}
	if err := query.Create(ctx, transaction, &row, clause.OnConflict{
		Columns:   []clause.Column{{Name: "granularity"}, {Name: "timestamp"}},
		UpdateAll: true,
	}); err != nil {
		return fmt.Errorf("write %s bucket: %w", granularity, db.Translate(err))
	}

	providers := make([]record.MetricBucketProvider, 0, len(bucket.ByProviderID)+len(bucket.ByProviderType))
	for dimension, entries := range map[string]map[string]*record.UsageCounters{dimensionProviderID: bucket.ByProviderID, dimensionProviderType: bucket.ByProviderType} {
		for key, counters := range entries {
			providers = append(providers, record.MetricBucketProvider{Granularity: granularity, Timestamp: timestamp, Dimension: dimension, Key: key, UsageCounters: *counters})
		}
	}
	modelRows := make([]record.MetricBucketModel, 0, len(bucket.ByModel))
	for key, counters := range bucket.ByModel {
		modelRows = append(modelRows, record.MetricBucketModel{Granularity: granularity, Timestamp: timestamp, ModelID: key, UsageCounters: *counters})
	}
	tokens := make([]record.MetricBucketToken, 0, len(bucket.ByTokenID))
	for key, metrics := range bucket.ByTokenID {
		tokens = append(tokens, record.MetricBucketToken{Granularity: granularity, Timestamp: timestamp, TokenID: key, UsageCounters: metrics.UsageCounters, LastUsed: metrics.LastUsed})
	}
	errorTypes := make([]record.MetricBucketErrorType, 0, len(bucket.ErrorsByType))
	for errorType, count := range bucket.ErrorsByType {
		errorTypes = append(errorTypes, record.MetricBucketErrorType{Granularity: granularity, Timestamp: timestamp, ErrorType: errorType, Count: count})
	}
	for _, replace := range []func() error{
		func() error { return replaceDimension(ctx, transaction, granularity, timestamp, providers) },
		func() error { return replaceDimension(ctx, transaction, granularity, timestamp, modelRows) },
		func() error { return replaceDimension(ctx, transaction, granularity, timestamp, tokens) },
		func() error { return replaceDimension(ctx, transaction, granularity, timestamp, errorTypes) },
	} {
		if err := replace(); err != nil {
			return fmt.Errorf("write %s bucket dimensions: %w", granularity, err)
		}
	}
	return nil
}

// replaceDimension replaces the rows of one dimension table in one bucket.
func replaceDimension[Row any](ctx context.Context, transaction *gorm.DB, granularity calendar.Tier, timestamp time.Time, rows []Row) error {
	if _, err := query.Delete[Row](ctx, transaction,
		clause.Eq{Column: "granularity", Value: granularity},
		clause.Eq{Column: "timestamp", Value: timestamp}); err != nil {
		return db.Translate(err)
	}
	if len(rows) == 0 {
		return nil
	}
	return db.Translate(query.CreateInBatches(ctx, transaction, &rows, maxFlushBatchSize))
}

// loadTierBuckets loads the buckets of one tier that start in [start, end),
// with their dimension rows.
func (s *Service) loadTierBuckets(ctx context.Context, granularity calendar.Tier, start, end time.Time) ([]*MetricBucket, error) {
	if s.sqliteDatabase == nil {
		return nil, nil
	}
	return loadBuckets(ctx, s.sqliteDatabase,
		clause.Eq{Column: "granularity", Value: granularity},
		clause.Gte{Column: "timestamp", Value: start.UTC()},
		clause.Lt{Column: "timestamp", Value: end.UTC()},
	)
}

// loadBuckets loads the buckets of one tier that match the conditions, in
// time order. The conditions apply to the dimension tables too.
func loadBuckets(ctx context.Context, handle *gorm.DB, conditions ...clause.Expression) ([]*MetricBucket, error) {
	rows, err := query.Find[record.MetricBucket](ctx, handle, append(conditions, clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "timestamp"}}}})...)
	if err != nil {
		return nil, db.Translate(err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	buckets := make([]*MetricBucket, 0, len(rows))
	// Buckets start on a full minute, so seconds identify them.
	byStart := make(map[int64]*MetricBucket, len(rows))
	for _, row := range rows {
		bucket := toMetricBucket(row)
		buckets = append(buckets, bucket)
		byStart[row.Timestamp.Unix()] = bucket
	}
	providers, err := query.Find[record.MetricBucketProvider](ctx, handle, conditions...)
	if err != nil {
		return nil, db.Translate(err)
	}
	for _, row := range providers {
		if bucket := byStart[row.Timestamp.Unix()]; bucket != nil {
			entries := bucket.ByProviderID
			if row.Dimension == dimensionProviderType {
				entries = bucket.ByProviderType
			}
			counters := row.UsageCounters
			entries[row.Key] = &counters
		}
	}
	modelRows, err := query.Find[record.MetricBucketModel](ctx, handle, conditions...)
	if err != nil {
		return nil, db.Translate(err)
	}
	for _, row := range modelRows {
		if bucket := byStart[row.Timestamp.Unix()]; bucket != nil {
			counters := row.UsageCounters
			bucket.ByModel[row.ModelID] = &counters
		}
	}
	tokens, err := query.Find[record.MetricBucketToken](ctx, handle, conditions...)
	if err != nil {
		return nil, db.Translate(err)
	}
	for _, row := range tokens {
		if bucket := byStart[row.Timestamp.Unix()]; bucket != nil {
			bucket.ByTokenID[row.TokenID] = &TokenMetrics{UsageCounters: row.UsageCounters, LastUsed: row.LastUsed}
		}
	}
	errorTypes, err := query.Find[record.MetricBucketErrorType](ctx, handle, conditions...)
	if err != nil {
		return nil, db.Translate(err)
	}
	for _, row := range errorTypes {
		if bucket := byStart[row.Timestamp.Unix()]; bucket != nil {
			bucket.ErrorsByType[row.ErrorType] = row.Count
		}
	}
	return buckets, nil
}
