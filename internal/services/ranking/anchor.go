package ranking

import (
	"github.com/TheSlopMachine/llm-router/internal/modelname"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// A ranked model owns the open interval of half a rank to each side of its
// position. Anchored models divide that interval by these fractions of its
// width and own an interval of their own, so a chain of anchors never
// reaches the next ranked model: before, target, like, after.
const (
	beforeOffset = -0.25
	likeOffset   = 0.125
	afterOffset  = 0.25
	anchorWidth  = 0.125
)

// spot is a position in the ranking and the width of the interval that
// models anchored to it may use.
type spot struct {
	position float64
	width    float64
}

// Positions places the models of one catalog in the ranking, in catalog
// order. A ranked model sits at its rank. A model the ranking does not know
// sits next to the target of its anchor, which may be another anchored model
// of the catalog. Every other model gets 0. unresolved names the models whose
// anchor leads nowhere: a cycle or an unknown target.
func (t *Table) Positions(catalog []models.ModelInfo) (positions []float64, unresolved []string) {
	positions = make([]float64, len(catalog))
	if t == nil {
		return positions, nil
	}
	byName := map[string]int{}
	var bySpelling modelname.Index[int]
	keepFirst := func(int) bool { return false }
	for index, model := range catalog {
		if model.Rank == nil {
			continue
		}
		if _, taken := byName[model.Name]; !taken {
			byName[model.Name] = index
		}
		bySpelling.Add(model.Name, index, keepFirst)
	}
	var locate func(name string, visited map[int]bool) (spot, bool)
	place := func(index int, visited map[int]bool) (spot, bool) {
		if visited[index] {
			return spot{}, false
		}
		visited[index] = true
		target, offset := catalog[index].Rank.Like, likeOffset
		switch anchor := catalog[index].Rank; {
		case anchor.Before != "":
			target, offset = anchor.Before, beforeOffset
		case anchor.After != "":
			target, offset = anchor.After, afterOffset
		}
		base, ok := locate(target, visited)
		return spot{position: base.position + offset*base.width, width: base.width * anchorWidth}, ok
	}
	locate = func(name string, visited map[int]bool) (spot, bool) {
		if rank, ok := t.Rank(name); ok {
			return spot{position: float64(rank), width: 1}, true
		}
		index, ok := byName[name]
		if !ok {
			index, ok = bySpelling.Find(name)
		}
		if !ok {
			return spot{}, false
		}
		return place(index, visited)
	}
	for index, model := range catalog {
		if rank, ok := t.Rank(model.Name); ok {
			positions[index] = float64(rank)
			continue
		}
		if model.Rank == nil {
			continue
		}
		if located, ok := place(index, map[int]bool{}); ok {
			positions[index] = located.position
		} else {
			unresolved = append(unresolved, model.Name)
		}
	}
	return positions, unresolved
}
