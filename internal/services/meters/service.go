// Package meters keeps the meter readings plugins report: the limits an
// upstream enforces, such as a daily request count or a credit balance.
//
// Each scope keeps its latest reading in the cache file. Between readings
// the state is projected: a passed reset refills the meter. Scopes that
// read empty skip routing until their reset; an in-memory index answers
// that check on the request path and is rebuilt from the table at start.
package meters

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// exhaustedWithoutReset is how long a scope stays out when it reads empty
// and names no reset.
const exhaustedWithoutReset = time.Hour

// ErrMeterUnknown reports a reading for a meter the provider does not
// declare.
var ErrMeterUnknown = errors.New("the provider declares no such meter")

// ErrNoExchangeRate reports a conversion between currencies without a rate.
var ErrNoExchangeRate = errors.New("no exchange rate between these currencies")

// Definitions returns the meters a provider declares.
type Definitions func(ctx context.Context, providerID string) ([]luaplugin.MeterDescriptor, error)

// exhaustion is one scope out of routing.
type exhaustion struct {
	scope        string
	meter        string
	title        string
	credentialID string
	model        string
	group        string
	until        time.Time
}

// Service is the usage engine the plugin runtime records readings into.
type Service struct {
	database    *db.Database
	definitions Definitions
	now         func() time.Time
	logger      *slog.Logger

	mutex sync.RWMutex
	// exhausted holds the scopes out of routing, by provider.
	exhausted map[string][]exhaustion
}

var _ luaplugin.UsageRecorder = (*Service)(nil)

// New builds the service. Load fills the exhaustion index.
func New(database *db.Database, definitions Definitions, logger *slog.Logger) *Service {
	return &Service{database: database, definitions: definitions, now: time.Now, logger: logger, exhausted: map[string][]exhaustion{}}
}

// SetClock replaces the time source, for the plugin test runner's frozen
// clock. Call it before the first reading.
func (s *Service) SetClock(now func() time.Time) { s.now = now }

// Load rebuilds the exhaustion index from the stored readings.
func (s *Service) Load(ctx context.Context) error {
	rows, err := query.Find[record.MeterState](ctx, s.database.Cache, clause.Gt{Column: "exhausted_until", Value: s.now().UTC()})
	if err != nil {
		return fmt.Errorf("load exhausted meters: %w", db.Translate(err))
	}
	index := map[string][]exhaustion{}
	for _, row := range rows {
		index[row.ProviderID] = append(index[row.ProviderID], exhaustionOf(row))
	}
	s.mutex.Lock()
	s.exhausted = index
	s.mutex.Unlock()
	return nil
}

func exhaustionOf(row record.MeterState) exhaustion {
	entry := exhaustion{
		scope: row.Scope, meter: row.Meter, title: row.Title,
		credentialID: row.CredentialID, model: row.Model, group: row.Group,
	}
	if row.ExhaustedUntil != nil {
		entry.until = *row.ExhaustedUntil
	}
	return entry
}

// covers reports whether the scope applies to a credential for a model.
func (entry exhaustion) covers(credentialID, model, group string) bool {
	switch entry.scope {
	case "provider":
		return true
	case "credential":
		return entry.credentialID == credentialID
	case "model":
		return entry.model == model
	case "credential_model":
		return entry.credentialID == credentialID && entry.model == model
	case "group":
		return entry.credentialID == credentialID && group != "" && entry.group == group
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

// complete fills the third of used, limit and remaining from the other
// two, and the fraction from remaining and limit.
func complete(observation luaplugin.MeterObservation) luaplugin.MeterObservation {
	value := func(number float64) *float64 { return &number }
	switch {
	case observation.Used != nil && observation.Limit != nil && observation.Remaining == nil:
		observation.Remaining = value(max(*observation.Limit-*observation.Used, 0))
	case observation.Remaining != nil && observation.Limit != nil && observation.Used == nil:
		observation.Used = value(max(*observation.Limit-*observation.Remaining, 0))
	case observation.Used != nil && observation.Remaining != nil && observation.Limit == nil:
		observation.Limit = value(*observation.Used + *observation.Remaining)
	}
	if observation.Fraction == nil && observation.Remaining != nil && observation.Limit != nil && *observation.Limit > 0 {
		observation.Fraction = value(min(max(*observation.Remaining / *observation.Limit, 0), 1))
	}
	return observation
}

// empty reports whether a reading leaves nothing of the meter.
func empty(observation luaplugin.MeterObservation) bool {
	if observation.Exhausted {
		return true
	}
	if observation.Remaining != nil && *observation.Remaining <= 0 {
		return true
	}
	return observation.Fraction != nil && *observation.Fraction <= 0
}

func titleOf(definition luaplugin.MeterDescriptor) string {
	if definition.Title.Plain != "" {
		return definition.Title.Plain
	}
	return definition.Key
}

// Observe stores one reading and updates the exhaustion index.
func (s *Service) Observe(ctx context.Context, scope luaplugin.MeterScope, observation luaplugin.MeterObservation) error {
	definition, err := s.definition(ctx, scope.ProviderID, scope.Meter)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	observation = complete(observation)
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
	// A meter with overage keeps serving past zero; "report" meters only show.
	if empty(observation) && definition.Exhaust != "report" && definition.Overage == nil {
		until := now.Add(exhaustedWithoutReset)
		if row.ResetsAt != nil && row.ResetsAt.After(now) {
			until = *row.ResetsAt
		}
		row.ExhaustedUntil = &until
	}
	if err := s.database.Cache.WithContext(ctx).Transaction(func(transaction *gorm.DB) error {
		return db.Translate(query.Create(ctx, transaction, &row, clause.OnConflict{
			Columns:   []clause.Column{{Name: "provider_id"}, {Name: "meter"}, {Name: "credential_id"}, {Name: "model"}, {Name: "meter_group"}, {Name: "exit"}},
			UpdateAll: true,
		}))
	}); err != nil {
		return fmt.Errorf("store meter reading: %w", err)
	}
	s.index(row)
	return nil
}

// index replaces the scope's entry in the exhaustion index.
func (s *Service) index(row record.MeterState) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	entries := s.exhausted[row.ProviderID][:0:0]
	for _, entry := range s.exhausted[row.ProviderID] {
		if entry.meter == row.Meter && entry.credentialID == row.CredentialID && entry.model == row.Model && entry.group == row.Group {
			continue
		}
		entries = append(entries, entry)
	}
	if row.ExhaustedUntil != nil {
		entries = append(entries, exhaustionOf(row))
	}
	s.exhausted[row.ProviderID] = entries
}

// Exhausted reports the first exhausted meter that covers a credential for
// a model, or nil.
func (s *Service) Exhausted(providerID, credentialID, model, group string) *luaplugin.Exhaustion {
	now := s.now()
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	for _, entry := range s.exhausted[providerID] {
		if !entry.until.After(now) {
			continue
		}
		if entry.covers(credentialID, model, group) {
			return &luaplugin.Exhaustion{Meter: entry.meter, Title: entry.title, ResetsAt: entry.until}
		}
	}
	return nil
}

// Meter returns the projected state of one scope, or nil without readings.
func (s *Service) Meter(ctx context.Context, scope luaplugin.MeterScope) (*luaplugin.MeterState, error) {
	row, err := query.First[record.MeterState](ctx, s.database.Cache,
		clause.Eq{Column: "provider_id", Value: scope.ProviderID}, clause.Eq{Column: "meter", Value: scope.Meter},
		clause.Eq{Column: "credential_id", Value: scope.CredentialID}, clause.Eq{Column: "model", Value: scope.Model},
		clause.Eq{Column: "meter_group", Value: scope.Group}, clause.Eq{Column: "exit", Value: scope.Exit})
	if err != nil {
		translated := db.Translate(err)
		if errors.Is(translated, apierrors.ErrNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("read meter state: %w", translated)
	}
	return project(row, s.now()), nil
}

// project moves a reading forward to now: a passed reset refills it.
func project(row record.MeterState, now time.Time) *luaplugin.MeterState {
	state := &luaplugin.MeterState{
		Used: row.Used, Limit: row.Limit, Remaining: row.Remaining, Fraction: row.Fraction,
		ResetsAt: row.ResetsAt, ObservedAt: row.ObservedAt,
		Exhausted: row.ExhaustedUntil != nil && row.ExhaustedUntil.After(now),
	}
	if row.ResetsAt != nil && !row.ResetsAt.After(now) {
		zero, whole := 0.0, 1.0
		state.Used, state.Fraction, state.Remaining, state.ResetsAt = &zero, &whole, row.Limit, nil
		state.Exhausted = false
	}
	return state
}

// Convert converts an amount between currencies. Rates arrive with the
// exchange rates service; until then only equal currencies convert.
func (s *Service) Convert(amount float64, from, to string) (float64, error) {
	if strings.EqualFold(from, to) {
		return amount, nil
	}
	return 0, fmt.Errorf("%s to %s: %w", from, to, ErrNoExchangeRate)
}
