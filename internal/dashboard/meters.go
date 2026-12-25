package dashboard

import (
	"net/http"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
)

// providerMeter is one declared meter of a provider with the state of every
// scope that has a reading.
type providerMeter struct {
	surfaceMeter
	ProviderID string `json:"provider_id" example:"groq"`
	// Exhaust is "skip" when an empty meter leaves routing until its reset.
	Exhaust string              `json:"exhaust" enums:"skip,report" example:"skip"`
	Scopes  []meters.ScopeState `json:"scopes"`
}

// metersReady answers 503 when the meters service is missing.
func (h *Handler) metersReady(w http.ResponseWriter) bool {
	if h.metersService == nil {
		h.jsonErr(w, http.StatusServiceUnavailable, "meters service is not configured")
		return false
	}
	return true
}

// apiMetersList returns the meters of one or all providers
// @Summary      List meters
// @Description  Returns the limits and balances that providers declare, with their current state per credential, model or group.
// @Tags         Metrics
// @Produce      json
// @Param        provider_id query string false "Provider ID. Empty selects every provider"
// @Param        locale query string false "Locale"
// @Success      200 {array} providerMeter
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/meters [get]
func (h *Handler) apiMetersList(w http.ResponseWriter, r *http.Request) {
	if !h.metersReady(w) {
		return
	}
	var instances []*models.ProviderInstance
	if identifier := r.URL.Query().Get("provider_id"); identifier != "" {
		instance, ok := h.loadVisibleProvider(r.Context(), identifier)
		if !ok {
			h.jsonErr(w, http.StatusNotFound, "provider not found")
			return
		}
		instances = append(instances, instance)
	} else {
		listed, err := h.gormProviderService.List(r.Context())
		if err != nil {
			h.failMetrics(w, "list_meters", err)
			return
		}
		instances = listed
	}
	locale := requestLocale(r)
	output := []providerMeter{}
	for _, instance := range instances {
		// A provider without an enabled plugin has no meters.
		pluginRecord, _, err := h.luaService.ProviderDescriptor(instance.TypeKey)
		if err != nil {
			continue
		}
		statuses, err := h.metersService.Statuses(r.Context(), instance.ID)
		if err != nil {
			h.failMetrics(w, "list_meters", err)
			return
		}
		for _, status := range statuses {
			output = append(output, providerMeter{
				surfaceMeter: newSurfaceMeter(pluginRecord.Descriptor, status.Definition, locale),
				ProviderID:   instance.ID, Exhaust: status.Definition.Exhaust, Scopes: status.Scopes,
			})
		}
	}
	h.json(w, http.StatusOK, output)
}

// metricsMeters is the history of one meter over a calendar period.
type metricsMeters struct {
	models.MetricsPeriod
	Points []meters.Point `json:"points"`
}

// apiMetricsMeters returns the history of a meter
// @Summary      Get meter history
// @Description  Returns what was left of a meter at the end of each bin of one calendar period, which models used it and where it refilled.
// @Tags         Metrics
// @Produce      json
// @Param        provider_id query string true "Provider ID"
// @Param        meter query string true "Meter key"
// @Param        scope_key query string false "One scope of the meter. Empty adds all of them up"
// @Param        period query string false "Calendar period" Enums(hour, day, week, month, year) default(hour)
// @Param        offset query int false "Periods back from the current one, 0 or below" default(0)
// @Param        from query string false "Custom range start (YYYY-MM-DD in router zone or RFC3339)"
// @Param        to query string false "Custom range end (YYYY-MM-DD inclusive in router zone or RFC3339 exclusive)"
// @Success      200 {object} metricsMeters
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/metrics/meters [get]
func (h *Handler) apiMetricsMeters(w http.ResponseWriter, r *http.Request) {
	if !h.metersReady(w) {
		return
	}
	described, span, err := h.requestSpan(r)
	if err != nil {
		h.failMetrics(w, "meter_history", err)
		return
	}
	parameters := r.URL.Query()
	selection := meters.HistoryQuery{
		ProviderID: parameters.Get("provider_id"), Meter: parameters.Get("meter"), ScopeKey: parameters.Get("scope_key"), Span: span,
	}
	points, err := h.metersService.History(r.Context(), selection)
	if err != nil {
		h.failMetrics(w, "meter_history", err)
		return
	}
	h.json(w, http.StatusOK, metricsMeters{MetricsPeriod: described, Points: points})
}
