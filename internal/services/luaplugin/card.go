package luaplugin

import (
	"fmt"
	"slices"
	"strings"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// Families are the endpoint families a card serves.
var Families = []string{"chat", "embeddings", "images", "speech", "transcriptions", "translations", "moderations", "videos"}

// Modalities are the input and output modalities of a card.
var Modalities = []string{"text", "image", "audio", "file", "video"}

// CardLimits are the published rate limits of a model.
type CardLimits struct {
	RPM int64 `json:"rpm,omitempty"`
	TPM int64 `json:"tpm,omitempty"`
	RPD int64 `json:"rpd,omitempty"`
}

// CardReasoning describes the reasoning controls of a model.
type CardReasoning struct {
	Efforts          []string `json:"efforts,omitempty"`
	DefaultEffort    string   `json:"default_effort,omitempty"`
	EnabledByDefault bool     `json:"enabled_by_default,omitempty"`
	Mandatory        bool     `json:"mandatory,omitempty"`
	BudgetTokens     bool     `json:"budget_tokens,omitempty"`
}

// PriceTier holds prices for prompts above a token count.
type PriceTier struct {
	Above       int64    `json:"above"`
	Input       *float64 `json:"input,omitempty"`
	Output      *float64 `json:"output,omitempty"`
	CachedInput *float64 `json:"cached_input,omitempty"`
	CacheWrite  *float64 `json:"cache_write,omitempty"`
}

// Pricing are the list prices of a model, per 1M tokens unless noted.
type Pricing struct {
	Currency    string      `json:"currency"`
	Input       *float64    `json:"input,omitempty"`
	Output      *float64    `json:"output,omitempty"`
	CachedInput *float64    `json:"cached_input,omitempty"`
	CacheWrite  *float64    `json:"cache_write,omitempty"`
	AudioInput  *float64    `json:"audio_input,omitempty"`
	AudioOutput *float64    `json:"audio_output,omitempty"`
	Request     *float64    `json:"request,omitempty"`
	ImageOutput *float64    `json:"image_output,omitempty"`
	Second      *float64    `json:"second,omitempty"`
	Tiers       []PriceTier `json:"tiers,omitempty"`
}

// RankAnchor places a model the global ranking does not know.
type RankAnchor struct {
	Like   string `json:"like,omitempty"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

// Target returns the anchored model name.
func (anchor *RankAnchor) Target() string {
	switch {
	case anchor.Like != "":
		return anchor.Like
	case anchor.Before != "":
		return anchor.Before
	}
	return anchor.After
}

// Card is one model card of a catalog.
type Card struct {
	Name             string         `json:"name"`
	DisplayName      string         `json:"display_name,omitempty"`
	Description      string         `json:"description,omitempty"`
	Serves           []string       `json:"serves,omitempty"`
	ContextWindow    int64          `json:"context_window,omitempty"`
	MaxOutputTokens  int64          `json:"max_output_tokens,omitempty"`
	Limits           *CardLimits    `json:"limits,omitempty"`
	InputModalities  []string       `json:"input_modalities,omitempty"`
	OutputModalities []string       `json:"output_modalities,omitempty"`
	Parameters       []string       `json:"parameters,omitempty"`
	Reasoning        *CardReasoning `json:"reasoning,omitempty"`
	Stream           *bool          `json:"stream,omitempty"`
	MaxMessages      int64          `json:"max_messages,omitempty"`
	Rank             *RankAnchor    `json:"rank,omitempty"`
	Pricing          *Pricing       `json:"pricing,omitempty"`
	MeterGroup       string         `json:"meter_group,omitempty"`
}

var cardFields = []string{
	"name", "display_name", "description", "serves", "context_window", "max_output_tokens",
	"limits", "input_modalities", "output_modalities", "parameters", "reasoning", "stream",
	"max_messages", "rank", "pricing", "meter_group",
}

func enumList(options *luavalue.Options, field string, allowed []string) []string {
	values := options.StringList(field)
	for _, value := range values {
		if !slices.Contains(allowed, value) {
			options.Fail(field, "has unknown value %q, expected one of %s", value, strings.Join(allowed, ", "))
		}
	}
	return values
}

func wholeNumber(options *luavalue.Options, field string) int64 {
	return int64(options.Integer(field, 0, 0, 1<<53))
}

func optionalPrice(options *luavalue.Options, field string) *float64 {
	if !options.Has(field) {
		return nil
	}
	value := options.Number(field, 0, 0, 1e9)
	return &value
}

func readPricing(L *lua.LState, value lua.LValue, label string) *Pricing {
	options := luavalue.CheckOptions(L, value, label+": pricing", "currency", "input", "output", "cached_input",
		"cache_write", "audio_input", "audio_output", "request", "image_output", "second", "tiers")
	pricing := &Pricing{
		Currency:    strings.ToUpper(options.String("currency", "USD")),
		Input:       optionalPrice(options, "input"),
		Output:      optionalPrice(options, "output"),
		CachedInput: optionalPrice(options, "cached_input"),
		CacheWrite:  optionalPrice(options, "cache_write"),
		AudioInput:  optionalPrice(options, "audio_input"),
		AudioOutput: optionalPrice(options, "audio_output"),
		Request:     optionalPrice(options, "request"),
		ImageOutput: optionalPrice(options, "image_output"),
		Second:      optionalPrice(options, "second"),
	}
	if len(pricing.Currency) != 3 {
		options.Fail("currency", "must be an ISO 4217 code")
	}
	if tiers := options.TableField("tiers"); tiers != nil {
		for i := 1; i <= tiers.Len(); i++ {
			tier := luavalue.CheckOptions(L, tiers.RawGetInt(i), fmt.Sprintf("%s: pricing.tiers[%d]", label, i), "above", "input", "output", "cached_input", "cache_write")
			pricing.Tiers = append(pricing.Tiers, PriceTier{
				Above:       int64(tier.Integer("above", 0, 1, 1<<40)),
				Input:       optionalPrice(tier, "input"),
				Output:      optionalPrice(tier, "output"),
				CachedInput: optionalPrice(tier, "cached_input"),
				CacheWrite:  optionalPrice(tier, "cache_write"),
			})
		}
		slices.SortFunc(pricing.Tiers, func(a, b PriceTier) int { return int(a.Above - b.Above) })
	}
	return pricing
}

func readRank(L *lua.LState, value lua.LValue, label string) *RankAnchor {
	options := luavalue.CheckOptions(L, value, label+": rank", "like", "before", "after")
	anchor := &RankAnchor{Like: options.String("like", ""), Before: options.String("before", ""), After: options.String("after", "")}
	set := 0
	for _, name := range []string{anchor.Like, anchor.Before, anchor.After} {
		if name != "" {
			set++
		}
	}
	if set != 1 {
		L.RaiseError("%s: rank must have exactly one of like, before, after", label)
	}
	return anchor
}

// readCard validates one card table. partial allows a missing name, for
// model_overrides.
func readCard(L *lua.LState, value lua.LValue, label string, partial bool) *Card {
	options := luavalue.CheckOptions(L, value, label, cardFields...)
	card := &Card{
		Name:             options.String("name", ""),
		DisplayName:      options.String("display_name", ""),
		Description:      options.String("description", ""),
		ContextWindow:    wholeNumber(options, "context_window"),
		MaxOutputTokens:  wholeNumber(options, "max_output_tokens"),
		MaxMessages:      wholeNumber(options, "max_messages"),
		Parameters:       options.StringList("parameters"),
		MeterGroup:       options.String("meter_group", ""),
		Serves:           enumList(options, "serves", Families),
		InputModalities:  enumList(options, "input_modalities", Modalities),
		OutputModalities: enumList(options, "output_modalities", Modalities),
	}
	if partial && options.Has("name") {
		options.Fail("name", "cannot be overridden")
	}
	if !partial && card.Name == "" {
		options.Fail("name", "is required")
	}
	if options.Has("stream") {
		stream := options.Bool("stream", true)
		card.Stream = &stream
	}
	if limits := options.Get("limits"); limits != lua.LNil {
		limitOptions := luavalue.CheckOptions(L, limits, label+": limits", "rpm", "tpm", "rpd")
		card.Limits = &CardLimits{RPM: wholeNumber(limitOptions, "rpm"), TPM: wholeNumber(limitOptions, "tpm"), RPD: wholeNumber(limitOptions, "rpd")}
	}
	if reasoning := options.Get("reasoning"); reasoning != lua.LNil {
		reasoningOptions := luavalue.CheckOptions(L, reasoning, label+": reasoning", "efforts", "default_effort", "enabled_by_default", "mandatory", "budget_tokens")
		card.Reasoning = &CardReasoning{
			Efforts:          reasoningOptions.StringList("efforts"),
			DefaultEffort:    reasoningOptions.String("default_effort", ""),
			EnabledByDefault: reasoningOptions.Bool("enabled_by_default", false),
			Mandatory:        reasoningOptions.Bool("mandatory", false),
			BudgetTokens:     reasoningOptions.Bool("budget_tokens", false),
		}
	}
	if rank := options.Get("rank"); rank != lua.LNil {
		card.Rank = readRank(L, rank, label)
	}
	if pricing := options.Get("pricing"); pricing != lua.LNil {
		card.Pricing = readPricing(L, pricing, label)
	}
	return card
}

// mergeCard lays the non-empty fields of override over base.
func mergeCard(base, override *Card) *Card {
	merged := *base
	if override.DisplayName != "" {
		merged.DisplayName = override.DisplayName
	}
	if override.Description != "" {
		merged.Description = override.Description
	}
	if len(override.Serves) > 0 {
		merged.Serves = override.Serves
	}
	if override.ContextWindow > 0 {
		merged.ContextWindow = override.ContextWindow
	}
	if override.MaxOutputTokens > 0 {
		merged.MaxOutputTokens = override.MaxOutputTokens
	}
	if override.Limits != nil {
		merged.Limits = override.Limits
	}
	if len(override.InputModalities) > 0 {
		merged.InputModalities = override.InputModalities
	}
	if len(override.OutputModalities) > 0 {
		merged.OutputModalities = override.OutputModalities
	}
	if len(override.Parameters) > 0 {
		merged.Parameters = override.Parameters
	}
	if override.Reasoning != nil {
		merged.Reasoning = override.Reasoning
	}
	if override.Stream != nil {
		merged.Stream = override.Stream
	}
	if override.MaxMessages > 0 {
		merged.MaxMessages = override.MaxMessages
	}
	if override.Rank != nil {
		merged.Rank = override.Rank
	}
	if override.Pricing != nil {
		merged.Pricing = override.Pricing
	}
	if override.MeterGroup != "" {
		merged.MeterGroup = override.MeterGroup
	}
	return &merged
}

// familyEndpoints maps a family to the router endpoint identifiers.
var familyEndpoints = map[string][]string{
	"chat":           {models.EndpointChatCompletions},
	"embeddings":     {models.EndpointEmbeddings},
	"images":         {models.EndpointImagesGenerations},
	"speech":         {models.EndpointAudioSpeech},
	"transcriptions": {models.EndpointAudioTranscription},
	"translations":   {models.EndpointAudioTranslation},
	"moderations":    {models.EndpointModerations},
	"videos":         {models.EndpointVideos},
}

// derivedCapabilities turns parameters and reasoning into dashboard chips.
func derivedCapabilities(card *Card) []string {
	var chips []string
	for _, parameter := range card.Parameters {
		switch parameter {
		case "tools":
			chips = append(chips, "tools")
		case "response_format":
			chips = append(chips, "json_mode")
		case "structured_outputs":
			chips = append(chips, "structured_outputs")
		}
	}
	if card.Reasoning != nil {
		chips = append(chips, "reasoning")
	}
	return chips
}

// ModelInfo converts a card into the router's model shape.
func (card *Card) ModelInfo() models.ModelInfo {
	info := models.ModelInfo{
		Name:                card.Name,
		DisplayName:         card.DisplayName,
		Description:         card.Description,
		ContextWindow:       card.ContextWindow,
		MaxTokens:           card.MaxOutputTokens,
		InputModalities:     card.InputModalities,
		OutputModalities:    card.OutputModalities,
		SupportedParameters: card.Parameters,
		Streaming:           card.Stream,
		MaxMessages:         card.MaxMessages,
		Capabilities:        derivedCapabilities(card),
		MeterGroup:          card.MeterGroup,
	}
	if info.DisplayName == "" {
		info.DisplayName = card.Name
	}
	if card.Limits != nil {
		info.RPM, info.TPM, info.RPD = card.Limits.RPM, card.Limits.TPM, card.Limits.RPD
	}
	serves := card.Serves
	if len(serves) == 0 {
		serves = []string{"chat"}
	}
	for _, family := range serves {
		info.Endpoints = append(info.Endpoints, familyEndpoints[family]...)
	}
	if card.Reasoning != nil {
		info.Reasoning = &models.ModelReasoning{
			SupportedEfforts:  card.Reasoning.Efforts,
			DefaultEffort:     card.Reasoning.DefaultEffort,
			DefaultEnabled:    card.Reasoning.EnabledByDefault,
			Mandatory:         card.Reasoning.Mandatory,
			SupportsMaxTokens: card.Reasoning.BudgetTokens,
		}
	}
	if card.Rank != nil {
		info.Rank = &models.RankAnchor{Like: card.Rank.Like, Before: card.Rank.Before, After: card.Rank.After}
	}
	if card.Pricing != nil {
		info.Pricing = card.Pricing.model()
	}
	return info
}

func (pricing *Pricing) model() *models.ModelPricing {
	result := &models.ModelPricing{
		Currency:    pricing.Currency,
		Input:       pricing.Input,
		Output:      pricing.Output,
		CachedInput: pricing.CachedInput,
		CacheWrite:  pricing.CacheWrite,
		AudioInput:  pricing.AudioInput,
		AudioOutput: pricing.AudioOutput,
		Request:     pricing.Request,
		ImageOutput: pricing.ImageOutput,
		Second:      pricing.Second,
	}
	for _, tier := range pricing.Tiers {
		result.Tiers = append(result.Tiers, models.PriceTier{
			Above: tier.Above, Input: tier.Input, Output: tier.Output,
			CachedInput: tier.CachedInput, CacheWrite: tier.CacheWrite,
		})
	}
	return result
}
