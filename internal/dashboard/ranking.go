package dashboard

import (
	"net/http"
)

// apiRanking reports the model ranking in use
// @Summary      Get model ranking status
// @Description  Reports where the model ranking comes from (download, snapshot embedded at build, or none), how many models it ranks and the last failed download.
// @Tags         Models
// @Produce      json
// @Success      200 {object} ranking.Status
// @Failure      401 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/ranking [get]
func (h *Handler) apiRanking(w http.ResponseWriter, _ *http.Request) {
	if h.rankingService == nil {
		h.jsonErr(w, http.StatusServiceUnavailable, "ranking service is not configured")
		return
	}
	h.json(w, http.StatusOK, h.rankingService.Status())
}
