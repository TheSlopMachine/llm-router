// Package accounting turns every finished request into money: what it is
// worth at list price and what the operator pays. It draws the request from
// the meters, counts it against the budgets and hands it to the metrics.
package accounting

import (
	"cmp"
	"context"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
)

// Cost sources in the request log.
const (
	sourceReported  = "reported"
	sourceEstimated = "estimated"
	sourceNone      = "none"
)

const currencyUSD = "USD"

// Dependencies are the services accounting reads and feeds. Budgets and
// Meters may be nil.
type Dependencies struct {
	Metrics interface{ RecordRequest(models.MetricEvent) }
	// Cards returns the model card a provider states, with its prices.
	Cards interface {
		PeekCard(ctx context.Context, providerID, modelName string) (models.ModelInfo, bool)
	}
	// Catalog returns the public list price of a model name, or nil.
	Catalog func(modelName string) *models.ModelPricing
	Rates   interface {
		Rate(from, to string, day time.Time) (float64, error)
	}
	Meters interface {
		Consume(ctx context.Context, request meters.Request) ([]meters.Overage, error)
	}
	Budgets interface{ Add(models.MetricEvent) }
	Logger  *slog.Logger
}

// Service accounts for finished requests.
type Service struct{ Dependencies }

// New builds the service.
func New(dependencies Dependencies) *Service { return &Service{dependencies} }

// Record accounts for one finished client request and records it. ctx carries
// the report the router filled. usage is what the answer states; a provider
// of this router reports more detail, which wins.
func (s *Service) Record(ctx context.Context, event models.MetricEvent, usage *models.ChatCompletionUsage) {
	report := ReportFrom(ctx)
	server, video := report.read()
	if server.ProviderID != "" {
		event.ProviderID, event.Model = server.ProviderID, server.Model
		event.ProviderType, _, _ = server.Model.Parse()
	}
	served := report.usedAs(server)
	if served.Usage != nil {
		usage = served.Usage
	}
	if usage != nil {
		event.TokensInput, event.TokensOutput = int64(usage.PromptTokens), int64(usage.CompletionTokens)
		if details := usage.PromptTokensDetails; details != nil {
			event.TokensCachedInput, event.TokensCacheWrite = int64(details.CachedTokens), int64(details.CacheWriteTokens)
		}
		if details := usage.CompletionTokensDetails; details != nil {
			event.TokensReasoning = int64(details.ReasoningTokens)
		}
	}
	// A failed request costs nothing the router could know of, but still
	// counts against request meters when it reached an upstream credential or exit.
	// A request without a model reads a stored object.
	if event.Model != "" {
		if event.ErrorType == "" {
			event.Amounts = s.account(ctx, event, served, server.Peer, quantity{usage: usage, requests: 1, images: served.Images, seconds: served.Seconds})
		} else {
			lastServer, lastUsed := report.lastUsed()
			if !lastServer.Peer && (lastUsed.CredentialID != "" || lastUsed.Exit != "") {
				s.consumeFailed(ctx, event, lastServer, lastUsed)
			}
		}
	}
	s.finish(event)
	if video != nil {
		s.completeVideo(ctx, event, *video, report.usedAs(video.Server))
	}
}

func (s *Service) finish(event models.MetricEvent) {
	s.Metrics.RecordRequest(event)
	if s.Budgets != nil {
		s.Budgets.Add(event)
	}
}

// completeVideo adds the amounts of a finished video job to its model. The
// submit already counted as the request.
func (s *Service) completeVideo(ctx context.Context, poll models.MetricEvent, video VideoCompletion, served luaplugin.RequestRecord) {
	providerType, _, _ := video.Model.Parse()
	event := models.MetricEvent{
		Timestamp: poll.Timestamp, ProviderID: video.ProviderID, ProviderType: providerType,
		Model: video.Model, TokenID: poll.TokenID, StatusCode: poll.StatusCode, Continuation: true,
	}
	if video.CostUSD != nil {
		served.Cost = &luaplugin.ReportedCost{Amount: *video.CostUSD, Currency: currencyUSD}
	}
	event.Amounts = s.account(ctx, event, served, video.Peer, quantity{seconds: float64(video.Seconds)})
	s.finish(event)
}

// price is a value in its own currency and in USD.
type price struct {
	source string
	// currency, amount and rate are what the log keeps, so an amount can
	// be checked against the bill of the upstream.
	currency string
	amount   float64
	rate     float64
}

func (value price) microUSD() int64 {
	return int64(math.Round(value.amount * value.rate * 1e6))
}

// account computes the amounts of one served request.
func (s *Service) account(ctx context.Context, event models.MetricEvent, served luaplugin.RequestRecord, peer bool, used quantity) models.RequestAmounts {
	value := s.value(ctx, event, served, used)
	amounts := models.RequestAmounts{Priced: value.source != sourceNone, Reported: value.source == sourceReported}
	if amounts.Priced {
		amounts.ValueMicroUSD = value.microUSD()
	}
	billing := cmp.Or(served.Billing, luaplugin.BillingMetered)
	// A peer serves on its own keys: nothing here pays for it.
	if !peer {
		if billing != luaplugin.BillingFree && billing != luaplugin.BillingSubscription {
			amounts.ChargeMicroUSD = amounts.ValueMicroUSD
		}
		s.consume(ctx, event, served, billing, used, &amounts)
	}
	s.log(event, served, peer, billing, value, amounts)
	return amounts
}

// value returns the list price of a request: the cost the upstream reported,
// else the price list of the card or the public catalog.
func (s *Service) value(ctx context.Context, event models.MetricEvent, served luaplugin.RequestRecord, used quantity) price {
	if served.Cost != nil {
		return s.convert(sourceReported, served.Cost.Amount, served.Cost.Currency, event.Timestamp)
	}
	if used.usage != nil && used.usage.Cost != nil {
		return s.convert(sourceReported, *used.usage.Cost, currencyUSD, event.Timestamp)
	}
	name := event.Model.Name()
	pricing := (*models.ModelPricing)(nil)
	if card, ok := s.Cards.PeekCard(ctx, event.ProviderID, name); ok {
		pricing = card.Pricing
	}
	if pricing == nil {
		pricing = s.Catalog(name)
	}
	if pricing == nil {
		return price{source: sourceNone}
	}
	micro, ok := estimate(pricing, used)
	if !ok {
		return price{source: sourceNone}
	}
	return s.convert(sourceEstimated, micro/1e6, cmp.Or(pricing.Currency, currencyUSD), event.Timestamp)
}

// convert notes the rate of the request day. An amount in a currency
// without a rate stays unpriced instead of guessed.
func (s *Service) convert(source string, amount float64, currency string, at time.Time) price {
	currency = strings.ToUpper(currency)
	value := price{source: source, currency: currency, amount: amount, rate: 1}
	if currency == currencyUSD {
		return value
	}
	rate, err := s.Rates.Rate(currency, currencyUSD, at)
	if err != nil {
		s.Logger.Warn("Cost conversion fails", "subsystem", "accounting", "currency", currency, "amount", amount, "error", err)
		value.source, value.rate = sourceNone, 0
		return value
	}
	value.rate = rate
	return value
}

// consume lowers the meters and adds what went beyond a plan's limit.
func (s *Service) consume(ctx context.Context, event models.MetricEvent, served luaplugin.RequestRecord, billing string, used quantity, amounts *models.RequestAmounts) {
	if s.Meters == nil {
		return
	}
	request := meters.Request{
		ProviderID: event.ProviderID, CredentialID: served.CredentialID, Model: event.Model.Name(),
		Group: served.Group, Exit: served.Exit, Consumption: served.Consumption, Observed: served.Observed, At: event.Timestamp, Continuation: event.Continuation,
	}
	if used.usage != nil {
		request.InputTokens, request.OutputTokens = int64(used.usage.PromptTokens), int64(used.usage.CompletionTokens)
	}
	if billing == luaplugin.BillingPrepaid {
		request.DrawUSD = models.USDFromMicro(amounts.ChargeMicroUSD)
	}
	overages, err := s.Meters.Consume(ctx, request)
	if err != nil {
		s.Logger.Warn("Meter consumption fails", "subsystem", "accounting", "provider_id", event.ProviderID, "model", string(event.Model), "error", err)
		return
	}
	for _, overage := range overages {
		extra := s.convert(sourceEstimated, overage.Amount, overage.Currency, event.Timestamp)
		if extra.source == sourceNone {
			continue
		}
		amounts.Priced = true
		amounts.OverageMicroUSD += extra.microUSD()
	}
	amounts.ChargeMicroUSD += amounts.OverageMicroUSD
}

// consumeFailed records one request against request-unit meters when a failed
// call reached an upstream credential or exit.
func (s *Service) consumeFailed(ctx context.Context, event models.MetricEvent, server Server, served luaplugin.RequestRecord) {
	if s.Meters == nil {
		return
	}
	providerID, model := event.ProviderID, event.Model
	if server.ProviderID != "" {
		providerID, model = server.ProviderID, server.Model
	}
	request := meters.Request{
		ProviderID: providerID, CredentialID: served.CredentialID, Model: model.Name(),
		Group: served.Group, Exit: served.Exit, Observed: served.Observed, At: event.Timestamp,
		Continuation: event.Continuation, Failed: true,
	}
	if _, err := s.Meters.Consume(ctx, request); err != nil {
		s.Logger.Warn("Meter consumption fails", "subsystem", "accounting", "provider_id", providerID, "model", string(model), "error", err)
	}
}

func (s *Service) log(event models.MetricEvent, served luaplugin.RequestRecord, peer bool, billing string, value price, amounts models.RequestAmounts) {
	attributes := []any{
		"subsystem", "accounting", "provider_id", event.ProviderID, "model", string(event.Model), "token_id", event.TokenID,
		"cost_source", value.source, "value_usd", models.USDFromMicro(amounts.ValueMicroUSD), "charge_usd", models.USDFromMicro(amounts.ChargeMicroUSD),
	}
	if value.currency != "" {
		attributes = append(attributes, "currency", value.currency, "amount", value.amount, "exchange_rate", value.rate)
	}
	if peer {
		attributes = append(attributes, "source", "network")
	} else {
		attributes = append(attributes, "billing", billing)
	}
	if served.CredentialID != "" {
		attributes = append(attributes, "credential_id", served.CredentialID)
	}
	if amounts.OverageMicroUSD > 0 {
		attributes = append(attributes, "overage_usd", models.USDFromMicro(amounts.OverageMicroUSD))
	}
	if len(served.Consumption) > 0 {
		attributes = append(attributes, "consumption", served.Consumption)
	}
	s.Logger.Debug("Request accounting completes", attributes...)
}
