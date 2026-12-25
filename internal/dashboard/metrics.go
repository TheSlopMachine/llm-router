package dashboard

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/TheSlopMachine/llm-router/internal/calendar"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// parsePeriod reads the period and offset parameters. The current hour is
// the default.
func parsePeriod(r *http.Request) (calendar.Period, int, error) {
	period := calendar.Hour
	if raw := r.URL.Query().Get("period"); raw != "" {
		parsed, err := calendar.ParsePeriod(raw)
		if err != nil {
			return "", 0, err
		}
		period = parsed
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			return "", 0, fmt.Errorf("offset %q is not a whole number: %w", raw, apierrors.ErrInvalidInput)
		}
		offset = parsed
	}
	return period, offset, nil
}

// apiMetricsUsage returns per-model usage split into time bins
// @Summary      Get metrics usage
// @Description  Returns the usage of each model over one calendar period in the router time zone, split into bins.
// @Tags         Metrics
// @Produce      json
// @Param        period query string false "Calendar period" Enums(hour, day, week, month, year) default(hour)
// @Param        offset query int false "Periods back from the current one, 0 or below" default(0)
// @Param        from query string false "Custom range start (YYYY-MM-DD in router zone or RFC3339)"
// @Param        to query string false "Custom range end (YYYY-MM-DD inclusive in router zone or RFC3339 exclusive)"
// @Param        provider_id query string false "Filter by provider ID"
// @Param        model query string false "Filter by model"
// @Success      200 {object} models.MetricsUsage
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/metrics/usage [get]
func (h *Handler) apiMetricsUsage(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	from, to := query.Get("from"), query.Get("to")
	var period calendar.Period
	var offset int
	if from == "" && to == "" {
		var err error
		period, offset, err = parsePeriod(r)
		if err != nil {
			h.jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	usage, err := h.metricsService.QueryUsage(models.MetricsFilters{
		ProviderID: query.Get("provider_id"),
		Model:      models.ModelId(query.Get("model")),
		Period:     period,
		Offset:     offset,
		From:       from,
		To:         to,
	})
	if errors.Is(err, calendar.ErrOffsetInvalid) || errors.Is(err, calendar.ErrRangeInvalid) {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		h.logError("Metrics usage query fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	h.json(w, http.StatusOK, usage)
}

// apiMetricsLastActivity returns when the newest request happened
// @Summary      Get last metrics activity
// @Description  Returns the start of the newest bucket with requests within the retention period, and the shortest calendar period that holds it.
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

	activity, err := h.metricsService.QueryLastActivity(filters)
	if err != nil {
		h.logError("Last metrics activity query fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	h.json(w, http.StatusOK, activity)
}

// apiMetricsPeriod returns the bounds of a calendar period
// @Summary      Get a metrics period
// @Description  Returns the bounds of one calendar period in the router time zone, for queries that take a start and an end.
// @Tags         Metrics
// @Produce      json
// @Param        period query string false "Calendar period" Enums(hour, day, week, month, year) default(hour)
// @Param        offset query int false "Periods back from the current one, 0 or below" default(0)
// @Param        from query string false "Custom range start (YYYY-MM-DD in router zone or RFC3339)"
// @Param        to query string false "Custom range end (YYYY-MM-DD inclusive in router zone or RFC3339 exclusive)"
// @Success      200 {object} models.MetricsPeriod
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/metrics/period [get]
func (h *Handler) apiMetricsPeriod(w http.ResponseWriter, r *http.Request) {
	described, _, err := h.requestSpan(r)
	if err != nil {
		h.failMetrics(w, "period", err)
		return
	}
	h.json(w, http.StatusOK, described)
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
