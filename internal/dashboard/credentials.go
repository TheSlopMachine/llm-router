package dashboard

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

type credentialView struct {
	ID             string     `json:"id"`
	ProviderID     string     `json:"provider_id"`
	ProviderName   string     `json:"provider_name"`
	Label          string     `json:"label"`
	IsExpired      bool       `json:"is_expired"`
	Disabled       bool       `json:"disabled"`
	DisabledBy     string     `json:"disabled_by,omitempty"`
	DisabledReason string     `json:"disabled_reason,omitempty"`
	DisabledAt     *time.Time `json:"disabled_at,omitempty"`
	// Blocks close the credential, or single models of it, for a time.
	// Exhausted limits are in the meters.
	Blocks       []luaplugin.Block `json:"blocks"`
	Order        int               `json:"order,omitempty"`
	RequestCount int64             `json:"request_count"`
	SuccessCount int64             `json:"success_count"`
	ExpiresAt    *time.Time        `json:"expires_at,omitempty"`
	UpdatedAt    time.Time         `json:"updated_at"`
	// Billing is how requests on the credential are paid.
	Billing string `json:"billing" enums:"metered,prepaid,free,subscription"`
	// Status is the status line the plugin set for the credential.
	Status *statusView `json:"status,omitempty"`
}

// isTerminalAccountBlock reports whether a block is a terminal error of the
// whole credential (not scoped to a model or group, and not a transient pause).
func isTerminalAccountBlock(block luaplugin.Block) bool {
	if block.Model != "" || block.Group != "" {
		return false
	}
	switch block.Code {
	case "authentication_error", "payment_required", "permission_denied":
		return true
	default:
		return false
	}
}

// toCredentialView renders a credential of owner, which is nil when the
// provider is gone.
func (h *Handler) toCredentialView(r *http.Request, credential *models.Credential, owner *models.ProviderInstance) credentialView {
	view := credentialView{
		ID:             credential.ID,
		ProviderID:     credential.ProviderID,
		Label:          credential.Label,
		IsExpired:      credential.IsExpired(),
		Disabled:       credential.Disabled,
		DisabledBy:     credential.DisabledBy,
		DisabledReason: credential.DisabledReason,
		DisabledAt:     credential.DisabledAt,
		Order:          credential.Order,
		RequestCount:   credential.RequestCount,
		SuccessCount:   credential.SuccessCount,
		ExpiresAt:      credential.ExpiresAt,
		UpdatedAt:      credential.UpdatedAt,
		Billing:        cmp.Or(credential.Billing, luaplugin.BillingMetered),
		Blocks:         []luaplugin.Block{},
	}
	if owner != nil {
		view.ProviderName = owner.Name
		if h.luaService != nil {
			view.Billing = h.luaService.CredentialBilling(owner.TypeKey, credential)
		}
		view.Status = h.pluginStatus(owner.TypeKey, credential.StatusJSON, requestLocale(r))
	}
	if h.metersService != nil {
		for _, block := range h.metersService.Blocks(credential.ProviderID, credential.ID) {
			if isTerminalAccountBlock(block) {
				view.Blocks = append(view.Blocks, block)
			}
		}
	}
	return view
}

// apiCredentialsList lists all credentials
// @Summary      List credentials
// @Description  Returns all stored provider credentials.
// @Tags         Credentials
// @Produce      json
// @Param        locale query string false "Locale"
// @Success      200 {array} credentialView
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/credentials [get]
func (h *Handler) apiCredentialsList(w http.ResponseWriter, r *http.Request) {
	providers, _ := h.gormProviderService.List(r.Context())
	owners := make(map[string]*models.ProviderInstance, len(providers))
	for _, provider := range providers {
		owners[provider.ID] = provider
	}
	credentials, err := h.gormCredentialService.ListAll(r.Context())
	if err != nil {
		h.logError("Credential listing fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]credentialView, len(credentials))
	for i, credential := range credentials {
		out[i] = h.toCredentialView(r, credential, owners[credential.ProviderID])
	}
	h.json(w, http.StatusOK, out)
}

// apiCredentialsCreate saves a credential from single-step schema data.
// @Summary      Create credential
// @Description  Validates and stores a credential for a provider.
// @Tags         Credentials
// @Accept       json
// @Produce      json
// @Param        body body object{provider_id=string,label=string,data=object} true "Credential details"
// @Success      200 {object} object{id=string,provider_id=string,provider_name=string,label=string,is_expired=bool,expires_at=string,updated_at=string}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/credentials [post]
func (h *Handler) apiCredentialsCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProviderID string         `json:"provider_id"`
		Label      string         `json:"label"`
		Data       map[string]any `json:"data"`
	}
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	if body.ProviderID == "" {
		h.jsonErr(w, http.StatusBadRequest, "provider_id is required")
		return
	}
	provider, ok := h.loadVisibleProvider(r.Context(), body.ProviderID)
	if !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	label := body.Label
	if label == "" {
		label = buildAutoCredentialLabel(provider.Name, body.Data)
	}
	credential, err := h.gormCredentialService.Add(r.Context(), credential.AddOptions{
		ProviderID: body.ProviderID,
		Label:      label,
		Data:       body.Data,
	})
	if err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.luaService != nil && h.luaService.ModelsPerCredential(provider.TypeKey) && h.gormModelInfoService != nil {
		if invalidateErr := h.gormModelInfoService.InvalidateProvider(r.Context(), body.ProviderID); invalidateErr != nil {
			h.logWarn("Model cache invalidate fails", "provider_id", body.ProviderID, "error", invalidateErr)
		}
	}
	h.logInfo("Credential created", "credential_id", credential.ID, "provider_id", body.ProviderID)
	h.json(w, http.StatusOK, h.toCredentialView(r, credential, provider))
}

// apiCredentialsUpdate edits label, enable/disable state or data of a credential
// @Summary      Update credential
// @Description  Renames, enables/disables or replaces the data of a stored credential.
// @Tags         Credentials
// @Accept       json
// @Produce      json
// @Param        id path string true "Credential ID"
// @Param        body body object{label=string,disabled=bool,data=object} true "Fields to update"
// @Success      200 {object} object{id=string,provider_id=string,provider_name=string,label=string,is_expired=bool,disabled=bool,order=int,updated_at=string}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/credentials/{id} [put]
func (h *Handler) apiCredentialsUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Label    *string        `json:"label"`
		Disabled *bool          `json:"disabled"`
		Data     map[string]any `json:"data"`
	}
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	if body.Label == nil && body.Disabled == nil && body.Data == nil {
		h.jsonErr(w, http.StatusBadRequest, "nothing to update")
		return
	}
	if err := h.gormCredentialService.UpdateDetails(r.Context(), id, body.Label, body.Disabled, body.Data); err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	credential, err := h.gormCredentialService.Get(r.Context(), id)
	if err != nil {
		h.jsonErr(w, http.StatusNotFound, "credential not found")
		return
	}
	if err := h.reopenCredential(r.Context(), credential, body.Data != nil, body.Disabled != nil && !*body.Disabled); err != nil {
		h.logError("Credential reopen fails", "credential_id", id, "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if body.Disabled != nil {
		h.logInfo("Credential admin state changed", "credential_id", id, "disabled", *body.Disabled)
	} else {
		h.logInfo("Credential updated", "credential_id", id)
	}
	owner, err := h.gormProviderService.Get(r.Context(), credential.ProviderID)
	if err != nil {
		owner = nil
	}
	h.json(w, http.StatusOK, h.toCredentialView(r, credential, owner))
}

// reopenCredential ends what closes a credential after a person changed it.
// Other data can belong to another account, so its limits and checks go as well.
func (h *Handler) reopenCredential(ctx context.Context, credential *models.Credential, replaced, enabled bool) error {
	switch {
	case replaced:
		if h.metersService != nil {
			if err := h.metersService.ForgetCredentials(ctx, []string{credential.ID}); err != nil {
				return err
			}
		}
		if h.gormModelInfoService != nil {
			if err := h.gormModelInfoService.ForgetModelChecksForCredentials(ctx, []string{credential.ID}); err != nil {
				return err
			}
			if h.luaService != nil {
				if owner, err := h.gormProviderService.Get(ctx, credential.ProviderID); err == nil && h.luaService.ModelsPerCredential(owner.TypeKey) {
					if invalidateErr := h.gormModelInfoService.InvalidateProvider(ctx, credential.ProviderID); invalidateErr != nil {
						h.logWarn("Model cache invalidate fails", "provider_id", credential.ProviderID, "error", invalidateErr)
					}
				}
			}
		}
	case enabled && h.metersService != nil:
		h.metersService.Unblock(credential.ProviderID, credential.ID)
	}
	return nil
}

// apiCredentialsTest verifies a credential through the provider's check_health
// handler. Explicit unhealthy disables the credential at once; types without
// the handler report unsupported and run nothing. A healthy key opens again:
// a person tests it after fixing what closed it. Background tests do not do
// that, because they follow a failure.
// @Summary      Test credential
// @Description  Runs the provider check_health handler for this credential and reports the verdict.
// @Tags         Credentials
// @Accept       json
// @Produce      json
// @Param        id path string true "Credential ID"
// @Param        body body object{model=string} false "Optional model override"
// @Success      200 {object} object{ok=bool,latency_ms=int,error=string,response=string,quota_exceeded=bool,code=string,summary=string,proxy=string}
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/credentials/{id}/test [post]
func (h *Handler) apiCredentialsTest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	credential, err := h.gormCredentialService.Get(r.Context(), id)
	if err != nil {
		h.jsonErr(w, http.StatusNotFound, "credential not found")
		return
	}
	var body struct {
		Model string `json:"model"`
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxDashboardJSONBytes)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				h.jsonErr(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
		}
	}
	result := h.routerService.TestCredential(r.Context(), credential.ProviderID, id, body.Model)
	if !result.OK {
		arguments := []any{"credential_id", id, "provider_id", credential.ProviderID, "error", result.Error}
		if result.Proxy != "" {
			arguments = append(arguments, "proxy_url", result.Proxy)
		}
		h.logWarn("Credential probe fails", arguments...)
	} else if h.metersService != nil {
		h.metersService.Unblock(credential.ProviderID, id)
	}
	h.json(w, http.StatusOK, result)
}

// apiCredentialsDelete deletes a credential
// @Summary      Delete credential
// @Description  Removes a stored credential.
// @Tags         Credentials
// @Produce      json
// @Param        id path string true "Credential ID"
// @Success      204 "No Content"
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/credentials/{id} [delete]
func (h *Handler) apiCredentialsDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.gormCredentialService.Delete(r.Context(), id); err != nil {
		h.logError("Credential deletion fails", "credential_id", id, "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.logInfo("Credential deleted", "credential_id", id)
	w.WriteHeader(http.StatusNoContent)
}

// apiModels fetches models for providers
// @Summary      Get models by providers
// @Description  Fetches available models and their metadata for specified providers.
// @Tags         Models
// @Produce      json
// @Param        provider_ids query []string true "Provider IDs" collectionFormat(multi)
// @Success      200 {object} object{providers=[]object{provider_id=string,provider_name=string,provider_type=string,models=[]string,model_info=[]models.ModelInfo,error=string}}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/models [get]
func (h *Handler) apiModels(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	providerIDs := r.Form["provider_ids"]
	if len(providerIDs) == 0 {
		h.jsonErr(w, http.StatusBadRequest, "no provider_ids provided")
		return
	}

	type ProviderModels struct {
		ProviderID   string             `json:"provider_id"`
		ProviderName string             `json:"provider_name"`
		ProviderType string             `json:"provider_type"`
		Models       []string           `json:"models,omitempty"`
		ModelInfo    []models.ModelInfo `json:"model_info,omitempty"`
		Error        string             `json:"error,omitempty"`
	}

	results := make([]ProviderModels, len(providerIDs))
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	runBounded(len(providerIDs), maxConcurrentStoreFetches, func(index int) {
		currentProviderID := providerIDs[index]
		provider, err := h.gormProviderService.Get(ctx, currentProviderID)
		if err != nil {
			results[index] = ProviderModels{ProviderID: currentProviderID, Error: "provider not found"}
			return
		}

		providerModels := ProviderModels{
			ProviderID:   provider.ID,
			ProviderName: provider.Name,
			ProviderType: provider.TypeKey,
		}

		modelInfos, err := h.gormModelInfoService.GetModelInfos(ctx, currentProviderID)
		if err != nil {
			h.logWarn("Model discovery fails", "provider_id", currentProviderID, "error", err)
			providerModels.Error = err.Error()
		} else {
			providerModels.ModelInfo = modelInfos

			providerModels.Models = make([]string, len(modelInfos))
			for i, model := range modelInfos {
				providerModels.Models[i] = model.Name
			}
		}

		results[index] = providerModels
	})
	h.json(w, http.StatusOK, map[string]any{"providers": results})
}
