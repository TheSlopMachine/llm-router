// Package metrics implements the Metrics Service for tracking API usage.
package metrics

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/repository"
	"gorm.io/gorm"
)

const (
	eventBufferSize   = 10000
	aggregateInterval = 1 * time.Minute
	cleanupInterval   = 1 * time.Hour
)

// DefaultRetention is how long the day tier is kept unless configured.
const DefaultRetention = 730 * 24 * time.Hour

// CalendarSource returns the current router calendar.
type CalendarSource func(ctx context.Context) (calendar.Calendar, error)

// Service manages metrics collection, aggregation, and querying on the
// cache SQLite handle.
type Service struct {
	// sqliteDatabase is the cache SQLite handle. Only the base handle is
	// stored, never a chained query.
	sqliteDatabase *gorm.DB
	// bucketRepository serves typed base-bucket reads and retention deletes.
	bucketRepository *repository.GormRepository[record.MetricBucket]
	logger           *slog.Logger
	calendar         CalendarSource
	retention        time.Duration
	now              func() time.Time

	// flushMutex keeps readers out while buckets move from memory to the
	// stored tiers. Lock it before mutex.
	flushMutex sync.RWMutex
	mutex      sync.RWMutex

	// recentBuckets holds the minutes since the last flush.
	recentBuckets map[time.Time]*MetricBucket

	// Background workers
	stopChannel chan struct{}
	stopOnce    sync.Once
	waitGroup   sync.WaitGroup

	// Non-blocking event channel
	eventChannel chan models.MetricEvent
}

// MetricBucket represents aggregated metrics for a time window.
type MetricBucket struct {
	Timestamp        time.Time                   `json:"timestamp"`
	TotalRequests    int64                       `json:"total_requests"`
	TotalErrors      int64                       `json:"total_errors"`
	TokensInput      int64                       `json:"tokens_input"`
	TokensOutput     int64                       `json:"tokens_output"`
	PeakRequests     int64                       `json:"peak_requests"`
	PeakInputTokens  int64                       `json:"peak_input_tokens"`
	PeakOutputTokens int64                       `json:"peak_output_tokens"`
	DurationSum      int64                       `json:"duration_sum"`   // microseconds
	DurationCount    int64                       `json:"duration_count"` // number of requests with duration
	ByProviderID     map[string]*ProviderMetrics `json:"by_provider_id"`
	ByProviderType   map[string]*ProviderMetrics `json:"by_provider_type"`
	ByModel          map[string]*ModelMetrics    `json:"by_model"`
	ByTokenID        map[string]*TokenMetrics    `json:"by_token_id"`
	ErrorsByType     map[string]int64            `json:"errors_by_type"`
	// Approximate marks counters split from a wider bucket of an older
	// version.
	Approximate bool `json:"approximate"`
}

// ProviderMetrics tracks metrics for a specific provider.
type ProviderMetrics struct {
	Requests         int64 `json:"requests"`
	Errors           int64 `json:"errors"`
	TokensInput      int64 `json:"tokens_input"`
	TokensOutput     int64 `json:"tokens_output"`
	PeakRequests     int64 `json:"peak_requests"`
	PeakInputTokens  int64 `json:"peak_input_tokens"`
	PeakOutputTokens int64 `json:"peak_output_tokens"`
	DurationSum      int64 `json:"duration_sum"`
	DurationCount    int64 `json:"duration_count"`
}

// ModelMetrics tracks metrics for a specific model.
type ModelMetrics struct {
	Requests         int64 `json:"requests"`
	Errors           int64 `json:"errors"`
	TokensInput      int64 `json:"tokens_input"`
	TokensOutput     int64 `json:"tokens_output"`
	PeakRequests     int64 `json:"peak_requests"`
	PeakInputTokens  int64 `json:"peak_input_tokens"`
	PeakOutputTokens int64 `json:"peak_output_tokens"`
}

// TokenMetrics tracks metrics for a specific token.
type TokenMetrics struct {
	Requests         int64      `json:"requests"`
	Errors           int64      `json:"errors"`
	TokensInput      int64      `json:"tokens_input"`
	TokensOutput     int64      `json:"tokens_output"`
	PeakRequests     int64      `json:"peak_requests"`
	PeakInputTokens  int64      `json:"peak_input_tokens"`
	PeakOutputTokens int64      `json:"peak_output_tokens"`
	LastUsed         *time.Time `json:"last_used,omitempty"`
}

// New constructs a new metrics Service on the cache SQLite handle. It uses
// the host time zone and DefaultRetention until SetCalendar and SetRetention.
func New(sqliteDatabase *db.Database, logger *slog.Logger) *Service {
	service := &Service{
		logger:    logger,
		retention: DefaultRetention,
		now:       time.Now,
		calendar: func(context.Context) (calendar.Calendar, error) {
			return calendar.Calendar{Location: time.Local, WeekStart: time.Monday}, nil
		},
		recentBuckets: make(map[time.Time]*MetricBucket),
		eventChannel:  make(chan models.MetricEvent, eventBufferSize),
		stopChannel:   make(chan struct{}),
	}
	if sqliteDatabase != nil && sqliteDatabase.Cache != nil {
		service.sqliteDatabase = sqliteDatabase.Cache
		service.bucketRepository = repository.NewGormRepository[record.MetricBucket](sqliteDatabase.Cache, "granularity", "timestamp")
	}
	return service
}

// SetCalendar sets the source of the router calendar. Call it before Start.
func (s *Service) SetCalendar(source CalendarSource) { s.calendar = source }

// SetRetention sets how long the day tier is kept. Call it before Start.
func (s *Service) SetRetention(retention time.Duration) { s.retention = retention }

// Start begins background workers for metrics processing.
func (s *Service) Start() {
	s.waitGroup.Add(3)
	go s.processEvents()
	go s.startAggregator()
	go s.startCleanup()
	s.logger.Info("Metrics service started")
}

// Stop gracefully shuts down the metrics service: workers finish, queued
// events drain into buckets, and all in-memory buckets flush to storage.
func (s *Service) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopChannel)
		s.waitGroup.Wait()
		s.drainEvents()
		if err := s.flush(); err != nil {
			s.logger.Error("Metrics final flush fails", "operation", "flush", "error", err)
		}
		s.logger.Info("Metrics service stopped")
	})
}

// drainEvents folds every queued event into its bucket after workers exit.
func (s *Service) drainEvents() {
	drained := 0
	for {
		select {
		case event := <-s.eventChannel:
			s.recordEvent(event)
			drained++
		default:
			if drained > 0 {
				s.logger.Debug("Metrics events drained", "operation", "drain", "count", drained)
			}
			return
		}
	}
}

// RecordRequest records a metric event (non-blocking).
func (s *Service) RecordRequest(event models.MetricEvent) {
	select {
	case s.eventChannel <- event:
		// Event queued successfully
	default:
		// Buffer full, drop event with warning
		s.logger.Warn("Metrics event buffer full", "operation", "record", "count", eventBufferSize)
	}
}

// processEvents consumes events from the channel and updates buckets.
func (s *Service) processEvents() {
	defer s.waitGroup.Done()
	for {
		select {
		case event := <-s.eventChannel:
			s.recordEvent(event)
		case <-s.stopChannel:
			return
		}
	}
}

// recordEvent updates the appropriate bucket with the event data.
func (s *Service) recordEvent(event models.MetricEvent) {
	// Round timestamp to minute boundary
	bucketTime := event.Timestamp.UTC().Truncate(time.Minute)

	s.mutex.Lock()
	defer s.mutex.Unlock()

	bucket, exists := s.recentBuckets[bucketTime]
	if !exists {
		bucket = newMetricBucket(bucketTime)
		s.recentBuckets[bucketTime] = bucket
	}

	// Update totals
	bucket.TotalRequests++
	bucket.TokensInput += event.TokensInput
	bucket.TokensOutput += event.TokensOutput
	if event.Duration > 0 {
		bucket.DurationSum += event.Duration.Microseconds()
		bucket.DurationCount++
	}
	// Peak per-minute = max per-minute bucket totals within window (1m buckets: peak == total)
	bucket.PeakRequests = max(bucket.PeakRequests, bucket.TotalRequests)
	bucket.PeakInputTokens = max(bucket.PeakInputTokens, bucket.TokensInput)
	bucket.PeakOutputTokens = max(bucket.PeakOutputTokens, bucket.TokensOutput)

	// Track errors
	if event.ErrorType != "" {
		bucket.TotalErrors++
		bucket.ErrorsByType[event.ErrorType]++
	}

	// Update provider ID metrics
	if event.ProviderID != "" {
		providerMetrics := bucket.ByProviderID[event.ProviderID]
		if providerMetrics == nil {
			providerMetrics = &ProviderMetrics{}
			bucket.ByProviderID[event.ProviderID] = providerMetrics
		}
		s.updateProviderMetrics(providerMetrics, event)
	}

	// Update provider type metrics
	if event.ProviderType != "" {
		providerMetrics := bucket.ByProviderType[event.ProviderType]
		if providerMetrics == nil {
			providerMetrics = &ProviderMetrics{}
			bucket.ByProviderType[event.ProviderType] = providerMetrics
		}
		s.updateProviderMetrics(providerMetrics, event)
	}

	// Update model metrics
	if event.Model != "" {
		modelMetrics := bucket.ByModel[string(event.Model)]
		if modelMetrics == nil {
			modelMetrics = &ModelMetrics{}
			bucket.ByModel[string(event.Model)] = modelMetrics
		}
		modelMetrics.Requests++
		modelMetrics.TokensInput += event.TokensInput
		modelMetrics.TokensOutput += event.TokensOutput
		modelMetrics.PeakRequests = max(modelMetrics.PeakRequests, modelMetrics.Requests)
		modelMetrics.PeakInputTokens = max(modelMetrics.PeakInputTokens, modelMetrics.TokensInput)
		modelMetrics.PeakOutputTokens = max(modelMetrics.PeakOutputTokens, modelMetrics.TokensOutput)
		if event.ErrorType != "" {
			modelMetrics.Errors++
		}
	}

	// Update token metrics
	if event.TokenID != "" {
		tokenMetrics := bucket.ByTokenID[event.TokenID]
		if tokenMetrics == nil {
			tokenMetrics = &TokenMetrics{}
			bucket.ByTokenID[event.TokenID] = tokenMetrics
		}
		tokenMetrics.Requests++
		tokenMetrics.TokensInput += event.TokensInput
		tokenMetrics.TokensOutput += event.TokensOutput
		tokenMetrics.PeakRequests = max(tokenMetrics.PeakRequests, tokenMetrics.Requests)
		tokenMetrics.PeakInputTokens = max(tokenMetrics.PeakInputTokens, tokenMetrics.TokensInput)
		tokenMetrics.PeakOutputTokens = max(tokenMetrics.PeakOutputTokens, tokenMetrics.TokensOutput)

		// Update last used timestamp
		eventTime := event.Timestamp
		tokenMetrics.LastUsed = &eventTime

		if event.ErrorType != "" {
			tokenMetrics.Errors++
		}
	}
}

// updateProviderMetrics updates provider metrics with event data.
func (s *Service) updateProviderMetrics(providerMetrics *ProviderMetrics, event models.MetricEvent) {
	providerMetrics.Requests++
	providerMetrics.TokensInput += event.TokensInput
	providerMetrics.TokensOutput += event.TokensOutput
	providerMetrics.PeakRequests = max(providerMetrics.PeakRequests, providerMetrics.Requests)
	providerMetrics.PeakInputTokens = max(providerMetrics.PeakInputTokens, providerMetrics.TokensInput)
	providerMetrics.PeakOutputTokens = max(providerMetrics.PeakOutputTokens, providerMetrics.TokensOutput)
	if event.Duration > 0 {
		providerMetrics.DurationSum += event.Duration.Microseconds()
		providerMetrics.DurationCount++
	}
	if event.ErrorType != "" {
		providerMetrics.Errors++
	}
}

// startAggregator flushes the in-memory buckets every minute.
func (s *Service) startAggregator() {
	defer s.waitGroup.Done()
	ticker := time.NewTicker(aggregateInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if err := s.flush(); err != nil {
				s.logger.Error("Metrics aggregation fails", "operation", "aggregate", "error", err)
			}
		case <-s.stopChannel:
			return
		}
	}
}

// startCleanup runs periodic cleanup of old data.
func (s *Service) startCleanup() {
	defer s.waitGroup.Done()
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if err := s.cleanup(); err != nil {
				s.logger.Error("Metrics cleanup fails", "operation", "cleanup", "error", err)
			}
		case <-s.stopChannel:
			return
		}
	}
}
