package meters

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
)

// Capacity is what a set of credentials has left for one model.
type Capacity struct {
	// Fraction is the lowest remaining fraction, from 0 to 1.
	Fraction float64
	// ResetsAt is the soonest reset, or the end of the exhaustion.
	ResetsAt *time.Time
	// Exhausted reports that no credential can serve the model now.
	Exhausted bool
}

// Capacity returns the remaining capacity per model. modelGroups maps each
// model to its meter group, or "". Each credential counts by its lowest
// meter, and the credential with the most left answers for the set. Hidden
// meters count only when they are exhausted. Models without a limiting
// reading are left out. Keyless providers pass no credentials.
func (s *Service) Capacity(ctx context.Context, providerID string, credentialIDs []string, modelGroups map[string]string) (map[string]Capacity, error) {
	rows, err := query.Find[record.MeterState](ctx, s.database.Cache, clause.Eq{Column: "provider_id", Value: providerID})
	if err != nil {
		return nil, fmt.Errorf("read meter states: %w", db.Translate(err))
	}
	if len(rows) == 0 {
		return nil, nil
	}
	definitions, err := s.definitions(ctx, providerID)
	if err != nil {
		return nil, err
	}
	shown := map[string]bool{}
	for _, definition := range definitions {
		shown[definition.Key] = !definition.Hidden
	}
	if len(credentialIDs) == 0 {
		credentialIDs = []string{""}
	}
	now := s.now()
	output := map[string]Capacity{}
	for model, group := range modelGroups {
		var best *Capacity
		for _, credentialID := range credentialIDs {
			current := capacityOf(rows, shown, credentialID, model, group, now)
			if current == nil {
				best = nil
				break
			}
			if best == nil || current.better(*best) {
				best = current
			}
		}
		if best != nil {
			output[model] = *best
		}
	}
	return output, nil
}

// capacityOf combines the meters that cover one credential for a model. Nil
// means that no reading limits it.
func capacityOf(rows []record.MeterState, shown map[string]bool, credentialID, model, group string, now time.Time) *Capacity {
	var output *Capacity
	for _, row := range rows {
		visible, declared := shown[row.Meter]
		if !declared || !exhaustionOf(row).covers(credentialID, model, group) {
			continue
		}
		if row.ExhaustedUntil != nil && row.ExhaustedUntil.After(now) {
			// The credential serves again when its last exhausted meter does.
			if output == nil || !output.Exhausted || output.ResetsAt.Before(*row.ExhaustedUntil) {
				output = &Capacity{ResetsAt: row.ExhaustedUntil, Exhausted: true}
			}
			continue
		}
		if !visible || (output != nil && output.Exhausted) {
			continue
		}
		state := project(row, now)
		if state.Fraction == nil {
			continue
		}
		if output == nil {
			output = &Capacity{Fraction: 1}
		}
		output.Fraction = min(output.Fraction, *state.Fraction)
		if state.ResetsAt != nil && (output.ResetsAt == nil || state.ResetsAt.Before(*output.ResetsAt)) {
			output.ResetsAt = state.ResetsAt
		}
	}
	return output
}

// better reports whether a credential has more left than another, or serves
// again sooner when both are exhausted.
func (capacity Capacity) better(other Capacity) bool {
	if capacity.Exhausted != other.Exhausted {
		return other.Exhausted
	}
	if capacity.Exhausted {
		return capacity.ResetsAt.Before(*other.ResetsAt)
	}
	return capacity.Fraction > other.Fraction
}
