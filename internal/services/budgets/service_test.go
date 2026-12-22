package budgets

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/metrics"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// spending is one request of the fake usage source.
type spending struct {
	at     time.Time
	scope  metrics.Scope
	model  models.ModelId
	charge int64
}

// fakeUsage answers from a list of requests.
type fakeUsage struct {
	zone  calendar.Calendar
	spent []spending
}

func (usage *fakeUsage) Calendar(context.Context) (calendar.Calendar, error) { return usage.zone, nil }

func matches(scope metrics.Scope, request spending) bool {
	return (scope.ProviderID == "" || scope.ProviderID == request.scope.ProviderID) && (scope.TokenID == "" || scope.TokenID == request.scope.TokenID)
}

func (usage *fakeUsage) Sum(_ context.Context, scope metrics.Scope, from, to time.Time) (record.UsageCounters, error) {
	var total record.UsageCounters
	for _, request := range usage.spent {
		if matches(scope, request) && !request.at.Before(from) && request.at.Before(to) {
			total.Add(record.UsageCounters{Requests: 1, ChargeMicroUSD: request.charge, ValueMicroUSD: 2 * request.charge})
		}
	}
	return total, nil
}

func (usage *fakeUsage) Bins(ctx context.Context, scope metrics.Scope, span calendar.Span) ([]metrics.BinUsage, error) {
	bins := make([]metrics.BinUsage, len(span.Bins))
	for _, request := range usage.spent {
		if !matches(scope, request) || request.at.Before(span.From) || !request.at.Before(span.To) {
			continue
		}
		bin := &bins[span.BinIndex(request.at)]
		counters := record.UsageCounters{Requests: 1, ChargeMicroUSD: request.charge, ValueMicroUSD: 2 * request.charge}
		bin.Total.Add(counters)
		if bin.Models == nil {
			bin.Models = map[models.ModelId]record.UsageCounters{}
		}
		sum := bin.Models[request.model]
		sum.Add(counters)
		bin.Models[request.model] = sum
	}
	return bins, nil
}

const dollar = 1_000_000

func newTestService(t *testing.T, now *time.Time) (*Service, *fakeUsage, *bytes.Buffer) {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	seed(t, database)
	usage := &fakeUsage{zone: calendar.Calendar{Location: time.UTC, WeekStart: time.Monday}}
	log := &bytes.Buffer{}
	service := New(database, usage, slog.New(slog.NewTextHandler(log, nil)))
	service.now = func() time.Time { return *now }
	return service, usage, log
}

func seed(t *testing.T, database *db.Database) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := query.Create(ctx, database.Handle, &record.ProviderInstance{ID: "groq", Name: "groq", TypeKey: "custom", Settings: map[string]any{}, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("seed provider: %v", err)
	}
	if err := query.Create(ctx, database.Handle, &record.RouterToken{ID: "token", Name: "token", TokenHash: "hash", CreatedAt: now}); err != nil {
		t.Fatalf("seed token: %v", err)
	}
}

func charge(usage *fakeUsage, service *Service, at time.Time, amount int64) {
	scope := metrics.Scope{ProviderID: "groq", TokenID: "token"}
	usage.spent = append(usage.spent, spending{at: at, scope: scope, model: "groq/llama", charge: amount})
	service.Add(models.MetricEvent{Timestamp: at, ProviderID: "groq", TokenID: "token", Amounts: models.RequestAmounts{Priced: true, ChargeMicroUSD: amount, ValueMicroUSD: 2 * amount}})
}

func TestTokenBudgetBlocksUntilItsPeriodEnds(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC)
	service, usage, log := newTestService(t, &now)
	budget, err := service.Create(ctx, Input{Name: "Token", AmountUSD: 10, Period: "month", TokenID: "token", Enforce: true})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	charge(usage, service, now, 7*dollar)
	if service.Exceeded("token") != nil || strings.Contains(log.String(), "Budget runs low") {
		t.Fatal("30% left must neither block nor warn")
	}
	charge(usage, service, now, dollar)
	charge(usage, service, now, dollar/2)
	if count := strings.Count(log.String(), "Budget runs low"); count != 1 {
		t.Fatalf("passing 25%% must warn once, got %d", count)
	}
	charge(usage, service, now, 2*dollar)
	exceeded := service.Exceeded("token")
	end := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if exceeded == nil || exceeded.Name != "Token" || !exceeded.RetryAt.Equal(end) || service.Exceeded("other") != nil {
		t.Fatalf("exceeded = %+v", exceeded)
	}
	if err := service.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := service.Get(budget.ID)
	if err != nil || status.SpentUSD != 10.5 || status.RemainingUSD != -0.5 || !status.PeriodEnd.Equal(end) {
		t.Fatalf("status = %+v, %v", status, err)
	}

	now = end
	if service.Exceeded("token") != nil {
		t.Fatal("a new month must unblock the token before the next refresh")
	}
	if err := service.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if status, _ = service.Get(budget.ID); status.SpentUSD != 0 {
		t.Fatalf("new month = %+v", status)
	}
}

func TestPotIgnoresEarlierSpendAndNeverRefills(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service, usage, _ := newTestService(t, &now)
	charge(usage, service, now.Add(-time.Hour), 3*dollar)
	budget, err := service.Create(ctx, Input{Name: "Pot", AmountUSD: 5, Period: PeriodNone, Alerts: []int{}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if budget.SpentUSD != 0 || budget.PeriodEnd != nil || len(budget.Alerts) != 0 {
		t.Fatalf("fresh pot = %+v", budget)
	}
	now = now.AddDate(0, 0, 2)
	charge(usage, service, now, 2*dollar)
	span, _ := usage.zone.Span(calendar.Week, 0, now)
	spend, err := service.Spend(ctx, SpendQuery{BudgetID: budget.ID, Span: span})
	if err != nil {
		t.Fatalf("spend: %v", err)
	}
	first, last := spend.Bins[0], spend.Bins[span.BinIndex(now)]
	if first.RemainingUSD != nil || last.RemainingUSD == nil || *last.RemainingUSD != 3 || spend.Bins[len(spend.Bins)-1].RemainingUSD != nil {
		t.Fatalf("first = %+v, last = %+v", first, last)
	}
}

func TestSpendRefillsAtEveryBudgetPeriod(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC) // a Wednesday
	service, usage, _ := newTestService(t, &now)
	budget, err := service.Create(ctx, Input{Name: "Daily", AmountUSD: 10, Period: "day", ProviderID: "groq", Measure: MeasureValue})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	charge(usage, service, now.AddDate(0, 0, -1), 2*dollar)
	charge(usage, service, now, dollar)
	span, _ := usage.zone.Span(calendar.Week, 0, now)
	spend, err := service.Spend(ctx, SpendQuery{BudgetID: budget.ID, Span: span})
	if err != nil {
		t.Fatalf("spend: %v", err)
	}
	tuesdayNight, wednesday, noon := spend.Bins[11], spend.Bins[12], spend.Bins[15]
	if *tuesdayNight.RemainingUSD != 6 || wednesday.RefillUSD != 4 || *wednesday.RemainingUSD != 10 || *noon.RemainingUSD != 8 {
		t.Fatalf("bins = %+v %+v %+v", tuesdayNight, wednesday, noon)
	}
	if spend.SpentUSD != 6 || len(noon.Models) != 1 || noon.Models[0].AmountUSD != 2 {
		t.Fatalf("spend = %+v, noon = %+v", spend.SpentUSD, noon)
	}
}

func TestInputRulesAndRemovedScopes(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	service, _, _ := newTestService(t, &now)
	valid := Input{Name: "x", AmountUSD: 1, Period: "day"}
	for name, change := range map[string]func(*Input){
		"no name":            func(input *Input) { input.Name = " " },
		"no amount":          func(input *Input) { input.AmountUSD = 0 },
		"unknown period":     func(input *Input) { input.Period = "hour" },
		"unknown measure":    func(input *Input) { input.Measure = "tokens" },
		"two scopes":         func(input *Input) { input.ProviderID, input.TokenID = "groq", "token" },
		"enforced for all":   func(input *Input) { input.Enforce = true },
		"alert out of range": func(input *Input) { input.Alerts = []int{100} },
		"unknown provider":   func(input *Input) { input.ProviderID = "missing" },
	} {
		input := valid
		change(&input)
		if _, err := service.Create(ctx, input); !errors.Is(err, apierrors.ErrInvalidInput) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	input := valid
	input.TokenID = "token"
	budget, err := service.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	input.AmountUSD = 2
	if updated, err := service.Update(ctx, budget.ID, input); err != nil || updated.AmountUSD != 2 {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	if _, err := service.Update(ctx, "missing", input); !errors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("update of a missing budget: %v", err)
	}
	if _, err := query.Delete[record.RouterToken](ctx, service.database.Handle, clause.Eq{Column: "id", Value: "token"}); err != nil {
		t.Fatal(err)
	}
	if err := service.Refresh(ctx); err != nil || len(service.List()) != 0 {
		t.Fatalf("a deleted token must take its budgets along: %+v, %v", service.List(), err)
	}
	if err := service.Delete(ctx, budget.ID); !errors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("delete of a missing budget: %v", err)
	}
}
