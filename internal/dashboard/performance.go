package dashboard

import (
	"net/http"
)

// apiMetricsPerformance returns the resource use of the router and its
// Docker containers
// @Summary      Get performance snapshot
// @Description  Returns CPU, memory and storage use of the router host, of a Docker host on another machine, and of every router container. Returns the latest sample at once. After the sampler was idle, the last sample comes back with stale set until the new sample is ready. Only the first call ever waits for a sample.
// @Tags         Metrics
// @Produce      json
// @Success      200 {object} performance.Snapshot
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/metrics/performance [get]
func (h *Handler) apiMetricsPerformance(w http.ResponseWriter, r *http.Request) {
	if h.performanceService == nil {
		h.jsonErr(w, http.StatusServiceUnavailable, "performance service is not configured")
		return
	}
	snapshot, err := h.performanceService.Snapshot(r.Context())
	if err != nil {
		h.logError("Performance sampling fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.json(w, http.StatusOK, snapshot)
}
