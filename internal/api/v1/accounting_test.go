package v1

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/budgets"
	"github.com/TheSlopMachine/llm-router/internal/services/metrics"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/token"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

// testAccounting records metrics without a price catalog, meters or budgets.
func testAccounting(cards *modelinfo.GormService, recorder *metrics.Service, logger *slog.Logger) *accounting.Service {
	return accounting.New(accounting.Dependencies{
		Metrics: recorder, Cards: cards, Logger: logger,
		Catalog: func(string) *models.ModelPricing { return nil },
	})
}

func TestSpentTokenBudgetAnswers429(t *testing.T) {
	ctx := t.Context()
	database := testutil.SetupTestSQLite(t)
	tokens := token.NewGorm(database)
	created, err := tokens.Create(ctx, token.CreateOptions{Name: "limited", Rules: models.AccessRules{AllowAllProviders: true, AllowAllModels: true, AllowAllCredentials: true}})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	recorder := metrics.New(database, slog.Default())
	limits := budgets.New(database, recorder, slog.Default())
	if _, err := limits.Create(ctx, budgets.Input{Name: "Daily", AmountUSD: 1, Period: string(calendar.Day), TokenID: created.ID, Enforce: true}); err != nil {
		t.Fatalf("create budget: %v", err)
	}
	handler := &Handler{tokens: tokens, budgets: limits, logger: slog.Default()}
	served := 0
	wrapped := handler.auth(func(w http.ResponseWriter, _ *http.Request, _ *models.Grant) { served++ })
	call := func(method string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/v1/chat/completions", nil)
		request.Header.Set("Authorization", "Bearer "+created.Token)
		response := httptest.NewRecorder()
		wrapped(response, request)
		return response
	}
	if response := call(http.MethodPost); served != 1 || response.Code != http.StatusOK {
		t.Fatalf("a budget with money left must serve: %d", response.Code)
	}
	limits.Add(models.MetricEvent{Timestamp: time.Now(), TokenID: created.ID, Amounts: models.RequestAmounts{Priced: true, ChargeMicroUSD: 1_000_000}})
	response := call(http.MethodPost)
	seconds, err := strconv.Atoi(response.Header().Get("Retry-After"))
	if response.Code != http.StatusTooManyRequests || err != nil || seconds < 1 || seconds > 25*3600 || served != 1 {
		t.Fatalf("spent budget = %d, Retry-After %q, served %d", response.Code, response.Header().Get("Retry-After"), served)
	}
	if response := call(http.MethodGet); response.Code != http.StatusOK || served != 2 {
		t.Fatalf("reads must stay possible: %d", response.Code)
	}
}
