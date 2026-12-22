package budgets

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/metrics"
)

// SpendModel is what one model spent in a bin.
type SpendModel struct {
	Model     models.ModelId `json:"model" example:"openrouter/gpt-5"`
	AmountUSD float64        `json:"amount_usd" example:"0.42"`
}

// SpendBin is the spend of one bin.
type SpendBin struct {
	Start time.Time `json:"start" example:"2026-05-04T18:00:00Z"`
	// RemainingUSD is what the budget holds at the end of the bin. It is
	// null without a budget, before the budget exists and after now.
	RemainingUSD *float64 `json:"remaining_usd" example:"93.39"`
	SpentUSD     float64  `json:"spent_usd" example:"0.42"`
	// RefillUSD is what a new budget period added at the start of the bin.
	RefillUSD float64 `json:"refill_usd" example:"0"`
	// Models is empty for a router token: history keeps no model per token.
	Models      []SpendModel `json:"models"`
	Approximate bool         `json:"approximate" example:"false"`
}

// Spend is the spend over one calendar period.
type Spend struct {
	// Budget is null when no budget was selected.
	Budget   *Status    `json:"budget"`
	Measure  string     `json:"measure" enums:"charge,value" example:"charge"`
	SpentUSD float64    `json:"spent_usd" example:"6.61"`
	Bins     []SpendBin `json:"bins"`
}

// SpendQuery selects the spend of a budget, or of a provider without one.
type SpendQuery struct {
	BudgetID string
	// ProviderID and Measure apply without a budget.
	ProviderID string
	Measure    string
	Span       calendar.Span
}

// Spend returns the spend per bin and, for a budget, what is left of it.
func (s *Service) Spend(ctx context.Context, selection SpendQuery) (*Spend, error) {
	scope := metrics.Scope{ProviderID: selection.ProviderID}
	output := &Spend{Measure: cmp.Or(selection.Measure, MeasureCharge)}
	if output.Measure != MeasureCharge && output.Measure != MeasureValue {
		return nil, invalid("measure must be charge or value")
	}
	var remaining *walk
	if selection.BudgetID != "" {
		status, err := s.Get(selection.BudgetID)
		if err != nil {
			return nil, err
		}
		output.Budget, output.Measure = status, status.Measure
		scope = metrics.Scope{ProviderID: status.ProviderID, TokenID: status.TokenID}
		if remaining, err = s.walk(ctx, selection.BudgetID, selection.Span); err != nil {
			return nil, err
		}
	}
	bins, err := s.usage.Bins(ctx, scope, selection.Span)
	if err != nil {
		return nil, err
	}
	now := s.now()
	var total int64
	for index, bin := range bins {
		start := selection.Span.Bins[index]
		spent := measured(output.Measure, bin.Total)
		total += spent
		point := SpendBin{Start: start, SpentUSD: models.USDFromMicro(spent), Models: []SpendModel{}, Approximate: bin.Approximate}
		for model, counters := range bin.Models {
			if amount := measured(output.Measure, counters); amount > 0 {
				point.Models = append(point.Models, SpendModel{Model: model, AmountUSD: models.USDFromMicro(amount)})
			}
		}
		slices.SortFunc(point.Models, func(first, second SpendModel) int {
			return cmp.Or(cmp.Compare(second.AmountUSD, first.AmountUSD), cmp.Compare(first.Model, second.Model))
		})
		if remaining != nil && !start.After(now) {
			if err := remaining.step(start, spent, &point); err != nil {
				return nil, err
			}
		}
		output.Bins = append(output.Bins, point)
	}
	output.SpentUSD = models.USDFromMicro(total)
	return output, nil
}

// walk follows what is left of a budget over the bins of a span.
type walk struct {
	entry entry
	zone  calendar.Calendar
	// left is what the budget holds now. It is meaningless before started.
	left    int64
	started bool
}

// walk starts at the state the budget had when the span began.
func (s *Service) walk(ctx context.Context, id string, span calendar.Span) (*walk, error) {
	zone, err := s.usage.Calendar(ctx)
	if err != nil {
		return nil, err
	}
	s.mutex.RLock()
	stored := s.entries[id]
	s.mutex.RUnlock()
	if stored == nil {
		return nil, apierrors.NewNotFoundError("budget", id)
	}
	current := entry{row: stored.row}
	path := &walk{entry: current, zone: zone}
	if path.entry.window, err = windowOf(current.row, zone, span.From); err != nil {
		return nil, err
	}
	start := path.entry.window.start
	if span.From.Before(start) {
		return path, nil
	}
	path.started = true
	path.left = current.row.AmountMicroUSD + current.row.BaselineMicroUSD
	if start.Before(span.From) {
		sum, err := s.usage.Sum(ctx, scopeOf(current.row), start, span.From)
		if err != nil {
			return nil, err
		}
		path.left -= amountOf(current.row, sum)
	}
	return path, nil
}

// step moves over one bin and fills in what is left at its end.
func (path *walk) step(start time.Time, spent int64, point *SpendBin) error {
	amount := path.entry.row.AmountMicroUSD
	switch {
	case !path.started:
		if start.Before(path.entry.window.start) {
			return nil
		}
		path.started = true
		path.left = amount + path.entry.row.BaselineMicroUSD
	case path.entry.window.over(start):
		point.RefillUSD = models.USDFromMicro(max(amount-path.left, 0))
		next, err := windowOf(path.entry.row, path.zone, start)
		if err != nil {
			return err
		}
		path.entry.window, path.left = next, amount
	}
	path.left -= spent
	// Spend of the first day before the budget existed does not count.
	left := models.USDFromMicro(min(path.left, amount))
	point.RemainingUSD = &left
	return nil
}
