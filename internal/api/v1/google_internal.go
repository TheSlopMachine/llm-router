package v1

import (
	"net/http"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// InternalGooglePaths lists the Code Assist (/v1internal:*) paths mounted on
// both the public and private API muxes.
func InternalGooglePaths() []string {
	return []string{
		"/v1internal:generateContent",
		"/v1internal:streamGenerateContent",
		"/v1internal:countTokens",
		"/v1internal:loadCodeAssist",
		"/v1internal:fetchAvailableModels",
	}
}

func (h *Handler) googleInternalGenerateContent(w http.ResponseWriter, r *http.Request, token *models.RouterToken) {
	start := time.Now()
	var envelope models.GoogleInternalRequest
	if err := decodeJSONBody(w, r, &envelope); err != nil {
		h.writeCompatDecodeError(w, r, err)
		return
	}
	modelID := normalizeGoogleModelID(envelope.Model)
	if modelID == "" {
		h.logValidationFailure(r, "", apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, "missing required field 'model'", stringPointer("model"))
		return
	}
	if envelope.Request == nil {
		h.logValidationFailure(r, modelID, apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, "missing required field 'request'", stringPointer("request"))
		return
	}
	h.executeGoogleGenerateContent(w, r, token, modelID, envelope.Request, start, true)
}

func (h *Handler) googleInternalStreamGenerateContent(w http.ResponseWriter, r *http.Request, token *models.RouterToken) {
	start := time.Now()
	var envelope models.GoogleInternalRequest
	if err := decodeJSONBody(w, r, &envelope); err != nil {
		h.writeCompatDecodeError(w, r, err)
		return
	}
	modelID := normalizeGoogleModelID(envelope.Model)
	if modelID == "" {
		h.logValidationFailure(r, "", apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, "missing required field 'model'", stringPointer("model"))
		return
	}
	if envelope.Request == nil {
		h.logValidationFailure(r, modelID, apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, "missing required field 'request'", stringPointer("request"))
		return
	}
	h.executeGoogleStreamGenerateContent(w, r, token, modelID, envelope.Request, start, true)
}

func (h *Handler) googleInternalCountTokens(w http.ResponseWriter, r *http.Request, token *models.RouterToken) {
	var envelope models.GoogleInternalCountTokensRequest
	if err := decodeJSONBody(w, r, &envelope); err != nil {
		h.writeCompatDecodeError(w, r, err)
		return
	}
	if envelope.Request == nil {
		h.logValidationFailure(r, "", apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, "missing required field 'request'", stringPointer("request"))
		return
	}
	rawModel := envelope.Model
	if rawModel == "" {
		rawModel = envelope.Request.Model
	}
	modelID := normalizeGoogleModelID(rawModel)
	if modelID == "" {
		h.logValidationFailure(r, "", apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, "missing required field 'model'", stringPointer("model"))
		return
	}
	h.executeGoogleCountTokens(w, r, token, modelID, envelope.Request)
}

func (h *Handler) googleInternalLoadCodeAssist(w http.ResponseWriter, r *http.Request, _ *models.RouterToken) {
	h.writeJSON(w, http.StatusOK, models.GoogleInternalLoadCodeAssistResponse{
		CloudAICompanionProject: "llm-router",
		CurrentTier: &models.GoogleInternalUserTier{
			ID:   "standard-tier",
			Name: "Standard",
		},
	})
}

func (h *Handler) googleInternalFetchAvailableModels(w http.ResponseWriter, r *http.Request, token *models.RouterToken) {
	records := h.collectVisibleModels(r, token)
	available := make(map[string]models.GoogleInternalAvailableModel, len(records))
	for _, record := range records {
		displayName := record.entry.Name
		if displayName == "" {
			displayName = record.entry.ID
		}
		available[record.entry.ID] = models.GoogleInternalAvailableModel{
			DisplayName: displayName,
			MaxTokens:   record.entry.MaxCompletionTokens,
		}
	}
	h.writeJSON(w, http.StatusOK, models.GoogleInternalAvailableModelsResponse{Models: available})
}
