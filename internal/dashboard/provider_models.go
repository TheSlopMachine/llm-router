package dashboard

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

// apiProviderModels returns the provider's models merged with admin overrides
// @Summary      List provider models with overrides
// @Description  Returns the upstream model list merged with enable/disable state, custom models, and live availability status.
// @Tags         Providers
// @Produce      json
// @Param        id path string true "Provider ID"
// @Param        credential_id query string false "Limit models and status to one credential"
// @Param        peek query bool false "Read cache only without upstream discovery"
// @Param        locale query string false "Locale"
// @Success      200 {array} providerModelView
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      502 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/models [get]
func (h *Handler) apiProviderModels(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("id")
	instance, ok := h.loadVisibleProvider(r.Context(), providerID)
	if !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	credentialID := r.URL.Query().Get("credential_id")
	if credentialID != "" {
		cred, err := h.gormCredentialService.Get(r.Context(), credentialID)
		if err != nil || cred.ProviderID != providerID {
			h.jsonErr(w, http.StatusNotFound, "credential not found")
			return
		}
	}
	peek := false
	if raw := r.URL.Query().Get("peek"); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			h.jsonErr(w, http.StatusBadRequest, "peek must be true or false")
			return
		}
		peek = parsed
	}
	var (
		views []modelinfo.ModelView
		err   error
	)
	if peek {
		views, err = h.gormModelInfoService.PeekMergedView(r.Context(), providerID)
	} else {
		views, err = h.gormModelInfoService.MergedView(r.Context(), providerID)
	}
	if err != nil {
		h.logWarn("Provider model listing fails", "provider_id", providerID, "error", err)
		h.jsonErr(w, http.StatusBadGateway, discoveryErrorMessage(err))
		return
	}
	if views == nil {
		views = []modelinfo.ModelView{}
	}
	// Viewing warms the cache on a miss; rebuild managed virtual models
	// from the warmed list so they never linger missing until a toggle.
	if !peek && credentialID == "" && h.gormVirtualService != nil {
		if _, err := h.gormVirtualService.SyncProviderModels(r.Context(), providerID); err != nil {
			h.logWarn("Managed virtual model sync fails", "provider_id", providerID, "error", err)
		}
	}
	h.json(w, http.StatusOK, h.attachModelStatuses(r.Context(), instance, credentialID, requestLocale(r), views))
}

// apiProviderModelSetOverride creates or updates the override for one model
// @Summary      Set model override
// @Description  Disables/enables a model, hides/shows it in API listings, adjusts display metadata, or registers a custom model.
// @Tags         Providers
// @Accept       json
// @Produce      json
// @Param        id path string true "Provider ID"
// @Param        model path string true "Model name"
// @Param        body body object{disabled=bool,hidden=bool,custom=bool,display_name=string,capabilities=[]string,input_modalities=[]string,output_modalities=[]string} true "Override"
// @Success      200 {object} models.ModelOverride
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/models/{model} [put]
func (h *Handler) apiProviderModelSetOverride(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("id")
	if _, ok := h.loadVisibleProvider(r.Context(), providerID); !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	var body struct {
		Disabled         *bool    `json:"disabled"`
		Hidden           *bool    `json:"hidden"`
		Custom           *bool    `json:"custom"`
		DisplayName      *string  `json:"display_name"`
		Capabilities     []string `json:"capabilities"`
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
	}
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	modelName := r.PathValue("model")
	if modelName == "" {
		h.jsonErr(w, http.StatusBadRequest, "model name is required")
		return
	}
	override := models.ModelOverride{ProviderID: providerID, Name: modelName}
	if existing, err := h.gormModelInfoService.ListOverrides(r.Context(), providerID); err == nil {
		for _, existingOverride := range existing {
			if existingOverride.Name == modelName {
				override = *existingOverride
				break
			}
		}
	}
	if body.Disabled != nil {
		override.Disabled = *body.Disabled
	}
	if body.Hidden != nil {
		override.Hidden = *body.Hidden
	}
	if body.Custom != nil {
		override.Custom = *body.Custom
	}
	if body.DisplayName != nil {
		override.DisplayName = *body.DisplayName
	}
	if body.Capabilities != nil {
		override.Capabilities = body.Capabilities
	}
	if body.InputModalities != nil {
		override.InputModalities = body.InputModalities
	}
	if body.OutputModalities != nil {
		override.OutputModalities = body.OutputModalities
	}
	if err := h.gormModelInfoService.SetOverride(r.Context(), override); err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Enable/disable flips reshape managed virtual models.
	if _, err := h.gormVirtualService.SyncProviderModels(r.Context(), providerID); err != nil {
		h.logWarn("Managed virtual model sync fails", "provider_id", providerID, "error", err)
	}
	h.logInfo("Model override saved", "provider_id", providerID, "model", modelName)
	h.json(w, http.StatusOK, override)
}

// apiProviderModelDeleteOverride removes the override for one model
// @Summary      Delete model override
// @Description  Removes the override; for custom models this removes the model.
// @Tags         Providers
// @Param        id path string true "Provider ID"
// @Param        model path string true "Model name"
// @Success      204 "No Content"
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/models/{model} [delete]
func (h *Handler) apiProviderModelDeleteOverride(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("id")
	if _, ok := h.loadVisibleProvider(r.Context(), providerID); !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	modelName := r.PathValue("model")
	if err := h.gormModelInfoService.DeleteOverride(r.Context(), providerID, modelName); err != nil {
		h.logError("Model override removal fails", "provider_id", providerID, "model", modelName, "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, err := h.gormVirtualService.SyncProviderModels(r.Context(), providerID); err != nil {
		h.logWarn("Managed virtual model sync fails", "provider_id", providerID, "error", err)
	}
	h.logInfo("Model override removed", "provider_id", providerID, "model", modelName)
	w.WriteHeader(http.StatusNoContent)
}

// discoveryErrorMessage is what the dashboard shows for a failed model list:
// the plugin's own message (it names the key and quotes the upstream), not
// the Go wrapping chain, which goes to the log.
func discoveryErrorMessage(err error) string {
	var providerErr *models.ProviderError
	if errors.As(err, &providerErr) && strings.TrimSpace(providerErr.Message) != "" {
		return providerErr.Message
	}
	var internalErr *models.PluginInternalError
	if errors.As(err, &internalErr) {
		return "plugin failed: " + internalErr.Cause
	}
	return err.Error()
}

// apiProviderModelsRefresh imports the provider model list again. The
// previous list stays live until a new one arrives: a failed fetch keeps
// the stale list cached instead of wiping it and answers 502 with the reason.
// @Summary      Import provider models
// @Description  Fetches the model list from the provider again and tests the new models. On failure the previous list stays cached and the reason comes back as 502.
// @Tags         Providers
// @Produce      json
// @Param        id path string true "Provider ID"
// @Success      200 {object} maintenance.ModelImport
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      502 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/models/refresh [post]
func (h *Handler) apiProviderModelsRefresh(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("id")
	if _, ok := h.loadVisibleProvider(r.Context(), providerID); !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	result, err := h.maintenanceService.ImportModels(r.Context(), providerID)
	if err != nil {
		// The stale list stays in the cache; the caller still learns why the import failed.
		h.logWarn("Model import fails, keeping stale list", "provider_id", providerID, "error", err)
		h.jsonErr(w, http.StatusBadGateway, discoveryErrorMessage(err))
		return
	}
	h.logInfo("Provider models imported", "provider_id", providerID, "count", len(result.Models))
	h.json(w, http.StatusOK, result)
}

// apiProviderVirtualModelsSync ensures one managed virtual model per
// non-empty endpoint group (idempotent, cache-only, no upstream fetch)
// and returns the groups.
// @Summary      Sync provider virtual models
// @Description  Creates missing managed virtual models and refreshes member lists from the cache, then returns the endpoint groups.
// @Tags         Providers
// @Produce      json
// @Param        id path string true "Provider ID"
// @Success      200  {array}  virtual.ProviderVMGroup
// @Failure      401  {object}  models.ErrorResponse
// @Failure      404  {object}  models.ErrorResponse
// @Failure      500  {object}  models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/virtual-models/sync [post]
func (h *Handler) apiProviderVirtualModelsSync(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("id")
	if _, ok := h.loadVisibleProvider(r.Context(), providerID); !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	groups, err := h.gormVirtualService.SyncProviderModels(r.Context(), providerID)
	if err != nil {
		h.logError("Managed virtual model sync fails", "provider_id", providerID, "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if groups == nil {
		groups = []virtual.ProviderVMGroup{}
	}
	h.json(w, http.StatusOK, groups)
}

// apiProviderVirtualModels lists endpoint groups of a provider with their
// managed virtual models. Computed from the cache, no upstream fetch.
// @Summary      List provider virtual-model groups
// @Description  Returns one group per served endpoint with member models and the managed virtual model, if any.
// @Tags         Providers
// @Produce      json
// @Param        id path string true "Provider ID"
// @Success      200 {array} virtual.ProviderVMGroup
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/virtual-models [get]
func (h *Handler) apiProviderVirtualModels(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("id")
	if _, ok := h.loadVisibleProvider(r.Context(), providerID); !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	groups, err := h.gormVirtualService.GroupsForProvider(r.Context(), providerID)
	if err != nil {
		h.logError("Provider virtual model listing fails", "provider_id", providerID, "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if groups == nil {
		groups = []virtual.ProviderVMGroup{}
	}
	h.json(w, http.StatusOK, groups)
}

// apiProviderVirtualSettings reports the switch of a provider's managed virtual models.
// @Summary      Get provider virtual-model settings
// @Description  Reports whether the provider's managed virtual models are on.
// @Tags         Providers
// @Produce      json
// @Param        id path string true "Provider ID"
// @Success      200 {object} virtual.ProviderVirtualSettings
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/virtual-models/settings [get]
func (h *Handler) apiProviderVirtualSettings(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("id")
	if _, ok := h.loadVisibleProvider(r.Context(), providerID); !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	settings, err := h.gormVirtualService.ProviderSettings(r.Context(), providerID)
	if err != nil {
		h.logError("Provider virtual setting read fails", "provider_id", providerID, "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.json(w, http.StatusOK, settings)
}

// apiProviderVirtualSettingsUpdate switches a provider's managed virtual models.
// @Summary      Switch provider virtual models
// @Description  Off deletes the provider's managed virtual models and keeps which were enabled; on rebuilds them with those enabled. Returns the endpoint groups.
// @Tags         Providers
// @Accept       json
// @Produce      json
// @Param        id path string true "Provider ID"
// @Param        body body virtual.ProviderVirtualSettings true "Switch state"
// @Success      200 {array} virtual.ProviderVMGroup
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/virtual-models/settings [put]
func (h *Handler) apiProviderVirtualSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("id")
	if _, ok := h.loadVisibleProvider(r.Context(), providerID); !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "enabled (true or false) is required") {
		return
	}
	if body.Enabled == nil {
		h.jsonErr(w, http.StatusBadRequest, "enabled (true or false) is required")
		return
	}
	groups, err := h.gormVirtualService.SetProviderVirtualModelsEnabled(r.Context(), providerID, *body.Enabled)
	if err != nil {
		h.logError("Provider virtual model switch fails", "provider_id", providerID, "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if groups == nil {
		groups = []virtual.ProviderVMGroup{}
	}
	h.json(w, http.StatusOK, groups)
}

// apiModelTest verifies one model through the type's check_model handler.
// @Summary      Test model
// @Description  Delegates liveness to the plugin check_model handler and reports success and latency. When credential_id is set, probes only that credential and disables the model globally only if every owning enabled credential is unavailable.
// @Tags         Models
// @Accept       json
// @Produce      json
// @Param        body body object{model_id=string,endpoint=string,credential_id=string} true "Full model id (provider/model), optional probe endpoint, and optional credential id"
// @Success      200 {object} object{ok=bool,latency_ms=int,error=string,response=string,quota_exceeded=bool,code=string,summary=string,proxy=string,disabled=bool}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/models/test [post]
func (h *Handler) apiModelTest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ModelID      string `json:"model_id"`
		Endpoint     string `json:"endpoint"`
		CredentialID string `json:"credential_id"`
	}
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	if body.ModelID == "" {
		h.jsonErr(w, http.StatusBadRequest, "model_id is required")
		return
	}
	modelID := models.ModelId(body.ModelID)
	providerID, modelName, parseErr := modelID.Parse()
	if parseErr != nil {
		h.jsonErr(w, http.StatusBadRequest, parseErr.Error())
		return
	}
	if body.CredentialID != "" {
		cred, err := h.gormCredentialService.Get(r.Context(), body.CredentialID)
		if err != nil {
			h.jsonErr(w, http.StatusNotFound, "credential not found")
			return
		}
		if cred.ProviderID != providerID {
			h.jsonErr(w, http.StatusBadRequest, "credential does not belong to this provider")
			return
		}
	}
	result := h.routerService.TestModelForCredential(r.Context(), modelID, body.Endpoint, body.CredentialID)
	disabled := false
	if body.CredentialID != "" {
		if h.gormModelInfoService != nil {
			if saveErr := h.gormModelInfoService.SaveModelCheck(r.Context(), modelinfo.ModelCheckRecord{
				ProviderID:   providerID,
				ModelName:    modelName,
				CredentialID: body.CredentialID,
				OK:           result.OK,
				LatencyMs:    result.Latency,
				Code:         result.Code,
				Summary:      result.Summary,
				Error:        result.Error,
			}); saveErr != nil {
				h.logWarn("Model check state save fails", "provider_id", providerID, "model", body.ModelID, "credential_id", body.CredentialID, "error", saveErr)
			}
		}
		if result.OK && h.metersService != nil {
			h.metersService.UnblockModel(providerID, body.CredentialID, modelName)
		}
		if !result.OK && result.ModelUnavailable() {
			if instance, err := h.gormProviderService.Get(r.Context(), providerID); err == nil {
				if enabled, _ := instance.Config["disable_failed_models"].(bool); enabled && h.gormModelInfoService != nil {
					if views, err := h.gormModelInfoService.PeekMergedView(r.Context(), providerID); err == nil {
						statuses := h.resolveProviderModelStatuses(r.Context(), providerID, instance.TypeKey, "", requestLocale(r), views)
						if statuses[modelName].State == modelStatusUnavailable {
							if disableErr := h.gormModelInfoService.DisableModel(r.Context(), providerID, modelName); disableErr != nil {
								h.logError("Model auto-disable fails", "provider_id", providerID, "model", body.ModelID, "error", disableErr)
							} else {
								disabled = true
								if h.gormVirtualService != nil {
									if _, syncErr := h.gormVirtualService.SyncProviderModels(r.Context(), providerID); syncErr != nil {
										h.logWarn("Managed virtual model sync fails", "provider_id", providerID, "error", syncErr)
									}
								}
							}
						}
					}
				}
			}
		}
	} else if h.maintenanceService != nil {
		h.maintenanceService.ObserveModelCheck(r.Context(), modelID, body.Endpoint, result)
	}
	if !result.OK && !result.Skipped() {
		arguments := []any{"model", body.ModelID, "endpoint", body.Endpoint, "error", result.Error}
		if body.CredentialID != "" {
			arguments = append(arguments, "credential_id", body.CredentialID)
		}
		if result.Proxy != "" {
			arguments = append(arguments, "proxy_url", result.Proxy)
		}
		h.logWarn("Model probe fails", arguments...)
	}
	h.json(w, http.StatusOK, struct {
		OK            bool   `json:"ok"`
		Latency       int64  `json:"latency_ms"`
		Error         string `json:"error,omitempty"`
		Response      string `json:"response,omitempty"`
		QuotaExceeded bool   `json:"quota_exceeded,omitempty"`
		Code          string `json:"code,omitempty"`
		Summary       string `json:"summary,omitempty"`
		Proxy         string `json:"proxy,omitempty"`
		Disabled      bool   `json:"disabled,omitempty"`
	}{
		OK:            result.OK,
		Latency:       result.Latency,
		Error:         result.Error,
		Response:      result.Response,
		QuotaExceeded: result.QuotaExceeded,
		Code:          result.Code,
		Summary:       result.Summary,
		Proxy:         result.Proxy,
		Disabled:      disabled,
	})
}
