package main

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// The mock plugin that declares a meter and reports costs, and its model.
const (
	meteredPlugin = "e2e-mock"
	meteredModel  = "e2e-metered"
	// reportedCostUSD is what the plugin reports for E2E_REPORT_COST.
	reportedCostUSD = 0.25
)

// runUsageSuite checks meters, reported costs and budgets. Only the mock
// plugin can spend a limit on demand.
func runUsageSuite(client *httpClient, cfg configuration, report *report, pluginType, providerID string) {
	if !cfg.targets["usage"] || pluginType != meteredPlugin {
		return
	}
	model := providerID + "/" + meteredModel
	for _, check := range []struct {
		name string
		run  func() error
	}{
		{"usage-meter", func() error { return checkMeterSpendsAndRefills(client, cfg, providerID, model) }},
		{"usage-cost", func() error { return checkReportedCost(client, cfg, providerID, model) }},
		{"usage-budget", func() error { return checkTokenBudget(client, cfg, model) }},
	} {
		start := time.Now()
		if err := check.run(); err != nil {
			report.add(pluginType, model, check.name, statusFail, err.Error(), time.Since(start))
			continue
		}
		report.add(pluginType, model, check.name, statusPass, "", time.Since(start))
	}
}

func dashboardURL(cfg configuration, path string) string {
	return cfg.adminURL + "/api/llm-router/dashboard" + path
}

func getDashboard(client *httpClient, cfg configuration, path string, output any) error {
	response, err := client.doJSON(http.MethodGet, dashboardURL(cfg, path), nil, nil)
	if err != nil {
		return err
	}
	return requireOK(protocolOpenAI, response, output)
}

func sendMarker(client *httpClient, baseURL, token, model, marker string) (httpResponse, error) {
	headers := map[string]string{}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	return client.doJSON(http.MethodPost, baseURL+"/v1/chat/completions", headers, map[string]any{
		"model": model, "messages": []any{map[string]any{"role": "user", "content": marker}},
	})
}

// requireQuota wants a 429 that tells the client when to come back.
func requireQuota(response httpResponse) error {
	if response.status != http.StatusTooManyRequests {
		return fmt.Errorf("want 429, got %d (%s)", response.status, string(response.body))
	}
	if code := decodeWireError(protocolOpenAI, response).normalizedCode(); code != "insufficient_quota" {
		return fmt.Errorf("want insufficient_quota, got %q (%s)", code, string(response.body))
	}
	if seconds, err := strconv.Atoi(response.headers.Get("Retry-After")); err != nil || seconds < 1 {
		return fmt.Errorf("Retry-After is %q", response.headers.Get("Retry-After"))
	}
	return nil
}

// checkMeterSpendsAndRefills spends a meter that refills within seconds. The
// key leaves routing until then and serves again after.
func checkMeterSpendsAndRefills(client *httpClient, cfg configuration, providerID, model string) error {
	response, err := sendMarker(client, cfg.adminURL, "", model, "E2E_SPEND_METER")
	if err != nil {
		return err
	}
	if err := requireOK(protocolOpenAI, response, nil); err != nil {
		return err
	}
	var listed []struct {
		Key    string `json:"key"`
		Scopes []struct {
			Model     string     `json:"model"`
			Remaining *float64   `json:"remaining"`
			ResetsAt  *time.Time `json:"resets_at"`
		} `json:"scopes"`
	}
	if err := getDashboard(client, cfg, "/meters?provider_id="+url.QueryEscape(providerID), &listed); err != nil {
		return err
	}
	if len(listed) != 1 || len(listed[0].Scopes) != 1 || listed[0].Scopes[0].Model != meteredModel {
		return fmt.Errorf("meters after a spent limit: %+v", listed)
	}
	scope := listed[0].Scopes[0]
	if scope.Remaining == nil || *scope.Remaining != 0 || scope.ResetsAt == nil {
		return fmt.Errorf("spent meter: %+v", scope)
	}
	if response, err = sendMarker(client, cfg.adminURL, "", model, "hello"); err != nil {
		return err
	}
	if err := requireQuota(response); err != nil {
		return fmt.Errorf("a spent meter must refuse: %w", err)
	}
	time.Sleep(time.Until(*scope.ResetsAt) + 500*time.Millisecond)
	if response, err = sendMarker(client, cfg.adminURL, "", model, "hello"); err != nil {
		return err
	}
	if err := requireOK(protocolOpenAI, response, nil); err != nil {
		return fmt.Errorf("a refilled meter must serve: %w", err)
	}
	return nil
}

// checkReportedCost compares the spend of the provider before and after a
// request whose plugin reports its cost.
func checkReportedCost(client *httpClient, cfg configuration, providerID, model string) error {
	spent := func() (float64, error) {
		var spend struct {
			SpentUSD float64 `json:"spent_usd"`
		}
		err := getDashboard(client, cfg, "/metrics/spend?period=year&provider_id="+url.QueryEscape(providerID), &spend)
		return spend.SpentUSD, err
	}
	before, err := spent()
	if err != nil {
		return err
	}
	response, err := sendMarker(client, cfg.adminURL, "", model, "E2E_REPORT_COST")
	if err != nil {
		return err
	}
	if err := requireOK(protocolOpenAI, response, nil); err != nil {
		return err
	}
	after, err := spent()
	if err != nil {
		return err
	}
	if math.Abs(after-before-reportedCostUSD) > 1e-6 {
		return fmt.Errorf("spend went from %v to %v, want %v more", before, after, reportedCostUSD)
	}
	return nil
}

// checkTokenBudget spends the budget of a router token with one request.
func checkTokenBudget(client *httpClient, cfg configuration, model string) error {
	token, cleanupToken, err := createEphemeralToken(client, cfg.adminURL, "e2e-budget", map[string]any{
		"allow_all_providers": true, "allow_all_models": true, "allow_all_credentials": true,
	})
	if err != nil {
		return err
	}
	defer cleanupToken()
	created, err := client.doJSON(http.MethodPost, dashboardURL(cfg, "/budgets"), nil, map[string]any{
		"name": "e2e-budget", "amount_usd": reportedCostUSD / 2, "period": "year", "token_id": token.id, "enforce": true,
	})
	if err != nil {
		return err
	}
	var budget struct {
		ID string `json:"id"`
	}
	if err := requireOK(protocolOpenAI, created, &budget); err != nil {
		return err
	}
	defer func() {
		_, _ = client.doJSON(http.MethodDelete, dashboardURL(cfg, "/budgets/"+budget.ID), nil, nil)
	}()
	response, err := sendMarker(client, cfg.publicURL, token.token, model, "E2E_REPORT_COST")
	if err != nil {
		return err
	}
	if err := requireOK(protocolOpenAI, response, nil); err != nil {
		return err
	}
	if response, err = sendMarker(client, cfg.publicURL, token.token, model, "hello"); err != nil {
		return err
	}
	if err := requireQuota(response); err != nil {
		return fmt.Errorf("a spent budget must refuse: %w", err)
	}
	return nil
}
