package meters

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/exchangerates"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func number(value float64) *float64 { return &value }

func newTestService(t *testing.T, now *time.Time) *Service {
	t.Helper()
	definitions := func(ctx context.Context, providerID string) ([]luaplugin.MeterDescriptor, error) {
		return []luaplugin.MeterDescriptor{
			{Key: "daily", Title: luaplugin.Text{Plain: "Daily requests"}, Unit: "requests", Scope: "credential_model", Window: "1d", Exhaust: "skip"},
			{Key: "credits", Scope: "credential", Window: "month", Exhaust: "skip"},
			{Key: "shown", Scope: "credential", Window: "month", Exhaust: "report"},
			{Key: "extra", Scope: "credential", Window: "month", Exhaust: "skip", Overage: &luaplugin.Overage{Amount: 0.01, Currency: "USD"}},
		}, nil
	}
	database := testutil.SetupTestSQLite(t)
	service := New(database, definitions, exchangerates.New(database), nil)
	service.now = func() time.Time { return *now }
	return service
}

func TestEmptyReadingSkipsTheScopeUntilReset(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	service := newTestService(t, &now)
	resets := now.Add(30 * time.Minute)
	scope := luaplugin.MeterScope{ProviderID: "groq", Meter: "daily", CredentialID: "key-a", Model: "llama"}
	if err := service.Observe(ctx, scope, luaplugin.MeterObservation{Limit: number(100), Remaining: number(0), ResetsAt: &resets}); err != nil {
		t.Fatalf("observe: %v", err)
	}
	closure := service.Closed("groq", "key-a", "llama", "")
	if closure == nil || closure.Meter != "daily" || closure.Reason != "Daily requests" || !closure.Until.Equal(resets) {
		t.Fatalf("closure = %+v", closure)
	}
	if service.Closed("groq", "key-a", "other-model", "") != nil || service.Closed("groq", "key-b", "llama", "") != nil || service.Closed("groq", "key-a", "", "") != nil {
		t.Fatal("a credential_model meter must cover only its credential and model")
	}
	state, err := service.Meter(ctx, scope)
	if err != nil || state == nil || *state.Used != 100 || *state.Fraction != 0 || !state.Exhausted || !state.ClosedUntil.Equal(resets) {
		t.Fatalf("state = %+v, %v", state, err)
	}

	now = resets.Add(time.Second)
	if service.Closed("groq", "key-a", "llama", "") != nil {
		t.Fatal("the scope must serve again after its reset")
	}
	state, err = service.Meter(ctx, scope)
	if err != nil || *state.Used != 0 || *state.Remaining != 100 || *state.Fraction != 1 || state.Exhausted || state.ClosedUntil != nil {
		t.Fatalf("projected state = %+v, %v", state, err)
	}
}

func TestNewReadingClearsExhaustionAndIndexReloads(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	service := newTestService(t, &now)
	scope := luaplugin.MeterScope{ProviderID: "kiro", Meter: "credits", CredentialID: "key-a"}
	if err := service.Observe(ctx, scope, luaplugin.MeterObservation{Exhausted: true}); err != nil {
		t.Fatalf("observe: %v", err)
	}
	closure := service.Closed("kiro", "key-a", "any", "")
	if closure == nil || !closure.Until.Equal(now.Add(firstPause)) {
		t.Fatalf("a refusal without a reset must start with the first pause: %+v", closure)
	}

	if err := service.Flush(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}
	reloaded := New(service.database, service.definitions, service.rates, nil)
	reloaded.now = service.now
	if err := reloaded.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	if reloaded.Closed("kiro", "key-a", "any", "") == nil {
		t.Fatal("the index must rebuild from the table")
	}

	if err := service.Observe(ctx, scope, luaplugin.MeterObservation{Used: number(10), Limit: number(50)}); err != nil {
		t.Fatalf("observe refill: %v", err)
	}
	if service.Closed("kiro", "key-a", "any", "") != nil {
		t.Fatal("a reading with credits left must clear the exhaustion")
	}
	state, _ := service.Meter(ctx, scope)
	if *state.Remaining != 40 || *state.Fraction != 0.8 {
		t.Fatalf("derived values = %+v", state)
	}
}

func TestReportAndOverageMetersNeverSkip(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	service := newTestService(t, &now)
	for _, meter := range []string{"shown", "extra"} {
		scope := luaplugin.MeterScope{ProviderID: "bridge", Meter: meter, CredentialID: "key-a"}
		if err := service.Observe(ctx, scope, luaplugin.MeterObservation{Fraction: number(0)}); err != nil {
			t.Fatalf("observe %s: %v", meter, err)
		}
	}
	if closure := service.Closed("bridge", "key-a", "", ""); closure != nil {
		t.Fatalf("report and overage meters must keep serving: %+v", closure)
	}
}

func TestUnknownMeterAndCurrencies(t *testing.T) {
	now := time.Now()
	service := newTestService(t, &now)
	err := service.Observe(context.Background(), luaplugin.MeterScope{ProviderID: "groq", Meter: "missing"}, luaplugin.MeterObservation{Exhausted: true})
	if !errors.Is(err, ErrMeterUnknown) {
		t.Fatalf("unknown meter: %v", err)
	}
	if converted, err := service.Convert(2.5, "usd", "USD"); err != nil || converted != 2.5 {
		t.Fatalf("same currency: %v %v", converted, err)
	}
	if _, err := service.Convert(1, "EUR", "USD"); !errors.Is(err, exchangerates.ErrNoRate) {
		t.Fatalf("other currency: %v", err)
	}
}
