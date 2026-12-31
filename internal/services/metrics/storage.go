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

// deleteBucketsOlderThan deletes the buckets of one tier that start before
// the cutoff. The foreign key cascade removes their dimension rows.
func (s *Service) deleteBucketsOlderThan(granularity calendar.Tier, cutoff time.Time) error {
	if s.bucketRepository == nil {
		return nil
	}
	removed, err := s.bucketRepository.Delete(context.Background(),
		clause.Eq{Column: "granularity", Value: granularity},
		clause.Lt{Column: "timestamp", Value: cutoff.UTC()},
	)
	if err != nil {
		s.logger.Error("Metrics retention fails", "operation", "retention", "granularity", granularity, "cutoff", cutoff, "error", err)
		return err
	}
	s.logger.Debug("Metrics retention completed", "operation", "retention", "granularity", granularity, "count", removed, "cutoff", cutoff)
	return nil
}

// loadTokenUsageFromDB sums the usage of each token over the day tier, which
// holds every stored request.
func (s *Service) loadTokenUsageFromDB() (map[string]*TokenUsageInfo, error) {
	usage := make(map[string]*TokenUsageInfo)
	if s.sqliteDatabase == nil {
		return usage, nil
	}
	rows, err := query.Find[record.MetricBucketToken](context.Background(), s.sqliteDatabase, clause.Eq{Column: "granularity", Value: calendar.TierDay})
	if err != nil {
		return nil, db.Translate(err)
	}
	for _, row := range rows {
		if usage[row.TokenID] == nil {
			usage[row.TokenID] = &TokenUsageInfo{}
		}
		usage[row.TokenID].Requests += row.Requests
		if row.LastUsed != nil {
			if usage[row.TokenID].LastUsed == nil || row.LastUsed.After(*usage[row.TokenID].LastUsed) {
				copied := *row.LastUsed
				usage[row.TokenID].LastUsed = &copied
			}
		}
	}
	return usage, nil
}

// loadDistinctModelsFromDB returns every model of the day tier, which holds
// every stored request.
func (s *Service) loadDistinctModelsFromDB() ([]string, error) {
	if s.sqliteDatabase == nil {
		return nil, nil
	}
	rows, err := query.Find[record.MetricBucketModel](context.Background(), s.sqliteDatabase, clause.Eq{Column: "granularity", Value: calendar.TierDay})
	if err != nil {
		return nil, db.Translate(err)
	}
	seen := map[string]bool{}
	models := []string{}
	for _, row := range rows {
		if !seen[row.ModelID] {
			seen[row.ModelID] = true
			models = append(models, row.ModelID)
		}
	}
	return models, nil
}

// CountBuckets returns the number of stored metric buckets plus unflushed
// in-memory minute buckets.
func (s *Service) CountBuckets(ctx context.Context) (int64, error) {
	var stored int64
	if s.sqliteDatabase != nil {
		count, err := query.Count[record.MetricBucket](ctx, s.sqliteDatabase)
		if err != nil {
			return 0, fmt.Errorf("count metric buckets: %w", db.Translate(err))
		}
		stored = count
	}
	s.mutex.RLock()
	pending := int64(len(s.recentBuckets))
	s.mutex.RUnlock()
	return stored + pending, nil
}

// Clear removes every stored metric bucket and discards queued or unflushed
// in-memory metrics.
func (s *Service) Clear(ctx context.Context) error {
	s.flushMutex.Lock()
	defer s.flushMutex.Unlock()
	s.mutex.Lock()
	// Drain queued events under mutex so they cannot repopulate buckets right after clearing.
	for drained := false; !drained; {
		select {
		case <-s.eventChannel:
		default:
			drained = true
		}
	}
	clear(s.recentBuckets)
	s.mutex.Unlock()
	if s.sqliteDatabase == nil {
		return nil
	}
	if err := s.sqliteDatabase.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		return db.Translate(transaction.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&record.MetricBucket{}).Error)
	}); err != nil {
		return fmt.Errorf("clear metric buckets: %w", err)
	}
	s.logger.Info("Metrics cleared", "subsystem", "metrics")
	return nil
}
