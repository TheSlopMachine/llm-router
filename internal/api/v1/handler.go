// Package v1 implements the OpenAI-compatible /v1/... API endpoints.
//
// Incoming requests are:
//  1. Authenticated via the Internal Token Service
//  2. Validated against the token's rules (allowed models)
//  3. Routed to the appropriate provider by the Router Service
//  4. Translated back to OpenAI-compatible responses
package v1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/dialogue"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/accounting"
	"github.com/TheSlopMachine/llm-router/internal/services/blobstore"
	"github.com/TheSlopMachine/llm-router/internal/services/budgets"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
	"github.com/TheSlopMachine/llm-router/internal/services/token"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

// Handler holds the dependencies for the v1 API.
type Handler struct {
	tokens         *token.GormService
	router         *router.Service
	accounting     *accounting.Service
	budgets        *budgets.Service
	providerSvc    *provider.GormService
	modelInfoSvc   *modelinfo.GormService
	virtualSvc     *virtual.GormService
	blobStore      *blobstore.Store
	maxUploadBytes func(ctx context.Context) (int64, error)
	logger         *slog.Logger
}

// RegisterPeer registers the routes members of a router network may call:
// the stateless pipeline routes only. Responses, threads, assistants and
// batches store records on the node that runs them, so peers never reach
// them; the origin converts those requests to chat before they leave it.
func (h *Handler) RegisterPeer(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/chat/completions", h.auth(h.chatCompletions))
	mux.HandleFunc("POST /v1/embeddings", h.auth(h.embeddings))
	mux.HandleFunc("POST /v1/images/generations", h.auth(h.imageGenerations))
	mux.HandleFunc("POST /v1/images/edits", h.auth(h.imageEdits))
	mux.HandleFunc("POST /v1/images/variations", h.auth(h.imageVariations))
	mux.HandleFunc("POST /v1/audio/transcriptions", h.auth(h.audioTranscriptions))
	mux.HandleFunc("POST /v1/audio/translations", h.auth(h.audioTranslations))
	mux.HandleFunc("POST /v1/audio/speech", h.auth(h.audioSpeech))
	mux.HandleFunc("POST /v1/moderations", h.auth(h.moderations))
	mux.HandleFunc("POST /v1/videos", h.auth(h.submitVideo))
	mux.HandleFunc("GET /v1/videos/{jobId}", h.auth(h.pollVideo))
	mux.HandleFunc("GET /v1/videos/{jobId}/content", h.auth(h.videoContent))
	mux.HandleFunc("/", h.notFound)
}

// Register mounts all /v1 routes onto mux. Every route requires a valid
// router token: discovery endpoints included, so anonymous listing can no
// longer leak provider inventory.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/chat/completions", h.auth(h.chatCompletions))
	mux.HandleFunc("POST /v1/completions", h.auth(h.legacyCompletions))
	mux.HandleFunc("POST /v1/audio/transcriptions", h.auth(h.audioTranscriptions))
	mux.HandleFunc("POST /v1/audio/translations", h.auth(h.audioTranslations))
	mux.HandleFunc("POST /v1/audio/speech", h.auth(h.audioSpeech))
	mux.HandleFunc("POST /v1/images/generations", h.auth(h.imageGenerations))
	mux.HandleFunc("POST /v1/images/edits", h.auth(h.imageEdits))
	mux.HandleFunc("POST /v1/images/variations", h.auth(h.imageVariations))
	mux.HandleFunc("POST /v1/embeddings", h.auth(h.embeddings))
	mux.HandleFunc("POST /v1/moderations", h.auth(h.moderations))
	mux.HandleFunc("POST /v1/videos", h.auth(h.submitVideo))
	mux.HandleFunc("GET /v1/videos/models", h.auth(h.listVideoModels))
	mux.HandleFunc("GET /v1/videos/{jobId}", h.auth(h.pollVideo))
	mux.HandleFunc("GET /v1/videos/{jobId}/content", h.auth(h.videoContent))
	mux.HandleFunc("POST /v1/messages", h.auth(h.anthropicMessages))
	mux.HandleFunc("POST /v1/messages/count_tokens", h.auth(h.anthropicCountTokens))
	mux.HandleFunc("POST /v1/complete", h.auth(h.anthropicComplete))
	mux.HandleFunc("POST /v1/messages/batches", h.auth(h.createBatch))
	mux.HandleFunc("GET /v1/messages/batches", h.auth(h.listBatches))
	mux.HandleFunc("GET /v1/messages/batches/{batch_id}", h.auth(h.getBatch))
	mux.HandleFunc("GET /v1/messages/batches/{batch_id}/results", h.auth(h.getBatchResults))
	mux.HandleFunc("POST /v1/messages/batches/{batch_id}/cancel", h.auth(h.cancelBatch))
	mux.HandleFunc("DELETE /v1/messages/batches/{batch_id}", h.auth(h.deleteBatch))
	mux.HandleFunc("POST /v1/responses", h.auth(h.createResponse))
	mux.HandleFunc("GET /v1/responses/{response_id}", h.auth(h.getResponse))
	mux.HandleFunc("POST /v1/responses/{response_id}/cancel", h.auth(h.cancelResponse))
	mux.HandleFunc("GET /v1/responses/{response_id}/input_items", h.auth(h.listResponseInputItems))
	mux.HandleFunc("POST /v1/responses/compact", h.auth(h.compactResponse))
	mux.HandleFunc("POST /v1/responses/input_tokens", h.auth(h.countResponseInputTokens))
	mux.HandleFunc("POST /v1/conversations", h.auth(h.createConversation))
	mux.HandleFunc("GET /v1/conversations/{conversation_id}", h.auth(h.getConversation))
	mux.HandleFunc("DELETE /v1/conversations/{conversation_id}", h.auth(h.deleteConversation))
	mux.HandleFunc("GET /v1/conversations/{conversation_id}/items", h.auth(h.listConversationItems))
	mux.HandleFunc("POST /v1/conversations/{conversation_id}/items", h.auth(h.createConversationItems))
	mux.HandleFunc("POST /v1/assistants", h.auth(h.createAssistant))
	mux.HandleFunc("GET /v1/assistants", h.auth(h.listAssistants))
	mux.HandleFunc("GET /v1/assistants/{assistant_id}", h.auth(h.getAssistant))
	mux.HandleFunc("POST /v1/assistants/{assistant_id}", h.auth(h.updateAssistant))
	mux.HandleFunc("DELETE /v1/assistants/{assistant_id}", h.auth(h.deleteAssistant))
	mux.HandleFunc("POST /v1/threads", h.auth(h.createThread))
	mux.HandleFunc("GET /v1/threads/{thread_id}", h.auth(h.getThread))
	mux.HandleFunc("POST /v1/threads/{thread_id}", h.auth(h.updateThread))
	mux.HandleFunc("DELETE /v1/threads/{thread_id}", h.auth(h.deleteThread))
	mux.HandleFunc("POST /v1/threads/{thread_id}/messages", h.auth(h.createThreadMessage))
	mux.HandleFunc("GET /v1/threads/{thread_id}/messages", h.auth(h.listThreadMessages))
	mux.HandleFunc("GET /v1/threads/{thread_id}/messages/{message_id}", h.auth(h.getThreadMessage))
	mux.HandleFunc("POST /v1/threads/{thread_id}/runs", h.auth(h.createRun))
	mux.HandleFunc("GET /v1/threads/{thread_id}/runs", h.auth(h.listRuns))
	mux.HandleFunc("GET /v1/threads/{thread_id}/runs/{run_id}", h.auth(h.getRun))
	mux.HandleFunc("POST /v1/threads/{thread_id}/runs/{run_id}/cancel", h.auth(h.cancelRun))
	mux.HandleFunc("POST /v1/threads/{thread_id}/runs/{run_id}/submit_tool_outputs", h.auth(h.submitRunToolOutputs))
	mux.HandleFunc("GET /v1/models", h.auth(h.listModels))
	mux.HandleFunc("HEAD /v1/models", h.auth(h.listModels))
	mux.HandleFunc("OPTIONS /v1/models", h.auth(h.listModels))
	mux.HandleFunc("POST /v1/models", h.notFound)
	mux.HandleFunc("GET /v1/models/{model}", h.auth(h.retrieveModel))
	mux.HandleFunc("HEAD /v1/models/{model}", h.auth(h.retrieveModel))
	mux.HandleFunc("OPTIONS /v1/models/{model}", h.auth(h.retrieveModel))
	mux.HandleFunc("POST /v1/models/{path...}", h.auth(h.googleModelAction))
	mux.HandleFunc("GET /v1beta/models", h.auth(h.googleListModels))
	mux.HandleFunc("HEAD /v1beta/models", h.auth(h.googleListModels))
	mux.HandleFunc("OPTIONS /v1beta/models", h.auth(h.googleListModels))
	mux.HandleFunc("POST /v1beta/models", h.notFound)
	mux.HandleFunc("GET /v1beta/models/{path...}", h.auth(h.googleRetrieveModel))
	mux.HandleFunc("HEAD /v1beta/models/{path...}", h.auth(h.googleRetrieveModel))
	mux.HandleFunc("OPTIONS /v1beta/models/{path...}", h.auth(h.googleRetrieveModel))
	mux.HandleFunc("POST /v1beta/models/{path...}", h.auth(h.googleModelAction))
	mux.HandleFunc("POST /v1internal:generateContent", h.auth(h.googleInternalGenerateContent))
	mux.HandleFunc("POST /v1internal:streamGenerateContent", h.auth(h.googleInternalStreamGenerateContent))
	mux.HandleFunc("POST /v1internal:countTokens", h.auth(h.googleInternalCountTokens))
	mux.HandleFunc("POST /v1internal:loadCodeAssist", h.auth(h.googleInternalLoadCodeAssist))
	mux.HandleFunc("POST /v1internal:fetchAvailableModels", h.auth(h.googleInternalFetchAvailableModels))
	// Fallback for unknown paths - always JSON, never SPA/redirect
	// Also handles slashed ModelIds like kiro/claude-haiku-4.5 via notFound delegation
	mux.HandleFunc("/", h.notFoundWithModelFallback)
}

// ─────────────────────────────────────────────
// Endpoints
// ─────────────────────────────────────────────

// chatCompletions handles POST /v1/chat/completions
// @Summary      Create chat completion
// @Description  Creates a completion for the chat message. Supports both streaming and non-streaming responses.
// @Description  Derivative-client aliases translate without new paths: random_seed→seed,
// @Description  reasoning{effort,max_tokens}, options{temperature,top_p,seed,stop,num_predict},
// @Description  format→response_format. prompt_cache_key, guardrails, think, keep_alive and
// @Description  top_k are accepted. OpenAI SSE terminates with data: [DONE].
// @Tags         OpenAI API
// @Accept       json
// @Produce      json
// @Param        request body models.ChatCompletionRequest true "Chat completion request"
// @Param        x-api-key header string false "Router token alias for Authorization: Bearer"
// @Success      200 {object} models.ChatCompletionResponse "Successful response"
// @Failure      400 {object} models.OpenAIError "Invalid request"
// @Failure      401 {object} models.OpenAIError "Unauthorized - invalid or missing token"
// @Failure      403 {object} models.OpenAIError "Forbidden - model not allowed by token rules"
// @Failure      502 {object} models.OpenAIError "Bad Gateway - upstream provider error"
// @Failure      503 {object} models.OpenAIError "Service Unavailable - no credential available"
// @Security     BearerAuth
// @Router       /v1/chat/completions [post]
func (h *Handler) chatCompletions(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	start := time.Now()
	var request models.ChatCompletionRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeDecodeError(w, r, err)
		return
	}
	request.NormalizeAliases()
	if request.Model == "" {
		h.logValidationFailure(r, "", "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", "missing required field 'model'", stringPointer("model"))
		return
	}
	if len(request.Messages) == 0 {
		h.logValidationFailure(r, request.Model, "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", "missing required field 'messages'", stringPointer("messages"))
		return
	}

	if deny := authorizeModel(grant, request.Model); deny != nil {
		h.logDenyFailure(r, request.Model, deny)
		h.writeError(w, deny.status, deny.code, deny.message, deny.parameter)
		return
	}

	if request.Stream {
		h.handleStreamWithMetrics(w, r, &request, grant, start)
		return
	}

	response, err := h.router.Complete(r.Context(), &request, grant)
	duration := time.Since(start)

	var usage *models.ChatCompletionUsage
	if err == nil && response != nil {
		usage = &response.Usage
	}
	h.recordRouteMetric(r.Context(), start, answeredModel(request.Model, response), grant, duration, err, usage)

	if err != nil {
		h.logRouterFailure(r, request.Model, err)
		h.handleRouterError(w, err)
		return
	}

	h.writeJSON(w, http.StatusOK, response)
}

// audioTranscriptions handles POST /v1/audio/transcriptions
// @Summary      Create audio transcription
// @Description  Transcribes an uploaded audio file. Multipart form: file (required),
// @Description  model (required), language, prompt, response_format (json|text|srt|verbose_json|vtt),
// @Description  temperature, timestamp_granularities[] (word|segment). The OpenRouter
// @Description  JSON variant (input_audio{data,format}, base64 or URL) is accepted.
// @Tags         OpenAI API
// @Accept       mpfd
// @Produce      json
// @Param        x-api-key header string false "Router token alias for Authorization: Bearer"
// @Success      200 {object} models.TranscriptionResponse "Successful response"
// @Failure      400 {object} models.OpenAIError "Invalid request"
// @Failure      401 {object} models.OpenAIError "Unauthorized - invalid or missing token"
// @Router       /v1/audio/transcriptions [post]
// @Security     BearerAuth
func (h *Handler) audioTranscriptions(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	start := time.Now()
	request, ok := h.readTranscriptionRequest(w, r, grant)
	if !ok {
		return
	}

	request.Task = "transcribe"
	response, err := h.router.Transcribe(r.Context(), request, grant)
	duration := time.Since(start)

	h.recordRouteMetric(r.Context(), start, request.Model, grant, duration, err, nil)

	if err != nil {
		h.logRouterFailure(r, request.Model, err)
		h.handleRouterError(w, err)
		return
	}
	h.writeTranscriptionResponse(w, request.ResponseFormat, response)
}

// readTranscriptionRequest parses an STT body, applies the token rules and
// only then loads deferred URL audio. It writes the error response itself;
// ok=false means the handler stops.
func (h *Handler) readTranscriptionRequest(w http.ResponseWriter, r *http.Request, grant *models.Grant) (*models.TranscriptionRequest, bool) {
	request, loadAudio, err := parseTranscriptionRequest(r)
	if err != nil {
		h.logValidationFailure(r, "", "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error(), nil)
		return nil, false
	}
	if deny := authorizeModel(grant, request.Model); deny != nil {
		h.logDenyFailure(r, request.Model, deny)
		h.writeError(w, deny.status, deny.code, deny.message, deny.parameter)
		return nil, false
	}
	if loadAudio != nil {
		if err := loadAudio(r); err != nil {
			h.logValidationFailure(r, request.Model, "invalid_request_error")
			h.writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error(), stringPointer("input_audio.data"))
			return nil, false
		}
	}
	return request, true
}

// parseTranscriptionRequest reads the multipart body of
// POST /v1/audio/transcriptions into a TranscriptionRequest. The OpenRouter
// JSON variant (model plus input_audio{data,format}, data base64 or URL) is
// accepted by translation: URLs download under the same size cap.
func parseTranscriptionRequest(r *http.Request) (*models.TranscriptionRequest, audioLoader, error) {
	if contentType := r.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "multipart/form-data") {
		if strings.HasPrefix(contentType, "application/json") {
			return parseJSONTranscriptionRequest(r)
		}
		return nil, nil, fmt.Errorf("Content-Type must be multipart/form-data")
	}
	request, err := parseMultipartTranscriptionRequest(r)
	return request, nil, err
}

// parseMultipartTranscriptionRequest reads the multipart upload variant.
func parseMultipartTranscriptionRequest(r *http.Request) (*models.TranscriptionRequest, error) {
	maxUpload := maxUploadBytesFromContext(r.Context())
	r.Body = http.MaxBytesReader(nil, r.Body, models.MaxMultipartBodyBytes(maxUpload))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		return nil, fmt.Errorf("malformed multipart body: %s", err)
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	model := strings.TrimSpace(r.FormValue("model"))
	if model == "" {
		return nil, fmt.Errorf("missing required field 'model'")
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		return nil, fmt.Errorf("missing required field 'file'")
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read file: %s", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("file is empty")
	}
	format := strings.TrimSpace(r.FormValue("response_format"))
	switch format {
	case "", "json", "text", "srt", "verbose_json", "vtt":
	default:
		return nil, fmt.Errorf("invalid response_format %q: expected json, text, srt, verbose_json or vtt", format)
	}
	request := &models.TranscriptionRequest{
		Model:          models.ModelId(model),
		File:           data,
		FileName:       header.Filename,
		ContentType:    header.Header.Get("Content-Type"),
		Language:       strings.TrimSpace(r.FormValue("language")),
		Prompt:         r.FormValue("prompt"),
		ResponseFormat: format,
	}
	if request.ContentType == "" {
		request.ContentType = "application/octet-stream"
	}
	if value := strings.TrimSpace(r.FormValue("temperature")); value != "" {
		temperature, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid temperature %q: must be a number", value)
		}
		request.Temperature = &temperature
	}
	if r.MultipartForm != nil {
		for _, granularity := range r.MultipartForm.Value["timestamp_granularities[]"] {
			granularity = strings.TrimSpace(granularity)
			if granularity == "word" || granularity == "segment" {
				request.TimestampGranularities = append(request.TimestampGranularities, granularity)
			} else if granularity != "" {
				return nil, fmt.Errorf("invalid timestamp granularity %q: expected word or segment", granularity)
			}
		}
	}
	return request, nil
}

// writeTranscriptionResponse renders the normalized transcription in the
// client's response_format. srt/vtt need segments; a model that returned
// none is a loud error, not an empty document.
func (h *Handler) writeTranscriptionResponse(w http.ResponseWriter, format string, response *models.TranscriptionResponse) {
	switch format {
	case "", "json":
		h.writeJSON(w, http.StatusOK, struct {
			Text string `json:"text"`
		}{Text: response.Text})
	case "verbose_json":
		h.writeJSON(w, http.StatusOK, response)
	case "text":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, response.Text)
	case "srt", "vtt":
		if len(response.Segments) == 0 {
			h.writeError(w, http.StatusBadGateway, "upstream_error",
				fmt.Sprintf("response_format %q requires segment timestamps the model did not return", format), nil)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if format == "srt" {
			_, _ = io.WriteString(w, response.SRT())
		} else {
			_, _ = io.WriteString(w, response.VTT())
		}
	}
}

// audioSpeech handles POST /v1/audio/speech
// @Summary      Create speech
// @Description  Generates audio from the input text. JSON body: model (required),
// @Description  input (required), voice, response_format (mp3|opus|aac|flac|wav|pcm),
// @Description  speed, instructions. The response body is raw audio bytes.
// @Tags         OpenAI API
// @Accept       json
// @Produce      audio/mpeg
// @Param        x-api-key header string false "Router token alias for Authorization: Bearer"
// @Success      200 "Audio stream"
// @Failure      400 {object} models.OpenAIError "Invalid request"
// @Failure      401 {object} models.OpenAIError "Unauthorized - invalid or missing token"
// @Router       /v1/audio/speech [post]
// @Security     BearerAuth
func (h *Handler) audioSpeech(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	start := time.Now()
	var request models.SpeechRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeDecodeError(w, r, err)
		return
	}
	if request.Model == "" {
		h.logValidationFailure(r, "", "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", "missing required field 'model'", stringPointer("model"))
		return
	}
	if strings.TrimSpace(request.Input) == "" {
		h.logValidationFailure(r, request.Model, "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", "missing required field 'input'", stringPointer("input"))
		return
	}
	switch request.ResponseFormat {
	case "", "mp3", "opus", "aac", "flac", "wav", "pcm":
	default:
		h.logValidationFailure(r, request.Model, "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error",
			fmt.Sprintf("invalid response_format %q: expected mp3, opus, aac, flac, wav or pcm", request.ResponseFormat), stringPointer("response_format"))
		return
	}
	if request.Speed != nil && (*request.Speed < 0.25 || *request.Speed > 4.0) {
		h.logValidationFailure(r, request.Model, "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", "speed must be between 0.25 and 4.0", stringPointer("speed"))
		return
	}

	if deny := authorizeModel(grant, request.Model); deny != nil {
		h.logDenyFailure(r, request.Model, deny)
		h.writeError(w, deny.status, deny.code, deny.message, deny.parameter)
		return
	}

	response, err := h.router.Speech(r.Context(), &request, grant)
	duration := time.Since(start)

	h.recordRouteMetric(r.Context(), start, request.Model, grant, duration, err, nil)

	if err != nil {
		h.logRouterFailure(r, request.Model, err)
		h.handleRouterError(w, err)
		return
	}
	format := response.Format
	if format == "" {
		format = request.ResponseFormat
	}
	w.Header().Set("Content-Type", models.SpeechContentType(format))
	w.WriteHeader(http.StatusOK)
	h.writeMedia(w, r, request.Model, response.Body, response.Audio)
}

// imageGenerations handles POST /v1/images/generations
// @Summary      Create image
// @Description  Generates images from a prompt. JSON body: prompt (required), model,
// @Description  n, size, quality, style, response_format (url|b64_json).
// @Tags         OpenAI API
// @Accept       json
// @Produce      json
// @Param        x-api-key header string false "Router token alias for Authorization: Bearer"
// @Success      200 {object} models.ImageGenerationResponse "Successful response"
// @Failure      400 {object} models.OpenAIError "Invalid request"
// @Failure      401 {object} models.OpenAIError "Unauthorized - invalid or missing token"
// @Router       /v1/images/generations [post]
// @Security     BearerAuth
func (h *Handler) imageGenerations(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	start := time.Now()
	var request models.ImageGenerationRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeDecodeError(w, r, err)
		return
	}
	if strings.TrimSpace(request.Prompt) == "" {
		h.logValidationFailure(r, request.Model, "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", "missing required field 'prompt'", stringPointer("prompt"))
		return
	}
	if request.N < 0 || request.N > 10 {
		h.logValidationFailure(r, request.Model, "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", "n must be between 1 and 10", stringPointer("n"))
		return
	}
	switch request.ResponseFormat {
	case "", "url", "b64_json":
	default:
		h.logValidationFailure(r, request.Model, "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error",
			fmt.Sprintf("invalid response_format %q: expected url or b64_json", request.ResponseFormat), stringPointer("response_format"))
		return
	}

	if deny := authorizeModel(grant, request.Model); deny != nil {
		h.logDenyFailure(r, request.Model, deny)
		h.writeError(w, deny.status, deny.code, deny.message, deny.parameter)
		return
	}

	response, err := h.router.GenerateImage(r.Context(), &request, grant)
	duration := time.Since(start)

	h.recordRouteMetric(r.Context(), start, request.Model, grant, duration, err, nil)

	if err != nil {
		h.logRouterFailure(r, request.Model, err)
		h.handleRouterError(w, err)
		return
	}
	if response.Created == 0 {
		response.Created = time.Now().Unix()
	}
	h.writeJSON(w, http.StatusOK, response)
}

// embeddings handles POST /v1/embeddings
// @Summary      Create embeddings
// @Description  Generates embedding vectors for the input. JSON body: model (required),
// @Description  input (string or array of strings, required), encoding_format (float|base64),
// @Description  dimensions (output_dimension alias), output_dtype and truncate accepted.
// @Tags         OpenAI API
// @Accept       json
// @Produce      json
// @Param        x-api-key header string false "Router token alias for Authorization: Bearer"
// @Success      200 {object} models.EmbeddingsResponse "Successful response"
// @Failure      400 {object} models.OpenAIError "Invalid request"
// @Failure      401 {object} models.OpenAIError "Unauthorized - invalid or missing token"
// @Router       /v1/embeddings [post]
// @Security     BearerAuth
func (h *Handler) embeddings(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	start := time.Now()
	var request models.EmbeddingsRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeDecodeError(w, r, err)
		return
	}
	if request.Model == "" {
		h.logValidationFailure(r, "", "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", "missing required field 'model'", stringPointer("model"))
		return
	}
	if len(request.Input) == 0 {
		h.logValidationFailure(r, request.Model, "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error", "missing required field 'input'", stringPointer("input"))
		return
	}
	for _, text := range request.Input {
		if strings.TrimSpace(text) == "" {
			h.logValidationFailure(r, request.Model, "invalid_request_error")
			h.writeError(w, http.StatusBadRequest, "invalid_request_error", "input must not contain empty strings", stringPointer("input"))
			return
		}
	}
	switch request.EncodingFormat {
	case "", "float", "base64":
	default:
		h.logValidationFailure(r, request.Model, "invalid_request_error")
		h.writeError(w, http.StatusBadRequest, "invalid_request_error",
			fmt.Sprintf("invalid encoding_format %q: expected float or base64", request.EncodingFormat), stringPointer("encoding_format"))
		return
	}

	if deny := authorizeModel(grant, request.Model); deny != nil {
		h.logDenyFailure(r, request.Model, deny)
		h.writeError(w, deny.status, deny.code, deny.message, deny.parameter)
		return
	}

	response, err := h.router.Embed(r.Context(), &request, grant)
	duration := time.Since(start)

	h.recordRouteMetric(r.Context(), start, request.Model, grant, duration, err, embeddingsUsage(response))

	if err != nil {
		h.logRouterFailure(r, request.Model, err)
		h.handleRouterError(w, err)
		return
	}
	if request.EncodingFormat == "base64" {
		for i := range response.Data {
			response.Data[i].B64Values = models.EmbeddingBase64(response.Data[i].Values)
			response.Data[i].Values = nil
		}
	}
	if response.Model == "" {
		response.Model = request.Model.String()
	}
	h.writeJSON(w, http.StatusOK, struct {
		Object string `json:"object"`
		*models.EmbeddingsResponse
	}{Object: "list", EmbeddingsResponse: response})
}

// anthropicMessages handles POST /v1/messages
// @Summary      Create message (Anthropic Messages API)
// @Description  Anthropic-compatible endpoint. The request is converted to the OpenAI
// @Description  chat shape, routed normally, and the answer converted back. Supports
// @Description  streaming (SSE), tools, system prompts, images, documents (base64 and
// @Description  text sources; url sources are forbidden) and tool results. cache_control,
// @Description  top_k and thinking budgets are accepted. Errors serialize as {type:error,error:{type,message}} when
// @Description  anthropic-version is present, OpenAIError otherwise. SSE uses
// @Description  event: message_start|content_block_delta|message_stop.
// @Tags         Anthropic API
// @Accept       json
// @Produce      json
// @Param        request body models.AnthropicMessageRequest true "Message request"
// @Param        anthropic-version header string false "Anthropic API version (accepted, never pinned)"
// @Param        anthropic-beta header string false "Anthropic beta flags (passthrough)"
// @Param        x-api-key header string false "Router token alias for Authorization: Bearer"
// @Success      200 {object} models.AnthropicMessage "Successful response"
// @Failure      400 {object} models.OpenAIError "Invalid request"
// @Failure      401 {object} models.OpenAIError "Unauthorized - invalid or missing token"
// @Failure      403 {object} models.OpenAIError "Forbidden - model not allowed by token rules"
// @Failure      502 {object} models.OpenAIError "Bad Gateway - upstream provider error"
// @Failure      503 {object} models.OpenAIError "Service Unavailable - no credential available"
// @Router       /v1/messages [post]
// @Security     BearerAuth
func (h *Handler) anthropicMessages(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	start := time.Now()
	var request anthropicRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		h.writeCompatDecodeError(w, r, err)
		return
	}
	if request.Model == "" {
		h.logValidationFailure(r, "", "invalid_request_error")
		h.writeCompatError(w, r, http.StatusBadRequest, "invalid_request_error", "missing required field 'model'", stringPointer("model"))
		return
	}
	if request.MaxTokens <= 0 {
		h.logValidationFailure(r, models.ModelId(request.Model), "invalid_request_error")
		h.writeCompatError(w, r, http.StatusBadRequest, "invalid_request_error", "missing required field 'max_tokens'", stringPointer("max_tokens"))
		return
	}
	if len(request.Messages) == 0 {
		h.logValidationFailure(r, models.ModelId(request.Model), "invalid_request_error")
		h.writeCompatError(w, r, http.StatusBadRequest, "invalid_request_error", "missing required field 'messages'", stringPointer("messages"))
		return
	}

	chatRequest, err := anthropicToOpenAI(&request)
	if err != nil {
		h.logValidationFailure(r, models.ModelId(request.Model), "invalid_request_error")
		h.writeCompatError(w, r, http.StatusBadRequest, "invalid_request_error", err.Error(), nil)
		return
	}

	if deny := authorizeModel(grant, chatRequest.Model); deny != nil {
		h.logDenyFailure(r, chatRequest.Model, deny)
		h.writeCompatError(w, r, deny.status, deny.code, deny.message, deny.parameter)
		return
	}

	if request.Stream {
		h.anthropicStream(w, r, chatRequest, grant, start)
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
	echoAnthropicVersion(w, r)
	// The router stamps the answering model (a virtual request reports its
	// member), so the Anthropic envelope names it too.
	h.writeJSON(w, http.StatusOK, anthropicFromOpenAI(response, response.Model))
}

// anthropicStream serves POST /v1/messages with stream=true: the OpenAI
// chunk stream is translated into Anthropic events.
func (h *Handler) anthropicStream(w http.ResponseWriter, r *http.Request, chatRequest *models.ChatCompletionRequest, grant *models.Grant, start time.Time) {
	stream, ok := h.openStream(w, r, chatRequest.Model)
	if !ok {
		return
	}
	// Order: router -> usage tap (OpenAI frames) -> Anthropic translator -> stream.
	translatedWriter := newAnthropicStreamWriter(stream, stream, chatRequest.Model.String())
	tap := NewStreamMetricsTap(translatedWriter, stream)
	err := h.router.CompleteStream(r.Context(), chatRequest, tap, grant)
	if err != nil && !stream.Started() {
		h.recordRouteMetric(r.Context(), start, chatRequest.Model, grant, time.Since(start), err, nil)
		h.logRouterFailure(r, chatRequest.Model, err)
		h.handleCompatRouterError(w, r, err)
		return
	}
	if err != nil {
		h.logStreamFailure(r, chatRequest.Model, err)
		_ = translatedWriter.emit("error", map[string]any{
			"type":  "error",
			"error": map[string]any{"type": "api_error", "message": WireMessage(err)},
		})
	}
	h.recordStreamMetric(r, start, tap.Model(chatRequest.Model), grant, err, tap.Usage())
}

// handleStreamWithMetrics serves POST /v1/chat/completions with stream=true.
// A failure before the first byte answers with its real status and JSON
// envelope; after that it arrives as an SSE error frame.
func (h *Handler) handleStreamWithMetrics(w http.ResponseWriter, r *http.Request, request *models.ChatCompletionRequest, grant *models.Grant, start time.Time) {
	stream, ok := h.openStream(w, r, request.Model)
	if !ok {
		return
	}
	tap := NewStreamMetricsTap(stream, stream)
	err := h.router.CompleteStream(r.Context(), request, tap, grant)
	if err != nil && !stream.Started() {
		h.recordRouteMetric(r.Context(), start, request.Model, grant, time.Since(start), err, nil)
		h.logRouterFailure(r, request.Model, err)
		h.handleRouterError(w, err)
		return
	}
	if err != nil {
		h.logStreamFailure(r, request.Model, err)
		WriteOpenAIStreamError(stream, stream, err)
	}
	h.recordStreamMetric(r, start, tap.Model(request.Model), grant, err, tap.Usage())
}

// openStream wraps w in the deferred-commit stream writer. A writer that
// cannot flush answers 500 and reports ok=false.
func (h *Handler) openStream(w http.ResponseWriter, r *http.Request, model models.ModelId) (*httpkit.StreamWriter, bool) {
	stream, ok := httpkit.NewStreamWriter(w)
	if ok {
		return stream, true
	}
	if h.logger != nil {
		h.logger.Error("Streaming not supported",
			"endpoint", endpointFromRequest(r),
			"code", apierrors.CodeServerError,
			"model", string(model))
	}
	h.writeError(w, http.StatusInternalServerError, "server_error", "streaming is not supported by this server", nil)
	return nil, false
}

// writeMedia sends a media answer: the upstream body when the backend
// passes it through, else the buffered bytes. It closes the body.
func (h *Handler) writeMedia(w http.ResponseWriter, r *http.Request, model models.ModelId, body io.ReadCloser, buffered []byte) {
	if body == nil {
		_, _ = w.Write(buffered)
		return
	}
	defer body.Close()
	if _, err := io.Copy(w, body); err != nil {
		h.logStreamFailure(r, model, err)
	}
}

// logStreamFailure records a failure after the stream committed.
func (h *Handler) logStreamFailure(r *http.Request, model models.ModelId, err error) {
	if h.logger == nil {
		return
	}
	providerID, _ := h.router.GetProviderIDForModel(r.Context(), model)
	h.logger.Error("Stream error",
		"endpoint", endpointFromRequest(r),
		"code", apierrors.ToAPIError(err).Code,
		"model", string(model),
		"provider_id", providerID,
		"error", err)
}

// recordStreamMetric records one committed stream with the usage it carried.
func (h *Handler) recordStreamMetric(r *http.Request, start time.Time, model models.ModelId, grant *models.Grant, err error, usage *models.ChatCompletionUsage) {
	providerID, _ := h.router.GetProviderIDForModel(r.Context(), model)
	h.accounting.Record(r.Context(), BuildMetricEvent(start, model, providerID, grant.TokenID(), time.Since(start), err), usage)
}

type visibleModelRecord struct {
	entry     models.ModelEntry
	endpoints []string
}

func modelEntryFromView(providerInstance *models.ProviderInstance, modelView modelinfo.ModelView) models.ModelEntry {
	entry := models.ModelEntry{
		ID:                  providerInstance.ID + "/" + modelView.Name,
		Object:              "model",
		Created:             providerInstance.CreatedAt.Unix(),
		OwnedBy:             providerInstance.TypeKey,
		Name:                modelView.DisplayName,
		Description:         modelView.Description,
		ContextLength:       modelView.ContextWindow,
		MaxCompletionTokens: modelView.MaxTokens,
		Reasoning:           modelView.Reasoning,
		SupportedParameters: modelView.SupportedParameters,
	}
	if len(modelView.InputModalities) > 0 || len(modelView.OutputModalities) > 0 {
		architecture := &models.ModelArchitecture{
			InputModalities:  modelView.InputModalities,
			OutputModalities: modelView.OutputModalities,
		}
		architecture.Modality = models.JoinModalities(modelView.InputModalities) + "->" + models.JoinModalities(modelView.OutputModalities)
		entry.Architecture = architecture
	}
	return entry
}

func (h *Handler) collectVisibleModels(r *http.Request, grant *models.Grant) []visibleModelRecord {
	var records []visibleModelRecord
	// byFullID indexes the already-fetched member views for virtual-model
	// resolution below: no second lookup pass.
	byFullID := map[string]modelinfo.ModelView{}
	// Global listing like dashboard Available Models, not per-token.
	// Never hide a provider on discovery error — log and optionally emit synthetic entry.
	if h.providerSvc != nil && h.modelInfoSvc != nil {
		if providers, err := h.providerSvc.List(r.Context()); err == nil {
			for _, providerInstance := range providers {
				if providerInstance.TypeKey == provider.TypeVirtual || providerInstance.Disabled || !h.providerSvc.IsTypeAvailable(providerInstance.TypeKey) {
					continue
				}
				modelViews, err := h.modelInfoSvc.MergedView(r.Context(), providerInstance.ID)
				if err != nil {
					if h.logger != nil {
						h.logger.Warn("List models discovery fails",
							"endpoint", endpointFromRequest(r),
							"provider_id", providerInstance.ID,
							"error", err)
					}
					if providerInstance.TypeKey == "custom" {
						// Compat servers may not implement GET /models — still advertise provider as routable.
						records = append(records, visibleModelRecord{
							entry: models.ModelEntry{
								ID:      providerInstance.ID + "/*",
								Object:  "model",
								Created: providerInstance.CreatedAt.Unix(),
								OwnedBy: providerInstance.TypeKey,
							},
						})
					}
					continue
				}
				if len(modelViews) == 0 {
					if providerInstance.TypeKey == "custom" {
						records = append(records, visibleModelRecord{
							entry: models.ModelEntry{
								ID:      providerInstance.ID + "/*",
								Object:  "model",
								Created: providerInstance.CreatedAt.Unix(),
								OwnedBy: providerInstance.TypeKey,
							},
						})
					}
					continue
				}
				for _, memberView := range modelViews {
					if memberView.Disabled {
						continue
					}
					// Keep hidden enabled models indexed so visible virtual models preserve folded metadata.
					byFullID[providerInstance.ID+"/"+memberView.Name] = memberView
					if memberView.Hidden {
						continue
					}
					records = append(records, visibleModelRecord{
						entry:     modelEntryFromView(providerInstance, memberView),
						endpoints: memberView.Endpoints,
					})
				}
			}
		}
	}
	if h.virtualSvc != nil {
		if agents, err := h.virtualSvc.List(r.Context()); err == nil {
			// Virtual metadata is folded serve-time from the member views
			// above: unknown members are skipped, a virtual model with no
			// available members stays hidden. Pure in-memory work, fanned out.
			type resolvedVirtual struct {
				agent    *models.VirtualModel
				metadata virtual.Metadata
			}
			var mutex sync.Mutex
			var resolvedVirtuals []resolvedVirtual
			var waitGroup sync.WaitGroup
			for _, agent := range agents {
				if agent.Disabled || agent.Hidden {
					continue
				}
				waitGroup.Add(1)
				go func(agent *models.VirtualModel) {
					defer waitGroup.Done()
					members := make([]modelinfo.ModelView, 0, len(agent.Models))
					for _, entry := range agent.Models {
						memberView, ok := byFullID[string(entry.ModelID)]
						if !ok {
							if h.logger != nil {
								memberProviderID, _, _ := entry.ModelID.Parse()
								fields := []any{
									"endpoint", endpointFromRequest(r),
									"code", "model_not_found",
									"model", string(entry.ModelID),
								}
								if memberProviderID != "" {
									fields = append(fields, "provider_id", memberProviderID)
								}
								h.logger.Warn("List models virtual member skipped", fields...)
							}
							continue
						}
						members = append(members, memberView)
					}
					if len(members) == 0 {
						if h.logger != nil {
							h.logger.Warn("List models virtual model hidden",
								"endpoint", endpointFromRequest(r),
								"code", "model_not_found",
								"model", provider.TypeVirtual+"/"+agent.ID,
								"provider_id", provider.TypeVirtual)
						}
						return
					}
					mutex.Lock()
					memberInfos := make([]models.ModelInfo, 0, len(members))
					for _, memberView := range members {
						memberInfos = append(memberInfos, memberView.ModelInfo)
					}
					resolvedVirtuals = append(resolvedVirtuals, resolvedVirtual{agent: agent, metadata: virtual.FoldMembers(memberInfos)})
					mutex.Unlock()
				}(agent)
			}
			waitGroup.Wait()
			for _, resolved := range resolvedVirtuals {
				agent, metadata := resolved.agent, resolved.metadata
				entry := models.ModelEntry{
					ID:                  provider.TypeVirtual + "/" + agent.ID,
					Object:              "model",
					Created:             agent.CreatedAt.Unix(),
					OwnedBy:             provider.TypeVirtual,
					Name:                agent.Name,
					Description:         agent.Description,
					ContextLength:       metadata.ContextLength,
					MaxCompletionTokens: metadata.MaxCompletionTokens,
					Reasoning:           metadata.Reasoning,
					SupportedParameters: metadata.SupportedParameters,
					Capabilities:        metadata.Capabilities,
				}
				if len(metadata.InputModalities) > 0 || len(metadata.OutputModalities) > 0 {
					entry.Architecture = &models.ModelArchitecture{
						InputModalities:  metadata.InputModalities,
						OutputModalities: metadata.OutputModalities,
						Modality:         models.JoinModalities(metadata.InputModalities) + "->" + models.JoinModalities(metadata.OutputModalities),
					}
				}
				records = append(records, visibleModelRecord{entry: entry})
			}
		}
	}
	sort.Slice(records, func(i, j int) bool { return records[i].entry.ID < records[j].entry.ID })
	if grant != nil {
		beforeFilter := len(records)
		kept := records[:0]
		for _, record := range records {
			if grant.Rules.Allows(models.ModelId(record.entry.ID)) {
				kept = append(kept, record)
			}
		}
		records = kept
		if h.logger != nil {
			if omitted := beforeFilter - len(records); omitted > 0 {
				h.logger.Debug("List models token filtered",
					"endpoint", endpointFromRequest(r),
					"code", "model_not_allowed",
					"count", omitted)
			}
		}
	}
	if h.logger != nil {
		h.logger.Debug("List models succeeded",
			"endpoint", endpointFromRequest(r),
			"count", len(records))
	}
	return records
}

// listModels handles GET /v1/models - token-filtered discovery listing.
// Entries the token rules deny are omitted silently. With anthropic-version
// present the same entries serialize in the Anthropic models shape.
// @Summary      List models
// @Description  Lists routable models as provider/model ids. AccessRules filter the
// @Description  listing: denied models are omitted, never error. Dual-serves the
// @Description  Anthropic models shape when anthropic-version is present.
// @Tags         OpenAI API
// @Tags         Anthropic API
// @Produce      json
// @Param        anthropic-version header string false "Anthropic API version (accepted, never pinned)"
// @Param        x-api-key header string false "Router token alias for Authorization: Bearer"
// @Success      200 {object} models.ModelListResponse "Model list (Anthropic shape when anthropic-version is present)"
// @Failure      401 {object} models.OpenAIError "Unauthorized - invalid or missing token"
// @Router       /v1/models [get]
// @Security     BearerAuth
func (h *Handler) listModels(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	records := h.collectVisibleModels(r, grant)
	entries := make([]models.ModelEntry, 0, len(records))
	for _, record := range records {
		entries = append(entries, record.entry)
	}
	if isAnthropicStyle(r) {
		echoAnthropicVersion(w, r)
		h.writeJSON(w, http.StatusOK, anthropicModelList(entries))
		return
	}
	h.writeJSON(w, http.StatusOK, models.ModelListResponse{Object: "list", Data: entries})
}

// filterModelsByGrant omits entries the token rules deny. Synthetic custom
// "provider/*" cards survive only under AllowAllModels: a literal wildcard
// never equals a listed model.
func filterModelsByGrant(grant *models.Grant, entries []models.ModelEntry) []models.ModelEntry {
	kept := entries[:0]
	for _, entry := range entries {
		if grant.Rules.Allows(models.ModelId(entry.ID)) {
			kept = append(kept, entry)
		}
	}
	if kept == nil {
		kept = []models.ModelEntry{}
	}
	return kept
}

// anthropicModelList renders model entries in the Anthropic models shape.
func anthropicModelList(entries []models.ModelEntry) models.AnthropicModelListResponse {
	output := models.AnthropicModelListResponse{Data: make([]models.AnthropicModelEntry, 0, len(entries))}
	for _, entry := range entries {
		anthropicEntry := models.AnthropicModelEntry{Type: "model", ID: entry.ID, DisplayName: entry.Name}
		if entry.Created > 0 {
			anthropicEntry.CreatedAt = time.Unix(entry.Created, 0).UTC().Format(time.RFC3339)
		}
		output.Data = append(output.Data, anthropicEntry)
	}
	if count := len(output.Data); count > 0 {
		first, last := output.Data[0].ID, output.Data[count-1].ID
		output.FirstID, output.LastID = &first, &last
	}
	return output
}

// retrieveModel handles GET /v1/models/{model} - token-filtered lookup.
// Unknown and token-denied ids both return 404 with the same message, so
// denied models are indistinguishable from missing ones. With
// anthropic-version present the card serializes in the Anthropic shape.
// @Summary      Retrieve model
// @Description  Retrieves one model card by provider/model id. Unknown or token-denied
// @Description  ids return 404. Dual-serves the Anthropic model shape when
// @Description  anthropic-version is present.
// @Tags         OpenAI API
// @Tags         Anthropic API
// @Produce      json
// @Param        model path string true "Model id (provider/model)"
// @Param        anthropic-version header string false "Anthropic API version (accepted, never pinned)"
// @Param        x-api-key header string false "Router token alias for Authorization: Bearer"
// @Success      200 {object} models.ModelEntry "Model card (Anthropic shape when anthropic-version is present)"
// @Failure      401 {object} models.OpenAIError "Unauthorized - invalid or missing token"
// @Failure      404 {object} models.OpenAIError "Unknown or denied model"
// @Router       /v1/models/{model} [get]
// @Security     BearerAuth
type visibleModelLookup struct {
	entry           models.ModelEntry
	endpoints       []string
	modelView       *modelinfo.ModelView
	virtualAgent    *models.VirtualModel
	virtualMetadata virtual.Metadata
}

func (h *Handler) lookupVisibleModel(w http.ResponseWriter, r *http.Request, grant *models.Grant, modelPath string) (visibleModelLookup, bool) {
	modelPath = strings.TrimSuffix(modelPath, "/")
	if modelPath == "" {
		h.logValidationFailure(r, "", "invalid_request_error")
		h.writeCompatError(w, r, http.StatusBadRequest, "invalid_request_error", "model id is required", stringPointer("model"))
		return visibleModelLookup{}, false
	}
	modelID := models.ModelId(modelPath)
	providerID, modelName, err := modelID.Parse()
	if err != nil || providerID == "" || modelName == "" {
		h.logValidationFailure(r, modelID, "not_found")
		h.writeCompatError(w, r, http.StatusNotFound, "not_found", fmt.Sprintf("The model '%s' does not exist", modelPath), nil)
		return visibleModelLookup{}, false
	}
	if grant != nil && !grant.Rules.Allows(modelID) {
		if h.logger != nil {
			h.logger.Debug("Retrieve model hidden by token rules",
				"endpoint", endpointFromRequest(r),
				"code", "not_found",
				"model", string(modelID),
				"provider_id", providerID)
		}
		h.writeCompatError(w, r, http.StatusNotFound, "not_found", fmt.Sprintf("The model '%s' does not exist", modelPath), nil)
		return visibleModelLookup{}, false
	}
	exists := false
	var ownedBy string
	var created int64
	var modelView *modelinfo.ModelView
	var virtualAgent *models.VirtualModel
	var virtualMetadata virtual.Metadata
	if providerID == provider.TypeVirtual && h.virtualSvc != nil {
		if agent, err := h.virtualSvc.Get(r.Context(), modelName); err == nil && !agent.Disabled && !agent.Hidden {
			if h.modelInfoSvc != nil {
				need := map[string][]string{}
				for _, entry := range agent.Models {
					memberProviderID, memberName, parseError := entry.ModelID.Parse()
					if parseError != nil {
						if h.logger != nil {
							h.logger.Warn("Retrieve model virtual member skipped",
								"endpoint", endpointFromRequest(r),
								"code", "not_found",
								"model", string(entry.ModelID))
						}
						continue
					}
					need[memberProviderID] = append(need[memberProviderID], memberName)
				}
				var members []modelinfo.ModelView
				for memberProviderID, memberNames := range need {
					memberViews, viewError := h.modelInfoSvc.PeekMergedView(r.Context(), memberProviderID)
					if viewError != nil {
						if h.logger != nil {
							h.logger.Warn("Retrieve model provider view unavailable",
								"endpoint", endpointFromRequest(r),
								"code", "model_not_found",
								"model", provider.TypeVirtual+"/"+agent.ID,
								"provider_id", memberProviderID,
								"error", viewError)
						}
						continue
					}
					byName := make(map[string]modelinfo.ModelView, len(memberViews))
					for _, view := range memberViews {
						if !view.Disabled {
							byName[view.Name] = view
						}
					}
					for _, memberName := range memberNames {
						memberView, ok := byName[memberName]
						if !ok {
							if h.logger != nil {
								h.logger.Warn("Retrieve model virtual member skipped",
									"endpoint", endpointFromRequest(r),
									"code", "not_found",
									"model", memberProviderID+"/"+memberName,
									"provider_id", memberProviderID)
							}
							continue
						}
						members = append(members, memberView)
					}
				}
				if len(members) > 0 {
					exists = true
					ownedBy = provider.TypeVirtual
					created = agent.CreatedAt.Unix()
					virtualAgent = agent
					memberInfos := make([]models.ModelInfo, 0, len(members))
					for _, memberView := range members {
						memberInfos = append(memberInfos, memberView.ModelInfo)
					}
					virtualMetadata = virtual.FoldMembers(memberInfos)
				} else if h.logger != nil {
					h.logger.Warn("Retrieve model virtual model hidden",
						"endpoint", endpointFromRequest(r),
						"code", "model_not_found",
						"model", provider.TypeVirtual+"/"+agent.ID,
						"provider_id", provider.TypeVirtual)
				}
			}
		}
	} else if h.providerSvc != nil && h.modelInfoSvc != nil {
		if providerInstance, err := h.providerSvc.Get(r.Context(), providerID); err == nil && !providerInstance.Disabled && h.providerSvc.IsTypeAvailable(providerInstance.TypeKey) {
			ownedBy = providerInstance.TypeKey
			created = providerInstance.CreatedAt.Unix()
			if views, err := h.modelInfoSvc.MergedView(r.Context(), providerID); err == nil {
				for i := range views {
					if views[i].Name == modelName && !views[i].Disabled && !views[i].Hidden {
						exists = true
						modelView = &views[i]
						break
					}
				}
			}
		}
	}
	if !exists {
		h.logValidationFailure(r, modelID, "not_found")
		h.writeCompatError(w, r, http.StatusNotFound, "not_found", fmt.Sprintf("The model '%s' does not exist", modelPath), nil)
		return visibleModelLookup{}, false
	}
	if h.logger != nil {
		h.logger.Debug("Retrieve model succeeded",
			"endpoint", endpointFromRequest(r),
			"model", string(modelID),
			"provider_id", providerID)
	}
	entry := models.ModelEntry{
		ID:      modelPath,
		Object:  "model",
		Created: created,
		OwnedBy: ownedBy,
	}
	var endpoints []string
	if virtualAgent != nil {
		entry.Name = virtualAgent.Name
		entry.Description = virtualAgent.Description
		entry.ContextLength = virtualMetadata.ContextLength
		entry.MaxCompletionTokens = virtualMetadata.MaxCompletionTokens
		entry.Capabilities = virtualMetadata.Capabilities
		entry.Reasoning = virtualMetadata.Reasoning
		entry.SupportedParameters = virtualMetadata.SupportedParameters
	}
	if modelView != nil {
		endpoints = modelView.Endpoints
		entry.Name = modelView.DisplayName
		entry.Description = modelView.Description
		entry.ContextLength = modelView.ContextWindow
		entry.MaxCompletionTokens = modelView.MaxTokens
		entry.Reasoning = modelView.Reasoning
		entry.SupportedParameters = modelView.SupportedParameters
	}
	return visibleModelLookup{
		entry:           entry,
		endpoints:       endpoints,
		modelView:       modelView,
		virtualAgent:    virtualAgent,
		virtualMetadata: virtualMetadata,
	}, true
}

func (h *Handler) retrieveModel(w http.ResponseWriter, r *http.Request, grant *models.Grant) {
	modelPath := strings.TrimPrefix(r.URL.Path, "/v1/models/")
	if modelPath == "" || modelPath == r.URL.Path {
		if pathValue := r.PathValue("model"); pathValue != "" {
			modelPath = pathValue
		}
	}
	lookup, ok := h.lookupVisibleModel(w, r, grant, modelPath)
	if !ok {
		return
	}
	if isAnthropicStyle(r) {
		echoAnthropicVersion(w, r)
		entry := models.AnthropicModelEntry{Type: "model", ID: lookup.entry.ID, DisplayName: lookup.entry.Name}
		if lookup.entry.Created > 0 {
			entry.CreatedAt = time.Unix(lookup.entry.Created, 0).UTC().Format(time.RFC3339)
		}
		h.writeJSON(w, http.StatusOK, entry)
		return
	}
	output := map[string]any{
		"id":       lookup.entry.ID,
		"object":   "model",
		"created":  lookup.entry.Created,
		"owned_by": lookup.entry.OwnedBy,
	}
	if lookup.virtualAgent != nil {
		output["name"] = lookup.virtualAgent.Name
		if lookup.virtualAgent.Description != "" {
			output["description"] = lookup.virtualAgent.Description
		}
		if lookup.virtualMetadata.ContextLength > 0 {
			output["context_length"] = lookup.virtualMetadata.ContextLength
		}
		if lookup.virtualMetadata.MaxCompletionTokens > 0 {
			output["max_completion_tokens"] = lookup.virtualMetadata.MaxCompletionTokens
		}
		if len(lookup.virtualMetadata.Capabilities) > 0 {
			output["capabilities"] = lookup.virtualMetadata.Capabilities
		}
		if len(lookup.virtualMetadata.InputModalities) > 0 || len(lookup.virtualMetadata.OutputModalities) > 0 {
			output["architecture"] = map[string]any{
				"input_modalities":  lookup.virtualMetadata.InputModalities,
				"output_modalities": lookup.virtualMetadata.OutputModalities,
				"modality":          models.JoinModalities(lookup.virtualMetadata.InputModalities) + "->" + models.JoinModalities(lookup.virtualMetadata.OutputModalities),
			}
		}
		if lookup.virtualMetadata.Reasoning != nil {
			output["reasoning"] = lookup.virtualMetadata.Reasoning
		}
		if len(lookup.virtualMetadata.SupportedParameters) > 0 {
			output["supported_parameters"] = lookup.virtualMetadata.SupportedParameters
		}
	}
	if lookup.modelView != nil {
		if lookup.modelView.DisplayName != "" {
			output["name"] = lookup.modelView.DisplayName
		}
		if lookup.modelView.Description != "" {
			output["description"] = lookup.modelView.Description
		}
		if lookup.modelView.ContextWindow > 0 {
			output["context_length"] = lookup.modelView.ContextWindow
		}
		if lookup.modelView.MaxTokens > 0 {
			output["max_completion_tokens"] = lookup.modelView.MaxTokens
		}
		if len(lookup.modelView.InputModalities) > 0 || len(lookup.modelView.OutputModalities) > 0 {
			output["architecture"] = map[string]any{
				"input_modalities":  lookup.modelView.InputModalities,
				"output_modalities": lookup.modelView.OutputModalities,
				"modality":          models.JoinModalities(lookup.modelView.InputModalities) + "->" + models.JoinModalities(lookup.modelView.OutputModalities),
			}
		}
		if lookup.modelView.Reasoning != nil {
			output["reasoning"] = lookup.modelView.Reasoning
		}
		if len(lookup.modelView.SupportedParameters) > 0 {
			output["supported_parameters"] = lookup.modelView.SupportedParameters
		}
	}
	h.writeJSON(w, http.StatusOK, output)
}

func (h *Handler) notFound(w http.ResponseWriter, r *http.Request) {
	if isGoogleStyle(r) {
		h.writeCompatError(w, r, http.StatusNotFound, apierrors.CodeNotFound, fmt.Sprintf("Invalid URL (%s %s)", r.Method, r.URL.Path), nil)
		return
	}
	h.writeError(w, http.StatusNotFound, "invalid_request_error", fmt.Sprintf("Invalid URL (%s %s)", r.Method, r.URL.Path), nil)
}

func (h *Handler) notFoundWithModelFallback(w http.ResponseWriter, r *http.Request) {
	// Handle slashed ModelIds like kiro/claude-haiku-4.5 which don't match {model} pattern
	if strings.HasPrefix(r.URL.Path, "/v1/models/") && r.URL.Path != "/v1/models/" {
		h.auth(h.retrieveModel)(w, r)
		return
	}
	h.notFound(w, r)
}

// ─────────────────────────────────────────────
// Middleware
// ─────────────────────────────────────────────

type authenticatedHandler func(w http.ResponseWriter, r *http.Request, grant *models.Grant)

// auth resolves the grant of a request. Authorization: Bearer llmr_* and
// the x-api-key: llmr_* alias (Anthropic SDK style) both work on every /v1
// route. Requests from the admin listener skip validation and route with a
// nil grant. Peer requests run under the network grant their link resolved
// and never read a bearer header. Every public request needs a valid token.
// It also attaches the report the router fills for the accounting.
func (h *Handler) auth(next authenticatedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := accounting.WithReport(r.Context())
		if h.maxUploadBytes != nil {
			if limit, err := h.maxUploadBytes(ctx); err == nil && limit > 0 {
				ctx = withMaxUploadBytes(ctx, limit)
			}
		}
		if h.blobStore != nil {
			scope := h.blobStore.NewScope(nil)
			defer scope.Close()
			ctx = blobstore.WithScope(ctx, scope)
		}
		r = r.WithContext(ctx)
		if sessionHeader := strings.TrimSpace(r.Header.Get("X-Session-ID")); sessionHeader != "" {
			r = r.WithContext(dialogue.WithClientSessionID(r.Context(), sessionHeader))
		}
		switch requestsource.SourceFromContext(r.Context()) {
		case requestsource.RequestSourcePrivate:
			next(w, r, nil)
			return
		case requestsource.RequestSourcePeer:
			grant := requestsource.PeerGrantFromContext(r.Context())
			if grant == nil {
				h.logAuthenticationFailure(r, "invalid_request_error")
				h.writeError(w, http.StatusUnauthorized, "invalid_request_error", "The peer request carries no network grant.", nil)
				return
			}
			next(w, r, grant)
			return
		}
		raw := extractToken(r)
		if raw == "" {
			h.logAuthenticationFailure(r, "invalid_request_error")
			if isGoogleStyle(r) {
				h.writeCompatError(w, r, http.StatusUnauthorized, apierrors.CodeMissingToken, "API key is required. Provide it in an x-goog-api-key header, Authorization: Bearer header, or key query parameter.", nil)
				return
			}
			h.writeError(w, http.StatusUnauthorized, "invalid_request_error", "You didn't provide an API key. Provide it in an Authorization: Bearer header or an x-api-key header.", stringPointer("Authorization"))
			return
		}

		token, err := h.tokens.Validate(r.Context(), raw)
		if err != nil {
			if errors.Is(err, apierrors.ErrUnauthorized) {
				h.logAuthenticationFailure(r, "invalid_request_error")
				if isGoogleStyle(r) {
					h.writeCompatError(w, r, http.StatusUnauthorized, apierrors.CodeInvalidToken, "Incorrect API key provided. Use a router token created in the llm-router dashboard.", nil)
					return
				}
				h.writeError(w, http.StatusUnauthorized, "invalid_request_error", "Incorrect API key provided. Use a router token created in the llm-router dashboard.", nil)
				return
			}
			h.logTokenValidationFailure(r, err)
			if isGoogleStyle(r) {
				h.writeCompatError(w, r, http.StatusInternalServerError, apierrors.CodeServerError, "token validation failed", nil)
				return
			}
			h.writeError(w, http.StatusInternalServerError, "server_error", "token validation failed", nil)
			return
		}

		if !h.withinBudget(w, r, token.ID) {
			return
		}
		next(w, r, token.Grant())
	}
}

// withinBudget rejects new work of a router token whose enforced budget is
// spent. Reading models and stored objects stays possible.
func (h *Handler) withinBudget(w http.ResponseWriter, r *http.Request, tokenID string) bool {
	if h.budgets == nil || r.Method != http.MethodPost {
		return true
	}
	exceeded := h.budgets.Exceeded(tokenID)
	if exceeded == nil {
		return true
	}
	message := fmt.Sprintf("The budget %q of this router token is spent.", exceeded.Name)
	if !exceeded.RetryAt.IsZero() {
		message = fmt.Sprintf("The budget %q of this router token is spent until %s.", exceeded.Name, exceeded.RetryAt.UTC().Format(time.RFC3339))
		seconds := max(int(math.Ceil(time.Until(exceeded.RetryAt).Seconds())), 1)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
	}
	if h.logger != nil {
		h.logger.Warn("Budget blocks request", "endpoint", endpointFromRequest(r),
			"code", apierrors.CodeInsufficientQuota, "token_id", tokenID, "budget", exceeded.Name)
	}
	h.writeCompatError(w, r, http.StatusTooManyRequests, apierrors.CodeInsufficientQuota, message, nil)
	return false
}

// ─────────────────────────────────────────────
// Helpers
// ─────────────────────────────────────────────

// extractToken reads the router token from Authorization: Bearer, x-api-key,
// x-goog-api-key, or the ?key= query parameter. Bearer wins when multiple
// credentials are present.
func extractToken(r *http.Request) string {
	if value := r.Header.Get("Authorization"); value != "" {
		if after, ok := strings.CutPrefix(value, "Bearer "); ok {
			if key := strings.TrimSpace(after); key != "" {
				return key
			}
		}
	}
	if value := strings.TrimSpace(r.Header.Get("x-api-key")); value != "" {
		if after, ok := strings.CutPrefix(value, "Bearer "); ok {
			return strings.TrimSpace(after)
		}
		return value
	}
	if value := strings.TrimSpace(r.Header.Get("x-goog-api-key")); value != "" {
		return value
	}
	if r.URL != nil {
		if value := strings.TrimSpace(r.URL.Query().Get("key")); value != "" {
			return value
		}
	}
	return ""
}

// isAnthropicStyle reports whether the request wants Anthropic shapes: the
// anthropic-version header opts a /v1 route into Anthropic serialization
// (success and error envelopes, SSE event names). The header value itself
// is accepted and echoed, never pinned.
func isAnthropicStyle(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("anthropic-version")) != ""
}

// isGoogleStyle reports whether the request targets a Google Gemini endpoint
// or presents an x-goog-api-key header.
func isGoogleStyle(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.URL != nil {
		if strings.HasPrefix(r.URL.Path, "/v1beta") || strings.HasPrefix(r.URL.Path, "/v1internal:") {
			return true
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/models/") {
			return true
		}
	}
	return strings.TrimSpace(r.Header.Get("x-goog-api-key")) != ""
}

func (h *Handler) handleRouterError(w http.ResponseWriter, err error) {
	// Wire only: callers record "Request fails" via logRouterFailure with
	// model context before calling. Shapes stay OpenAI; see compatErrors
	// for the Anthropic translation.
	routerError := h.classifyError(err)
	apierrors.WriteResponseHeaders(w, pluginResponseHeaders(err))
	h.writeError(w, routerError.status, routerError.code, WireMessage(err), nil)
}

// pluginResponseHeaders returns the sanitized response headers a plugin
// attached to its terminal error, or nil. Only unary paths call it: once
// streaming starts, headers no longer reach the client.
func pluginResponseHeaders(err error) map[string]string {
	var providerError *models.ProviderError
	if errors.As(err, &providerError) {
		return providerError.Headers
	}
	return nil
}

// WireMessage renders the client-facing message: the raw plugin message
// for terminal provider errors, the router-authored sentinel text otherwise.
// Every edge (v1 unary, v1 streams, dashboard chat) renders through it.
func WireMessage(err error) string {
	var providerError *models.ProviderError
	if errors.As(err, &providerError) && providerError.Message != "" {
		return providerError.Message
	}
	return err.Error()
}

type routerError struct {
	status int
	code   string
}

func (h *Handler) classifyError(err error) routerError {
	apiError := apierrors.ToAPIError(err)
	return routerError{apiError.Status, apiError.Code}
}

func (h *Handler) writeError(w http.ResponseWriter, status int, code, message string, parameter *string) {
	// Map internal code to OpenAI error type
	errType := errorTypeForCode(code)
	h.writeJSON(w, status, models.OpenAIError{
		Error: models.OpenAIErrorBody{
			Message: message,
			Type:    errType,
			Param:   parameter,
			Code:    code,
		},
	})
}

func stringPointer(text string) *string { return &text }

func errorTypeForCode(code string) string {
	return apierrors.ErrorTypeForCode(code)
}

func (h *Handler) writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		if h != nil && h.logger != nil {
			h.logger.Error("JSON encode error", "error", err)
		}
	}
}
