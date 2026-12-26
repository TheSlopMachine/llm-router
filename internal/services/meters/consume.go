package meters

import (
	"context"
	"slices"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db/record"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// tolerance separates a real amount from floating point noise.
const tolerance = 1e-9

// Request is what one served request used.
type Request struct {
	ProviderID   string
	CredentialID string
	// Model is the model name without its provider.
	Model        string
	Group        string
	Exit         string
	InputTokens  int64
	OutputTokens int64
	// DrawUSD is paid from the credential's balance. Zero draws nothing.
	DrawUSD float64
	// Consumption holds the amounts the upstream reported.
	Consumption []luaplugin.MeterConsumption
	// Observed lists the scopes read while the request ran: those readings
	// already include it.
	Observed []luaplugin.MeterScope
	At       time.Time
	// Continuation marks late amounts of a request counted before.
	Continuation bool
	// Failed marks an upstream request that returned an error. It counts
	// against request meters without resetting refusal pauses or drawing money.
	Failed bool
}

// usage is one amount a request used of a meter scope.
type usage struct {
	scope  luaplugin.MeterScope
	amount float64
}

// Overage is what a request used beyond the limit of one meter.
type Overage struct {
	Meter    string
	Units    float64
	Amount   float64
	Currency string
}

// Consume lowers the meters a request used and returns what it used beyond
// their limits.
func (s *Service) Consume(ctx context.Context, request Request) ([]Overage, error) {
	if !request.Failed {
		s.mutex.Lock()
		s.served(request)
		s.mutex.Unlock()
	}
	definitions, err := s.definitions(ctx, request.ProviderID)
	if err != nil || len(definitions) == 0 {
		return nil, err
	}
	now := s.now().UTC()
	var overages []Overage
	drawn := false
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for _, definition := range definitions {
		used, exact := s.usageOf(definition, request, &drawn)
		if !exact {
			s.weigh(definition, request)
			continue
		}
		for _, entry := range used {
			beyond := s.take(definition, entry, request, now)
			if beyond > tolerance && definition.Overage != nil {
				overages = append(overages, Overage{
					Meter: definition.Key, Units: beyond,
					Amount: beyond * definition.Overage.Amount, Currency: definition.Overage.Currency,
				})
			}
		}
	}
	return overages, nil
}

// scopeFor names the scope of a meter a request falls into. False means
// that the request lacks a key the scope needs.
func scopeFor(definition luaplugin.MeterDescriptor, request Request, model, group string) (luaplugin.MeterScope, bool) {
	scope := luaplugin.MeterScope{ProviderID: request.ProviderID, Meter: definition.Key}
	switch definition.Scope {
	case "provider":
		return scope, true
	case "credential":
		scope.CredentialID = request.CredentialID
		return scope, scope.CredentialID != ""
	case "model":
		scope.Model = model
		return scope, scope.Model != ""
	case "credential_model":
		scope.CredentialID, scope.Model = request.CredentialID, model
		return scope, scope.CredentialID != "" && scope.Model != ""
	case "group":
		scope.CredentialID, scope.Group = request.CredentialID, group
		if len(definition.Groups) > 0 && !slices.Contains(definition.Groups, group) {
			return scope, false
		}
		return scope, scope.CredentialID != "" && scope.Group != ""
	case "exit":
		scope.Exit = request.Exit
		return scope, scope.Exit != ""
	}
	return scope, false
}

// usageOf returns what a request used of a meter: the reported amounts,
// else the count the unit names, else the draw from a balance. False means
// that only readings can tell.
func (s *Service) usageOf(definition luaplugin.MeterDescriptor, request Request, drawn *bool) ([]usage, bool) {
	var used []usage
	reported := false
	for _, consumption := range request.Consumption {
		if consumption.Meter != definition.Key {
			continue
		}
		reported = true
		model, group := request.Model, request.Group
		if consumption.Model != "" {
			model = consumption.Model
		}
		if consumption.Group != "" {
			group = consumption.Group
		}
		if scope, ok := scopeFor(definition, request, model, group); ok && consumption.Amount > 0 {
			used = append(used, usage{scope, consumption.Amount})
		}
	}
	if reported {
		return used, true
	}
	if request.Failed && definition.Unit != "requests" {
		return nil, true
	}
	amount := 0.0
	switch definition.Unit {
	case "requests":
		if !request.Continuation {
			amount = 1
		}
	case "tokens":
		amount = float64(request.InputTokens + request.OutputTokens)
	case "input_tokens":
		amount = float64(request.InputTokens)
	case "output_tokens":
		amount = float64(request.OutputTokens)
	default:
		if !isCurrency(definition.Unit) || request.DrawUSD <= 0 || *drawn {
			return nil, false
		}
		// A currency without a rate cannot be drawn from; the next reading
		// tells the balance.
		converted, err := s.Convert(request.DrawUSD, "USD", definition.Unit)
		if err != nil {
			return nil, false
		}
		amount, *drawn = converted, true
	}
	scope, ok := scopeFor(definition, request, request.Model, request.Group)
	if !ok || amount <= 0 {
		return nil, true
	}
	return []usage{{scope, amount}}, true
}

func isCurrency(unit string) bool {
	if len(unit) != 3 {
		return false
	}
	for _, letter := range unit {
		if letter < 'A' || letter > 'Z' {
			return false
		}
	}
	return true
}

// take lowers one scope by an amount and returns the part beyond its limit.
// The caller holds the mutex.
func (s *Service) take(definition luaplugin.MeterDescriptor, used usage, request Request, now time.Time) float64 {
	if !definition.Hidden {
		s.addConsumption(used.scope, request.Model, request.At, consumedAmount{amount: used.amount})
	}
	state := s.states[used.scope]
	if state == nil {
		return 0
	}
	state.known(used.amount)
	refill(&state.row, definition.Window, now)
	before := project(state.row, now)
	if slices.Contains(request.Observed, used.scope) {
		return min(used.amount, excess(before))
	}
	state.row.Consumed += used.amount
	state.changed, state.hidden = true, definition.Hidden
	s.meterChanged(used.scope.ProviderID)
	after := project(state.row, now)
	wasEmpty := empty(before.Remaining, before.Fraction)
	// An already empty meter that serves again waits for its next reading.
	if !wasEmpty && empty(after.Remaining, after.Fraction) && exhausts(definition) {
		closeMeter(&state.row, definition, now)
		s.index(state.row)
	}
	return min(used.amount, excess(after))
}

// excess returns the units used beyond the limit.
func excess(state *luaplugin.MeterState) float64 {
	if state.Used == nil || state.Limit == nil {
		return 0
	}
	return max(*state.Used-*state.Limit, 0)
}

// refill starts a new window once the reset of a row has passed.
func refill(row *record.MeterState, window string, now time.Time) {
	if row.ResetsAt == nil || row.ResetsAt.After(now) {
		return
	}
	row.Used, row.Remaining, row.Fraction, row.Consumed = pointer(0), row.Limit, pointer(1), 0
	row.ResetsAt, row.ExhaustedUntil = nil, nil
	// A rolling window starts with its first request. Calendar windows
	// follow the clock of the upstream, which only a reading tells.
	if length, err := luavalue.ParseDuration(window); err == nil && length > 0 {
		next := now.Add(length)
		row.ResetsAt = &next
	}
}

// attribution finds the models behind a drop between two readings that no
// request accounts for by itself.
type attribution struct {
	// unexplained is the drop of the readings minus the known amounts.
	unexplained float64
	// weights are the tokens of the requests since the last split, by model.
	weights map[string]float64
	// readings reports a reading since the last flush.
	readings bool
	// waited reports that a drop already waited one flush for its requests.
	waited bool
}

// read notes the drop from one reading to the next.
func (split *attribution) read(previous, current record.MeterState, now time.Time) {
	split.readings = true
	previous.Consumed = 0
	before := project(previous, now)
	if before.Remaining == nil || current.Remaining == nil {
		return
	}
	if drop := *before.Remaining - *current.Remaining; drop >= 0 {
		split.unexplained += drop
	} else {
		split.unexplained = 0
	}
}

func (split *attribution) known(amount float64) { split.unexplained -= amount }

// weigh counts a request toward the next split of an unexplained drop. The
// caller holds the mutex.
func (s *Service) weigh(definition luaplugin.MeterDescriptor, request Request) {
	scope, ok := scopeFor(definition, request, request.Model, request.Group)
	state := s.states[scope]
	if !ok || state == nil || definition.Hidden {
		return
	}
	if state.weights == nil {
		state.weights = map[string]float64{}
	}
	// A request without tokens still counts.
	state.weights[request.Model] += float64(max(request.InputTokens+request.OutputTokens, 1))
}

// settle splits the unexplained drop between the requests that ran since the
// last split. Without any, the drop waits one flush for a request that still
// streams, and then counts as use outside this router.
func (split *attribution) settle(emit func(model string, amount float64)) {
	defer func() { split.readings = false }()
	if !split.readings && !split.waited {
		return
	}
	if split.unexplained <= tolerance {
		// The upstream counted less than the requests did.
		split.unexplained, split.waited, split.weights = 0, false, nil
		return
	}
	if len(split.weights) == 0 && !split.waited {
		split.waited = true
		return
	}
	total := 0.0
	for _, weight := range split.weights {
		total += weight
	}
	if total == 0 {
		emit("", split.unexplained)
	}
	for model, weight := range split.weights {
		emit(model, split.unexplained*weight/total)
	}
	split.unexplained, split.waited, split.weights = 0, false, nil
}
