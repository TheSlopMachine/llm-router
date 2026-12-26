package accounting

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
)

// fakes stands in for every service accounting talks to.
type fakes struct {
	events   []models.MetricEvent
	budgeted []models.MetricEvent
	consumed []meters.Request
	overages []meters.Overage
	card     *models.ModelPricing
	catalog  *models.ModelPricing
}

func (fake *fakes) RecordRequest(event models.MetricEvent) { fake.events = append(fake.events, event) }
func (fake *fakes) Add(event models.MetricEvent)           { fake.budgeted = append(fake.budgeted, event) }

func (fake *fakes) PeekCard(_ context.Context, _, modelName string) (models.ModelInfo, bool) {
	return models.ModelInfo{Name: modelName, Pricing: fake.card}, fake.card != nil
}

func (fake *fakes) Rate(from, to string, _ time.Time) (float64, error) {
	if from == "CNY" && to == "USD" {
		return 0.14, nil
	}
	return 0, errors.New("no rate")
}

func (fake *fakes) Consume(_ context.Context, request meters.Request) ([]meters.Overage, error) {
	fake.consumed = append(fake.consumed, request)
	return fake.overages, nil
}

func (fake *fakes) service() *Service {
	return New(Dependencies{
		Metrics: fake, Cards: fake, Rates: fake, Meters: fake, Budgets: fake,
		Catalog: func(string) *models.ModelPricing { return fake.catalog },
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func price64(amount float64) *float64 { return &amount }

func event() models.MetricEvent {
	return models.MetricEvent{Timestamp: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC), ProviderID: "groq", ProviderType: "groq", Model: "groq/llama", TokenID: "token"}
}

var perMillion = &models.ModelPricing{Input: price64(2), Output: price64(10)}

func usageOf(input, output int) *models.ChatCompletionUsage {
	return &models.ChatCompletionUsage{PromptTokens: input, CompletionTokens: output, TotalTokens: input + output}
}

func TestBillingKindDecidesTheCharge(t *testing.T) {
	overage := []meters.Overage{{Meter: "credits", Units: 2, Amount: 0.5, Currency: "USD"}}
	for name, test := range map[string]struct {
		billing                string
		overages               []meters.Overage
		charge, overage, drawn int64
	}{
		"metered":                   {luaplugin.BillingMetered, nil, 700, 0, 0},
		"unstated":                  {"", nil, 700, 0, 0},
		"prepaid":                   {luaplugin.BillingPrepaid, nil, 700, 0, 700},
		"free":                      {luaplugin.BillingFree, nil, 0, 0, 0},
		"subscription":              {luaplugin.BillingSubscription, nil, 0, 0, 0},
		"subscription with overage": {luaplugin.BillingSubscription, overage, 500_000, 500_000, 0},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakes{card: perMillion, overages: test.overages}
			ctx := WithReport(context.Background())
			ReportFrom(ctx).Use("groq", "groq/llama", luaplugin.RequestRecord{Billing: test.billing, CredentialID: "key"})
			ReportFrom(ctx).ServedBy(Server{ProviderID: "groq", Model: "groq/llama"})
			fake.service().Record(ctx, event(), usageOf(100, 50))
			amounts := fake.events[0].Amounts
			if !amounts.Priced || amounts.Reported || amounts.ValueMicroUSD != 700 || amounts.ChargeMicroUSD != test.charge || amounts.OverageMicroUSD != test.overage {
				t.Fatalf("amounts = %+v", amounts)
			}
			request := fake.consumed[0]
			if request.CredentialID != "key" || request.Model != "llama" || request.InputTokens != 100 || math.Abs(request.DrawUSD-float64(test.drawn)/1e6) > 1e-12 {
				t.Fatalf("consumed = %+v", request)
			}
			if len(fake.budgeted) != 1 || fake.budgeted[0].Amounts != amounts {
				t.Fatalf("budgets got %+v", fake.budgeted)
			}
		})
	}
}

func TestReportedCostWinsAndConverts(t *testing.T) {
	fake := &fakes{card: perMillion}
	record := func(cost luaplugin.ReportedCost) models.RequestAmounts {
		ctx := WithReport(context.Background())
		ReportFrom(ctx).Use("groq", "groq/llama", luaplugin.RequestRecord{ReplyRecord: luaplugin.ReplyRecord{Cost: &cost}})
		ReportFrom(ctx).ServedBy(Server{ProviderID: "groq", Model: "groq/llama"})
		fake.service().Record(ctx, event(), usageOf(100, 50))
		return fake.events[len(fake.events)-1].Amounts
	}
	if amounts := record(luaplugin.ReportedCost{Amount: 0.5, Currency: "CNY"}); !amounts.Reported || amounts.ValueMicroUSD != 70_000 {
		t.Fatalf("CNY cost = %+v", amounts)
	}
	if amounts := record(luaplugin.ReportedCost{Amount: 0.5, Currency: "XXX"}); amounts.Priced || amounts.ChargeMicroUSD != 0 {
		t.Fatalf("a cost without a rate must stay unpriced: %+v", amounts)
	}
}

func TestPeerAnswersCostNothing(t *testing.T) {
	fake := &fakes{catalog: perMillion}
	ctx := WithReport(context.Background())
	// The own key was tried first, then a peer answered.
	ReportFrom(ctx).Use("groq", "groq/llama", luaplugin.RequestRecord{CredentialID: "key"})
	ReportFrom(ctx).ServedBy(Server{ProviderID: "groq", Model: "groq/llama", Peer: true})
	fake.service().Record(ctx, event(), usageOf(100, 50))
	if amounts := fake.events[0].Amounts; amounts.ValueMicroUSD != 700 || amounts.ChargeMicroUSD != 0 || len(fake.consumed) != 0 {
		t.Fatalf("amounts = %+v, consumed %+v", amounts, fake.consumed)
	}
}

func TestVirtualRequestCountsForItsMember(t *testing.T) {
	fake := &fakes{card: perMillion}
	ctx := WithReport(context.Background())
	detailed := usageOf(100, 50)
	detailed.PromptTokensDetails = &models.PromptTokensDetails{CachedTokens: 40}
	ReportFrom(ctx).Use("openai", "openai/embed", luaplugin.RequestRecord{ReplyRecord: luaplugin.ReplyRecord{Usage: detailed}})
	ReportFrom(ctx).ServedBy(Server{ProviderID: "openai", Model: "openai/embed"})
	virtual := event()
	virtual.ProviderID, virtual.ProviderType, virtual.Model = "virtual", "virtual", "virtual/embed"
	fake.service().Record(ctx, virtual, nil)
	got := fake.events[0]
	if got.ProviderID != "openai" || got.ProviderType != "openai" || got.Model != "openai/embed" || got.TokensCachedInput != 40 || got.TokensInput != 100 {
		t.Fatalf("event = %+v", got)
	}
}

func TestFailedAndStoredRequestsHaveNoAmounts(t *testing.T) {
	fake := &fakes{card: perMillion}
	failed := event()
	failed.ErrorType = "server_error"
	fake.service().Record(context.Background(), failed, usageOf(100, 50))
	stored := event()
	stored.Model, stored.ProviderID = "", ""
	fake.service().Record(context.Background(), stored, nil)
	for _, got := range fake.events {
		if got.Amounts != (models.RequestAmounts{}) {
			t.Fatalf("event = %+v", got)
		}
	}
	if len(fake.consumed) != 0 {
		t.Fatalf("consumed = %+v", fake.consumed)
	}
}

func TestFinishedVideoAddsItsAmountsToTheSubmit(t *testing.T) {
	fake := &fakes{card: &models.ModelPricing{Second: price64(0.05)}}
	submitted := WithReport(context.Background())
	job := Server{ProviderID: "groq", Model: "groq/video"}
	ReportFrom(submitted).ServedBy(job)
	fake.service().Record(submitted, event(), nil)
	if fake.events[0].Amounts.Priced {
		t.Fatalf("a submit has no cost yet: %+v", fake.events[0])
	}
	polled := WithReport(context.Background())
	ReportFrom(polled).Use(job.ProviderID, job.Model, luaplugin.RequestRecord{CredentialID: "key"})
	ReportFrom(polled).CompleteVideo(VideoCompletion{Server: job, Seconds: 8})
	poll := event()
	poll.Model, poll.ProviderID, poll.ProviderType = "", "", ""
	fake.service().Record(polled, poll, nil)
	if len(fake.events) != 3 {
		t.Fatalf("events = %+v", fake.events)
	}
	finished := fake.events[2]
	if !finished.Continuation || finished.Model != "groq/video" || finished.Amounts.ChargeMicroUSD != 400_000 || finished.TokenID != "token" {
		t.Fatalf("finished = %+v", finished)
	}
	if last := fake.consumed[len(fake.consumed)-1]; !last.Continuation || last.CredentialID != "key" {
		t.Fatalf("consumed = %+v", last)
	}
}

func TestEstimate(t *testing.T) {
	detailed := usageOf(1000, 100)
	detailed.PromptTokensDetails = &models.PromptTokensDetails{CachedTokens: 600, CacheWriteTokens: 200}
	tiered := &models.ModelPricing{Input: price64(1), Output: price64(4), CachedInput: price64(0.1), CacheWrite: price64(1.25),
		Tiers: []models.PriceTier{{Above: 500, Input: price64(2), Output: price64(8)}, {Above: 5000, Input: price64(100)}}}
	for name, test := range map[string]struct {
		pricing *models.ModelPricing
		used    quantity
		micro   float64
		priced  bool
	}{
		"plain":                  {perMillion, quantity{usage: usageOf(100, 50), requests: 1}, 700, true},
		"cache and tier":         {tiered, quantity{usage: detailed, requests: 1}, 200*2 + 600*0.1 + 200*1.25 + 100*8, true},
		"cache without a price":  {perMillion, quantity{usage: detailed, requests: 1}, 1000*2 + 100*10, true},
		"no output price":        {&models.ModelPricing{Input: price64(2)}, quantity{usage: usageOf(100, 50), requests: 1}, 0, false},
		"input only, embeddings": {&models.ModelPricing{Input: price64(2)}, quantity{usage: usageOf(100, 0), requests: 1}, 200, true},
		"per request":            {&models.ModelPricing{Request: price64(0.01)}, quantity{requests: 1}, 10_000, true},
		"images":                 {&models.ModelPricing{ImageOutput: price64(0.04)}, quantity{requests: 1, images: 2}, 80_000, true},
		"no usage":               {perMillion, quantity{requests: 1}, 0, false},
		"free":                   {&models.ModelPricing{Input: price64(0), Output: price64(0)}, quantity{requests: 1}, 0, true},
	} {
		micro, priced := estimate(test.pricing, test.used)
		if priced != test.priced || math.Abs(micro-test.micro) > 1e-6 {
			t.Errorf("%s = %v, %v; want %v, %v", name, micro, priced, test.micro, test.priced)
		}
	}
}

func TestFailedUpstreamRequestConsumesRequestMeterOnly(t *testing.T) {
	fake := &fakes{card: perMillion}
	ctx := WithReport(context.Background())
	ReportFrom(ctx).Use("openrouter", "openrouter/model:free", luaplugin.RequestRecord{
		CredentialID: "key-a",
		Group:        "free",
	})
	failed := event()
	failed.ProviderID = "openrouter"
	failed.Model = "openrouter/model:free"
	failed.StatusCode = 500
	failed.ErrorType = "upstream_error"
	fake.service().Record(ctx, failed, nil)
	if len(fake.consumed) != 1 {
		t.Fatalf("expected 1 failed meter consume, got %d", len(fake.consumed))
	}
	got := fake.consumed[0]
	if !got.Failed || got.CredentialID != "key-a" || got.Group != "free" || got.DrawUSD != 0 || got.InputTokens != 0 || got.OutputTokens != 0 {
		t.Fatalf("unexpected failed consume request: %+v", got)
	}
}
