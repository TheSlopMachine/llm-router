// Package meters keeps the meter readings plugins report: the limits an
// upstream enforces, such as a daily request count or a credit balance.
//
// Each scope keeps its latest reading in memory and in the cache file.
// Between readings the state is projected: what requests consume lowers it
// and a passed reset refills it. Scopes that run empty skip routing until
// their reset. The package also holds the blocks of credentials, so one
// in-memory lookup tells the request path what is closed.
package meters

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/services/exchangerates"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// unitPercent is the unit of meters that state only a share.
const unitPercent = "percent"

// ErrMeterUnknown reports a meter the provider does not declare.
var ErrMeterUnknown = errors.New("the provider declares no such meter")

// Definitions returns the meters a provider declares. A provider that may
// not use overage gets its meters without one.
type Definitions func(ctx context.Context, providerID string) ([]luaplugin.MeterDescriptor, error)

// exhaustion is one scope out of routing.
type exhaustion struct {
	key   luaplugin.MeterScope
	scope string
	title string
	until time.Time
}

// scopeState is what the service holds about one meter scope.
type scopeState struct {
	row record.MeterState
	// changed marks a row the next flush stores and samples.
	changed bool
	// hidden meters keep no history.
	hidden bool
	attribution
}

// Service is the usage engine the plugin runtime records readings into.
type Service struct {
	database    *db.Database
	definitions Definitions
	rates       *exchangerates.Service
	calendar    func(ctx context.Context) (calendar.Calendar, error)
	retention   time.Duration
	now         func() time.Time
	logger      *slog.Logger

	mutex  sync.RWMutex
	states map[luaplugin.MeterScope]*scopeState
	// exhausted holds the scopes out of routing, by provider.
	exhausted map[string][]exhaustion
	// blocks holds the blocks of credentials, by provider.
	blocks        map[string]map[luaplugin.BlockScope]blockState
	blocksChanged bool
	// consumption collects what the next flush stores.
	consumption map[consumptionKey]consumedAmount

	changes changes

	// flushMutex keeps flushes from overtaking each other.
	flushMutex  sync.Mutex
	stopChannel chan struct{}
	stopOnce    sync.Once
	waitGroup   sync.WaitGroup
}

var _ luaplugin.UsageRecorder = (*Service)(nil)

// New builds the service. Load reads the stored states, Start begins the
// background work. History uses the host time zone until SetCalendar.
func New(database *db.Database, definitions Definitions, rates *exchangerates.Service, logger *slog.Logger) *Service {
	return &Service{
		database: database, definitions: definitions, rates: rates, now: time.Now, logger: logger,
		calendar: func(context.Context) (calendar.Calendar, error) {
			return calendar.Calendar{Location: time.Local, WeekStart: time.Monday}, nil
		},
		retention:   defaultRetention,
		states:      map[luaplugin.MeterScope]*scopeState{},
		exhausted:   map[string][]exhaustion{},
		blocks:      map[string]map[luaplugin.BlockScope]blockState{},
		consumption: map[consumptionKey]consumedAmount{},
		stopChannel: make(chan struct{}),
	}
}

// SetClock replaces the time source, for the plugin test runner's frozen
// clock. Call it before the first reading.
func (s *Service) SetClock(now func() time.Time) { s.now = now }

// Load reads the stored states and blocks and rebuilds the index.
func (s *Service) Load(ctx context.Context) error {
	rows, err := query.Find[record.MeterState](ctx, s.database.Cache)
	if err != nil {
		return fmt.Errorf("load meter states: %w", db.Translate(err))
	}
	blocks, err := query.Find[record.CredentialBlock](ctx, s.database.Cache)
	if err != nil {
		return fmt.Errorf("load credential blocks: %w", db.Translate(err))
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for _, row := range blocks {
		scope := luaplugin.BlockScope{ProviderID: row.ProviderID, CredentialID: row.CredentialID, Model: row.Model, Group: row.Group}
		s.setBlock(scope, blockState{reason: row.Reason, code: row.Code, until: row.Until, refusals: row.Refusals})
	}
	s.blocksChanged = false
	for _, row := range rows {
		s.states[scopeOf(row)] = &scopeState{row: row}
		s.index(row)
	}
	return nil
}

func scopeOf(row record.MeterState) luaplugin.MeterScope {
	return luaplugin.MeterScope{
		ProviderID: row.ProviderID, Meter: row.Meter, CredentialID: row.CredentialID,
		Model: row.Model, Group: row.Group, Exit: row.Exit,
	}
}

// covers reports whether a scope of the given kind applies to a credential
// for a model.
func covers(kind string, key luaplugin.MeterScope, credentialID, model, group string) bool {
	switch kind {
	case "provider":
		return true
	case "credential":
		return key.CredentialID == credentialID
	case "model":
		return key.Model == model
	case "credential_model":
		return key.CredentialID == credentialID && key.Model == model
	case "group":
		return key.CredentialID == credentialID && group != "" && key.Group == group
	}
	return false
}

func (s *Service) definition(ctx context.Context, providerID, meter string) (luaplugin.MeterDescriptor, error) {
	definitions, err := s.definitions(ctx, providerID)
	if err != nil {
		return luaplugin.MeterDescriptor{}, err
	}
	for _, definition := range definitions {
		if definition.Key == meter {
			return definition, nil
		}
	}
	return luaplugin.MeterDescriptor{}, fmt.Errorf("provider %q, meter %q: %w", providerID, meter, ErrMeterUnknown)
}

func pointer(number float64) *float64 { return &number }

// complete fills the third of used, limit and remaining from the other
// two, and the fraction from remaining and limit. A percent meter that
// states only a fraction counts from 100.
func complete(observation luaplugin.MeterObservation, unit string) luaplugin.MeterObservation {
	if unit == unitPercent && observation.Fraction != nil && observation.Limit == nil && observation.Remaining == nil && observation.Used == nil {
		observation.Limit, observation.Remaining = pointer(100), pointer(100**observation.Fraction)
	}
	switch {
	case observation.Used != nil && observation.Limit != nil && observation.Remaining == nil:
		observation.Remaining = pointer(max(*observation.Limit-*observation.Used, 0))
	case observation.Remaining != nil && observation.Limit != nil && observation.Used == nil:
		observation.Used = pointer(max(*observation.Limit-*observation.Remaining, 0))
	case observation.Used != nil && observation.Remaining != nil && observation.Limit == nil:
		observation.Limit = pointer(*observation.Used + *observation.Remaining)
	}
	if observation.Fraction == nil {
		observation.Fraction = fractionOf(observation.Remaining, observation.Limit)
	}
	return observation
}

func fractionOf(remaining, limit *float64) *float64 {
	if remaining == nil || limit == nil || *limit <= 0 {
		return nil
	}
	return pointer(min(max(*remaining / *limit, 0), 1))
}

func titleOf(definition luaplugin.MeterDescriptor) string {
	if definition.Title.Plain != "" {
		return definition.Title.Plain
	}
	return definition.Key
}

// exhausts reports whether running empty takes a scope out of routing. A
// meter with overage keeps serving past zero until the upstream refuses;
// "report" meters only show.
func exhausts(definition luaplugin.MeterDescriptor) bool {
	return definition.Exhaust != "report" && definition.Overage == nil
}

// Observe records one reading and updates the exhaustion index.
func (s *Service) Observe(ctx context.Context, scope luaplugin.MeterScope, observation luaplugin.MeterObservation) error {
	definition, err := s.definition(ctx, scope.ProviderID, scope.Meter)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	refused := observation.Exhausted
	observation = complete(observation, definition.Unit)
	row := record.MeterState{
		ProviderID: scope.ProviderID, Meter: scope.Meter, CredentialID: scope.CredentialID, Model: scope.Model,
		Group: scope.Group, Exit: scope.Exit, Scope: definition.Scope, Title: titleOf(definition),
		Used: observation.Used, Limit: observation.Limit, Remaining: observation.Remaining, Fraction: observation.Fraction,
		ObservedAt: now,
	}
	if observation.ResetsAt != nil {
		resetsAt := observation.ResetsAt.UTC()
		row.ResetsAt = &resetsAt
	}

	s.mutex.Lock()
	defer s.mutex.Unlock()
	state := s.states[scope]
	var closedUntil *time.Time
	if state == nil {
		state = &scopeState{}
		s.states[scope] = state
	} else {
		state.read(state.row, row, now)
		row.Refusals = state.row.Refusals
		if state.row.ExhaustedUntil != nil && state.row.ExhaustedUntil.After(now) {
			closedUntil = state.row.ExhaustedUntil
		}
	}
	spent := refused || empty(row.Remaining, row.Fraction)
	resets := row.ResetsAt != nil && row.ResetsAt.After(now) && definition.Overage == nil
	if refused && resets && definition.Unit == unitPercent && row.Fraction == nil {
		row.Used, row.Limit, row.Remaining, row.Fraction = pointer(100), pointer(100), pointer(0), pointer(0)
	}
	switch {
	case definition.Exhaust == "report" || !spent:
	case closedUntil != nil && !resets:
		// Requests that ran in parallel are one refusal.
		row.ExhaustedUntil = closedUntil
	case refused || exhausts(definition):
		closeMeter(&row, definition, now)
	}
	if !sameReading(state.row, row) {
		s.meterChanged(scope.ProviderID)
	}
	state.row, state.changed, state.hidden = row, true, definition.Hidden
	s.index(row)
	return nil
}

// empty reports whether nothing of the meter is left.
func empty(remaining, fraction *float64) bool {
	if remaining != nil && *remaining <= 0 {
		return true
	}
	return fraction != nil && *fraction <= 0
}

// index replaces the scope's entry in the exhaustion index. The caller
// holds the mutex.
func (s *Service) index(row record.MeterState) {
	key := scopeOf(row)
	entries := s.exhausted[row.ProviderID][:0:0]
	for _, entry := range s.exhausted[row.ProviderID] {
		if entry.key != key {
			entries = append(entries, entry)
		}
	}
	if row.ExhaustedUntil != nil && row.ExhaustedUntil.After(s.now()) {
		entries = append(entries, exhaustion{key: key, scope: row.Scope, title: row.Title, until: *row.ExhaustedUntil})
	}
	s.exhausted[row.ProviderID] = entries
}

// Reevaluate applies the current definitions to the stored readings of a
// provider, after its overage switch or its plugin changed. A meter the
// plugin no longer declares gets no more readings, so it closes nothing. A
// disabled plugin declares none, and its readings stay for its return.
func (s *Service) Reevaluate(ctx context.Context, providerID string) error {
	definitions, err := s.definitions(ctx, providerID)
	if err != nil {
		return err
	}
	byKey := make(map[string]luaplugin.MeterDescriptor, len(definitions))
	for _, definition := range definitions {
		byKey[definition.Key] = definition
	}
	now := s.now().UTC()
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for scope, state := range s.states {
		definition, declared := byKey[scope.Meter]
		if scope.ProviderID != providerID || len(definitions) == 0 {
			continue
		}
		skips := declared && exhausts(definition)
		current := project(state.row, now)
		switch {
		case !skips && state.row.ExhaustedUntil != nil:
			state.row.ExhaustedUntil, state.row.Refusals = nil, 0
		case skips && current.ResetsAt != nil && empty(current.Remaining, current.Fraction):
			state.row.ExhaustedUntil = current.ResetsAt
		default:
			continue
		}
		state.changed = true
		s.index(state.row)
		s.meterChanged(providerID)
	}
	return nil
}

// Meter returns the projected state of one scope, or nil without readings.
func (s *Service) Meter(_ context.Context, scope luaplugin.MeterScope) (*luaplugin.MeterState, error) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	state := s.states[scope]
	if state == nil {
		return nil, nil
	}
	return project(state.row, s.now()), nil
}

// project moves a reading forward to now: consumption lowers it and a
// passed reset refills it.
func project(row record.MeterState, now time.Time) *luaplugin.MeterState {
	state := &luaplugin.MeterState{
		Used: row.Used, Limit: row.Limit, Remaining: row.Remaining, Fraction: row.Fraction,
		ResetsAt: row.ResetsAt, ObservedAt: row.ObservedAt,
	}
	if row.ExhaustedUntil != nil && row.ExhaustedUntil.After(now) {
		state.Exhausted, state.ClosedUntil = true, row.ExhaustedUntil
	}
	if row.ResetsAt != nil && !row.ResetsAt.After(now) {
		state.Used, state.Fraction, state.Remaining, state.ResetsAt = pointer(0), pointer(1), row.Limit, nil
		state.Exhausted, state.ClosedUntil = false, nil
		return state
	}
	if row.Consumed == 0 {
		return state
	}
	if row.Used != nil {
		state.Used = pointer(*row.Used + row.Consumed)
	}
	if row.Remaining != nil {
		state.Remaining = pointer(max(*row.Remaining-row.Consumed, 0))
		if fraction := fractionOf(state.Remaining, row.Limit); fraction != nil {
			state.Fraction = fraction
		}
	}
	return state
}

// Convert converts an amount between currencies at the rate of today.
// Currencies without a rate fail with exchangerates.ErrNoRate.
func (s *Service) Convert(amount float64, from, to string) (float64, error) {
	rate, err := s.rates.Rate(from, to, s.now())
	if err != nil {
		return 0, err
	}
	return amount * rate, nil
}
