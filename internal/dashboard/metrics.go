package dashboard

import (
	"net/http"

	"github.com/TheSlopMachine/llm-router/internal/models"
)

// apiMetricsUsage returns per-model usage split into time bins
// @Summary      Get metrics usage
// @Description  Returns the usage of each model over the time range, split into bins of equal width.
// @Tags         Metrics
// @Produce      json
// @Param        time_range query string false "Time range" Enums(hour, 1d, 7d, 28d, 90d, month) default(hour)
// @Param        provider_id query string false "Filter by provider ID"
// @Param        model query string false "Filter by model"
// @Success      200 {object} models.MetricsUsage
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/metrics/usage [get]
func (h *Handler) apiMetricsUsage(w http.ResponseWriter, r *http.Request) {
	filters := models.MetricsFilters{
		ProviderID: r.URL.Query().Get("provider_id"),
		Model:      models.ModelId(r.URL.Query().Get("model")),
		TimeRange:  models.TimeRange(r.URL.Query().Get("time_range")),
	}
	if filters.TimeRange == "" {
		filters.TimeRange = models.TimeRangeHour
	}

	usage, err := h.metricsService.QueryUsage(filters)
	if err != nil {
		h.logError("Metrics usage query fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	h.json(w, http.StatusOK, usage)
}

// apiMetricsLastActivity returns when the newest request happened
// @Summary      Get last metrics activity
// @Description  Returns the start of the newest bucket with requests within the retention period.
// @Tags         Metrics
// @Produce      json
// @Param        provider_id query string false "Filter by provider ID"
// @Param        model query string false "Filter by model"
// @Success      200 {object} models.MetricsLastActivity
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/metrics/last-activity [get]
func (h *Handler) apiMetricsLastActivity(w http.ResponseWriter, r *http.Request) {
	filters := models.MetricsFilters{
		ProviderID: r.URL.Query().Get("provider_id"),
		Model:      models.ModelId(r.URL.Query().Get("model")),
	}

	at, err := h.metricsService.QueryLastActivity(filters)
	if err != nil {
		h.logError("Last metrics activity query fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	h.json(w, http.StatusOK, models.MetricsLastActivity{At: at})
}

// apiMetricsModels returns distinct models from metrics data
// @Summary      Get distinct models
// @Description  Returns list of models that have been used in API requests.
// @Tags         Metrics
// @Produce      json
// @Success      200 {array} string
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/metrics/models [get]
func (h *Handler) apiMetricsModels(w http.ResponseWriter, r *http.Request) {
	distinctModels, err := h.metricsService.GetDistinctModels()
	if err != nil {
		h.logError("Metric model listing fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	h.json(w, http.StatusOK, distinctModels)
}

// apiTokenUsage returns request counts for all tokens
// @Summary      Get token usage statistics
// @Description  Returns total request count for each token.
// @Tags         Tokens
// @Produce      json
// @Success      200 {object} map[string]int64
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/tokens/usage [get]
func (h *Handler) apiTokenUsage(w http.ResponseWriter, r *http.Request) {
	usage, err := h.metricsService.GetTokenUsage()
	if err != nil {
		h.logError("Token usage query fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	h.json(w, http.StatusOK, usage)
}
