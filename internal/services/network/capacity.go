package network

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
)

// allModels is the capacity key that covers every model of an offer.
const allModels = "*"

// lowestCapacity keeps a nearly used up offer in the draw.
const lowestCapacity = 0.05

// Capacity is what an offer has left for a model.
type Capacity struct {
	// Remaining is the lowest remaining meter fraction, from 0 to 1.
	Remaining float64    `json:"remaining"`
	ResetsAt  *time.Time `json:"resets_at,omitempty"`
	// Exhausted offers serve again at ResetsAt.
	Exhausted bool `json:"exhausted,omitempty"`
}

// MeterReader reports what credentials have left per model and which are
// closed.
type MeterReader interface {
	Closed(providerID, credentialID, model, group string) *luaplugin.Closure
	Capacity(ctx context.Context, providerID string, credentialIDs []string, modelGroups map[string]string) (map[string]meters.Capacity, error)
}

// capacity reads what keys of a provider have left for the named models.
func (s *Service) capacity(ctx context.Context, providerID string, credentialIDs, modelNames []string) (map[string]Capacity, error) {
	if s.meters == nil || len(modelNames) == 0 {
		return nil, nil
	}
	luaService := s.providers.LuaService()
	groups := make(map[string]string, len(modelNames))
	for _, name := range modelNames {
		groups[name] = ""
		if luaService != nil {
			groups[name] = luaService.ModelGroup(providerID, name)
		}
	}
	readings, err := s.meters.Capacity(ctx, providerID, credentialIDs, groups)
	if err != nil {
		return nil, fmt.Errorf("read capacity of provider %q: %w", providerID, err)
	}
	if len(readings) == 0 {
		return nil, nil
	}
	output := make(map[string]Capacity, len(readings))
	for name, reading := range readings {
		// Whole percents and seconds keep small changes from publishing a
		// new node state.
		current := Capacity{Remaining: math.Ceil(reading.Fraction*100) / 100, Exhausted: reading.Exhausted}
		if reading.ResetsAt != nil {
			resetsAt := reading.ResetsAt.UTC().Truncate(time.Second)
			if reading.Exhausted {
				resetsAt = resetsAt.Add(time.Second)
			}
			current.ResetsAt = &resetsAt
		}
		output[name] = current
	}
	return foldCapacity(output, len(modelNames)), nil
}

// foldCapacity replaces equal entries of every model with one entry.
func foldCapacity(capacities map[string]Capacity, modelCount int) map[string]Capacity {
	if len(capacities) != modelCount || modelCount < 2 {
		return capacities
	}
	var shared *Capacity
	for _, current := range capacities {
		if shared == nil {
			shared = &current
			continue
		}
		if !shared.equal(current) {
			return capacities
		}
	}
	return map[string]Capacity{allModels: *shared}
}

func (capacity Capacity) equal(other Capacity) bool {
	if capacity.Remaining != other.Remaining || capacity.Exhausted != other.Exhausted || (capacity.ResetsAt == nil) != (other.ResetsAt == nil) {
		return false
	}
	return capacity.ResetsAt == nil || capacity.ResetsAt.Equal(*other.ResetsAt)
}

// capacityOf returns the capacity entry of a model, or nil without one.
func capacityOf(capacities map[string]Capacity, modelName string) *Capacity {
	if current, ok := capacities[modelName]; ok {
		return &current
	}
	if current, ok := capacities[allModels]; ok {
		return &current
	}
	return nil
}

// exhaustedUntil returns when an exhausted capacity serves again, or the
// zero time when it can serve now.
func (capacity *Capacity) exhaustedUntil(now time.Time) time.Time {
	if capacity == nil || !capacity.Exhausted || capacity.ResetsAt == nil || !capacity.ResetsAt.After(now) {
		return time.Time{}
	}
	return *capacity.ResetsAt
}

// share is the part of a candidate's weight that counts: what is left
// before the reset, and all of it without a limit or after the reset.
func (capacity *Capacity) share(now time.Time) float64 {
	if capacity == nil || (capacity.ResetsAt != nil && !capacity.ResetsAt.After(now)) {
		return 1
	}
	return min(max(capacity.Remaining, lowestCapacity), 1)
}
