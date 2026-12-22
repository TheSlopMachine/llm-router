package accounting

import (
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// quantity is what a request used, in the units prices are stated in.
type quantity struct {
	usage *models.ChatCompletionUsage
	// requests is zero for the late amounts of a request counted before.
	requests int
	images   int
	seconds  float64
}

// estimate prices a request from a price list, in millionths of the list's
// currency. False means that the list lacks a price the request needs.
func estimate(pricing *models.ModelPricing, used quantity) (float64, bool) {
	// Prices are per 1M tokens, so tokens times price gives millionths.
	total, covered, missing := 0.0, false, false
	add := func(units float64, price *float64, scale float64) {
		if units <= 0 {
			return
		}
		if price == nil {
			missing = true
			return
		}
		total += units * *price * scale
		covered = true
	}
	if usage := used.usage; usage != nil {
		prices := tierPrices(pricing, int64(usage.PromptTokens))
		cached, written, audioInput := 0, 0, 0
		if details := usage.PromptTokensDetails; details != nil {
			cached, written, audioInput = details.CachedTokens, details.CacheWriteTokens, details.AudioTokens
		}
		audioOutput := 0
		if details := usage.CompletionTokensDetails; details != nil {
			audioOutput = details.AudioTokens
		}
		add(float64(usage.PromptTokens-cached-written-audioInput), prices.Input, 1)
		add(float64(cached), first(prices.CachedInput, prices.Input), 1)
		add(float64(written), first(prices.CacheWrite, prices.Input), 1)
		add(float64(audioInput), first(prices.AudioInput, prices.Input), 1)
		// Reasoning tokens are part of the output and cost the same.
		add(float64(usage.CompletionTokens-audioOutput), prices.Output, 1)
		add(float64(audioOutput), first(prices.AudioOutput, prices.Output), 1)
	}
	// A price per unit covers a request whose tokens have none.
	perUnit := false
	for _, unit := range []struct {
		units float64
		price *float64
	}{{float64(used.images), pricing.ImageOutput}, {used.seconds, pricing.Second}, {float64(used.requests), pricing.Request}} {
		if unit.units > 0 && unit.price != nil && *unit.price > 0 {
			add(unit.units, unit.price, 1e6)
			perUnit = true
		}
	}
	if perUnit || (covered && !missing) || isFree(pricing) {
		return total, true
	}
	return 0, false
}

func first(prices ...*float64) *float64 {
	for _, price := range prices {
		if price != nil {
			return price
		}
	}
	return nil
}

// tierPrices returns the prices that apply to a prompt length.
func tierPrices(pricing *models.ModelPricing, promptTokens int64) models.ModelPricing {
	prices := *pricing
	above := int64(-1)
	for _, tier := range pricing.Tiers {
		if promptTokens <= tier.Above || tier.Above <= above {
			continue
		}
		above = tier.Above
		prices.Input, prices.Output = first(tier.Input, pricing.Input), first(tier.Output, pricing.Output)
		prices.CachedInput, prices.CacheWrite = first(tier.CachedInput, pricing.CachedInput), first(tier.CacheWrite, pricing.CacheWrite)
	}
	return prices
}

// isFree reports a list that states prices and all of them are zero.
func isFree(pricing *models.ModelPricing) bool {
	stated := false
	for _, price := range []*float64{
		pricing.Input, pricing.Output, pricing.CachedInput, pricing.CacheWrite, pricing.AudioInput,
		pricing.AudioOutput, pricing.Request, pricing.ImageOutput, pricing.Second,
	} {
		if price == nil {
			continue
		}
		if *price != 0 {
			return false
		}
		stated = true
	}
	return stated && len(pricing.Tiers) == 0
}
