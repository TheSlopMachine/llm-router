// Calendar metric buckets own migration version 14 of the cache file.
//
// Buckets used to be 30 minutes, 2 hours and 6 hours wide, aligned to UTC.
// Version 14 converts them to local hours ("1h") and local days ("1d").
// Buckets wider than an hour split evenly into the hours they cover, and
// the result is marked approximate. Totals stay the same. The router time
// zone is a newer setting than these buckets, so the host zone applies.
package migrations

import (
	"context"
	"fmt"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// calendarBucketBatch keeps one insert below the SQLite parameter limit.
const calendarBucketBatch = 500

type calendarMetricBucket struct {
	Granularity             string    `gorm:"primaryKey"`
	Timestamp               time.Time `gorm:"primaryKey;index:idx_metric_buckets_timestamp"`
	TotalRequests           int64     `gorm:"not null"`
	TotalErrors             int64     `gorm:"not null"`
	TokensInput             int64     `gorm:"not null"`
	TokensOutput            int64     `gorm:"not null"`
	PeakRequests            int64     `gorm:"not null"`
	PeakInputTokens         int64     `gorm:"not null"`
	PeakOutputTokens        int64     `gorm:"not null"`
	DurationSumMicroseconds int64     `gorm:"not null"`
	DurationCount           int64     `gorm:"not null"`
	Approximate             bool      `gorm:"not null;default:false"`
}

// TableName pins the metric buckets table name.
func (calendarMetricBucket) TableName() string {
	return "metric_buckets"
}

func upCacheCalendarMetricBuckets(transaction *gorm.DB) error {
	return convertMetricBuckets(transaction, calendar.Calendar{Location: time.Local, WeekStart: time.Monday})
}

// convertMetricBuckets rewrites the stored buckets for one calendar.
func convertMetricBuckets(transaction *gorm.DB, zone calendar.Calendar) error {
	ctx := context.Background()
	migrator := transaction.Migrator()
	if !migrator.HasColumn(&calendarMetricBucket{}, "Approximate") {
		if err := migrator.AddColumn(&calendarMetricBucket{}, "Approximate"); err != nil {
			return fmt.Errorf("add metric_buckets.approximate: %w", err)
		}
	}
	buckets, err := query.Find[calendarMetricBucket](ctx, transaction)
	if err != nil {
		return fmt.Errorf("load metric buckets: %w", err)
	}
	providers, err := query.Find[cacheMetricBucketProvider](ctx, transaction)
	if err != nil {
		return fmt.Errorf("load metric bucket providers: %w", err)
	}
	modelRows, err := query.Find[cacheMetricBucketModel](ctx, transaction)
	if err != nil {
		return fmt.Errorf("load metric bucket models: %w", err)
	}
	tokens, err := query.Find[cacheMetricBucketToken](ctx, transaction)
	if err != nil {
		return fmt.Errorf("load metric bucket tokens: %w", err)
	}
	errorTypes, err := query.Find[cacheMetricBucketErrorType](ctx, transaction)
	if err != nil {
		return fmt.Errorf("load metric bucket error types: %w", err)
	}

	type bucketKey struct {
		granularity string
		unix        int64
	}
	type childKey struct {
		bucketKey
		dimension, key string
	}
	newBuckets := map[bucketKey]*calendarMetricBucket{}
	for _, row := range buckets {
		targets := calendarTargets(zone, row.Granularity, row.Timestamp)
		for _, target := range targets {
			key := bucketKey{target.granularity, target.start.Unix()}
			sum := newBuckets[key]
			if sum == nil {
				sum = &calendarMetricBucket{Granularity: target.granularity, Timestamp: target.start}
				newBuckets[key] = sum
			}
			sum.TotalRequests += target.share(row.TotalRequests)
			sum.TotalErrors += target.share(row.TotalErrors)
			sum.TokensInput += target.share(row.TokensInput)
			sum.TokensOutput += target.share(row.TokensOutput)
			sum.DurationSumMicroseconds += target.share(row.DurationSumMicroseconds)
			sum.DurationCount += target.share(row.DurationCount)
			sum.PeakRequests = max(sum.PeakRequests, row.PeakRequests)
			sum.PeakInputTokens = max(sum.PeakInputTokens, row.PeakInputTokens)
			sum.PeakOutputTokens = max(sum.PeakOutputTokens, row.PeakOutputTokens)
			sum.Approximate = sum.Approximate || target.parts > 1
		}
	}
	newProviders := map[childKey]*cacheMetricBucketProvider{}
	for _, row := range providers {
		for _, target := range calendarTargets(zone, row.Granularity, row.Timestamp) {
			key := childKey{bucketKey{target.granularity, target.start.Unix()}, row.Dimension, row.Key}
			sum := newProviders[key]
			if sum == nil {
				sum = &cacheMetricBucketProvider{Granularity: target.granularity, Timestamp: target.start, Dimension: row.Dimension, Key: row.Key}
				newProviders[key] = sum
			}
			sum.Requests += target.share(row.Requests)
			sum.Errors += target.share(row.Errors)
			sum.TokensInput += target.share(row.TokensInput)
			sum.TokensOutput += target.share(row.TokensOutput)
			sum.PeakRequests = max(sum.PeakRequests, row.PeakRequests)
			sum.PeakInputTokens = max(sum.PeakInputTokens, row.PeakInputTokens)
			sum.PeakOutputTokens = max(sum.PeakOutputTokens, row.PeakOutputTokens)
		}
	}
	newModels := map[childKey]*cacheMetricBucketModel{}
	for _, row := range modelRows {
		for _, target := range calendarTargets(zone, row.Granularity, row.Timestamp) {
			key := childKey{bucketKey{target.granularity, target.start.Unix()}, "", row.ModelID}
			sum := newModels[key]
			if sum == nil {
				sum = &cacheMetricBucketModel{Granularity: target.granularity, Timestamp: target.start, ModelID: row.ModelID}
				newModels[key] = sum
			}
			sum.Requests += target.share(row.Requests)
			sum.Errors += target.share(row.Errors)
			sum.TokensInput += target.share(row.TokensInput)
			sum.TokensOutput += target.share(row.TokensOutput)
			sum.PeakRequests = max(sum.PeakRequests, row.PeakRequests)
			sum.PeakInputTokens = max(sum.PeakInputTokens, row.PeakInputTokens)
			sum.PeakOutputTokens = max(sum.PeakOutputTokens, row.PeakOutputTokens)
		}
	}
	newTokens := map[childKey]*cacheMetricBucketToken{}
	for _, row := range tokens {
		for _, target := range calendarTargets(zone, row.Granularity, row.Timestamp) {
			key := childKey{bucketKey{target.granularity, target.start.Unix()}, "", row.TokenID}
			sum := newTokens[key]
			if sum == nil {
				sum = &cacheMetricBucketToken{Granularity: target.granularity, Timestamp: target.start, TokenID: row.TokenID}
				newTokens[key] = sum
			}
			sum.Requests += target.share(row.Requests)
			sum.Errors += target.share(row.Errors)
			sum.TokensInput += target.share(row.TokensInput)
			sum.TokensOutput += target.share(row.TokensOutput)
			sum.PeakRequests = max(sum.PeakRequests, row.PeakRequests)
			sum.PeakInputTokens = max(sum.PeakInputTokens, row.PeakInputTokens)
			sum.PeakOutputTokens = max(sum.PeakOutputTokens, row.PeakOutputTokens)
			if row.LastUsed != nil && (sum.LastUsed == nil || row.LastUsed.After(*sum.LastUsed)) {
				sum.LastUsed = row.LastUsed
			}
		}
	}
	newErrorTypes := map[childKey]*cacheMetricBucketErrorType{}
	for _, row := range errorTypes {
		for _, target := range calendarTargets(zone, row.Granularity, row.Timestamp) {
			key := childKey{bucketKey{target.granularity, target.start.Unix()}, "", row.ErrorType}
			sum := newErrorTypes[key]
			if sum == nil {
				sum = &cacheMetricBucketErrorType{Granularity: target.granularity, Timestamp: target.start, ErrorType: row.ErrorType}
				newErrorTypes[key] = sum
			}
			sum.Count += target.share(row.Count)
		}
	}

	// Children first: the parent delete must not depend on the cascade.
	stale := clause.Neq{Column: "granularity", Value: "1m"}
	if _, err := query.Delete[cacheMetricBucketProvider](ctx, transaction, stale); err != nil {
		return fmt.Errorf("delete old metric bucket providers: %w", err)
	}
	if _, err := query.Delete[cacheMetricBucketModel](ctx, transaction, stale); err != nil {
		return fmt.Errorf("delete old metric bucket models: %w", err)
	}
	if _, err := query.Delete[cacheMetricBucketToken](ctx, transaction, stale); err != nil {
		return fmt.Errorf("delete old metric bucket tokens: %w", err)
	}
	if _, err := query.Delete[cacheMetricBucketErrorType](ctx, transaction, stale); err != nil {
		return fmt.Errorf("delete old metric bucket error types: %w", err)
	}
	if _, err := query.Delete[calendarMetricBucket](ctx, transaction, stale); err != nil {
		return fmt.Errorf("delete old metric buckets: %w", err)
	}
	if err := insertCalendarRows(ctx, transaction, newBuckets); err != nil {
		return fmt.Errorf("store metric buckets: %w", err)
	}
	if err := insertCalendarRows(ctx, transaction, newProviders); err != nil {
		return fmt.Errorf("store metric bucket providers: %w", err)
	}
	if err := insertCalendarRows(ctx, transaction, newModels); err != nil {
		return fmt.Errorf("store metric bucket models: %w", err)
	}
	if err := insertCalendarRows(ctx, transaction, newTokens); err != nil {
		return fmt.Errorf("store metric bucket tokens: %w", err)
	}
	if err := insertCalendarRows(ctx, transaction, newErrorTypes); err != nil {
		return fmt.Errorf("store metric bucket error types: %w", err)
	}
	return nil
}

func insertCalendarRows[K comparable, T any](ctx context.Context, transaction *gorm.DB, sums map[K]*T) error {
	if len(sums) == 0 {
		return nil
	}
	rows := make([]T, 0, len(sums))
	for _, sum := range sums {
		rows = append(rows, *sum)
	}
	return query.CreateInBatches(ctx, transaction, &rows, calendarBucketBatch)
}

// calendarTarget is one new bucket that receives a part of an old one.
type calendarTarget struct {
	granularity string
	start       time.Time
	part, parts int64
}

// share returns the part of a counter that belongs to the target. The first
// parts take the remainder, so all shares add up to the counter.
func (target calendarTarget) share(count int64) int64 {
	share := count / target.parts
	if target.part < count%target.parts {
		share++
	}
	return share
}

// calendarTargets lists the hour and day buckets an old bucket spreads over.
func calendarTargets(zone calendar.Calendar, granularity string, start time.Time) []calendarTarget {
	parts := int64(1)
	switch granularity {
	case "2h":
		parts = 2
	case "6h":
		parts = 6
	}
	targets := make([]calendarTarget, 0, 2*parts)
	for part := range parts {
		hour := zone.HourStart(start.Add(time.Duration(part) * time.Hour))
		targets = append(targets,
			calendarTarget{granularity: "1h", start: hour.UTC(), part: part, parts: parts},
			calendarTarget{granularity: "1d", start: zone.DayStart(hour).UTC(), part: part, parts: parts})
	}
	return targets
}
