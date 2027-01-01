package v1

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

func normalizeGoogleModelID(raw string) models.ModelId {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "models/")
	return models.ModelId(trimmed)
}

func parseGoogleModelAction(rawPath string) (models.ModelId, string, bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(rawPath), "models/")
	suffixes := []string{
		":generateContent",
		":streamGenerateContent",
		":countTokens",
		":embedContent",
		":batchEmbedContents",
	}
	for _, suffix := range suffixes {
		if prefix, found := strings.CutSuffix(trimmed, suffix); found {
			if prefix == "" {
				return "", "", false
			}
			return models.ModelId(prefix), strings.TrimPrefix(suffix, ":"), true
		}
	}
	return "", "", false
}

func isGoogleSSE(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("alt")), "sse")
}

func (h *Handler) googleModelAction(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	modelID, action, ok := parseGoogleModelAction(r.PathValue("path"))
	if !ok {
		h.logValidationFailure(r, "", apierrors.CodeNotFound)
		h.writeCompatError(w, r, http.StatusNotFound, apierrors.CodeNotFound, "unknown model action", nil)
		return
	}
	switch action {
	case "generateContent":
		h.googleGenerateContent(w, r, grant, modelID, false)
	case "streamGenerateContent":
		h.googleStreamGenerateContent(w, r, grant, modelID, false)
	case "countTokens":
		h.googleCountTokens(w, r, grant, modelID)
	case "embedContent":
		h.googleEmbedContent(w, r, grant, modelID)
	case "batchEmbedContents":
		h.googleBatchEmbedContents(w, r, grant, modelID)
	}
}

func (h *Handler) googleGenerateContent(w http.ResponseWriter, r *http.Request, grant *models.Grant, modelID models.ModelId, wrapInternal bool) {
	start := time.Now()
	var request models.GoogleGenerateContentRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeCompatDecodeError(w, r, err)
		return
	}
	h.executeGoogleGenerateContent(w, r, grant, modelID, &request, start, wrapInternal)
}

func (h *Handler) executeGoogleGenerateContent(w http.ResponseWriter, r *http.Request, grant *models.Grant, modelID models.ModelId, request *models.GoogleGenerateContentRequest, start time.Time, wrapInternal bool) {
	chatRequest, err := request.ToChat(modelID, false)
	if err != nil {
		h.logValidationFailure(r, modelID, apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, err.Error(), nil)
		return
	}
	if deny := authorizeModel(grant, chatRequest.Model); deny != nil {
		h.logDenyFailure(r, chatRequest.Model, deny)
		h.writeCompatError(w, r, deny.status, deny.code, deny.message, deny.parameter)
		return
	}
	response, err := h.router.Complete(r.Context(), chatRequest, grant)
	duration := time.Since(start)
	var usage *models.ChatCompletionUsage
	if err == nil && response != nil {
		usage = &response.Usage
	}
	h.recordRouteMetric(r.Context(), start, answeredModel(chatRequest.Model, response), grant, duration, err, usage)
	if err != nil {
		h.logRouterFailure(r, chatRequest.Model, err)
		h.handleCompatRouterError(w, r, err)
		return
	}
	converted := models.GoogleGenerateContentResponseFromChat(response, response.Model)
	if wrapInternal {
		h.writeJSON(w, http.StatusOK, &models.GoogleInternalResponse{Response: converted})
		return
	}
	h.writeJSON(w, http.StatusOK, converted)
}

func (h *Handler) googleStreamGenerateContent(w http.ResponseWriter, r *http.Request, grant *models.Grant, modelID models.ModelId, wrapInternal bool) {
	start := time.Now()
	var request models.GoogleGenerateContentRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeCompatDecodeError(w, r, err)
		return
	}
	h.executeGoogleStreamGenerateContent(w, r, grant, modelID, &request, start, wrapInternal)
}

func (h *Handler) executeGoogleStreamGenerateContent(w http.ResponseWriter, r *http.Request, grant *models.Grant, modelID models.ModelId, request *models.GoogleGenerateContentRequest, start time.Time, wrapInternal bool) {
	chatRequest, err := request.ToChat(modelID, true)
	if err != nil {
		h.logValidationFailure(r, modelID, apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, err.Error(), nil)
		return
	}
	if deny := authorizeModel(grant, chatRequest.Model); deny != nil {
		h.logDenyFailure(r, chatRequest.Model, deny)
		h.writeCompatError(w, r, deny.status, deny.code, deny.message, deny.parameter)
		return
	}
	sse := isGoogleSSE(r)
	var stream *httpkit.StreamWriter
	var ok bool
	if sse {
		stream, ok = httpkit.NewStreamWriter(w)
	} else {
		stream, ok = httpkit.NewJSONStreamWriter(w)
	}
	if !ok {
		if h.logger != nil {
			h.logger.Error("Streaming not supported",
				"endpoint", endpointFromRequest(r),
				"code", apierrors.CodeServerError,
				"model", string(chatRequest.Model))
		}
		h.writeCompatError(w, r, http.StatusInternalServerError, apierrors.CodeServerError, "streaming is not supported by this server", nil)
		return
	}
	translatedWriter := newGoogleStreamWriter(stream, stream, chatRequest.Model.String(), sse, wrapInternal)
	tap := NewStreamMetricsTap(translatedWriter, stream)
	err = h.router.CompleteStream(r.Context(), chatRequest, tap, grant)
	if err != nil && !stream.Started() {
		h.recordRouteMetric(r.Context(), start, chatRequest.Model, grant, time.Since(start), err, nil)
		h.logRouterFailure(r, chatRequest.Model, err)
		h.handleCompatRouterError(w, r, err)
		return
	}
	if err != nil {
		h.logStreamFailure(r, chatRequest.Model, err)
		translatedWriter.writeStreamError(err)
	} else {
		_ = translatedWriter.Finish()
	}
	h.recordStreamMetric(r, start, tap.Model(chatRequest.Model), grant, err, tap.Usage())
}

func (h *Handler) googleCountTokens(w http.ResponseWriter, r *http.Request, grant *models.Grant, modelID models.ModelId) {
	var request models.GoogleCountTokensRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeCompatDecodeError(w, r, err)
		return
	}
	h.executeGoogleCountTokens(w, r, grant, modelID, request.EffectiveRequest())
}

func (h *Handler) executeGoogleCountTokens(w http.ResponseWriter, r *http.Request, grant *models.Grant, modelID models.ModelId, request *models.GoogleGenerateContentRequest) {
	chatRequest, err := request.ToChat(modelID, false)
	if err != nil {
		h.logValidationFailure(r, modelID, apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, err.Error(), nil)
		return
	}
	if deny := authorizeModel(grant, chatRequest.Model); deny != nil {
		h.logDenyFailure(r, chatRequest.Model, deny)
		h.writeCompatError(w, r, deny.status, deny.code, deny.message, deny.parameter)
		return
	}
	h.writeJSON(w, http.StatusOK, models.GoogleCountTokensResponse{
		TotalTokens: models.EstimateInputTokens(chatRequest.InputTexts()) + chatRequest.EstimateAttachmentTokens(),
	})
}

func (h *Handler) googleEmbedContent(w http.ResponseWriter, r *http.Request, grant *models.Grant, modelID models.ModelId) {
	start := time.Now()
	var request models.GoogleEmbedContentRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeCompatDecodeError(w, r, err)
		return
	}
	text, err := googleEmbedText(request.Content)
	if err != nil {
		h.logValidationFailure(r, modelID, apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, err.Error(), nil)
		return
	}
	if deny := authorizeModel(grant, modelID); deny != nil {
		h.logDenyFailure(r, modelID, deny)
		h.writeCompatError(w, r, deny.status, deny.code, deny.message, deny.parameter)
		return
	}
	embedRequest := &models.EmbeddingsRequest{
		Model:      modelID,
		Input:      []string{text},
		Dimensions: request.OutputDimensionality,
	}
	response, err := h.router.Embed(r.Context(), embedRequest, grant)
	h.recordRouteMetric(r.Context(), start, modelID, grant, time.Since(start), err, embeddingsUsage(response))
	if err != nil {
		h.logRouterFailure(r, modelID, err)
		h.handleCompatRouterError(w, r, err)
		return
	}
	var values []float64
	if response != nil && len(response.Data) > 0 {
		values = response.Data[0].Values
	}
	if values == nil {
		values = []float64{}
	}
	h.writeJSON(w, http.StatusOK, models.GoogleEmbedContentResponse{
		Embedding: models.GoogleContentEmbedding{Values: values},
	})
}

func (h *Handler) googleBatchEmbedContents(w http.ResponseWriter, r *http.Request, grant *models.Grant, modelID models.ModelId) {
	start := time.Now()
	var request models.GoogleBatchEmbedContentsRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeCompatDecodeError(w, r, err)
		return
	}
	if len(request.Requests) == 0 {
		h.logValidationFailure(r, modelID, apierrors.CodeInvalidRequest)
		h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, "requests must not be empty", stringPointer("requests"))
		return
	}
	inputs := make([]string, 0, len(request.Requests))
	dimensions := 0
	for index, item := range request.Requests {
		if item.Model != "" && normalizeGoogleModelID(item.Model) != modelID {
			h.logValidationFailure(r, modelID, apierrors.CodeInvalidRequest)
			h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, "all requests in batchEmbedContents must target the same model", stringPointer("requests"))
			return
		}
		if item.OutputDimensionality > 0 && dimensions == 0 {
			dimensions = item.OutputDimensionality
		}
		text, err := googleEmbedText(item.Content)
		if err != nil {
			h.logValidationFailure(r, modelID, apierrors.CodeInvalidRequest)
			h.writeCompatError(w, r, http.StatusBadRequest, apierrors.CodeInvalidRequest, fmt.Sprintf("requests[%d]: %v", index, err), nil)
			return
		}
		inputs = append(inputs, text)
	}
	if deny := authorizeModel(grant, modelID); deny != nil {
		h.logDenyFailure(r, modelID, deny)
		h.writeCompatError(w, r, deny.status, deny.code, deny.message, deny.parameter)
		return
	}
	embedRequest := &models.EmbeddingsRequest{
		Model:      modelID,
		Input:      inputs,
		Dimensions: dimensions,
	}
	response, err := h.router.Embed(r.Context(), embedRequest, grant)
	h.recordRouteMetric(r.Context(), start, modelID, grant, time.Since(start), err, embeddingsUsage(response))
	if err != nil {
		h.logRouterFailure(r, modelID, err)
		h.handleCompatRouterError(w, r, err)
		return
	}
	embeddings := make([]models.GoogleContentEmbedding, 0)
	if response != nil {
		embeddings = make([]models.GoogleContentEmbedding, 0, len(response.Data))
		for _, item := range response.Data {
			values := item.Values
			if values == nil {
				values = []float64{}
			}
			embeddings = append(embeddings, models.GoogleContentEmbedding{Values: values})
		}
	}
	h.writeJSON(w, http.StatusOK, models.GoogleBatchEmbedContentsResponse{Embeddings: embeddings})
}

func googleEmbedText(content models.GoogleContent) (string, error) {
	var texts []string
	for _, part := range content.Parts {
		if part.InlineData != nil || part.FileData != nil || part.FunctionCall != nil || part.FunctionResponse != nil {
			return "", apierrors.ErrInputNotSupported
		}
		if strings.TrimSpace(part.Text) != "" {
			texts = append(texts, part.Text)
		}
	}
	if len(texts) == 0 {
		return "", apierrors.ErrInputNotSupported
	}
	return strings.Join(texts, "\n"), nil
}

func (h *Handler) googleListModels(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	records := h.collectVisibleModels(r, grant)
	output := make([]models.GoogleModelEntry, 0, len(records))
	for _, record := range records {
		output = append(output, googleModelEntryFromRecord(record.entry, record.endpoints))
	}
	h.writeJSON(w, http.StatusOK, models.GoogleModelListResponse{Models: output})
}

func (h *Handler) googleRetrieveModel(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	modelPath := strings.TrimPrefix(strings.TrimSuffix(r.PathValue("path"), "/"), "models/")
	if modelPath == "" {
		h.googleListModels(w, r, grant)
		return
	}
	lookup, ok := h.lookupVisibleModel(w, r, grant, modelPath)
	if !ok {
		return
	}
	h.writeJSON(w, http.StatusOK, googleModelEntryFromRecord(lookup.entry, lookup.endpoints))
}

func googleModelEntryFromRecord(entry models.ModelEntry, endpoints []string) models.GoogleModelEntry {
	displayName := entry.Name
	if displayName == "" {
		displayName = entry.ID
	}
	return models.GoogleModelEntry{
		Name:                       "models/" + entry.ID,
		DisplayName:                displayName,
		Description:                entry.Description,
		InputTokenLimit:            entry.ContextLength,
		OutputTokenLimit:           entry.MaxCompletionTokens,
		SupportedGenerationMethods: googleSupportedGenerationMethods(endpoints),
	}
}

func googleSupportedGenerationMethods(endpoints []string) []string {
	var methods []string
	if len(endpoints) == 0 || slices.Contains(endpoints, models.EndpointChatCompletions) {
		methods = append(methods, "generateContent", "countTokens")
	}
	if slices.Contains(endpoints, models.EndpointEmbeddings) {
		methods = append(methods, "embedContent", "batchEmbedContents")
	}
	return methods
}
