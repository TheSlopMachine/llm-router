package record

import (
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
)

// UsageCounters are the sums every metric row holds. Amounts are millionths
// of a US dollar: integers keep the sums exact.
type UsageCounters struct {
	Requests          int64 `gorm:"not null"`
	Errors            int64 `gorm:"not null"`
	TokensInput       int64 `gorm:"not null"`
	TokensOutput      int64 `gorm:"not null"`
	TokensCachedInput int64 `gorm:"not null;default:0"`
	TokensCacheWrite  int64 `gorm:"not null;default:0"`
	TokensReasoning   int64 `gorm:"not null;default:0"`
	// ValueMicroUSD is the list price of the requests.
	ValueMicroUSD int64 `gorm:"column:value_micro_usd;not null;default:0"`
	// ChargeMicroUSD is what the operator pays, OverageMicroUSD the part of
	// it beyond a plan allowance.
	ChargeMicroUSD  int64 `gorm:"column:charge_micro_usd;not null;default:0"`
	OverageMicroUSD int64 `gorm:"column:overage_micro_usd;not null;default:0"`
	// PricedRequests counts the requests with a value. The upstream
	// reported the value of ReportedRequests, the router estimated the rest.
	PricedRequests   int64 `gorm:"not null;default:0"`
	ReportedRequests int64 `gorm:"not null;default:0"`
	// The peaks are the highest totals of one minute.
	PeakRequests     int64 `gorm:"not null"`
	PeakInputTokens  int64 `gorm:"not null"`
	PeakOutputTokens int64 `gorm:"not null"`
}

// Add adds the sums of other and keeps the higher peaks.
func (counters *UsageCounters) Add(other UsageCounters) {
	counters.Requests += other.Requests
	counters.Errors += other.Errors
	counters.TokensInput += other.TokensInput
	counters.TokensOutput += other.TokensOutput
	counters.TokensCachedInput += other.TokensCachedInput
	counters.TokensCacheWrite += other.TokensCacheWrite
	counters.TokensReasoning += other.TokensReasoning
	counters.ValueMicroUSD += other.ValueMicroUSD
	counters.ChargeMicroUSD += other.ChargeMicroUSD
	counters.OverageMicroUSD += other.OverageMicroUSD
	counters.PricedRequests += other.PricedRequests
	counters.ReportedRequests += other.ReportedRequests
	counters.PeakRequests = max(counters.PeakRequests, other.PeakRequests)
	counters.PeakInputTokens = max(counters.PeakInputTokens, other.PeakInputTokens)
	counters.PeakOutputTokens = max(counters.PeakOutputTokens, other.PeakOutputTokens)
}

// MetricBucket is one aggregated time window. Dimension child tables share
// this header through a composite foreign key. Usage history outlives
// providers, models, and tokens, so children carry no foreign keys to
// those rows: deleting the parent bucket cascades, deleting a provider
// never erases history.
type MetricBucket struct {
	Granularity calendar.Tier `gorm:"primaryKey"`
	Timestamp   time.Time     `gorm:"primaryKey;index:idx_metric_buckets_timestamp"`
	UsageCounters
	DurationSumMicroseconds int64 `gorm:"not null"`
	DurationCount           int64 `gorm:"not null"`
	Approximate             bool  `gorm:"not null;default:false"`
}

// TableName pins the metric buckets table name.
func (MetricBucket) TableName() string {
	return "metric_buckets"
}

// MetricBucketProvider is one provider dimension row. Dimension reads
// provider_id or provider_type; both share this table.
type MetricBucketProvider struct {
	Granularity calendar.Tier `gorm:"primaryKey"`
	Timestamp   time.Time     `gorm:"primaryKey"`
	Bucket      MetricBucket  `gorm:"foreignKey:Granularity,Timestamp;references:Granularity,Timestamp;belongsTo;constraint:OnDelete:CASCADE"`
	Dimension   string        `gorm:"primaryKey;check:dimension IN ('provider_id','provider_type')"`
	Key         string        `gorm:"primaryKey"`
	UsageCounters
}

// TableName pins the metric bucket providers table name.
func (MetricBucketProvider) TableName() string {
	return "metric_bucket_providers"
}

// MetricBucketModel is one model dimension row.
type MetricBucketModel struct {
	Granularity calendar.Tier `gorm:"primaryKey"`
	Timestamp   time.Time     `gorm:"primaryKey"`
	Bucket      MetricBucket  `gorm:"foreignKey:Granularity,Timestamp;references:Granularity,Timestamp;belongsTo;constraint:OnDelete:CASCADE"`
	ModelID     string        `gorm:"primaryKey"`
	UsageCounters
}

// TableName pins the metric bucket models table name.
func (MetricBucketModel) TableName() string {
	return "metric_bucket_models"
}

// MetricBucketToken is one token dimension row.
type MetricBucketToken struct {
	Granularity calendar.Tier `gorm:"primaryKey"`
	Timestamp   time.Time     `gorm:"primaryKey"`
	Bucket      MetricBucket  `gorm:"foreignKey:Granularity,Timestamp;references:Granularity,Timestamp;belongsTo;constraint:OnDelete:CASCADE"`
	TokenID     string        `gorm:"primaryKey"`
	UsageCounters
	LastUsed *time.Time `gorm:""`
}

// TableName pins the metric bucket tokens table name.
func (MetricBucketToken) TableName() string {
	return "metric_bucket_tokens"
}

// MetricBucketErrorType is one error-type dimension row.
type MetricBucketErrorType struct {
	Granularity calendar.Tier `gorm:"primaryKey"`
	Timestamp   time.Time     `gorm:"primaryKey"`
	Bucket      MetricBucket  `gorm:"foreignKey:Granularity,Timestamp;references:Granularity,Timestamp;belongsTo;constraint:OnDelete:CASCADE"`
	ErrorType   string        `gorm:"primaryKey"`
	Count       int64         `gorm:"not null"`
}

// TableName pins the metric bucket error types table name.
func (MetricBucketErrorType) TableName() string {
	return "metric_bucket_error_types"
}
