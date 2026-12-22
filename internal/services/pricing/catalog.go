// Package pricing knows list prices of models whose provider states none. The
// prices come from the public OpenRouter model list.
package pricing

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/modelname"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/dataset"
)

// SourceURL is the public OpenRouter model list.
const SourceURL = "https://openrouter.ai/api/v1/models"

// DatasetName keys the stored download.
const DatasetName = "pricing"

// ErrInvalidCatalog reports a price list the router cannot read.
var ErrInvalidCatalog = errors.New("invalid price catalog")

// The pattern names the files so the committed .keep embeds too: a build
// without a downloaded snapshot still compiles.
//
//go:embed snapshot/*
var snapshotFiles embed.FS

// Service holds the price catalog in use.
type Service struct {
	*dataset.Service[*Catalog]
}

// New builds the service. Construction performs no I/O.
func New(database *db.Database) *Service {
	return &Service{dataset.New(database, dataset.Definition[*Catalog]{
		Name: DatasetName, URL: SourceURL,
		Snapshot: snapshotFiles, SnapshotPath: "snapshot/models.json.zst",
		Parse: Parse, Count: (*Catalog).Models,
	})}
}

// Catalog maps model names to list prices.
type Catalog struct {
	prices modelname.Index[*models.ModelPricing]
	models int
}

// listedPrice is an OpenRouter price in USD for one unit, as decimal text.
type listedPrice string

// perMillion converts a price of one token to a price of 1M tokens. A
// missing or negative price is no price: OpenRouter lists -1 for models
// whose price depends on the routed one.
func (price listedPrice) perMillion() *float64 {
	return price.times(1e6)
}

func (price listedPrice) times(factor float64) *float64 {
	parsed, err := strconv.ParseFloat(string(price), 64)
	if err != nil || parsed < 0 || math.IsInf(parsed, 0) || math.IsNaN(parsed) {
		return nil
	}
	// The product carries binary noise far below any listed digit.
	scaled := math.Round(parsed*factor*1e9) / 1e9
	return &scaled
}

type listedModel struct {
	ID            string `json:"id"`
	CanonicalSlug string `json:"canonical_slug"`
	Pricing       struct {
		Prompt          listedPrice `json:"prompt"`
		Completion      listedPrice `json:"completion"`
		InputCacheRead  listedPrice `json:"input_cache_read"`
		InputCacheWrite listedPrice `json:"input_cache_write"`
		Audio           listedPrice `json:"audio"`
		AudioOutput     listedPrice `json:"audio_output"`
		Request         listedPrice `json:"request"`
		Overrides       []struct {
			MinPromptTokens int64           `json:"min_prompt_tokens"`
			Days            json.RawMessage `json:"utc_days"`
			Start           json.RawMessage `json:"utc_start"`
			Prompt          listedPrice     `json:"prompt"`
			Completion      listedPrice     `json:"completion"`
			InputCacheRead  listedPrice     `json:"input_cache_read"`
			InputCacheWrite listedPrice     `json:"input_cache_write"`
		} `json:"overrides"`
	} `json:"pricing"`
}

func (listed listedModel) pricing() *models.ModelPricing {
	source := listed.Pricing
	pricing := &models.ModelPricing{
		Currency: "USD",
		Input:    source.Prompt.perMillion(), Output: source.Completion.perMillion(),
		CachedInput: source.InputCacheRead.perMillion(), CacheWrite: source.InputCacheWrite.perMillion(),
		AudioInput: source.Audio.perMillion(), AudioOutput: source.AudioOutput.perMillion(),
		Request: source.Request.times(1),
	}
	if pricing.Input == nil || pricing.Output == nil {
		return nil
	}
	for _, override := range source.Overrides {
		// Discounts for hours or weekdays are OpenRouter's own.
		if override.MinPromptTokens < 1 || override.Days != nil || override.Start != nil {
			continue
		}
		pricing.Tiers = append(pricing.Tiers, models.PriceTier{
			Above: override.MinPromptTokens,
			Input: override.Prompt.perMillion(), Output: override.Completion.perMillion(),
			CachedInput: override.InputCacheRead.perMillion(), CacheWrite: override.InputCacheWrite.perMillion(),
		})
	}
	slices.SortFunc(pricing.Tiers, func(first, second models.PriceTier) int { return int(first.Above - second.Above) })
	return pricing
}

// Parse reads the OpenRouter model list. A list without one priced model
// fails with ErrInvalidCatalog.
func Parse(body []byte) (*Catalog, error) {
	var list struct {
		Data []listedModel `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidCatalog, err)
	}
	catalog := &Catalog{}
	// The list starts with the newest model, which keeps a shared name.
	keep := func(*models.ModelPricing) bool { return false }
	for _, listed := range list.Data {
		// Variants such as ":free" have the price of an OpenRouter offer,
		// not the list price of the model.
		if strings.Contains(listed.ID, ":") {
			continue
		}
		pricing := listed.pricing()
		if pricing == nil {
			continue
		}
		catalog.models++
		catalog.prices.Add(listed.ID, pricing, keep)
		catalog.prices.Add(listed.CanonicalSlug, pricing, keep)
	}
	if catalog.models == 0 {
		return nil, fmt.Errorf("%w: no priced models", ErrInvalidCatalog)
	}
	return catalog, nil
}

// Models counts the priced models.
func (catalog *Catalog) Models() int {
	if catalog == nil {
		return 0
	}
	return catalog.models
}

// Find returns the list price of a model name, or nil. Callers must not
// change it. A nil catalog has no prices.
func (catalog *Catalog) Find(modelName string) *models.ModelPricing {
	if catalog == nil {
		return nil
	}
	pricing, _ := catalog.prices.Find(modelName)
	return pricing
}
