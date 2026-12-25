package dashboard

import (
	"errors"
	"net/http"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/budgets"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
)

// failMetrics renders an error of the budgets, meters and spend routes.
func (h *Handler) failMetrics(w http.ResponseWriter, operation string, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, apierrors.ErrNotFound), errors.Is(err, meters.ErrMeterUnknown):
		status = http.StatusNotFound
	case errors.Is(err, apierrors.ErrInvalidInput), errors.Is(err, calendar.ErrOffsetInvalid), errors.Is(err, calendar.ErrPeriodUnknown), errors.Is(err, calendar.ErrRangeInvalid):
		status = http.StatusBadRequest
	}
	h.logFailure(status, "Metrics operation fails", "operation", operation, "error", err)
	h.jsonErr(w, status, err.Error())
}

// budgetsReady answers 503 when the budgets service is missing.
func (h *Handler) budgetsReady(w http.ResponseWriter) bool {
	if h.budgetsService == nil {
		h.jsonErr(w, http.StatusServiceUnavailable, "budgets service is not configured")
		return false
	}
	return true
}

// apiBudgetsList returns every budget with its spend
// @Summary      List budgets
// @Description  Returns every budget with its spend in the current calendar period.
// @Tags         Budgets
// @Produce      json
// @Success      200 {array} budgets.Status
// @Failure      401 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/budgets [get]
func (h *Handler) apiBudgetsList(w http.ResponseWriter, _ *http.Request) {
	if h.budgetsReady(w) {
		h.json(w, http.StatusOK, h.budgetsService.List())
	}
}

// apiBudgetsCreate creates a budget
// @Summary      Create a budget
// @Description  Creates a budget for a provider, a router token or all requests. A budget without a period counts from now.
// @Tags         Budgets
// @Accept       json
// @Produce      json
// @Param        request body budgets.Input true "Budget"
// @Success      201 {object} budgets.Status
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/budgets [post]
func (h *Handler) apiBudgetsCreate(w http.ResponseWriter, r *http.Request) {
	var input budgets.Input
	if !h.budgetsReady(w) || !h.decodeJSONBody(w, r, &input, maxDashboardJSONBytes, "malformed request body") {
		return
	}
	created, err := h.budgetsService.Create(r.Context(), input)
	if err != nil {
		h.failMetrics(w, "create_budget", err)
		return
	}
	h.logInfo("Budget created", "budget_id", created.ID, "budget", created.Name)
	h.json(w, http.StatusCreated, created)
}

// apiBudgetsUpdate replaces the settings of a budget
// @Summary      Update a budget
// @Description  Replaces the settings of a budget. A new scope, measure or period starts a budget without a period anew.
// @Tags         Budgets
// @Accept       json
// @Produce      json
// @Param        id path string true "Budget ID"
// @Param        request body budgets.Input true "Budget"
// @Success      200 {object} budgets.Status
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/budgets/{id} [put]
func (h *Handler) apiBudgetsUpdate(w http.ResponseWriter, r *http.Request) {
	var input budgets.Input
	if !h.budgetsReady(w) || !h.decodeJSONBody(w, r, &input, maxDashboardJSONBytes, "malformed request body") {
		return
	}
	updated, err := h.budgetsService.Update(r.Context(), r.PathValue("id"), input)
	if err != nil {
		h.failMetrics(w, "update_budget", err)
		return
	}
	h.logInfo("Budget updated", "budget_id", updated.ID, "budget", updated.Name)
	h.json(w, http.StatusOK, updated)
}

// apiBudgetsDelete removes a budget
// @Summary      Delete a budget
// @Description  Removes a budget. The recorded spend stays in the metrics.
// @Tags         Budgets
// @Param        id path string true "Budget ID"
// @Success      204
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/budgets/{id} [delete]
func (h *Handler) apiBudgetsDelete(w http.ResponseWriter, r *http.Request) {
	if !h.budgetsReady(w) {
		return
	}
	identifier := r.PathValue("id")
	if err := h.budgetsService.Delete(r.Context(), identifier); err != nil {
		h.failMetrics(w, "delete_budget", err)
		return
	}
	h.logInfo("Budget deleted", "budget_id", identifier)
	w.WriteHeader(http.StatusNoContent)
}

// metricsSpend is the spend of a calendar period with its bounds.
type metricsSpend struct {
	models.MetricsPeriod
	budgets.Spend
}

// apiMetricsSpend returns what was spent over a calendar period
// @Summary      Get spend history
// @Description  Returns the spend per bin of one calendar period. With a budget it also returns what is left of the budget at the end of each bin and where it refilled.
// @Tags         Metrics
// @Produce      json
// @Param        period query string false "Calendar period" Enums(hour, day, week, month, year) default(hour)
// @Param        offset query int false "Periods back from the current one, 0 or below" default(0)
// @Param        from query string false "Custom range start (YYYY-MM-DD in router zone or RFC3339)"
// @Param        to query string false "Custom range end (YYYY-MM-DD inclusive in router zone or RFC3339 exclusive)"
// @Param        budget_id query string false "Budget to follow. It sets the provider, the router token and the measure"
// @Param        provider_id query string false "Provider, without a budget"
// @Param        measure query string false "What counts, without a budget" Enums(charge, value) default(charge)
// @Success      200 {object} metricsSpend
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/metrics/spend [get]
func (h *Handler) apiMetricsSpend(w http.ResponseWriter, r *http.Request) {
	if !h.budgetsReady(w) {
		return
	}
	described, span, err := h.requestSpan(r)
	if err != nil {
		h.failMetrics(w, "spend_history", err)
		return
	}
	parameters := r.URL.Query()
	spend, err := h.budgetsService.Spend(r.Context(), budgets.SpendQuery{
		BudgetID: parameters.Get("budget_id"), ProviderID: parameters.Get("provider_id"), Measure: parameters.Get("measure"), Span: span,
	})
	if err != nil {
		h.failMetrics(w, "spend_history", err)
		return
	}
	h.json(w, http.StatusOK, metricsSpend{MetricsPeriod: described, Spend: *spend})
}

// requestSpan returns the calendar period or custom range a request selects.
func (h *Handler) requestSpan(r *http.Request) (models.MetricsPeriod, calendar.Span, error) {
	query := r.URL.Query()
	if from, to := query.Get("from"), query.Get("to"); from != "" || to != "" {
		return h.metricsService.RangeSpan(r.Context(), from, to)
	}
	period, offset, err := parsePeriod(r)
	if err != nil {
		return models.MetricsPeriod{}, calendar.Span{}, err
	}
	return h.metricsService.Span(r.Context(), period, offset)
}
