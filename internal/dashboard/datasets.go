package dashboard

import (
	"net/http"
)

// apiRanking reports the model ranking in use
// @Summary      Get model ranking status
// @Description  Reports where the model ranking comes from (download, snapshot embedded at build, or none), how many models it ranks and the last failed download.
// @Tags         Models
// @Produce      json
// @Success      200 {object} dataset.Status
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

// apiPricingStatus reports the price catalog in use
// @Summary      Get price catalog status
// @Description  Reports where the public price catalog comes from (download, snapshot embedded at build, or none), how many models it prices and the last failed download.
// @Tags         Metrics
// @Produce      json
// @Success      200 {object} dataset.Status
// @Failure      401 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/pricing/status [get]
func (h *Handler) apiPricingStatus(w http.ResponseWriter, _ *http.Request) {
	if h.pricingService == nil {
		h.jsonErr(w, http.StatusServiceUnavailable, "pricing service is not configured")
		return
	}
	h.json(w, http.StatusOK, h.pricingService.Status())
}

// apiExchangeRatesStatus reports the exchange rates in use
// @Summary      Get exchange rate status
// @Description  Reports where the exchange rates come from (download, snapshot embedded at build, or none), how many currencies they cover and the last failed download.
// @Tags         Metrics
// @Produce      json
// @Success      200 {object} dataset.Status
// @Failure      401 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/exchange-rates/status [get]
func (h *Handler) apiExchangeRatesStatus(w http.ResponseWriter, _ *http.Request) {
	if h.exchangeRatesService == nil {
		h.jsonErr(w, http.StatusServiceUnavailable, "exchange rates service is not configured")
		return
	}
	h.json(w, http.StatusOK, h.exchangeRatesService.Status())
}
