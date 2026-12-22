// Usage amounts own migration version 16 of the cache file.
//
// Version 16 adds cached, cache-write and reasoning tokens, the value and
// charge in millionths of a US dollar, and the priced request counts to
// every metric row. Older rows read as unpriced. The request and error
// counts of metric_buckets take the names its child tables use.
package migrations

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

// UsageAmountColumns is exported because GORM skips unexported embedded types.
type UsageAmountColumns struct {
	TokensCachedInput int64 `gorm:"not null;default:0"`
	TokensCacheWrite  int64 `gorm:"not null;default:0"`
	TokensReasoning   int64 `gorm:"not null;default:0"`
	ValueMicroUSD     int64 `gorm:"column:value_micro_usd;not null;default:0"`
	ChargeMicroUSD    int64 `gorm:"column:charge_micro_usd;not null;default:0"`
	OverageMicroUSD   int64 `gorm:"column:overage_micro_usd;not null;default:0"`
	PricedRequests    int64 `gorm:"not null;default:0"`
	ReportedRequests  int64 `gorm:"not null;default:0"`
}

type usageAmountBucket struct{ UsageAmountColumns }

// TableName pins the metric buckets table name.
func (usageAmountBucket) TableName() string { return "metric_buckets" }

type usageAmountProvider struct{ UsageAmountColumns }

// TableName pins the metric bucket providers table name.
func (usageAmountProvider) TableName() string { return "metric_bucket_providers" }

type usageAmountModel struct{ UsageAmountColumns }

// TableName pins the metric bucket models table name.
func (usageAmountModel) TableName() string { return "metric_bucket_models" }

type usageAmountToken struct{ UsageAmountColumns }

// TableName pins the metric bucket tokens table name.
func (usageAmountToken) TableName() string { return "metric_bucket_tokens" }

// countedMetricBucket is a metric_buckets row with the version 16 names.
type countedMetricBucket struct {
	Granularity             string    `gorm:"primaryKey"`
	Timestamp               time.Time `gorm:"primaryKey"`
	Requests                int64     `gorm:"not null"`
	Errors                  int64     `gorm:"not null"`
	TokensInput             int64     `gorm:"not null"`
	TokensOutput            int64     `gorm:"not null"`
	PeakRequests            int64     `gorm:"not null"`
	PeakInputTokens         int64     `gorm:"not null"`
	PeakOutputTokens        int64     `gorm:"not null"`
	DurationSumMicroseconds int64     `gorm:"not null"`
	DurationCount           int64     `gorm:"not null"`
}

// TableName pins the metric buckets table name.
func (countedMetricBucket) TableName() string { return "metric_buckets" }

// renamedMetricBucket gives a row of a single-file database the version 16
// names, for the copy into a cache file that is already on that version.
func renamedMetricBucket(row cacheMetricBucket) countedMetricBucket {
	return countedMetricBucket{
		Granularity: row.Granularity, Timestamp: row.Timestamp, Requests: row.TotalRequests, Errors: row.TotalErrors,
		TokensInput: row.TokensInput, TokensOutput: row.TokensOutput,
		PeakRequests: row.PeakRequests, PeakInputTokens: row.PeakInputTokens, PeakOutputTokens: row.PeakOutputTokens,
		DurationSumMicroseconds: row.DurationSumMicroseconds, DurationCount: row.DurationCount,
	}
}

func upCacheUsageAmounts(transaction *gorm.DB) error {
	migrator := transaction.Migrator()
	for _, table := range []any{&usageAmountBucket{}, &usageAmountProvider{}, &usageAmountModel{}, &usageAmountToken{}} {
		for _, column := range []string{
			"TokensCachedInput", "TokensCacheWrite", "TokensReasoning", "ValueMicroUSD",
			"ChargeMicroUSD", "OverageMicroUSD", "PricedRequests", "ReportedRequests",
		} {
			if err := migrator.AddColumn(table, column); err != nil {
				return fmt.Errorf("add %T.%s: %w", table, column, err)
			}
		}
	}
	for from, to := range map[string]string{"total_requests": "requests", "total_errors": "errors"} {
		if err := migrator.RenameColumn(&usageAmountBucket{}, from, to); err != nil {
			return fmt.Errorf("rename metric_buckets.%s: %w", from, err)
		}
	}
	return nil
}
