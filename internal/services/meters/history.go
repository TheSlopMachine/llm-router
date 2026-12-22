package meters

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// ScopeState is the projected state of one scope of a meter.
type ScopeState struct {
	// ScopeKey names the scope in history requests.
	ScopeKey     string `json:"scope_key" example:"3f2a|llama-3.3-70b-versatile||"`
	CredentialID string `json:"credential_id,omitempty"`
	Model        string `json:"model,omitempty" example:"llama-3.3-70b-versatile"`
	Group        string `json:"group,omitempty"`
	Exit         string `json:"exit,omitempty" example:"direct"`
	luaplugin.MeterState
}

// Status is a declared meter with the state of every scope that has a
// reading.
type Status struct {
	Definition luaplugin.MeterDescriptor
	Scopes     []ScopeState
}

// scopeKey joins the scope columns. Callers only compare it.
func scopeKey(scope luaplugin.MeterScope) string {
	return strings.Join([]string{scope.CredentialID, scope.Model, scope.Group, scope.Exit}, "|")
}

// Statuses returns the meters of a provider with their projected states.
func (s *Service) Statuses(ctx context.Context, providerID string) ([]Status, error) {
	definitions, err := s.definitions(ctx, providerID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	scopes := map[string][]ScopeState{}
	s.mutex.RLock()
	for scope, state := range s.states {
		if scope.ProviderID == providerID {
			scopes[scope.Meter] = append(scopes[scope.Meter], ScopeState{
				ScopeKey: scopeKey(scope), CredentialID: scope.CredentialID, Model: scope.Model, Group: scope.Group, Exit: scope.Exit,
				MeterState: *project(state.row, now),
			})
		}
	}
	s.mutex.RUnlock()
	statuses := make([]Status, 0, len(definitions))
	for _, definition := range definitions {
		states := scopes[definition.Key]
		if states == nil {
			states = []ScopeState{}
		}
		slices.SortFunc(states, func(first, second ScopeState) int { return cmp.Compare(first.ScopeKey, second.ScopeKey) })
		statuses = append(statuses, Status{Definition: definition, Scopes: states})
	}
	return statuses, nil
}

// Consumption is what one model used of a meter in a bin.
type Consumption struct {
	// Model is empty for use outside this router.
	Model  string  `json:"model" example:"groq/llama-3.3-70b-versatile"`
	Amount float64 `json:"amount" example:"42"`
	// Attributed marks an amount split between models by their tokens.
	Attributed bool `json:"attributed" example:"false"`
}

// Point is the state of a meter at the end of one bin. The amounts are null
// before the first reading and after now.
type Point struct {
	Start     time.Time     `json:"start" example:"2026-05-04T18:00:00Z"`
	Remaining *float64      `json:"remaining" example:"9400"`
	Limit     *float64      `json:"limit" example:"14400"`
	Fraction  *float64      `json:"fraction" example:"0.65"`
	Consumed  []Consumption `json:"consumed"`
	// Refill is what a reset or a top-up added in the bin.
	Refill    float64 `json:"refill" example:"0"`
	Exhausted bool    `json:"exhausted" example:"false"`
}

// Series is the history of one scope, or of all scopes of a meter together.
type Series struct {
	// ScopeKey is empty for a pooled series.
	ScopeKey string  `json:"scope_key"`
	Points   []Point `json:"points"`
}

// HistoryQuery selects the history of one meter.
type HistoryQuery struct {
	ProviderID string
	Meter      string
	// ScopeKey selects one scope. Empty selects all.
	ScopeKey string
	// Each returns one series per scope instead of a pooled one.
	Each bool
	Span calendar.Span
}

// lookback bounds the search for the last sample before a span.
func lookback(tier calendar.Tier) time.Duration {
	switch tier {
	case calendar.TierMinute:
		return 2 * time.Hour
	case calendar.TierHour:
		return 3 * 24 * time.Hour
	default:
		return staleAfter
	}
}

// History returns the state of a meter at the end of every bin of a span.
func (s *Service) History(ctx context.Context, selection HistoryQuery) ([]Series, error) {
	if _, err := s.definition(ctx, selection.ProviderID, selection.Meter); err != nil {
		return nil, err
	}
	// The newest minute is still in memory.
	if err := s.Flush(ctx); err != nil {
		return nil, err
	}
	span, now := selection.Span, s.now()
	tier, _ := span.Tier(now)
	conditions := func(from time.Time) []clause.Expression {
		return []clause.Expression{
			clause.Eq{Column: "provider_id", Value: selection.ProviderID}, clause.Eq{Column: "meter", Value: selection.Meter},
			clause.Eq{Column: "granularity", Value: tier},
			clause.Gte{Column: "timestamp", Value: from.UTC()}, clause.Lt{Column: "timestamp", Value: span.To.UTC()},
			clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "timestamp"}}}},
		}
	}
	samples, err := query.Find[record.MeterSample](ctx, s.database.Cache, conditions(span.From.Add(-lookback(tier)))...)
	if err != nil {
		return nil, fmt.Errorf("read meter samples: %w", db.Translate(err))
	}
	consumption, err := query.Find[record.MeterConsumption](ctx, s.database.Cache, conditions(span.From)...)
	if err != nil {
		return nil, fmt.Errorf("read meter consumption: %w", db.Translate(err))
	}

	histories := map[luaplugin.MeterScope]*scopeHistory{}
	history := func(scope luaplugin.MeterScope) *scopeHistory {
		if selection.ScopeKey != "" && scopeKey(scope) != selection.ScopeKey {
			return nil
		}
		if histories[scope] == nil {
			histories[scope] = &scopeHistory{consumed: make([]map[string]consumedAmount, len(span.Bins))}
		}
		return histories[scope]
	}
	for _, sample := range samples {
		scope := luaplugin.MeterScope{ProviderID: sample.ProviderID, Meter: sample.Meter, CredentialID: sample.CredentialID, Model: sample.Model, Group: sample.Group, Exit: sample.Exit}
		if target := history(scope); target != nil {
			target.samples = append(target.samples, sample)
		}
	}
	for _, row := range consumption {
		scope := luaplugin.MeterScope{ProviderID: row.ProviderID, Meter: row.Meter, CredentialID: row.CredentialID, Model: row.Model, Group: row.Group, Exit: row.Exit}
		if target := history(scope); target != nil {
			target.consume(span.BinIndex(row.Timestamp), row)
		}
	}
	// A scope without a sample near the span kept its last reading.
	s.mutex.RLock()
	for scope, state := range s.states {
		if target := histories[scope]; target != nil {
			target.live = true
		}
		if scope.ProviderID != selection.ProviderID || scope.Meter != selection.Meter || !state.row.ObservedAt.Before(span.From) {
			continue
		}
		if target := history(scope); target != nil && len(target.samples) == 0 {
			sample := sampleOf(state.row, state.row.ObservedAt)
			sample.Timestamp = state.row.ObservedAt
			target.samples, target.live = append(target.samples, sample), true
		}
	}
	s.mutex.RUnlock()

	series := make([]Series, 0, len(histories))
	for scope, target := range histories {
		series = append(series, Series{ScopeKey: scopeKey(scope), Points: target.points(selection.ProviderID, span, now)})
	}
	slices.SortFunc(series, func(first, second Series) int { return cmp.Compare(first.ScopeKey, second.ScopeKey) })
	if selection.Each {
		return series, nil
	}
	return []Series{pool(series, span)}, nil
}

// scopeHistory holds the stored history of one scope.
type scopeHistory struct {
	samples []record.MeterSample
	// live reports that the scope still has a state.
	live     bool
	consumed []map[string]consumedAmount
}

func (history *scopeHistory) consume(bin int, row record.MeterConsumption) {
	if history.consumed[bin] == nil {
		history.consumed[bin] = map[string]consumedAmount{}
	}
	history.consumed[bin][row.ConsumedBy] = history.consumed[bin][row.ConsumedBy].plus(consumedAmount{row.Amount, row.Attributed})
}

// points walks the samples over the bins. Between samples the last one
// holds, and refills when its reset passes.
func (history *scopeHistory) points(providerID string, span calendar.Span, now time.Time) []Point {
	points := make([]Point, len(span.Bins))
	next := 0
	var current *record.MeterSample
	for next < len(history.samples) && history.samples[next].Timestamp.Before(span.From) {
		current = &history.samples[next]
		next++
	}
	var previous *float64
	if current != nil {
		previous = refilled(*current, span.From).Remaining
	}
	for index, start := range span.Bins {
		point := Point{Start: start, Consumed: []Consumption{}}
		if start.After(now) {
			points[index] = point
			continue
		}
		end := span.To
		if index+1 < len(span.Bins) {
			end = span.Bins[index+1]
		}
		if end.After(now) {
			end = now
		}
		total, wasReset := 0.0, false
		for model, amount := range history.consumed[index] {
			total += amount.amount
			if model != "" {
				model = providerID + "/" + model
			}
			point.Consumed = append(point.Consumed, Consumption{Model: model, Amount: amount.amount, Attributed: amount.attributed > 0})
		}
		sortConsumption(point.Consumed)
		for ; ; next++ {
			if current != nil && current.ResetsAt != nil && current.ResetsAt.After(start) && !current.ResetsAt.After(end) {
				wasReset = true
			}
			if current != nil && current.Exhausted && !current.Timestamp.Before(start) {
				point.Exhausted = true
			}
			if next >= len(history.samples) || !history.samples[next].Timestamp.Before(end) {
				break
			}
			current = &history.samples[next]
		}
		if !history.live && next == len(history.samples) && current != nil && current.Timestamp.Before(start) {
			// The credential is deleted: nothing holds after its last sample.
			points[index] = point
			continue
		}
		if current != nil {
			state := refilled(*current, end)
			point.Remaining, point.Limit, point.Fraction = state.Remaining, state.Limit, state.Fraction
			point.Exhausted = point.Exhausted || state.Exhausted
			if state.Remaining != nil {
				if previous != nil && (wasReset || *state.Remaining > *previous+tolerance) {
					point.Refill = max(*state.Remaining-*previous+total, 0)
				}
				previous = state.Remaining
			}
		}
		points[index] = point
	}
	return points
}

// refilled moves a sample forward to a moment.
func refilled(sample record.MeterSample, at time.Time) record.MeterSample {
	if sample.ResetsAt != nil && !sample.ResetsAt.After(at) {
		sample.Used, sample.Remaining, sample.Fraction, sample.Exhausted = pointer(0), sample.Limit, pointer(1), false
	}
	return sample
}

func sortConsumption(consumed []Consumption) {
	slices.SortFunc(consumed, func(first, second Consumption) int {
		return cmp.Or(cmp.Compare(second.Amount, first.Amount), cmp.Compare(first.Model, second.Model))
	})
}

// pool adds up the scopes of a meter: what is left over their combined
// limit. Scopes that state only a share count equally.
func pool(series []Series, span calendar.Span) Series {
	points := make([]Point, len(span.Bins))
	for index, start := range span.Bins {
		point := Point{Start: start, Consumed: []Consumption{}}
		consumed := map[string]Consumption{}
		fractions, shares, exhausted := 0.0, 0, 0
		limited := true
		for _, single := range series {
			from := single.Points[index]
			for _, entry := range from.Consumed {
				sum := consumed[entry.Model]
				consumed[entry.Model] = Consumption{Model: entry.Model, Amount: sum.Amount + entry.Amount, Attributed: sum.Attributed || entry.Attributed}
			}
			point.Refill += from.Refill
			if from.Exhausted {
				exhausted++
			}
			if from.Fraction != nil {
				fractions += *from.Fraction
				shares++
			}
			if from.Remaining == nil {
				continue
			}
			point.Remaining = sum(point.Remaining, *from.Remaining)
			if from.Limit == nil {
				limited = false
				continue
			}
			point.Limit = sum(point.Limit, *from.Limit)
		}
		if !limited {
			point.Limit = nil
		}
		point.Fraction = fractionOf(point.Remaining, point.Limit)
		if point.Fraction == nil && shares > 0 {
			point.Fraction = pointer(fractions / float64(shares))
		}
		point.Exhausted = len(series) > 0 && exhausted == len(series)
		for _, entry := range consumed {
			point.Consumed = append(point.Consumed, entry)
		}
		sortConsumption(point.Consumed)
		points[index] = point
	}
	return Series{Points: points}
}

func sum(total *float64, amount float64) *float64 {
	if total != nil {
		amount += *total
	}
	return &amount
}
