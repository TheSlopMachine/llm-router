package meters

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/services/exchangerates"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// consumeService declares one meter of each kind that requests can lower.
func consumeService(t *testing.T, now *time.Time, overage bool) *Service {
	t.Helper()
	credits := luaplugin.MeterDescriptor{Key: "credits", Unit: "credits", Scope: "credential", Window: "month", Exhaust: "skip"}
	if overage {
		credits.Overage = &luaplugin.Overage{Amount: 0.5, Currency: "USD"}
	}
	definitions := func(context.Context, string) ([]luaplugin.MeterDescriptor, error) {
		return []luaplugin.MeterDescriptor{
			{Key: "daily", Unit: "requests", Scope: "credential_model", Window: "1d", Exhaust: "skip"},
			{Key: "tokens", Unit: "tokens", Scope: "credential", Window: "1m", Exhaust: "skip", Hidden: true},
			{Key: "balance", Unit: "USD", Scope: "credential", Window: "none", Exhaust: "skip"},
			{Key: "session", Unit: "percent", Scope: "credential", Window: "5h", Exhaust: "skip"},
			credits,
		}, nil
	}
	database := testutil.SetupTestSQLite(t)
	service := New(database, definitions, exchangerates.New(database), nil)
	service.now = func() time.Time { return *now }
	service.SetCalendar(func(context.Context) (calendar.Calendar, error) {
		return calendar.Calendar{Location: time.UTC, WeekStart: time.Monday}, nil
	})
	return service
}

func observe(t *testing.T, service *Service, meter, model string, observation luaplugin.MeterObservation) luaplugin.MeterScope {
	t.Helper()
	scope := luaplugin.MeterScope{ProviderID: "groq", Meter: meter, CredentialID: "key-a", Model: model}
	if err := service.Observe(context.Background(), scope, observation); err != nil {
		t.Fatalf("observe %s: %v", meter, err)
	}
	return scope
}

func consume(t *testing.T, service *Service, request Request) []Overage {
	t.Helper()
	request.ProviderID, request.CredentialID, request.At = "groq", "key-a", service.now()
	if request.Model == "" {
		request.Model = "llama"
	}
	overages, err := service.Consume(context.Background(), request)
	if err != nil {
		t.Fatalf("consume: %v", err)
	}
	return overages
}

func remaining(t *testing.T, service *Service, scope luaplugin.MeterScope) float64 {
	t.Helper()
	state, err := service.Meter(context.Background(), scope)
	if err != nil || state == nil || state.Remaining == nil {
		t.Fatalf("state = %+v, %v", state, err)
	}
	return *state.Remaining
}

func TestRequestsLowerTheMetersTheirUnitCounts(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	resets := now.Add(time.Hour)
	daily := observe(t, service, "daily", "llama", luaplugin.MeterObservation{Limit: number(2), Remaining: number(2), ResetsAt: &resets})
	tokens := observe(t, service, "tokens", "", luaplugin.MeterObservation{Limit: number(1000), Remaining: number(1000)})

	consume(t, service, Request{InputTokens: 100, OutputTokens: 50})
	if remaining(t, service, daily) != 1 || remaining(t, service, tokens) != 850 {
		t.Fatalf("remaining = %v requests, %v tokens", remaining(t, service, daily), remaining(t, service, tokens))
	}
	// The reading of this request already includes it.
	observe(t, service, "tokens", "", luaplugin.MeterObservation{Limit: number(1000), Remaining: number(700)})
	consume(t, service, Request{InputTokens: 150, Observed: []luaplugin.MeterScope{tokens}})
	if remaining(t, service, tokens) != 700 {
		t.Fatalf("an observed scope was lowered twice: %v", remaining(t, service, tokens))
	}
	closure := service.Closed("groq", "key-a", "llama", "")
	if closure == nil || !closure.Until.Equal(resets) {
		t.Fatalf("two of two requests must exhaust the meter until its reset: %+v", closure)
	}
	now = resets.Add(time.Minute)
	if service.Closed("groq", "key-a", "llama", "") != nil || remaining(t, service, daily) != 2 {
		t.Fatal("the meter must refill at its reset")
	}
	consume(t, service, Request{})
	state, _ := service.Meter(context.Background(), daily)
	if *state.Remaining != 1 || state.ResetsAt == nil || !state.ResetsAt.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("a rolling window starts with its first request: %+v", state)
	}
}

func TestPrepaidDrawsFromTheBalance(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	balance := observe(t, service, "balance", "", luaplugin.MeterObservation{Remaining: number(1)})
	consume(t, service, Request{DrawUSD: 0.4})
	consume(t, service, Request{})
	if got := remaining(t, service, balance); math.Abs(got-0.6) > tolerance {
		t.Fatalf("balance = %v, want 0.6", got)
	}
	consume(t, service, Request{DrawUSD: 0.7})
	if remaining(t, service, balance) != 0 || service.Closed("groq", "key-a", "llama", "") == nil {
		t.Fatal("an empty balance must exhaust the credential")
	}
}

func TestOverageChargesOnlyTheUnitsBeyondTheLimit(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for _, allowed := range []bool{true, false} {
		service := consumeService(t, &now, allowed)
		observe(t, service, "credits", "", luaplugin.MeterObservation{Limit: number(10), Used: number(9)})
		first := consume(t, service, Request{Consumption: []luaplugin.MeterConsumption{{Meter: "credits", Amount: 3}}})
		second := consume(t, service, Request{Consumption: []luaplugin.MeterConsumption{{Meter: "credits", Amount: 4}}})
		exhausted := service.Closed("groq", "key-a", "llama", "") != nil
		if !allowed {
			if len(first)+len(second) != 0 || !exhausted {
				t.Fatalf("without overage: %+v %+v exhausted=%v", first, second, exhausted)
			}
			continue
		}
		if len(first) != 1 || first[0].Units != 2 || first[0].Amount != 1 || len(second) != 1 || second[0].Units != 4 || exhausted {
			t.Fatalf("with overage: %+v %+v exhausted=%v", first, second, exhausted)
		}
	}
}

func TestReevaluateFollowsTheOverageSwitch(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, true)
	resets := now.Add(48 * time.Hour)
	observe(t, service, "credits", "", luaplugin.MeterObservation{Limit: number(10), Used: number(10), ResetsAt: &resets})
	if service.Closed("groq", "key-a", "llama", "") != nil {
		t.Fatal("overage must keep the credential serving")
	}
	withOverage := service.definitions
	service.definitions = consumeService(t, &now, false).definitions
	if err := service.Reevaluate(ctx, "groq"); err != nil {
		t.Fatal(err)
	}
	if service.Closed("groq", "key-a", "llama", "") == nil {
		t.Fatal("without overage the used up meter must exhaust")
	}
	service.definitions = withOverage
	if err := service.Reevaluate(ctx, "groq"); err != nil {
		t.Fatal(err)
	}
	if service.Closed("groq", "key-a", "llama", "") != nil {
		t.Fatal("with overage the credential must serve again")
	}
}

func TestReevaluateOpensKeysOfRemovedMeters(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	resets := now.Add(48 * time.Hour)
	observe(t, service, "credits", "", luaplugin.MeterObservation{Limit: number(10), Used: number(10), ResetsAt: &resets})

	service.definitions = func(context.Context, string) ([]luaplugin.MeterDescriptor, error) { return nil, nil }
	if err := service.Reevaluate(ctx, "groq"); err != nil {
		t.Fatal(err)
	}
	if service.Closed("groq", "key-a", "llama", "") == nil {
		t.Fatal("a disabled plugin must keep its spent limits")
	}

	service.definitions = func(context.Context, string) ([]luaplugin.MeterDescriptor, error) {
		return []luaplugin.MeterDescriptor{{Key: "weekly", Unit: "percent", Scope: "credential"}}, nil
	}
	if err := service.Reevaluate(ctx, "groq"); err != nil {
		t.Fatal(err)
	}
	if service.Closed("groq", "key-a", "llama", "") != nil {
		t.Fatal("a removed meter must not keep the key closed")
	}
}

// history returns the pooled points of a meter for one period.
func history(t *testing.T, service *Service, meter string, period calendar.Period) []Point {
	t.Helper()
	zone, _ := service.calendar(context.Background())
	span, err := zone.Span(period, 0, service.now())
	if err != nil {
		t.Fatal(err)
	}
	points, err := service.History(context.Background(), HistoryQuery{ProviderID: "groq", Meter: meter, Span: span})
	if err != nil {
		t.Fatal(err)
	}
	return points
}

func TestPooledHistoryCountsSpentScopes(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 30, 0, time.UTC)
	service := consumeService(t, &now, false)
	resets := now.Add(time.Hour)
	pooled := func(meter string, left, spent luaplugin.MeterObservation) *float64 {
		t.Helper()
		for credential, observation := range map[string]luaplugin.MeterObservation{"key-a": left, "key-b": spent} {
			scope := luaplugin.MeterScope{ProviderID: "groq", Meter: meter, CredentialID: credential}
			if err := service.Observe(context.Background(), scope, observation); err != nil {
				t.Fatal(err)
			}
		}
		return history(t, service, meter, calendar.Hour)[0].Fraction
	}
	for name, fraction := range map[string]*float64{
		"percent":              pooled("session", luaplugin.MeterObservation{Fraction: number(1)}, luaplugin.MeterObservation{Exhausted: true, ResetsAt: &resets}),
		"percent, no reset":    pooled("session", luaplugin.MeterObservation{Fraction: number(1)}, luaplugin.MeterObservation{Exhausted: true}),
		"amounts beside a gap": pooled("credits", luaplugin.MeterObservation{Used: number(0), Limit: number(50)}, luaplugin.MeterObservation{Exhausted: true}),
	} {
		if fraction == nil || *fraction != 0.5 {
			t.Errorf("%s: a full and a spent key must leave half, got %v", name, fraction)
		}
	}
	if fraction := pooled("balance", luaplugin.MeterObservation{Remaining: number(5)}, luaplugin.MeterObservation{Exhausted: true}); fraction != nil {
		t.Errorf("a balance without a limit has no share, got %v", *fraction)
	}
}

func TestHistoryDropsAnEndedPause(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 30, 0, time.UTC)
	service := consumeService(t, &now, false)
	observe(t, service, "credits", "", luaplugin.MeterObservation{Exhausted: true})
	if points := history(t, service, "credits", calendar.Hour); !points[0].Exhausted {
		t.Fatal("a refused key is spent")
	}
	now = now.Add(5 * time.Minute)
	if points := history(t, service, "credits", calendar.Hour); points[5].Exhausted || points[5].Fraction != nil {
		t.Fatalf("after its pause the key must not stay spent: %+v", points[5])
	}
}

func TestDropsSplitByTokensAndUseElsewhereStaysUnnamed(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 30, 0, time.UTC)
	service := consumeService(t, &now, false)
	observe(t, service, "session", "", luaplugin.MeterObservation{Fraction: number(0.9)})
	consume(t, service, Request{Model: "large", InputTokens: 300})
	consume(t, service, Request{Model: "small", InputTokens: 100})
	observe(t, service, "session", "", luaplugin.MeterObservation{Fraction: number(0.7)})

	points := history(t, service, "session", calendar.Hour)
	consumed := points[0].Consumed
	if len(consumed) != 2 || consumed[0].Model != "groq/large" || math.Abs(consumed[0].Amount-15) > 1e-6 || math.Abs(consumed[1].Amount-5) > 1e-6 || !consumed[0].Attributed {
		t.Fatalf("a 20 point drop split = %+v", consumed)
	}
	if points[0].Fraction == nil || math.Abs(*points[0].Fraction-0.7) > 1e-9 || points[1].Fraction != nil {
		t.Fatalf("points = %+v %+v", points[0], points[1])
	}

	// Nobody here used the next 10 points.
	now = now.Add(time.Minute)
	observe(t, service, "session", "", luaplugin.MeterObservation{Fraction: number(0.6)})
	if points = history(t, service, "session", calendar.Hour); len(points[1].Consumed) != 0 {
		t.Fatalf("a fresh drop must wait for its request: %+v", points[1].Consumed)
	}
	points = history(t, service, "session", calendar.Hour)
	if len(points[1].Consumed) != 1 || points[1].Consumed[0].Model != "" || math.Abs(points[1].Consumed[0].Amount-10) > 1e-6 {
		t.Fatalf("outside use = %+v", points[1].Consumed)
	}
}

func TestHistoryShowsRefillsInEveryTier(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 10, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	resets := now.Add(10 * time.Minute)
	observe(t, service, "daily", "llama", luaplugin.MeterObservation{Limit: number(10), Remaining: number(4), ResetsAt: &resets})
	consume(t, service, Request{})
	if err := service.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = resets.Add(5 * time.Minute)

	points := history(t, service, "daily", calendar.Hour)
	if *points[10].Remaining != 3 || len(points[10].Consumed) != 1 || points[10].Consumed[0].Amount != 1 {
		t.Fatalf("bin of the request = %+v", points[10])
	}
	refills := 0.0
	for _, point := range points {
		refills += point.Refill
	}
	if refills != 7 || *points[24].Remaining != 10 {
		t.Fatalf("refills = %v, last = %+v", refills, points[24])
	}
	for _, period := range []calendar.Period{calendar.Day, calendar.Month} {
		consumed := 0.0
		for _, point := range history(t, service, "daily", period) {
			for _, entry := range point.Consumed {
				consumed += entry.Amount
			}
		}
		if consumed != 1 {
			t.Fatalf("%s consumption = %v, want 1", period, consumed)
		}
	}
}

func TestDeletedCredentialLeavesOnlyItsHistory(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 10, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	observe(t, service, "balance", "", luaplugin.MeterObservation{Remaining: number(0)})
	if err := service.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.ForgetCredentials(ctx, []string{"key-a"}); err != nil {
		t.Fatal(err)
	}
	if service.Closed("groq", "key-a", "llama", "") != nil {
		t.Fatal("a deleted credential must leave the exhaustion index")
	}
	now = now.Add(5 * time.Minute)
	points := history(t, service, "balance", calendar.Hour)
	if points[10].Remaining == nil || points[11].Remaining != nil {
		t.Fatalf("history = %+v then %+v", points[10], points[11])
	}
}

func TestCleanupDropsStaleStatesAndOldHistory(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	service := consumeService(t, &now, false)
	scope := observe(t, service, "daily", "llama", luaplugin.MeterObservation{Limit: number(10), Remaining: number(4)})
	if err := service.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.AddDate(0, 3, 0)
	if err := service.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if state, _ := service.Meter(ctx, scope); state != nil {
		t.Fatalf("stale state = %+v", state)
	}
	reloaded := New(service.database, service.definitions, service.rates, nil)
	if err := reloaded.Load(ctx); err != nil || len(reloaded.states) != 0 {
		t.Fatalf("reloaded %d states, %v", len(reloaded.states), err)
	}
}

func TestGroupBoundMetersIsolateConsumptionAndExhaustion(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	definitions := func(context.Context, string) ([]luaplugin.MeterDescriptor, error) {
		return []luaplugin.MeterDescriptor{
			{Key: "balance", Unit: "USD", Scope: "group", Groups: []string{"paid"}, Window: "none", Exhaust: "skip"},
			{Key: "free_requests", Unit: "requests", Scope: "group", Groups: []string{"free"}, Window: "day", Exhaust: "skip"},
		}, nil
	}
	database := testutil.SetupTestSQLite(t)
	service := New(database, definitions, exchangerates.New(database), nil)
	service.now = func() time.Time { return now }

	paidScope := luaplugin.MeterScope{ProviderID: "openrouter", Meter: "balance", CredentialID: "key-a", Group: "paid"}
	freeScope := luaplugin.MeterScope{ProviderID: "openrouter", Meter: "free_requests", CredentialID: "key-a", Group: "free"}
	if err := service.Observe(ctx, paidScope, luaplugin.MeterObservation{Remaining: number(1)}); err != nil {
		t.Fatal(err)
	}
	if err := service.Observe(ctx, freeScope, luaplugin.MeterObservation{Limit: number(50), Remaining: number(50)}); err != nil {
		t.Fatal(err)
	}

	// Paid request draws from balance only; free_requests stays untouched.
	if _, err := service.Consume(ctx, Request{
		ProviderID: "openrouter", CredentialID: "key-a", Model: "gpt-4o", Group: "paid", DrawUSD: 1.5, At: now,
	}); err != nil {
		t.Fatal(err)
	}
	if service.Closed("openrouter", "key-a", "gpt-4o", "paid") == nil {
		t.Fatal("paid group must close when balance hits zero")
	}
	if service.Closed("openrouter", "key-a", "llama:free", "free") != nil {
		t.Fatal("free group must remain open when paid balance hits zero")
	}
	if got := remaining(t, service, freeScope); got != 50 {
		t.Fatalf("free_requests remaining = %v, want 50", got)
	}

	// Clearing the paid balance scope reopens paid models and deletes persisted state.
	if err := service.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.Forget(ctx, paidScope); err != nil {
		t.Fatal(err)
	}
	if service.Closed("openrouter", "key-a", "gpt-4o", "paid") != nil {
		t.Fatal("forgetting an exhausted meter must reopen its scope")
	}
	if state, _ := service.Meter(ctx, paidScope); state != nil {
		t.Fatalf("forgotten scope must return nil, got %+v", state)
	}
	if state, _ := service.Meter(ctx, freeScope); state == nil {
		t.Fatal("forgetting one scope must keep other scopes intact")
	}
}
