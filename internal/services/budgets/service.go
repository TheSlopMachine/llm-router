// Package budgets keeps the spend budgets of the operator: how much of each
// is spent in its calendar period, when to warn, and which router tokens
// have to stop.
package budgets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/metrics"
)

const refreshInterval = time.Minute

// PeriodNone is the period of a budget that never refills.
const PeriodNone = "none"

// What a budget counts.
const (
	MeasureCharge = "charge"
	MeasureValue  = "value"
)

// maxAmountUSD keeps amounts far from the integer range of the storage.
const maxAmountUSD = 1e9

var defaultAlerts = []int{25, 10}

// Budget is one spend budget. It covers one provider, one router token, or
// all requests when both ids are empty.
type Budget struct {
	ID         string  `json:"id" example:"3f2a7c1e-0000-4000-8000-000000000000"`
	Name       string  `json:"name" example:"Monthly"`
	AmountUSD  float64 `json:"amount_usd" example:"100"`
	Period     string  `json:"period" enums:"day,week,month,year,none" example:"month"`
	ProviderID string  `json:"provider_id"`
	TokenID    string  `json:"token_id"`
	// Measure is what counts: the charge, or the list price.
	Measure string `json:"measure" enums:"charge,value" example:"charge"`
	// Alerts are the remaining shares, in percent, that log a warning.
	Alerts []int `json:"alerts" example:"25,10"`
	// Enforce rejects requests of the router token once the budget is spent.
	Enforce   bool      `json:"enforce" example:"false"`
	CreatedAt time.Time `json:"created_at" example:"2026-05-04T18:00:00Z"`
	UpdatedAt time.Time `json:"updated_at" example:"2026-05-04T18:00:00Z"`
}

// Status is a budget with its spend in the current period.
type Status struct {
	Budget
	SpentUSD float64 `json:"spent_usd" example:"6.61"`
	// RemainingUSD is negative once the budget is overspent.
	RemainingUSD float64 `json:"remaining_usd" example:"93.39"`
	// PeriodStart and PeriodEnd are null for a budget without a period.
	PeriodStart *time.Time `json:"period_start" example:"2026-05-01T00:00:00Z"`
	PeriodEnd   *time.Time `json:"period_end" example:"2026-06-01T00:00:00Z"`
}

// UsageSource sums what requests cost. metrics.Service implements it.
type UsageSource interface {
	Calendar(ctx context.Context) (calendar.Calendar, error)
	Sum(ctx context.Context, scope metrics.Scope, from, to time.Time) (record.UsageCounters, error)
	Bins(ctx context.Context, scope metrics.Scope, span calendar.Span) ([]metrics.BinUsage, error)
}

// window is the current period of a budget. End is zero without a period.
type window struct{ start, end time.Time }

func (current window) over(now time.Time) bool {
	return !current.end.IsZero() && !now.Before(current.end)
}

// entry is a budget with its spend, kept in memory for the request path.
type entry struct {
	row    record.Budget
	window window
	spent  int64
	// warned holds the alerts already logged in this period.
	warned map[int]bool
}

func (current *entry) scope() metrics.Scope { return scopeOf(current.row) }

func scopeOf(row record.Budget) metrics.Scope {
	var scope metrics.Scope
	if row.ProviderID != nil {
		scope.ProviderID = *row.ProviderID
	}
	if row.TokenID != nil {
		scope.TokenID = *row.TokenID
	}
	return scope
}

func amountOf(row record.Budget, counters record.UsageCounters) int64 {
	return measured(row.Measure, counters)
}

func measured(measure string, counters record.UsageCounters) int64 {
	if measure == MeasureValue {
		return counters.ValueMicroUSD
	}
	return counters.ChargeMicroUSD
}

// Service owns the budgets.
type Service struct {
	database *db.Database
	usage    UsageSource
	logger   *slog.Logger
	now      func() time.Time

	// changeMutex keeps a refresh from restoring what an edit replaced.
	changeMutex sync.Mutex
	mutex       sync.RWMutex
	entries     map[string]*entry
}

// New builds the service. Construction performs no I/O.
func New(database *db.Database, usage UsageSource, logger *slog.Logger) *Service {
	return &Service{database: database, usage: usage, logger: logger, now: time.Now, entries: map[string]*entry{}}
}

// Start refreshes the spend every minute until ctx ends.
func (s *Service) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(refreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
					s.logger.Error("Budget refresh fails", "subsystem", "budgets", "error", err)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
}

// Refresh reads the budgets and their spend from storage.
func (s *Service) Refresh(ctx context.Context) error {
	s.changeMutex.Lock()
	defer s.changeMutex.Unlock()
	return s.refresh(ctx)
}

func (s *Service) refresh(ctx context.Context) error {
	rows, err := query.Find[record.Budget](ctx, s.database.Handle)
	if err != nil {
		return fmt.Errorf("read budgets: %w", db.Translate(err))
	}
	zone, err := s.usage.Calendar(ctx)
	if err != nil {
		return fmt.Errorf("read calendar: %w", err)
	}
	now := s.now()
	entries := make(map[string]*entry, len(rows))
	for _, row := range rows {
		current, err := windowOf(row, zone, now)
		if err != nil {
			return err
		}
		sum, err := s.usage.Sum(ctx, scopeOf(row), current.start, now.Add(time.Minute))
		if err != nil {
			return err
		}
		entries[row.ID] = &entry{row: row, window: current, spent: max(amountOf(row, sum)-row.BaselineMicroUSD, 0), warned: map[int]bool{}}
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for id, updated := range entries {
		previous := s.entries[id]
		if previous == nil || !previous.window.start.Equal(updated.window.start) {
			// Alerts of an earlier run were logged then.
			updated.mark()
			continue
		}
		updated.warned = previous.warned
		s.warn(updated)
	}
	s.entries = entries
	return nil
}

// windowOf returns the period of a budget that holds a moment. A budget
// without a period counts from the day of its creation.
func windowOf(row record.Budget, zone calendar.Calendar, moment time.Time) (window, error) {
	if row.Period == PeriodNone {
		return window{start: zone.DayStart(row.CreatedAt)}, nil
	}
	span, err := zone.Span(calendar.Period(row.Period), 0, moment)
	if err != nil {
		return window{}, fmt.Errorf("budget %q: %w", row.ID, err)
	}
	return window{start: span.From, end: span.To}, nil
}

// remainingPercent is the share of a budget that is left.
func (current *entry) remainingPercent() float64 {
	return 100 * float64(current.row.AmountMicroUSD-current.spent) / float64(current.row.AmountMicroUSD)
}

// mark notes the alerts the spend has passed without logging them.
func (current *entry) mark() bool {
	crossed := false
	for _, alert := range current.row.Alerts {
		if !current.warned[alert] && current.remainingPercent() <= float64(alert) {
			current.warned[alert] = true
			crossed = true
		}
	}
	return crossed
}

// warn logs a budget that passed an alert. The caller holds the mutex.
func (s *Service) warn(current *entry) {
	if !current.mark() {
		return
	}
	s.logger.Warn("Budget runs low", "subsystem", "budgets", "budget_id", current.row.ID, "budget", current.row.Name,
		"provider_id", scopeOf(current.row).ProviderID, "token_id", scopeOf(current.row).TokenID,
		"spent_usd", models.USDFromMicro(current.spent), "amount_usd", models.USDFromMicro(current.row.AmountMicroUSD))
}

// Add counts a finished request at once, so a budget does not wait for the
// next refresh.
func (s *Service) Add(event models.MetricEvent) {
	if !event.Amounts.Priced {
		return
	}
	amounts := record.UsageCounters{ValueMicroUSD: event.Amounts.ValueMicroUSD, ChargeMicroUSD: event.Amounts.ChargeMicroUSD}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for _, current := range s.entries {
		scope := current.scope()
		// A period that ended waits for the refresh to start the next one.
		if (scope.ProviderID != "" && scope.ProviderID != event.ProviderID) || (scope.TokenID != "" && scope.TokenID != event.TokenID) ||
			event.Timestamp.Before(current.window.start) || current.window.over(s.now()) {
			continue
		}
		current.spent += amountOf(current.row, amounts)
		s.warn(current)
	}
}

// Exceeded is a spent budget that blocks a router token.
type Exceeded struct {
	Name string
	// RetryAt is when the budget refills. Zero means never.
	RetryAt time.Time
}

// Exceeded returns the enforced budget that blocks a router token now, or
// nil. Of several it returns the one that refills last.
func (s *Service) Exceeded(tokenID string) *Exceeded {
	if tokenID == "" {
		return nil
	}
	now := s.now()
	var result *Exceeded
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	for _, current := range s.entries {
		if !current.row.Enforce || current.scope().TokenID != tokenID || current.spent < current.row.AmountMicroUSD || current.window.over(now) {
			continue
		}
		end := current.window.end
		if result == nil || (!result.RetryAt.IsZero() && (end.IsZero() || end.After(result.RetryAt))) {
			result = &Exceeded{Name: current.row.Name, RetryAt: end}
		}
	}
	return result
}

// List returns every budget with its spend, ordered by name.
func (s *Service) List() []Status {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	output := make([]Status, 0, len(s.entries))
	for _, current := range s.entries {
		output = append(output, current.status())
	}
	slices.SortFunc(output, func(first, second Status) int {
		return strings.Compare(first.Name+"\x00"+first.ID, second.Name+"\x00"+second.ID)
	})
	return output
}

// Get returns one budget with its spend.
func (s *Service) Get(id string) (*Status, error) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	current := s.entries[id]
	if current == nil {
		return nil, apierrors.NewNotFoundError("budget", id)
	}
	status := current.status()
	return &status, nil
}

func (current *entry) status() Status {
	row, scope := current.row, current.scope()
	status := Status{
		Budget: Budget{
			ID: row.ID, Name: row.Name, AmountUSD: models.USDFromMicro(row.AmountMicroUSD), Period: row.Period,
			ProviderID: scope.ProviderID, TokenID: scope.TokenID, Measure: row.Measure,
			Alerts: slices.Clone(row.Alerts), Enforce: row.Enforce, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		},
		SpentUSD:     models.USDFromMicro(current.spent),
		RemainingUSD: models.USDFromMicro(row.AmountMicroUSD - current.spent),
	}
	if !current.window.end.IsZero() {
		start, end := current.window.start, current.window.end
		status.PeriodStart, status.PeriodEnd = &start, &end
	}
	return status
}

// Input is what an operator sets on a budget.
type Input struct {
	Name       string  `json:"name" example:"Monthly"`
	AmountUSD  float64 `json:"amount_usd" example:"100"`
	Period     string  `json:"period" enums:"day,week,month,year,none" example:"month"`
	ProviderID string  `json:"provider_id"`
	TokenID    string  `json:"token_id"`
	// Measure is "charge" when empty.
	Measure string `json:"measure" enums:"charge,value" example:"charge"`
	// Alerts are 25 and 10 when absent. An empty list turns them off.
	Alerts  []int `json:"alerts" example:"25,10"`
	Enforce bool  `json:"enforce" example:"false"`
}

func invalid(format string, arguments ...any) error {
	return fmt.Errorf("%s: %w", fmt.Sprintf(format, arguments...), apierrors.ErrInvalidInput)
}

func (input Input) row() (record.Budget, error) {
	row := record.Budget{Name: strings.TrimSpace(input.Name), Period: input.Period, Measure: input.Measure, Enforce: input.Enforce}
	if row.Name == "" {
		return row, invalid("name is required")
	}
	if !(input.AmountUSD >= 0.01 && input.AmountUSD <= maxAmountUSD) {
		return row, invalid("amount_usd must be from 0.01 to %.0f", maxAmountUSD)
	}
	row.AmountMicroUSD = int64(math.Round(input.AmountUSD * 1e6))
	switch input.Period {
	case string(calendar.Day), string(calendar.Week), string(calendar.Month), string(calendar.Year), PeriodNone:
	default:
		return row, invalid("period must be day, week, month, year or none")
	}
	switch input.Measure {
	case "":
		row.Measure = MeasureCharge
	case MeasureCharge, MeasureValue:
	default:
		return row, invalid("measure must be charge or value")
	}
	if input.ProviderID != "" && input.TokenID != "" {
		return row, invalid("a budget covers a provider or a router token, not both")
	}
	if input.Enforce && input.TokenID == "" {
		return row, invalid("only the budget of a router token can be enforced")
	}
	if input.ProviderID != "" {
		row.ProviderID = &input.ProviderID
	}
	if input.TokenID != "" {
		row.TokenID = &input.TokenID
	}
	row.Alerts = slices.Clone(input.Alerts)
	if input.Alerts == nil {
		row.Alerts = slices.Clone(defaultAlerts)
	}
	slices.Sort(row.Alerts)
	slices.Reverse(row.Alerts)
	row.Alerts = slices.Compact(row.Alerts)
	for _, alert := range row.Alerts {
		if alert < 1 || alert > 99 {
			return row, invalid("alerts must be percentages from 1 to 99")
		}
	}
	return row, nil
}

// Create stores a new budget. Spend before its creation does not count
// against a budget without a period.
func (s *Service) Create(ctx context.Context, input Input) (*Status, error) {
	row, err := input.row()
	if err != nil {
		return nil, err
	}
	row.ID = uuid.NewString()
	row.CreatedAt = s.now().UTC()
	return s.save(ctx, row, true)
}

// Update replaces the settings of a budget. A new scope, measure or period
// of a budget without a refill starts it anew.
func (s *Service) Update(ctx context.Context, id string, input Input) (*Status, error) {
	row, err := input.row()
	if err != nil {
		return nil, err
	}
	stored, err := query.First[record.Budget](ctx, s.database.Handle, clause.Eq{Column: "id", Value: id})
	if err != nil {
		return nil, notFound(db.Translate(err), id)
	}
	row.ID, row.CreatedAt, row.BaselineMicroUSD = stored.ID, stored.CreatedAt, stored.BaselineMicroUSD
	restart := scopeOf(row) != scopeOf(stored) || row.Measure != stored.Measure || row.Period != stored.Period
	if restart {
		row.CreatedAt = s.now().UTC()
	}
	return s.save(ctx, row, restart)
}

func notFound(err error, id string) error {
	if errors.Is(err, apierrors.ErrNotFound) {
		return apierrors.NewNotFoundError("budget", id)
	}
	return fmt.Errorf("read budget: %w", err)
}

func (s *Service) save(ctx context.Context, row record.Budget, restart bool) (*Status, error) {
	s.changeMutex.Lock()
	defer s.changeMutex.Unlock()
	now := s.now()
	row.UpdatedAt = now.UTC()
	if restart {
		row.BaselineMicroUSD = 0
		if row.Period == PeriodNone {
			zone, err := s.usage.Calendar(ctx)
			if err != nil {
				return nil, fmt.Errorf("read calendar: %w", err)
			}
			sum, err := s.usage.Sum(ctx, scopeOf(row), zone.DayStart(now), now.Add(time.Minute))
			if err != nil {
				return nil, err
			}
			row.BaselineMicroUSD = amountOf(row, sum)
		}
	}
	if err := query.Create(ctx, s.database.Handle, &row, clause.OnConflict{UpdateAll: true}); err != nil {
		return nil, fmt.Errorf("store budget: %w", db.Translate(err))
	}
	if err := s.refresh(ctx); err != nil {
		return nil, err
	}
	return s.Get(row.ID)
}

// Delete removes a budget.
func (s *Service) Delete(ctx context.Context, id string) error {
	s.changeMutex.Lock()
	defer s.changeMutex.Unlock()
	removed, err := query.Delete[record.Budget](ctx, s.database.Handle, clause.Eq{Column: "id", Value: id})
	if err != nil {
		return fmt.Errorf("delete budget: %w", db.Translate(err))
	}
	if removed == 0 {
		return apierrors.NewNotFoundError("budget", id)
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	delete(s.entries, id)
	return nil
}

// Clear removes every budget.
func (s *Service) Clear(ctx context.Context) error {
	s.changeMutex.Lock()
	defer s.changeMutex.Unlock()
	if err := s.database.Handle.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		return db.Translate(transaction.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&record.Budget{}).Error)
	}); err != nil {
		return fmt.Errorf("clear budgets: %w", err)
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	clear(s.entries)
	return nil
}
