package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/services/budgets"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

const meteredPluginSource = `local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "tester/metered", name = "Metered", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
plugin.locales { en = { ["metered.balance"] = "Balance" }, ru = { ["metered.balance"] = "Баланс" } }
plugin.provider("metered", {
  credentials = { ui.raw_json_form },
  test_credential = function(ctx, credential) return "healthy" end,
  meters = { balance = { title = ui.t "metered.balance", unit = "USD", scope = "credential", window = "none" } },
  chat = function(ctx, request, reply) reply:text("ok") reply:finish("stop") end,
})
`

// call runs one handler function and decodes its answer into target.
func call(t *testing.T, handler http.HandlerFunc, method, path, identifier, body string, wantStatus int, target any) {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.SetPathValue("id", identifier)
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	if recorder.Code != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, recorder.Code, wantStatus, recorder.Body.String())
	}
	if target != nil {
		if err := json.Unmarshal(recorder.Body.Bytes(), target); err != nil {
			t.Fatalf("%s %s: decode %q: %v", method, path, recorder.Body.String(), err)
		}
	}
}

func TestBudgetRoutes(t *testing.T) {
	handler, err := New(buildWiredParams(t))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	var raw json.RawMessage
	call(t, handler.apiBudgetsList, http.MethodGet, "/budgets", "", "", http.StatusOK, &raw)
	if string(raw) != "[]" {
		t.Fatalf("no budgets must be an empty array, got %s", raw)
	}
	call(t, handler.apiBudgetsCreate, http.MethodPost, "/budgets", "", `{"name":"","amount_usd":1,"period":"day"}`, http.StatusBadRequest, nil)
	var created budgets.Status
	call(t, handler.apiBudgetsCreate, http.MethodPost, "/budgets", "", `{"name":"Monthly","amount_usd":10,"period":"month"}`, http.StatusCreated, &created)
	if created.ID == "" || created.AmountUSD != 10 {
		t.Fatalf("created = %+v", created)
	}

	var spend map[string]any
	call(t, handler.apiMetricsSpend, http.MethodGet, "/metrics/spend?period=month&budget_id="+created.ID, "", "", http.StatusOK, &spend)
	bins, _ := spend["bins"].([]any)
	if budget, _ := spend["budget"].(map[string]any); budget["id"] != created.ID || len(bins) < 28 || spend["time_zone"] == nil {
		t.Fatalf("spend = %+v", spend)
	}
	call(t, handler.apiMetricsSpend, http.MethodGet, "/metrics/spend?period=decade", "", "", http.StatusBadRequest, nil)
	call(t, handler.apiMetricsSpend, http.MethodGet, "/metrics/spend?from=2026-12-20&to=2026-12-22&budget_id="+created.ID, "", "", http.StatusOK, &spend)
	if spend["period"] != "custom" {
		t.Fatalf("custom spend period = %v", spend["period"])
	}
	call(t, handler.apiMetricsSpend, http.MethodGet, "/metrics/spend?from=2026-12-22&to=2026-12-20", "", "", http.StatusBadRequest, nil)
	call(t, handler.apiMetricsSpend, http.MethodGet, "/metrics/spend?measure=weight", "", "", http.StatusBadRequest, nil)
	call(t, handler.apiMetricsSpend, http.MethodGet, "/metrics/spend?budget_id=missing", "", "", http.StatusNotFound, nil)

	call(t, handler.apiBudgetsUpdate, http.MethodPut, "/budgets/"+created.ID, created.ID, `{"name":"Monthly","amount_usd":20,"period":"month"}`, http.StatusOK, &created)
	if created.AmountUSD != 20 {
		t.Fatalf("updated = %+v", created)
	}
	call(t, handler.apiBudgetsUpdate, http.MethodPut, "/budgets/missing", "missing", `{"name":"Monthly","amount_usd":20,"period":"month"}`, http.StatusNotFound, nil)
	call(t, handler.apiBudgetsDelete, http.MethodDelete, "/budgets/"+created.ID, created.ID, "", http.StatusNoContent, nil)
	call(t, handler.apiBudgetsDelete, http.MethodDelete, "/budgets/"+created.ID, created.ID, "", http.StatusNotFound, nil)
}

func TestMeterRoutes(t *testing.T) {
	ctx := context.Background()
	parameters := buildWiredParams(t)
	handler, err := New(parameters)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if _, err := parameters.LuaSvc.InstallSQLite(ctx, []byte(meteredPluginSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	instance, err := parameters.ProviderSvc.Create(ctx, provider.CreateOptions{Name: "Metered", TypeKey: "metered"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	remaining := 7.5
	scope := luaplugin.MeterScope{ProviderID: instance.ID, Meter: "balance", CredentialID: "key"}
	if err := parameters.MetersSvc.Observe(ctx, scope, luaplugin.MeterObservation{Remaining: &remaining}); err != nil {
		t.Fatalf("observe: %v", err)
	}

	var listed []providerMeter
	call(t, handler.apiMetersList, http.MethodGet, "/meters?locale=ru&provider_id="+instance.ID, "", "", http.StatusOK, &listed)
	if len(listed) != 1 || listed[0].Title != "Баланс" || listed[0].Unit != "USD" || len(listed[0].Scopes) != 1 || *listed[0].Scopes[0].Remaining != remaining {
		t.Fatalf("meters = %+v", listed)
	}
	call(t, handler.apiMetersList, http.MethodGet, "/meters?provider_id=missing", "", "", http.StatusNotFound, nil)

	path := "/metrics/meters?period=day&meter=balance&provider_id=" + instance.ID
	for _, query := range []string{"", "&scope_key=" + strings.ReplaceAll(listed[0].Scopes[0].ScopeKey, "|", "%7C")} {
		var history metricsMeters
		call(t, handler.apiMetricsMeters, http.MethodGet, path+query, "", "", http.StatusOK, &history)
		if len(history.Points) < 23 {
			t.Fatalf("history%s = %+v", query, history)
		}
		filled := false
		for _, point := range history.Points {
			filled = filled || point.Remaining != nil && *point.Remaining == remaining
		}
		if !filled {
			t.Fatalf("history%s holds no reading", query)
		}
	}
	call(t, handler.apiMetricsMeters, http.MethodGet, "/metrics/meters?meter=other&provider_id="+instance.ID, "", "", http.StatusNotFound, nil)
}
