package dashboard

import (
	"net/http"

	"github.com/TheSlopMachine/llm-router/internal/config"
	"github.com/TheSlopMachine/llm-router/internal/logging"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

func (h *Handler) effectiveLogLevel() string {
	if h == nil || h.logger == nil {
		return ""
	}
	handler, ok := h.logger.Handler().(*logging.EventsHandler)
	if !ok {
		return ""
	}
	return string(config.LogLevelFromSlog(handler.Level()))
}

// apiConfigGet returns the instance RouterConfiguration
// @Summary      Get router configuration
// @Description  Returns the deployment-wide router configuration.
// @Tags         Config
// @Produce      json
// @Success      200 {object} models.RouterConfiguration
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/config [get]
func (h *Handler) apiConfigGet(w http.ResponseWriter, r *http.Request) {
	routerConfig, err := h.configService.GetSettings(r.Context())
	if err != nil {
		h.logError("Router configuration read fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	routerConfig.EffectiveLogLevel = h.effectiveLogLevel()
	h.json(w, http.StatusOK, routerConfig)
}

// apiConfigPut updates the instance RouterConfiguration
// @Summary      Update router configuration
// @Description  Updates the deployment-wide router configuration.
// @Tags         Config
// @Accept       json
// @Produce      json
// @Param        body body models.RouterConfiguration true "Router configuration"
// @Success      200 {object} models.RouterConfiguration
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/config [put]
func (h *Handler) apiConfigPut(w http.ResponseWriter, r *http.Request) {
	var body models.RouterConfiguration
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	if err := body.Validate(); err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var wasAutoUpdate bool
	if body.PluginsAutoUpdate != nil && *body.PluginsAutoUpdate {
		current, err := h.configService.PluginsAutoUpdate(r.Context())
		if err != nil {
			h.logWarn("Read previous plugin auto-update setting fails", "error", err)
		} else {
			wasAutoUpdate = current
		}
	}
	if err := h.configService.PutSettings(r.Context(), body); err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !wasAutoUpdate && body.PluginsAutoUpdate != nil && *body.PluginsAutoUpdate && h.maintenanceService != nil {
		h.maintenanceService.ResetPluginAutoUpdate()
	}
	if h.proxyService != nil {
		if err := h.proxyService.ApplyConfiguration(body); err != nil {
			h.logError("Proxy settings apply fails", "error", err)
		}
	}
	if body.LogLevel != nil && *body.LogLevel != "" {
		if parsed, err := config.ParseLogLevel(*body.LogLevel); err == nil {
			normalized := string(parsed)
			body.LogLevel = &normalized
		}
	}
	body.EffectiveLogLevel = h.effectiveLogLevel()
	h.logInfo("Router configuration updated")
	h.json(w, http.StatusOK, body)
}
