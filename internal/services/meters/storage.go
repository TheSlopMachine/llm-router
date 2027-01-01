package meters

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

const (
	flushInterval    = time.Minute
	cleanupInterval  = time.Hour
	defaultRetention = 730 * 24 * time.Hour
	writeBatch       = 200
	// staleAfter drops states whose upstream stopped reporting.
	staleAfter = 62 * 24 * time.Hour
	// maxConsumptionMinutes bounds pending consumption when a flush cannot
	// store it (24 hours of 1-minute keys), matching metrics.
	maxConsumptionMinutes = 24 * 60
)

// consumptionKey names one row of consumption before it reaches the tiers.
type consumptionKey struct {
	minute time.Time
	scope  luaplugin.MeterScope
	model  string
}

type consumedAmount struct{ amount, attributed float64 }

func (amount consumedAmount) plus(other consumedAmount) consumedAmount {
	return consumedAmount{amount.amount + other.amount, amount.attributed + other.attributed}
}

// addConsumption notes what a model used of a scope. The caller holds the
// mutex.
func (s *Service) addConsumption(scope luaplugin.MeterScope, model string, at time.Time, amount consumedAmount) {
	key := consumptionKey{minute: at.UTC().Truncate(time.Minute), scope: scope, model: model}
	s.consumption[key] = s.consumption[key].plus(amount)
}

// SetCalendar sets the source of the router calendar. Call it before Start.
func (s *Service) SetCalendar(source func(ctx context.Context) (calendar.Calendar, error)) {
	s.calendar = source
}

// SetRetention sets how long the day tier is kept. Call it before Start.
func (s *Service) SetRetention(retention time.Duration) { s.retention = retention }

// Start stores the states and their history every minute until Stop.
func (s *Service) Start() {
	s.waitGroup.Add(1)
	go func() {
		defer s.waitGroup.Done()
		flush, cleanup := time.NewTicker(flushInterval), time.NewTicker(cleanupInterval)
		defer flush.Stop()
		defer cleanup.Stop()
		for {
			select {
			case <-flush.C:
				s.flushLogged()
			case <-cleanup.C:
				if err := s.cleanup(context.Background()); err != nil {
					s.logger.Error("Meter history cleanup fails", "subsystem", "meters", "error", err)
				}
			case <-s.stopChannel:
				return
			}
		}
	}()
}

// Stop ends the background work and stores what is left.
func (s *Service) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopChannel)
		s.waitGroup.Wait()
		s.flushLogged()
	})
}

func (s *Service) flushLogged() {
	if err := s.Flush(context.Background()); err != nil {
		s.logger.Error("Meter flush fails", "subsystem", "meters", "error", err)
	}
}

// Flush splits the open drops and stores the changed states, their samples
// and the consumption since the last flush.
func (s *Service) Flush(ctx context.Context) error {
	zone, err := s.calendar(ctx)
	if err != nil {
		s.mutex.Lock()
		dropped := s.capConsumptionLocked()
		s.mutex.Unlock()
		s.logConsumptionDrop(dropped)
		return fmt.Errorf("read calendar: %w", err)
	}
	s.flushMutex.Lock()
	defer s.flushMutex.Unlock()
	now := s.now().UTC()

	s.mutex.Lock()
	var rows []record.MeterState
	var samples []record.MeterSample
	for scope, state := range s.states {
		if !state.hidden {
			state.settle(func(model string, amount float64) {
				s.addConsumption(scope, model, now, consumedAmount{amount, amount})
			})
		}
		if state.row.ExhaustedUntil != nil && !state.row.ExhaustedUntil.After(now) {
			// The history shows a scope as spent until its next sample.
			state.row.ExhaustedUntil, state.changed = nil, true
		}
		if !state.changed {
			continue
		}
		state.changed = false
		rows = append(rows, state.row)
		if !state.hidden {
			samples = append(samples, sampleOf(state.row, now))
		}
	}
	consumption := s.consumption
	s.consumption = map[consumptionKey]consumedAmount{}
	s.dropBlocks(func(_ luaplugin.BlockScope, block blockState) bool { return block.forgotten(now) })
	blocksChanged := s.blocksChanged
	s.blocksChanged = false
	var blocks []record.CredentialBlock
	if blocksChanged {
		blocks = s.blockRows()
	}
	s.mutex.Unlock()

	if len(rows) == 0 && len(consumption) == 0 && !blocksChanged {
		return nil
	}
	err = s.database.Cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		if blocksChanged {
			if err := replaceBlocks(ctx, transaction, blocks); err != nil {
				return err
			}
		}
		return store(ctx, transaction, zone, now, rows, samples, consumption)
	})
	if err == nil {
		return nil
	}
	s.mutex.Lock()
	s.blocksChanged = s.blocksChanged || blocksChanged
	for _, row := range rows {
		if state := s.states[scopeOf(row)]; state != nil {
			state.changed = true
		}
	}
	for key, amount := range consumption {
		s.consumption[key] = s.consumption[key].plus(amount)
	}
	dropped := s.capConsumptionLocked()
	s.mutex.Unlock()
	s.logConsumptionDrop(dropped)
	return fmt.Errorf("store meters: %w", err)
}

// capConsumptionLocked drops the oldest minute keys above
// maxConsumptionMinutes. The caller holds the mutex.
func (s *Service) capConsumptionLocked() int {
	minutes := map[time.Time]struct{}{}
	for key := range s.consumption {
		minutes[key.minute] = struct{}{}
	}
	dropped := 0
	for len(minutes) > maxConsumptionMinutes {
		var oldest time.Time
		for minute := range minutes {
			if oldest.IsZero() || minute.Before(oldest) {
				oldest = minute
			}
		}
		for key := range s.consumption {
			if key.minute.Equal(oldest) {
				delete(s.consumption, key)
			}
		}
		delete(minutes, oldest)
		dropped++
	}
	return dropped
}

func (s *Service) logConsumptionDrop(dropped int) {
	if dropped == 0 || s.logger == nil {
		return
	}
	s.logger.Warn("Meter oldest consumption dropped after persist failures", "subsystem", "meters", "count", dropped)
}

// blockRows copies the blocks. The caller holds the mutex.
func (s *Service) blockRows() []record.CredentialBlock {
	var rows []record.CredentialBlock
	for _, blocks := range s.blocks {
		for scope, block := range blocks {
			rows = append(rows, record.CredentialBlock{
				ProviderID: scope.ProviderID, CredentialID: scope.CredentialID, Model: scope.Model, Group: scope.Group,
				Reason: block.reason, Code: block.code, Until: block.until, Refusals: block.refusals,
			})
		}
	}
	return rows
}

// replaceBlocks stores the blocks in place of the stored ones.
func replaceBlocks(ctx context.Context, transaction *gorm.DB, rows []record.CredentialBlock) error {
	if _, err := query.Delete[record.CredentialBlock](ctx, transaction, clause.Neq{Column: "provider_id", Value: ""}); err != nil {
		return db.Translate(err)
	}
	if len(rows) == 0 {
		return nil
	}
	return db.Translate(query.CreateInBatches(ctx, transaction, &rows, writeBatch))
}

func sampleOf(row record.MeterState, now time.Time) record.MeterSample {
	state := project(row, now)
	return record.MeterSample{
		ProviderID: row.ProviderID, Meter: row.Meter, CredentialID: row.CredentialID, Model: row.Model, Group: row.Group, Exit: row.Exit,
		Used: state.Used, Limit: state.Limit, Remaining: state.Remaining, Fraction: state.Fraction,
		ResetsAt: state.ResetsAt, Exhausted: state.Exhausted,
	}
}

func store(ctx context.Context, transaction *gorm.DB, zone calendar.Calendar, now time.Time, rows []record.MeterState, samples []record.MeterSample, consumption map[consumptionKey]consumedAmount) error {
	replace := clause.OnConflict{UpdateAll: true}
	if len(rows) > 0 {
		if err := query.CreateInBatches(ctx, transaction, &rows, writeBatch, replace); err != nil {
			return db.Translate(err)
		}
	}
	for _, tier := range calendar.Tiers {
		if len(samples) > 0 {
			tierSamples := make([]record.MeterSample, len(samples))
			for index, sample := range samples {
				sample.Granularity, sample.Timestamp = tier, zone.TierStart(tier, now).UTC()
				tierSamples[index] = sample
			}
			if err := query.CreateInBatches(ctx, transaction, &tierSamples, writeBatch, replace); err != nil {
				return db.Translate(err)
			}
		}
		for key, amount := range consumption {
			row := record.MeterConsumption{
				Granularity: tier, Timestamp: zone.TierStart(tier, key.minute).UTC(),
				ProviderID: key.scope.ProviderID, Meter: key.scope.Meter, CredentialID: key.scope.CredentialID,
				Model: key.scope.Model, Group: key.scope.Group, Exit: key.scope.Exit, ConsumedBy: key.model,
			}
			stored, err := query.First[record.MeterConsumption](ctx, transaction,
				clause.Eq{Column: "granularity", Value: row.Granularity}, clause.Eq{Column: "timestamp", Value: row.Timestamp},
				clause.Eq{Column: "provider_id", Value: row.ProviderID}, clause.Eq{Column: "meter", Value: row.Meter},
				clause.Eq{Column: "credential_id", Value: row.CredentialID}, clause.Eq{Column: "model", Value: row.Model},
				clause.Eq{Column: "meter_group", Value: row.Group}, clause.Eq{Column: "exit", Value: row.Exit},
				clause.Eq{Column: "consumed_by", Value: row.ConsumedBy})
			if err != nil && !errors.Is(db.Translate(err), apierrors.ErrNotFound) {
				return db.Translate(err)
			}
			row.Amount, row.Attributed = stored.Amount+amount.amount, stored.Attributed+amount.attributed
			if err := query.Create(ctx, transaction, &row, replace); err != nil {
				return db.Translate(err)
			}
		}
	}
	return nil
}

// Forget drops the stored reading and exhaustion state of one scope.
// Its history stays.
func (s *Service) Forget(ctx context.Context, scope luaplugin.MeterScope) error {
	// A flush that already copied the state must not store it again.
	s.flushMutex.Lock()
	defer s.flushMutex.Unlock()
	s.mutex.Lock()
	s.drop(scope)
	s.mutex.Unlock()
	if _, err := query.Delete[record.MeterState](ctx, s.database.Cache,
		clause.Eq{Column: "provider_id", Value: scope.ProviderID},
		clause.Eq{Column: "meter", Value: scope.Meter},
		clause.Eq{Column: "credential_id", Value: scope.CredentialID},
		clause.Eq{Column: "model", Value: scope.Model},
		clause.Eq{Column: "meter_group", Value: scope.Group},
		clause.Eq{Column: "exit", Value: scope.Exit},
	); err != nil {
		return fmt.Errorf("delete meter state: %w", db.Translate(err))
	}
	return nil
}

// ForgetProvider drops the states and blocks of a deleted provider. Its
// history stays.
func (s *Service) ForgetProvider(ctx context.Context, providerID string) error {
	return s.forget(ctx, clause.Eq{Column: "provider_id", Value: providerID}, func(scopeProviderID, _ string) bool {
		return scopeProviderID == providerID
	})
}

// ForgetCredentials drops the states and blocks of credentials that were
// deleted or got other data. Their history stays.
func (s *Service) ForgetCredentials(ctx context.Context, credentialIDs []string) error {
	values := make([]any, len(credentialIDs))
	for index, id := range credentialIDs {
		values[index] = id
	}
	return s.forget(ctx, clause.IN{Column: "credential_id", Values: values}, func(_, credentialID string) bool {
		return slices.Contains(credentialIDs, credentialID)
	})
}

func (s *Service) forget(ctx context.Context, condition clause.Expression, matches func(providerID, credentialID string) bool) error {
	// A flush that already copied the states must not store them again.
	s.flushMutex.Lock()
	defer s.flushMutex.Unlock()
	s.mutex.Lock()
	for scope := range s.states {
		if matches(scope.ProviderID, scope.CredentialID) {
			s.drop(scope)
		}
	}
	s.dropBlocks(func(scope luaplugin.BlockScope, _ blockState) bool {
		return matches(scope.ProviderID, scope.CredentialID)
	})
	s.mutex.Unlock()
	if _, err := query.Delete[record.MeterState](ctx, s.database.Cache, condition); err != nil {
		return fmt.Errorf("delete meter states: %w", db.Translate(err))
	}
	if _, err := query.Delete[record.CredentialBlock](ctx, s.database.Cache, condition); err != nil {
		return fmt.Errorf("delete credential blocks: %w", db.Translate(err))
	}
	return nil
}

// drop removes a scope from memory. The caller holds the mutex.
func (s *Service) drop(scope luaplugin.MeterScope) {
	delete(s.states, scope)
	s.meterChanged(scope.ProviderID)
	s.exhausted[scope.ProviderID] = slices.DeleteFunc(s.exhausted[scope.ProviderID], func(entry exhaustion) bool { return entry.key == scope })
}

// cleanup deletes history past the retention of its tier and states whose
// upstream stopped reporting.
func (s *Service) cleanup(ctx context.Context) error {
	now := s.now().UTC()
	for _, tier := range calendar.Tiers {
		conditions := []clause.Expression{
			clause.Eq{Column: "granularity", Value: tier},
			clause.Lt{Column: "timestamp", Value: now.Add(-tier.Retention(s.retention))},
		}
		if _, err := query.Delete[record.MeterSample](ctx, s.database.Cache, conditions...); err != nil {
			return fmt.Errorf("delete old meter samples: %w", db.Translate(err))
		}
		if _, err := query.Delete[record.MeterConsumption](ctx, s.database.Cache, conditions...); err != nil {
			return fmt.Errorf("delete old meter consumption: %w", db.Translate(err))
		}
	}
	cutoff := now.Add(-staleAfter)
	if _, err := query.Delete[record.MeterState](ctx, s.database.Cache, clause.Lt{Column: "observed_at", Value: cutoff}); err != nil {
		return fmt.Errorf("delete stale meter states: %w", db.Translate(err))
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for scope, state := range s.states {
		if state.row.ObservedAt.Before(cutoff) {
			s.drop(scope)
		}
	}
	return nil
}
