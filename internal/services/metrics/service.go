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
	// bucketRepository serves retention deletes.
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

// MetricBucket holds the counters of a time window, in total and split by
// provider, provider type, model and router token.
type MetricBucket struct {
	Timestamp time.Time
	record.UsageCounters
	DurationSum    int64 // microseconds
	DurationCount  int64 // number of requests with duration
	ByProviderID   map[string]*record.UsageCounters
	ByProviderType map[string]*record.UsageCounters
	ByModel        map[string]*record.UsageCounters
	ByTokenID      map[string]*TokenMetrics
	ErrorsByType   map[string]int64
	// Approximate marks counters split from a wider bucket of an older
	// version.
	Approximate bool
}

// TokenMetrics tracks metrics for a specific token.
type TokenMetrics struct {
	record.UsageCounters
	LastUsed *time.Time
}

// usedAt keeps the latest use.
func (metrics *TokenMetrics) usedAt(moment time.Time) {
	if metrics.LastUsed == nil || moment.After(*metrics.LastUsed) {
		metrics.LastUsed = &moment
	}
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

// eventCounters returns the counters one request adds.
func eventCounters(event models.MetricEvent) record.UsageCounters {
	counters := record.UsageCounters{
		Requests:          1,
		TokensInput:       event.TokensInput,
		TokensOutput:      event.TokensOutput,
		TokensCachedInput: event.TokensCachedInput,
		TokensCacheWrite:  event.TokensCacheWrite,
		TokensReasoning:   event.TokensReasoning,
	}
	if event.Continuation {
		counters.Requests = 0
	}
	if event.ErrorType != "" {
		counters.Errors = 1
	}
	if event.Amounts.Priced {
		counters.PricedRequests = 1
		if event.Amounts.Reported {
			counters.ReportedRequests = 1
		}
		counters.ValueMicroUSD = event.Amounts.ValueMicroUSD
		counters.ChargeMicroUSD = event.Amounts.ChargeMicroUSD
		counters.OverageMicroUSD = event.Amounts.OverageMicroUSD
	}
	return counters
}

// recordEvent adds one request to the bucket of its minute.
func (s *Service) recordEvent(event models.MetricEvent) {
	start := event.Timestamp.UTC().Truncate(time.Minute)
	addition := eventCounters(event)
	// A bucket covers one minute, so its peaks are its totals.
	add := func(counters *record.UsageCounters) {
		counters.Add(addition)
		raiseCounterPeaks(counters)
	}

	s.mutex.Lock()
	defer s.mutex.Unlock()
	bucket := s.recentBuckets[start]
	if bucket == nil {
		bucket = newMetricBucket(start)
		s.recentBuckets[start] = bucket
	}
	add(&bucket.UsageCounters)
	if event.Duration > 0 {
		bucket.DurationSum += event.Duration.Microseconds()
		bucket.DurationCount++
	}
	if event.ErrorType != "" {
		bucket.ErrorsByType[event.ErrorType]++
	}
	if event.ProviderID != "" {
		add(entryOf(bucket.ByProviderID, event.ProviderID))
	}
	if event.ProviderType != "" {
		add(entryOf(bucket.ByProviderType, event.ProviderType))
	}
	if event.Model != "" {
		add(entryOf(bucket.ByModel, string(event.Model)))
	}
	if event.TokenID != "" {
		metrics := entryOf(bucket.ByTokenID, event.TokenID)
		add(&metrics.UsageCounters)
		metrics.usedAt(event.Timestamp)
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
